// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build ignore

// Command compose_pod is the CRI probe for experiments 27-30 (jobs from
// Compose): a hosts file mounted at /etc/hosts, healthchecks through
// ExecSync, two services in one pod, and where a container's root overlay
// keeps its writes. It is a throwaway spike, not product code.
//
// Build for the host it runs on and copy it there:
//
//	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o dist/compose_pod spike/compose_pod/main.go   # smaug
//	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -o dist/compose_pod spike/compose_pod/main.go   # the Mac runner's VM
//
// Then, as a user who may use containerd's socket:
//
//	compose_pod hosts     # experiments 27 and 28
//	compose_pod services  # experiment 29
//	compose_pod overlay   # experiment 30: write -mib MiB as uid 999 and watch memory and disk
//	compose_pod cleanup   # remove every pod this probe made (a failed run leaves its pod)
//
// Common flags: -socket (containerd's CRI socket), -handler (runsc),
// -logdir (an absolute directory containerd may write the pod's logs in; it
// must exist), -keep (leave the pod running). Each subcommand prints what it
// saw, one line per check, and removes its pod unless -keep is given.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	runtimeapi "k8s.io/cri-api/pkg/apis/runtime/v1"

	"allmyram.org/internal/cri"
)

const (
	debianImage   = "docker.io/library/debian:trixie-slim"
	alpineImage   = "docker.io/library/alpine:3.22"
	postgresImage = "docker.io/library/postgres:18"
	emulatorImage = "gcr.io/cloud-spanner-emulator/emulator:1.5.56"

	spikeNamespace = "allmyram-spike"
)

var (
	socket            = flag.String("socket", "/run/containerd/containerd.sock", "containerd's CRI socket")
	handler           = flag.String("handler", "runsc", "CRI runtime handler")
	logDir            = flag.String("logdir", "", "absolute directory for the pod's container logs (must exist; empty: a new directory under /tmp)")
	keep              = flag.Bool("keep", false, "leave the pod running")
	overlayAnnotation = flag.String("overlay-annotation", "", "if set, the pod's dev.gvisor.flag.overlay2 annotation (containerd passes it on only if the runtime's pod_annotations lists it)")
	hostNet           = flag.Bool("hostnet", false, "use the host's network namespace, so the pod needs no CNI network (experiment 30's scratch containerd)")

	mib       = flag.Int("mib", 2048, "overlay: MiB to write")
	diskPath  = flag.String("disk", "/var/lib/containerd", "overlay: a path on the filesystem containerd keeps containers' root filesystems on, for free space")
	watchDir  = flag.String("watch", "", "overlay: a directory to search for files of 64 MiB or more before and after (needs read access, so usually root)")
	writeDir  = flag.String("dir", "/tmp", "overlay: the directory in the container to write into")
	writeUser = flag.Int64("uid", 999, "overlay: the uid that writes")
	limitMiB  = flag.Int("limit", 0, "overlay: if set, write this many MiB to the sandbox cgroup's memory.max before writing (needs write access to it, so usually root)")
)

type probe struct {
	c   *cri.Client
	rt  runtimeapi.RuntimeServiceClient
	pod string
	cfg *runtimeapi.PodSandboxConfig
	ids map[string]string
}

func main() {
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "usage: compose_pod [flags] hosts|services|overlay|cleanup\n")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() != 1 {
		flag.Usage()
		os.Exit(2)
	}
	ctx := context.Background()
	c, err := cri.New(*socket)
	check(err)
	defer c.Close()
	conn, err := grpc.NewClient("unix://"+*socket, grpc.WithTransportCredentials(insecure.NewCredentials()))
	check(err)
	defer conn.Close()
	p := &probe{c: c, rt: runtimeapi.NewRuntimeServiceClient(conn), ids: map[string]string{}}

	switch flag.Arg(0) {
	case "hosts":
		p.hosts(ctx)
	case "services":
		p.services(ctx)
	case "overlay":
		p.overlay(ctx)
	case "cleanup":
		p.cleanup(ctx)
	default:
		flag.Usage()
		os.Exit(2)
	}
}

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "compose_pod:", err)
		os.Exit(1)
	}
}

func say(format string, args ...any) {
	fmt.Printf("%s "+format+"\n", append([]any{time.Now().Format("15:04:05.000")}, args...)...)
}

// cleanup removes every pod in the probe's namespace.
func (p *probe) cleanup(ctx context.Context) {
	r, err := p.rt.ListPodSandbox(ctx, &runtimeapi.ListPodSandboxRequest{})
	check(err)
	for _, pod := range r.Items {
		if pod.GetMetadata().GetNamespace() != spikeNamespace {
			continue
		}
		check(p.c.RemovePod(ctx, pod.Id))
		say("removed pod %s (%s)", pod.Id[:12], pod.GetMetadata().GetName())
	}
}

// startPod runs a pod named name under the handler, logging to -logdir.
func (p *probe) startPod(ctx context.Context, name string) {
	dir := *logDir
	if dir == "" {
		d, err := os.MkdirTemp("", "compose_pod-logs-")
		check(err)
		check(os.Chmod(d, 0o755))
		dir = d
	}
	uid := fmt.Sprintf("%s-%d", name, time.Now().UnixNano())
	ns := &runtimeapi.NamespaceOption{Network: runtimeapi.NamespaceMode_POD, Pid: runtimeapi.NamespaceMode_POD, Ipc: runtimeapi.NamespaceMode_POD}
	if *hostNet {
		ns.Network = runtimeapi.NamespaceMode_NODE
	}
	p.cfg = &runtimeapi.PodSandboxConfig{
		Metadata:     &runtimeapi.PodSandboxMetadata{Name: name, Uid: uid, Namespace: spikeNamespace},
		Hostname:     name,
		LogDirectory: filepath.Join(dir, uid),
		Linux: &runtimeapi.LinuxPodSandboxConfig{
			SecurityContext: &runtimeapi.LinuxSandboxSecurityContext{NamespaceOptions: ns},
		},
	}
	if *overlayAnnotation != "" {
		p.cfg.Annotations = map[string]string{"dev.gvisor.flag.overlay2": *overlayAnnotation}
	}
	check(os.MkdirAll(p.cfg.LogDirectory, 0o755))
	start := time.Now()
	id, err := p.c.RunPod(ctx, p.cfg, *handler)
	check(err)
	p.pod = id
	say("pod %s started in %.1fs (logs in %s)", id[:12], time.Since(start).Seconds(), p.cfg.LogDirectory)
}

func (p *probe) stopPod(ctx context.Context) {
	if *keep {
		say("pod %s kept (-keep)", p.pod[:12])
		return
	}
	check(p.c.RemovePod(ctx, p.pod))
	say("pod %s removed", p.pod[:12])
}

// container starts one container in the pod. user < 0 keeps the image's own user.
func (p *probe) container(ctx context.Context, name, image string, command []string, env map[string]string, mounts []*runtimeapi.Mount, user int64) {
	check(p.c.EnsureImage(ctx, image))
	sec := &runtimeapi.LinuxContainerSecurityContext{NamespaceOptions: p.cfg.Linux.SecurityContext.NamespaceOptions}
	if user >= 0 {
		sec.RunAsUser = &runtimeapi.Int64Value{Value: user}
	}
	var envs []*runtimeapi.KeyValue
	for k, v := range env {
		envs = append(envs, &runtimeapi.KeyValue{Key: k, Value: []byte(v)})
	}
	cfg := &runtimeapi.ContainerConfig{
		Metadata: &runtimeapi.ContainerMetadata{Name: name},
		Image:    &runtimeapi.ImageSpec{Image: image},
		Command:  command,
		Envs:     envs,
		Mounts:   mounts,
		LogPath:  name + ".log",
		Linux:    &runtimeapi.LinuxContainerConfig{SecurityContext: sec},
	}
	id, err := p.c.StartContainer(ctx, p.pod, cfg, p.cfg)
	check(err)
	p.ids[name] = id
	say("container %s (%s) started", name, image)
}

// exec runs argv in a container through ExecSync and reports what came back.
func (p *probe) exec(ctx context.Context, name string, timeout int64, argv ...string) (int32, string, error, time.Duration) {
	start := time.Now()
	r, err := p.rt.ExecSync(ctx, &runtimeapi.ExecSyncRequest{ContainerId: p.ids[name], Cmd: argv, Timeout: timeout})
	took := time.Since(start)
	if err != nil {
		return -1, "", err, took
	}
	out := strings.TrimSpace(string(r.Stdout))
	if e := strings.TrimSpace(string(r.Stderr)); e != "" {
		out += " [stderr: " + e + "]"
	}
	return r.ExitCode, out, nil, took
}

func (p *probe) report(ctx context.Context, name string, timeout int64, argv ...string) int32 {
	code, out, err, took := p.exec(ctx, name, timeout, argv...)
	if err != nil {
		say("%s: %q -> error after %.2fs: %v", name, argv, took.Seconds(), err)
		return -1
	}
	if len(out) > 2000 {
		out = fmt.Sprintf("%s... (%d bytes)", out[:80], len(out))
	}
	say("%s: %q -> exit %d after %.2fs: %s", name, argv, code, took.Seconds(), out)
	return code
}

// writeHosts writes a hosts file mapping names to the loopback addresses and
// returns its path. The file is world-readable: the sandbox's gofer reads it.
func writeHosts(names ...string) string {
	dir, err := os.MkdirTemp("", "compose_pod-hosts-")
	check(err)
	check(os.Chmod(dir, 0o755))
	line := strings.Join(names, " ")
	content := fmt.Sprintf("127.0.0.1 %s\n::1 %s\n", line, line)
	path := filepath.Join(dir, "hosts")
	check(os.WriteFile(path, []byte(content), 0o644))
	return path
}

func hostsMount(path string) []*runtimeapi.Mount {
	return []*runtimeapi.Mount{{ContainerPath: "/etc/hosts", HostPath: path, Readonly: true}}
}

// hosts is experiments 27 and 28.
func (p *probe) hosts(ctx context.Context) {
	hostsFile := writeHosts("localhost", "svc-a", "svc-b")
	p.startPod(ctx, "exp27")
	defer p.stopPod(ctx)
	sleep := []string{"sleep", "infinity"}
	p.container(ctx, "glibc", debianImage, sleep, nil, hostsMount(hostsFile), -1)
	p.container(ctx, "musl", alpineImage, sleep, nil, hostsMount(hostsFile), -1)
	p.container(ctx, "control", debianImage, sleep, nil, nil, -1)

	say("== experiment 27: the hosts file")
	for _, n := range []string{"glibc", "musl", "control"} {
		p.report(ctx, n, 10, "cat", "/etc/hosts")
		p.report(ctx, n, 10, "sh", "-c", "grep -E ' /etc/hosts ' /proc/mounts || echo no /etc/hosts mount listed")
	}
	for _, n := range []string{"glibc", "musl"} {
		p.report(ctx, n, 10, "getent", "hosts", "svc-b")
		p.report(ctx, n, 10, "getent", "hosts", "svc-a")
		p.report(ctx, n, 10, "getent", "ahostsv4", "svc-b")
		p.report(ctx, n, 10, "getent", "hosts", "localhost")
		p.report(ctx, n, 10, "sh", "-c", "echo x > /etc/hosts")
	}
	p.report(ctx, "control", 10, "getent", "hosts", "svc-b")

	say("== experiment 28: ExecSync as a healthcheck")
	p.report(ctx, "glibc", 10, "true")
	p.report(ctx, "glibc", 10, "false")
	p.report(ctx, "glibc", 10, "/bin/sh", "-c", "echo checking; exit 3")
	// Neither image has ps; read the process table from /proc.
	procs := "for d in /proc/[0-9]*; do tr '\\0' ' ' < $d/cmdline 2>/dev/null; echo; done | grep -c '^sleep 30' || true"
	p.report(ctx, "glibc", 2, "sleep", "30")
	p.report(ctx, "glibc", 10, "sh", "-c", procs)
	p.report(ctx, "musl", 2, "sleep", "30")
	p.report(ctx, "musl", 10, "sh", "-c", procs)
	p.report(ctx, "glibc", 0, "sleep", "3")
	p.report(ctx, "glibc", 10, "no-such-binary")
	p.report(ctx, "glibc", 10, "/bin/sh", "-c", "no-such-binary")
	p.report(ctx, "glibc", 10, "sh", "-c", "head -c 100000 /dev/zero | tr '\\0' x")
	// Control for the count above: a sleep 30 left running is counted.
	p.report(ctx, "glibc", 10, "sh", "-c", "sleep 30 >/dev/null 2>&1 & sleep 0.2; "+procs)
}

// services is experiment 29.
func (p *probe) services(ctx context.Context) {
	hostsFile := writeHosts("localhost", "exp29", "postgres", "spanner-emulator")
	p.startPod(ctx, "exp29")
	defer p.stopPod(ctx)
	start := time.Now()
	p.container(ctx, "postgres", postgresImage, nil, map[string]string{"POSTGRES_PASSWORD": "spike"}, hostsMount(hostsFile), -1)
	p.container(ctx, "spanner-emulator", emulatorImage, nil, nil, hostsMount(hostsFile), -1)
	mainScript := `getent hosts postgres spanner-emulator;
until pg_isready -h postgres -p 5432 -U postgres; do sleep 0.5; done; echo main: postgres reached by name;
until (exec 3<>/dev/tcp/spanner-emulator/9010) 2>/dev/null; do sleep 0.5; done; echo main: spanner-emulator:9010 reached by name;
until (exec 3<>/dev/tcp/spanner-emulator/9020) 2>/dev/null; do sleep 0.5; done; echo main: spanner-emulator:9020 reached by name;
sleep infinity`
	p.container(ctx, "main", postgresImage, []string{"bash", "-c", mainScript}, nil, hostsMount(hostsFile), 1000)

	say("== experiment 29: postgres and the Spanner emulator in one pod")
	for {
		code, out, err, took := p.exec(ctx, "postgres", 5, "pg_isready", "-U", "postgres")
		if err != nil {
			say("postgres: pg_isready -> error after %.2fs: %v", took.Seconds(), err)
		} else {
			say("postgres: pg_isready -> exit %d: %s", code, out)
		}
		if err == nil && code == 0 {
			say("postgres ready by ExecSync %.1fs after its container was created", time.Since(start).Seconds())
			break
		}
		if time.Since(start) > 3*time.Minute {
			say("postgres not ready after 3 minutes")
			break
		}
		time.Sleep(time.Second)
	}
	p.report(ctx, "postgres", 10, "id")
	p.report(ctx, "postgres", 10, "sh", "-c", "ps -eo user,pid,args | head -20")
	p.report(ctx, "postgres", 10, "sh", "-c", "ls -ld /var/lib/postgresql /var/lib/postgresql/*; touch /var/lib/postgresql/probe && echo writable as $(id -un)")
	p.report(ctx, "postgres", 10, "psql", "-U", "postgres", "-tAc", "select version()")
	p.report(ctx, "spanner-emulator", 10, "id")
	p.report(ctx, "spanner-emulator", 10, "/bin/sh", "-c", "true")
	p.report(ctx, "main", 10, "id")
	// Without -U, libpq looks the uid up in /etc/passwd, which has no 1000.
	p.report(ctx, "main", 10, "pg_isready", "-h", "postgres")

	deadline := time.Now().Add(2 * time.Minute)
	mainLog := filepath.Join(p.cfg.LogDirectory, "main.log")
	for {
		b, _ := os.ReadFile(mainLog)
		if strings.Contains(string(b), "9020 reached") || time.Now().After(deadline) {
			break
		}
		time.Sleep(time.Second)
	}
	for _, n := range []string{"main", "spanner-emulator", "postgres"} {
		b, err := os.ReadFile(filepath.Join(p.cfg.LogDirectory, n+".log"))
		if err != nil {
			say("%s log: %v", n, err)
			continue
		}
		lines := strings.Split(strings.TrimSpace(string(b)), "\n")
		if len(lines) > 12 {
			lines = lines[len(lines)-12:]
		}
		say("%s log (last %d lines):\n  %s", n, len(lines), strings.Join(lines, "\n  "))
	}
	for _, n := range []string{"postgres", "spanner-emulator", "main"} {
		st, err := p.c.ContainerStatus(ctx, p.pod, n)
		check(err)
		say("%s state %v", n, st.GetState())
	}
}

// overlay is experiment 30: write -mib MiB inside a container and watch the
// sandbox cgroup's memory and the host's free space.
func (p *probe) overlay(ctx context.Context) {
	var before []string
	if *watchDir != "" {
		before = bigFiles(*watchDir)
		say("files of 64 MiB or more under %s before: %v", *watchDir, before)
	}
	p.startPod(ctx, "exp30")
	removed := false
	defer func() {
		if !removed {
			p.stopPod(ctx)
		}
	}()
	p.container(ctx, "writer", debianImage, []string{"sleep", "infinity"}, nil, nil, *writeUser)
	cg := p.sandboxCgroup(ctx)
	say("sandbox cgroup %s", cg)
	if *limitMiB > 0 {
		check(os.WriteFile(filepath.Join(cg, "memory.max"), []byte(fmt.Sprint(*limitMiB<<20)), 0o644))
		say("sandbox cgroup memory.max set to %d MiB", *limitMiB)
	}
	free0 := freeMiB(*diskPath)
	p.memory(cg, "before")
	p.report(ctx, "writer", 10, "sh", "-c", "id; df -m / | tail -1; grep ' / ' /proc/mounts")
	file := filepath.Join(*writeDir, "big")
	code := p.report(ctx, "writer", 900, "sh", "-c",
		fmt.Sprintf("dd if=/dev/urandom of=%s bs=1M count=%d 2>&1 | tail -4; sync; ls -l %s; df -m / | tail -1", file, *mib, file))
	p.memory(cg, "after the write")
	free1 := freeMiB(*diskPath)
	say("free space on %s: %d MiB before, %d MiB after (%+d MiB)", *diskPath, free0, free1, free1-free0)
	if *watchDir != "" {
		say("files of 64 MiB or more under %s with the pod up: %v", *watchDir, bigFiles(*watchDir))
	}
	_ = code
	if *keep {
		say("pod %s kept (-keep)", p.pod[:12])
		removed = true
		return
	}
	p.stopPod(ctx)
	removed = true
	time.Sleep(2 * time.Second)
	free2 := freeMiB(*diskPath)
	say("free space on %s after removing the pod: %d MiB (%+d MiB against before)", *diskPath, free2, free2-free0)
	if _, err := os.Stat(cg); err == nil {
		say("sandbox cgroup %s still exists", cg)
	} else {
		say("sandbox cgroup gone")
	}
	if *watchDir != "" {
		say("files of 64 MiB or more under %s after removal: %v", *watchDir, bigFiles(*watchDir))
	}
}

// sandboxCgroup finds the pod sandbox's cgroup directory through the
// sandbox process's /proc/PID/cgroup.
func (p *probe) sandboxCgroup(ctx context.Context) string {
	r, err := p.rt.PodSandboxStatus(ctx, &runtimeapi.PodSandboxStatusRequest{PodSandboxId: p.pod, Verbose: true})
	check(err)
	var info struct {
		Pid int `json:"pid"`
	}
	check(json.Unmarshal([]byte(r.Info["info"]), &info))
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", info.Pid))
	check(err)
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if rest, ok := strings.CutPrefix(l, "0::"); ok {
			return filepath.Join("/sys/fs/cgroup", rest)
		}
	}
	check(fmt.Errorf("no cgroup v2 line in /proc/%d/cgroup: %s", info.Pid, b))
	return ""
}

func (p *probe) memory(cg, when string) {
	cur, err := os.ReadFile(filepath.Join(cg, "memory.current"))
	check(err)
	stat, err := os.ReadFile(filepath.Join(cg, "memory.stat"))
	check(err)
	var fields []string
	for _, l := range strings.Split(string(stat), "\n") {
		f := strings.Fields(l)
		if len(f) == 2 {
			switch f[0] {
			case "anon", "file", "shmem", "file_dirty", "file_writeback", "file_mapped":
				var n int64
				fmt.Sscan(f[1], &n)
				fields = append(fields, fmt.Sprintf("%s=%dMiB", f[0], n>>20))
			}
		}
	}
	var n int64
	fmt.Sscan(strings.TrimSpace(string(cur)), &n)
	var peak int64
	if b, err := os.ReadFile(filepath.Join(cg, "memory.peak")); err == nil {
		fmt.Sscan(strings.TrimSpace(string(b)), &peak)
	}
	events, _ := os.ReadFile(filepath.Join(cg, "memory.events"))
	say("memory %s: current=%dMiB peak=%dMiB %s; events: %s", when, n>>20, peak>>20, strings.Join(fields, " "),
		strings.Join(strings.Fields(string(events)), " "))
}

func freeMiB(path string) int64 {
	var st syscall.Statfs_t
	check(syscall.Statfs(path, &st))
	return int64(st.Bavail) * int64(st.Bsize) >> 20
}

func bigFiles(root string) []string {
	var out []string
	filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		if fi, err := d.Info(); err == nil && fi.Size() >= 64<<20 {
			var st syscall.Stat_t
			syscall.Stat(path, &st)
			out = append(out, fmt.Sprintf("%s (%d MiB apparent, %d MiB on disk)", path, fi.Size()>>20, st.Blocks*512>>20))
		}
		return nil
	})
	return out
}
