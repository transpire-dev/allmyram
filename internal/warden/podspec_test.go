// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package warden

import (
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/net/http/httpproxy"
	runtimeapi "k8s.io/cri-api/pkg/apis/runtime/v1"

	"allmyram.org/job"
)

// podAddresses opens every container's NO_PROXY: the names and addresses
// by which a process in the pod dials the pod itself, in the forms clients
// match (see TestNoProxyKeepsThePodsOwnTrafficOffTheProxy).
const podAddresses = "localhost,127.0.0.1,::1,0.0.0.0,::"

const (
	testUID = 1500
	testGID = 1501
	testRun = "r-0123456789abcdef"
)

func testJob() job.Job {
	return job.Job{
		Image:      "golang:1.27",
		Command:    []string{"go", "test", "./..."},
		Env:        map[string]string{"FOO": "bar"},
		WorkingDir: "sub/dir",
		Limits:     job.Limits{MemoryBytes: 1 << 30, CPUMillis: 2000, Pids: 512},
		Services: []job.Service{
			{Name: "db", Image: "postgres:18", Env: map[string]string{"POSTGRES_PASSWORD": "x"}},
			{Name: "cache", Image: "redis:8"},
		},
	}
}

// workspaceDirs makes a workspace root holding a workspace and a hosts file
// for testRun, with symlinks resolved.
func workspaceDirs(t *testing.T) (root, workspace string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	workspace = filepath.Join(root, testRun)
	if err := os.Mkdir(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(HostsFile(root, testRun), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	return root, workspace
}

func build(t *testing.T, j job.Job) (PodSpec, string, string) {
	t.Helper()
	root, ws := workspaceDirs(t)
	spec, err := BuildPodSpec(testRun, j, "allmyram.slice/run-"+testRun, root, "/var/log/allmyram/"+testRun, "", testUID, testGID)
	if err != nil {
		t.Fatal(err)
	}
	return spec, root, ws
}

func allContainers(s PodSpec) []*runtimeapi.ContainerConfig {
	return append(append([]*runtimeapi.ContainerConfig{}, s.Services...), s.Main)
}

func envMap(c *runtimeapi.ContainerConfig) map[string]string {
	m := map[string]string{}
	for _, kv := range c.Envs {
		m[kv.Key] = string(kv.Value)
	}
	return m
}

func TestPodSpecIsConfined(t *testing.T) {
	spec, _, ws := build(t, testJob())

	if got := spec.Sandbox.Linux.CgroupParent; got != "allmyram.slice/run-"+testRun {
		t.Errorf("CgroupParent = %q", got)
	}
	if got := spec.Sandbox.Labels[LabelRunID]; got != testRun {
		t.Errorf("run-id label = %q", got)
	}
	sb := spec.Sandbox.Linux.SecurityContext
	if sb == nil || sb.Privileged {
		t.Fatalf("sandbox security context = %v", sb)
	}
	assertPodNamespaces(t, "sandbox", sb.NamespaceOptions)
	assertNoUnconfined(t, "sandbox", sb.Seccomp, sb.Apparmor)
	if len(spec.Sandbox.Annotations) != 0 || len(spec.Sandbox.Linux.Sysctls) != 0 {
		t.Errorf("sandbox annotations %v or sysctls %v set", spec.Sandbox.Annotations, spec.Sandbox.Linux.Sysctls)
	}

	if len(spec.Services) != 2 {
		t.Fatalf("got %d services", len(spec.Services))
	}
	for _, c := range allContainers(spec) {
		sc := c.Linux.SecurityContext
		if sc == nil {
			t.Fatalf("%s: no security context", c.Metadata.Name)
		}
		if sc.Privileged {
			t.Errorf("%s: privileged", c.Metadata.Name)
		}
		if sc.Capabilities != nil && len(sc.Capabilities.AddCapabilities) != 0 {
			t.Errorf("%s: adds capabilities %v", c.Metadata.Name, sc.Capabilities.AddCapabilities)
		}
		assertPodNamespaces(t, c.Metadata.Name, sc.NamespaceOptions)
		assertNoUnconfined(t, c.Metadata.Name, sc.Seccomp, sc.Apparmor)
		if len(c.Annotations) != 0 || len(c.Devices) != 0 || len(c.CDIDevices) != 0 {
			t.Errorf("%s: annotations %v, devices %v or CDI devices %v set", c.Metadata.Name, c.Annotations, c.Devices, c.CDIDevices)
		}
		for _, m := range c.Mounts {
			if c != spec.Main && m.ContainerPath != hostsMount {
				t.Errorf("%s: has mount %v; only main may mount anything but the hosts file", c.Metadata.Name, m)
			}
		}
	}

	if len(spec.Main.Mounts) != 2 {
		t.Fatalf("main mounts = %v, want the workspace and the hosts file", spec.Main.Mounts)
	}
	m := spec.Main.Mounts[0]
	if m.HostPath != ws || m.ContainerPath != "/workspace" {
		t.Errorf("main mount = %s -> %s", m.HostPath, m.ContainerPath)
	}
}

func assertNoUnconfined(t *testing.T, who string, profiles ...*runtimeapi.SecurityProfile) {
	t.Helper()
	for _, p := range profiles {
		if p != nil && p.ProfileType == runtimeapi.SecurityProfile_Unconfined {
			t.Errorf("%s: unconfined security profile", who)
		}
	}
}

// assertPodNamespaces checks that the containers share the pod's network, so
// the job reaches its services on localhost, and that each has its own pid
// namespace, so a service running as root can't reach the job's files through
// /proc/<pid>/root. Ipc is POD: see BuildPodSpec.
func assertPodNamespaces(t *testing.T, who string, o *runtimeapi.NamespaceOption) {
	t.Helper()
	if o == nil {
		t.Errorf("%s: no namespace options", who)
		return
	}
	if o.Network != runtimeapi.NamespaceMode_POD || o.Pid != runtimeapi.NamespaceMode_CONTAINER || o.Ipc != runtimeapi.NamespaceMode_POD {
		t.Errorf("%s: namespaces net=%v pid=%v ipc=%v, want net and ipc POD, pid CONTAINER", who, o.Network, o.Pid, o.Ipc)
	}
}

func TestPodSpecRunsMainAsGivenUser(t *testing.T) {
	spec, _, _ := build(t, testJob())
	sc := spec.Main.Linux.SecurityContext
	if sc.RunAsUser == nil || sc.RunAsUser.Value != testUID {
		t.Errorf("main RunAsUser = %v, want %d", sc.RunAsUser, testUID)
	}
	if sc.RunAsGroup == nil || sc.RunAsGroup.Value != testGID {
		t.Errorf("main RunAsGroup = %v, want %d", sc.RunAsGroup, testGID)
	}
	if !sc.NoNewPrivs {
		t.Error("main does not set NoNewPrivs")
	}
	if sc.Capabilities == nil || !slices.Equal(sc.Capabilities.DropCapabilities, []string{"ALL"}) {
		t.Errorf("main capabilities = %v, want drop ALL", sc.Capabilities)
	}
	for _, c := range spec.Services {
		s := c.Linux.SecurityContext
		if s.NoNewPrivs || (s.Capabilities != nil && len(s.Capabilities.DropCapabilities) != 0) {
			t.Errorf("service %s gets main's privilege drops", c.Metadata.Name)
		}
		if s.RunAsUser != nil || s.RunAsGroup != nil || s.RunAsUsername != "" {
			t.Errorf("service %s overrides the image user", c.Metadata.Name)
		}
	}
}

func TestPodSpecEnv(t *testing.T) {
	spec, _, _ := build(t, testJob())
	env := envMap(spec.Main)
	if env["HTTP_PROXY"] != ProxyURL || env["HTTPS_PROXY"] != ProxyURL {
		t.Errorf("proxy env = %q, %q", env["HTTP_PROXY"], env["HTTPS_PROXY"])
	}
	if want := podAddresses + "," + testRun + ",db,cache"; env["NO_PROXY"] != want {
		t.Errorf("NO_PROXY = %q, want %q", env["NO_PROXY"], want)
	}
	if env["FOO"] != "bar" {
		t.Errorf("job env not passed through: %v", env)
	}
	if want := "/workspace/sub/dir"; spec.Main.WorkingDir != want {
		t.Errorf("WorkingDir = %q, want %q", spec.Main.WorkingDir, want)
	}
	if spec.Main.Image.Image != "golang:1.27" || spec.Main.Command != nil || strings.Join(spec.Main.Args, " ") != "go test ./..." {
		t.Errorf("image/command/args = %v %v %v", spec.Main.Image, spec.Main.Command, spec.Main.Args)
	}
	if env := envMap(spec.Services[0]); env["POSTGRES_PASSWORD"] != "x" {
		t.Errorf("service env = %v", env)
	}
}

func TestPodSpecWorkingDirDefaultsToWorkspace(t *testing.T) {
	j := testJob()
	j.WorkingDir = ""
	spec, _, _ := build(t, j)
	if spec.Main.WorkingDir != "/workspace" {
		t.Errorf("WorkingDir = %q", spec.Main.WorkingDir)
	}
}

func removeDir(t *testing.T, dir string) {
	t.Helper()
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
}

func TestPodSpecRefusesUnsafeWorkspace(t *testing.T) {
	build := func(root, runID string) error {
		_, err := BuildPodSpec(runID, testJob(), "cg", root, "/logs", "", testUID, testGID)
		return err
	}
	wantErr := func(t *testing.T, err error, substr string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), substr) {
			t.Errorf("err = %v, want it to contain %q", err, substr)
		}
	}

	t.Run("symlink at the workspace path", func(t *testing.T) {
		root, ws := workspaceDirs(t)
		removeDir(t, ws)
		if err := os.Symlink("/", ws); err != nil {
			t.Fatal(err)
		}
		wantErr(t, build(root, testRun), "is not a real directory")
	})
	t.Run("file at the workspace path", func(t *testing.T) {
		root, ws := workspaceDirs(t)
		removeDir(t, ws)
		if err := os.WriteFile(ws, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		wantErr(t, build(root, testRun), "is not a real directory")
	})
	t.Run("missing workspace", func(t *testing.T) {
		root, ws := workspaceDirs(t)
		removeDir(t, ws)
		wantErr(t, build(root, testRun), "podspec: workspace:")
	})
	t.Run("missing root", func(t *testing.T) {
		root, _ := workspaceDirs(t)
		wantErr(t, build(filepath.Join(root, "nope"), testRun), "podspec: workspace root:")
	})
	t.Run("root is a file", func(t *testing.T) {
		root, _ := workspaceDirs(t)
		f := filepath.Join(root, "file")
		if err := os.WriteFile(f, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		wantErr(t, build(f, testRun), "is not a directory")
	})
	for _, id := range []string{"", "r-abc", "../r-0123456789abcdef", "r-0123456789abcdeg", "r-0123456789ABCDEF", "r-0123456789abcdef/x", "x-0123456789abcdef"} {
		t.Run("bad run id "+id, func(t *testing.T) {
			root, _ := workspaceDirs(t)
			wantErr(t, build(root, id), "is not of the form r-<16 hex digits>")
		})
	}
}

func TestPodSpecMountsWorkspaceUnderSymlinkedRoot(t *testing.T) {
	root, ws := workspaceDirs(t)
	link := filepath.Join(t.TempDir(), "rootlink")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	spec, err := BuildPodSpec(testRun, testJob(), "cg", link, "/logs", "", testUID, testGID)
	if err != nil {
		t.Fatal(err)
	}
	if got := spec.Main.Mounts[0].HostPath; got != ws {
		t.Errorf("HostPath = %q, want %q", got, ws)
	}
}

func TestPodSpecRefusesInvalidJob(t *testing.T) {
	root, _ := workspaceDirs(t)
	j := testJob()
	j.Env = map[string]string{"http_proxy": "http://evil"}
	want := j.Validate()
	if want == nil {
		t.Fatal("test job should be invalid")
	}
	_, err := BuildPodSpec(testRun, j, "cg", root, "/logs", "", testUID, testGID)
	if err == nil || err.Error() != want.Error() {
		t.Errorf("err = %v, want %v", err, want)
	}
}

func TestPodSpecMetadataAndLogPaths(t *testing.T) {
	spec, _, _ := build(t, testJob())
	if spec.Sandbox.LogDirectory != "/var/log/allmyram/"+testRun {
		t.Errorf("LogDirectory = %q", spec.Sandbox.LogDirectory)
	}
	if spec.Services[0].Metadata.Name != "db" || spec.Services[1].Metadata.Name != "cache" {
		t.Errorf("service order = %s, %s", spec.Services[0].Metadata.Name, spec.Services[1].Metadata.Name)
	}
	if spec.Services[0].LogPath != "db.log" || spec.Services[1].LogPath != "cache.log" || spec.Main.LogPath != "main.log" {
		t.Errorf("log paths = %q %q %q", spec.Services[0].LogPath, spec.Services[1].LogPath, spec.Main.LogPath)
	}
	if md := spec.Sandbox.Metadata; md.Name != testRun || md.Uid != testRun || md.Namespace != "allmyram" {
		t.Errorf("sandbox metadata = %v", md)
	}
}

func TestPodSpecSandboxHostnameIsRunID(t *testing.T) {
	spec, _, _ := build(t, testJob())
	if spec.Sandbox.Hostname != testRun {
		t.Errorf("sandbox hostname = %q, want %q", spec.Sandbox.Hostname, testRun)
	}
}

func TestPodSpecMainHome(t *testing.T) {
	for name, tc := range map[string]struct {
		jobEnv map[string]string
		want   string
	}{
		"default":           {map[string]string{"FOO": "bar"}, "/tmp"},
		"job sets HOME":     {map[string]string{"HOME": "/workspace/.home"}, "/workspace/.home"},
		"job sets it empty": {map[string]string{"HOME": ""}, "/tmp"},
	} {
		j := testJob()
		j.Env = tc.jobEnv
		spec, _, _ := build(t, j)
		got, ok := envMap(spec.Main)["HOME"]
		if !ok || got != tc.want {
			t.Errorf("%s: main HOME = %q (set %v), want %q", name, got, ok, tc.want)
		}
		for _, svc := range spec.Services {
			if _, ok := envMap(svc)["HOME"]; ok {
				t.Errorf("%s: service %s got a HOME", name, svc.Metadata.Name)
			}
		}
	}
}

func TestPodSpecAttachesGPUToMainOnly(t *testing.T) {
	root, _ := workspaceDirs(t)
	j := testJob()
	j.GPU = true
	spec, err := BuildPodSpec(testRun, j, "cg", root, "/logs", "nvidia.com/gpu=all", testUID, testGID)
	if err != nil {
		t.Fatal(err)
	}
	if got := spec.Main.CDIDevices; len(got) != 1 || got[0].Name != "nvidia.com/gpu=all" {
		t.Errorf("main CDI devices = %v, want exactly nvidia.com/gpu=all", got)
	}
	for _, svc := range spec.Services {
		if len(svc.CDIDevices) != 0 {
			t.Errorf("service %s got CDI devices %v; only main may have the GPU", svc.Metadata.Name, svc.CDIDevices)
		}
	}
}

func TestPodSpecNoGPUWithoutAsking(t *testing.T) {
	root, _ := workspaceDirs(t)
	spec, err := BuildPodSpec(testRun, testJob(), "cg", root, "/logs", "nvidia.com/gpu=all", testUID, testGID)
	if err != nil {
		t.Fatal(err)
	}
	if len(spec.Main.CDIDevices) != 0 {
		t.Errorf("a job that did not ask for a GPU got CDI devices %v", spec.Main.CDIDevices)
	}
}

func TestPodSpecRefusesGPUWithoutDevice(t *testing.T) {
	root, _ := workspaceDirs(t)
	j := testJob()
	j.GPU = true
	if _, err := BuildPodSpec(testRun, j, "cg", root, "/logs", "", testUID, testGID); err == nil || !strings.Contains(err.Error(), "asks for a GPU") {
		t.Errorf("err = %v, want a refusal saying the job asks for a GPU", err)
	}
}

// padDirs makes <root>/<testRun>.pad-<name> for each name and returns their paths.
func padDirs(t *testing.T, root string, names ...string) []string {
	t.Helper()
	var out []string
	for _, n := range names {
		d := filepath.Join(root, testRun+".pad-"+n)
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
		out = append(out, d)
	}
	return out
}

func padJob() job.Job {
	j := testJob()
	j.Pads = []job.Pad{
		{Name: "go", Scope: job.PadRepo, Path: "/root/go"},
		{Name: "apt", Scope: job.PadGlobal, Path: "/var/cache/apt", ReadOnly: true},
	}
	return j
}

func TestPodSpecMountsPads(t *testing.T) {
	root, ws := workspaceDirs(t)
	pads := padDirs(t, root, "go", "apt")
	spec, err := BuildPodSpec(testRun, padJob(), "cg", root, "/logs", "", testUID, testGID)
	if err != nil {
		t.Fatal(err)
	}
	type mount struct {
		container, host string
		readonly        bool
	}
	var got []mount
	for _, m := range spec.Main.Mounts {
		got = append(got, mount{m.ContainerPath, m.HostPath, m.Readonly})
	}
	want := []mount{
		{workspaceMount, ws, false},
		{"/root/go", pads[0], false},
		{"/var/cache/apt", pads[1], true},
		{hostsMount, HostsFile(root, testRun), true},
	}
	if !slices.Equal(got, want) {
		t.Errorf("mounts = %+v, want %+v", got, want)
	}
	for _, s := range spec.Services {
		if len(s.Mounts) != 1 || s.Mounts[0].ContainerPath != hostsMount {
			t.Errorf("service %s has mounts %v, want only the hosts file", s.Metadata.Name, s.Mounts)
		}
	}
}

func TestPodSpecRefusesUnsafePads(t *testing.T) {
	build := func(root string) error {
		_, err := BuildPodSpec(testRun, padJob(), "cg", root, "/logs", "", testUID, testGID)
		return err
	}
	wantErr := func(t *testing.T, err error, substr string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), substr) {
			t.Errorf("err = %v, want it to contain %q", err, substr)
		}
	}
	t.Run("missing pad", func(t *testing.T) {
		root, _ := workspaceDirs(t)
		padDirs(t, root, "go")
		wantErr(t, build(root), "podspec: pad:")
	})
	t.Run("symlink at a pad", func(t *testing.T) {
		root, _ := workspaceDirs(t)
		padDirs(t, root, "go")
		if err := os.Symlink("/", filepath.Join(root, testRun+".pad-apt")); err != nil {
			t.Fatal(err)
		}
		wantErr(t, build(root), "is not a real directory")
	})
	t.Run("file at a pad", func(t *testing.T) {
		root, _ := workspaceDirs(t)
		padDirs(t, root, "go")
		if err := os.WriteFile(filepath.Join(root, testRun+".pad-apt"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		wantErr(t, build(root), "is not a real directory")
	})
}

func argv(a ...string) *[]string { return &a }

// Entrypoint and command keep Compose's meaning: an entrypoint replaces the
// image's and drops its default command, a command replaces only the default
// command, and an explicitly empty entrypoint runs the command directly.
func TestCommandMapping(t *testing.T) {
	for _, tc := range []struct {
		name             string
		entrypoint       *[]string
		command          *[]string // nil: a service that keeps the image's command
		wantCmd, wantArg []string
	}{
		{"image entrypoint, own command", nil, argv("x", "y"), nil, []string{"x", "y"}},
		{"image entrypoint and command", nil, nil, nil, nil},
		{"own entrypoint and command", argv("e"), argv("x"), []string{"e"}, []string{"x"}},
		{"own entrypoint, no command", argv("e"), nil, []string{"e"}, nil},
		{"empty entrypoint runs the command", argv(), argv("x", "y"), []string{"x", "y"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			check := func(who string, c *runtimeapi.ContainerConfig) {
				t.Helper()
				if !slices.Equal(c.Command, tc.wantCmd) || !slices.Equal(c.Args, tc.wantArg) {
					t.Errorf("%s: Command %q, Args %q; want %q, %q", who, c.Command, c.Args, tc.wantCmd, tc.wantArg)
				}
				if (c.Command == nil) != (tc.wantCmd == nil) || (c.Args == nil) != (tc.wantArg == nil) {
					t.Errorf("%s: Command %#v, Args %#v; want nil exactly where %#v, %#v are", who, c.Command, c.Args, tc.wantCmd, tc.wantArg)
				}
			}

			j := testJob()
			j.Services[0].Entrypoint = tc.entrypoint
			j.Services[0].Command = tc.command
			if tc.command != nil {
				j.Entrypoint = tc.entrypoint
				j.Command = *tc.command
			}
			spec, _, _ := build(t, j)
			check("service", spec.Services[0])
			if tc.command != nil { // the job's own command is required
				check("main", spec.Main)
			}
		})
	}
}

func TestProxyEnvOnEveryContainer(t *testing.T) {
	j := testJob()
	j.Services[0].Aliases = []string{"postgres", "pg.internal"}
	j.Services[1].Aliases = []string{"redis"}
	j.Aliases = []string{"app"}
	spec, _, _ := build(t, j)
	want := map[string]string{
		"HTTP_PROXY":  ProxyURL,
		"HTTPS_PROXY": ProxyURL,
		"NO_PROXY":    podAddresses + "," + testRun + ",db,cache,postgres,pg.internal,redis,app",
	}
	for _, c := range allContainers(spec) {
		env := envMap(c)
		// Clients differ in which spelling they read (curl takes only
		// http_proxy for http URLs), so both carry the same value.
		for k, v := range want {
			for _, key := range []string{k, strings.ToLower(k)} {
				if env[key] != v {
					t.Errorf("%s: %s = %q, want %q", c.Metadata.Name, key, env[key], v)
				}
			}
		}
	}
	if env := envMap(spec.Services[0]); env["POSTGRES_PASSWORD"] != "x" {
		t.Errorf("service env lost beside the proxy settings: %v", env)
	}
}

// Go's net/http decides through httpproxy, so this is the real decision a Go
// client in the pod makes, such as the Spanner emulator's gateway dialling
// its own backend at 0.0.0.0. The URLs are the ones a process uses to reach
// its own pod: a wildcard listen address, the loopbacks and the pod's names.
func TestNoProxyKeepsThePodsOwnTrafficOffTheProxy(t *testing.T) {
	j := testJob()
	j.Services[0].Aliases = []string{"postgres"}
	spec, _, _ := build(t, j)
	for _, c := range allContainers(spec) {
		env := envMap(c)
		for _, spell := range []func(string) string{strings.ToUpper, strings.ToLower} {
			checkGoProxyDecisions(t, c.Metadata.Name, &httpproxy.Config{
				HTTPProxy:  env[spell("HTTP_PROXY")],
				HTTPSProxy: env[spell("HTTPS_PROXY")],
				NoProxy:    env[spell("NO_PROXY")],
			})
		}
	}
}

func checkGoProxyDecisions(t *testing.T, container string, cfg *httpproxy.Config) {
	t.Helper()
	proxyFor := cfg.ProxyFunc()
	for _, raw := range []string{
		"http://0.0.0.0:9010", "https://0.0.0.0:9010", "http://[::]:9010", "http://[::1]:9010",
		"http://127.0.0.1:9010", "http://localhost:9010", "http://" + testRun + ":8080",
		"http://db:5432", "http://postgres:5432", "http://cache:6379",
	} {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if p, err := proxyFor(u); err != nil || p != nil {
			t.Errorf("%s: %s goes to proxy %v (err %v), want direct", container, raw, p, err)
		}
	}
	u, _ := url.Parse("https://proxy.golang.org/")
	if p, err := proxyFor(u); err != nil || p == nil || p.String() != ProxyURL {
		t.Errorf("%s: a public host goes to %v (err %v), want %s", container, p, err, ProxyURL)
	}
}

// httpx (0.28.1) reads NO_PROXY whenever a Client is built, and an entry it
// can't parse raises InvalidURL there, so every client in the pod would fail
// to start. get_environment_proxies (httpx/_utils.py) maps each entry to a
// URL pattern: "*" and an address or "localhost" are always fine ("all://1.2.3.4",
// "all://[::1]"); any other entry becomes "all://*<entry>", which URLPattern
// parses with urlparse (httpx/_urlparse.py). There the authority runs to the
// first '/', '?' or '#', AUTHORITY_REGEX splits it into userinfo, host and
// port, normalize_port refuses a port that isn't a number, and encode_host
// sends a non-ASCII host through IDNA, which refuses the '*'. So "[::1]"
// becomes host "*[" and port ":1]": "Invalid port: ':1]'".
var (
	httpxAuthority      = regexp.MustCompile(`^[^/?#]*`)
	httpxAuthorityParts = regexp.MustCompile(`^(?:(.*)@)?(\[.*\]|[^:@]*):?(.*)`)
	httpxPort           = regexp.MustCompile(`^[0-9]+$`)
)

func httpxRefusesNoProxyEntry(entry string) error {
	entry = strings.TrimSpace(entry)
	if entry == "" || entry == "*" || strings.EqualFold(entry, "localhost") {
		return nil
	}
	if strings.Contains(entry, "://") {
		return fmt.Errorf("%q: URL-form entries are not modelled", entry)
	}
	if _, err := netip.ParseAddr(strings.SplitN(entry, "/", 2)[0]); err == nil {
		return nil
	}
	authority := httpxAuthority.FindString("*" + entry)
	parts := httpxAuthorityParts.FindStringSubmatch(authority)
	if port := parts[3]; port != "" && !httpxPort.MatchString(port) {
		return fmt.Errorf("%q: Invalid port: %q", entry, port)
	}
	for _, r := range parts[2] {
		if r > 0x7f || !strconv.IsPrint(r) {
			return fmt.Errorf("%q: host %q is not printable ASCII", entry, parts[2])
		}
	}
	return nil
}

// The model refuses what httpx 0.28.1 was seen to refuse, and accepts what it
// was seen to accept, so a pass below means something.
func TestHTTPXNoProxyModel(t *testing.T) {
	for entry, want := range map[string]string{
		"[::1]": `"[::1]": Invalid port: ":1]"`,
		"[::]":  `"[::]": Invalid port: ":]"`,
		"::1":   "", "::": "", "0.0.0.0": "", "localhost": "", "example.com": "", "10.0.0.0/8": "",
	} {
		got := ""
		if err := httpxRefusesNoProxyEntry(entry); err != nil {
			got = err.Error()
		}
		if got != want {
			t.Errorf("%s: got %q, want %q", entry, got, want)
		}
	}
}

func TestNoProxyEntriesAreAcceptedByHTTPX(t *testing.T) {
	j := testJob()
	j.Services[0].Aliases = []string{"postgres", "pg.internal"}
	j.Aliases = []string{"app"}
	spec, _, _ := build(t, j)
	for _, c := range allContainers(spec) {
		env := envMap(c)
		for _, key := range []string{"NO_PROXY", "no_proxy"} {
			for _, entry := range strings.Split(env[key], ",") {
				if err := httpxRefusesNoProxyEntry(entry); err != nil {
					t.Errorf("%s: %s: %v", c.Metadata.Name, key, err)
				}
			}
		}
	}
}

func TestHostsMount(t *testing.T) {
	spec, root, _ := build(t, testJob())
	for _, c := range allContainers(spec) {
		var found []*runtimeapi.Mount
		for _, m := range c.Mounts {
			if m.ContainerPath == "/etc/hosts" {
				found = append(found, m)
			}
		}
		if len(found) != 1 || found[0].HostPath != HostsFile(root, testRun) || !found[0].Readonly {
			t.Errorf("%s: /etc/hosts mounts = %v, want one read-only mount of %s", c.Metadata.Name, found, HostsFile(root, testRun))
		}
	}

	buildIn := func(root string) error {
		_, err := BuildPodSpec(testRun, testJob(), "cg", root, "/logs", "", testUID, testGID)
		return err
	}
	t.Run("missing", func(t *testing.T) {
		root, _ := workspaceDirs(t)
		if err := os.Remove(HostsFile(root, testRun)); err != nil {
			t.Fatal(err)
		}
		if err := buildIn(root); err == nil || !strings.Contains(err.Error(), "podspec: hosts file:") {
			t.Errorf("err = %v, want a missing hosts file refused", err)
		}
	})
	t.Run("symlink", func(t *testing.T) {
		root, _ := workspaceDirs(t)
		hosts := HostsFile(root, testRun)
		if err := os.Remove(hosts); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("/etc/passwd", hosts); err != nil {
			t.Fatal(err)
		}
		if err := buildIn(root); err == nil || !strings.Contains(err.Error(), "is not a regular file") {
			t.Errorf("err = %v, want a symlinked hosts file refused", err)
		}
	})
	t.Run("directory", func(t *testing.T) {
		root, _ := workspaceDirs(t)
		hosts := HostsFile(root, testRun)
		if err := os.Remove(hosts); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(hosts, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := buildIn(root); err == nil || !strings.Contains(err.Error(), "is not a regular file") {
			t.Errorf("err = %v, want a directory at the hosts file refused", err)
		}
	})
}

func TestServiceWorkingDir(t *testing.T) {
	j := testJob()
	j.Services[0].WorkingDir = "/srv/app"
	spec, _, _ := build(t, j)
	if got := spec.Services[0].WorkingDir; got != "/srv/app" {
		t.Errorf("service WorkingDir = %q, want /srv/app", got)
	}
	if got := spec.Services[1].WorkingDir; got != "" {
		t.Errorf("service without a working_dir got %q, want the image's", got)
	}
}

func TestPodSpecRefusesNativeJob(t *testing.T) {
	j := job.Job{Target: job.TargetMacOS, Command: []string{"true"}}
	_, err := BuildPodSpec(testRun, j, "cg", t.TempDir(), "/logs", "", testUID, testGID)
	if err == nil || !strings.Contains(err.Error(), "target \"macos\"") {
		t.Fatalf("native job rejection: %v", err)
	}
}

// artifactsDir makes <root>/<testRun>.artifacts and returns its path.
func artifactsDir(t *testing.T, root string) string {
	t.Helper()
	d := filepath.Join(root, testRun+job.ArtifactsStagingSuffix)
	if err := os.Mkdir(d, 0o700); err != nil {
		t.Fatal(err)
	}
	return d
}

// The run's artifacts directory is mounted read-write, and named by
// ALLMYRAM_ARTIFACTS, in the job's own container only: a service gets
// neither.
func TestArtifactsMountOnlyInJobContainer(t *testing.T) {
	root, _ := workspaceDirs(t)
	dir := artifactsDir(t, root)
	j := testJob()
	j.Services = j.Services[:1]
	spec, err := BuildPodSpec(testRun, j, "cg", root, "/logs", "", testUID, testGID)
	if err != nil {
		t.Fatal(err)
	}
	var found []*runtimeapi.Mount
	for _, m := range spec.Main.Mounts {
		if m.ContainerPath == job.ArtifactsMount {
			found = append(found, m)
		}
	}
	if len(found) != 1 || found[0].HostPath != dir || found[0].Readonly {
		t.Errorf("job's artifacts mounts = %v, want one read-write of %s", found, dir)
	}
	if got := envMap(spec.Main)[job.ArtifactsEnv]; got != job.ArtifactsMount {
		t.Errorf("job's %s = %q, want %q", job.ArtifactsEnv, got, job.ArtifactsMount)
	}
	if got := envMap(spec.Main)["FOO"]; got != "bar" {
		t.Errorf("job's own env lost: FOO = %q", got)
	}
	for _, s := range spec.Services {
		for _, m := range s.Mounts {
			if m.ContainerPath == job.ArtifactsMount || m.HostPath == dir {
				t.Errorf("service %s mounts the artifacts directory: %v", s.Metadata.Name, m)
			}
		}
		if v, ok := envMap(s)[job.ArtifactsEnv]; ok {
			t.Errorf("service %s has %s=%q", s.Metadata.Name, job.ArtifactsEnv, v)
		}
	}
}

// A run with no artifacts directory (the egress self-check's probe) gets no
// mount and no variable.
func TestNoArtifactsDirNoMount(t *testing.T) {
	spec, _, _ := build(t, testJob())
	for _, c := range allContainers(spec) {
		for _, m := range c.Mounts {
			if m.ContainerPath == job.ArtifactsMount {
				t.Errorf("%s mounts %s with no artifacts directory", c.Metadata.Name, job.ArtifactsMount)
			}
		}
		if _, ok := envMap(c)[job.ArtifactsEnv]; ok {
			t.Errorf("%s has %s with no artifacts directory", c.Metadata.Name, job.ArtifactsEnv)
		}
	}
}

// Anything but a real directory at the artifacts entry is refused: the
// runner stages it, and could leave a symlink there to a directory of the
// warden's.
func TestArtifactsDirSymlinkRefused(t *testing.T) {
	for name, place := range map[string]func(string) error{
		"symlink": func(p string) error { return os.Symlink("/", p) },
		"file":    func(p string) error { return os.WriteFile(p, nil, 0o644) },
	} {
		t.Run(name, func(t *testing.T) {
			root, _ := workspaceDirs(t)
			if err := place(filepath.Join(root, testRun+job.ArtifactsStagingSuffix)); err != nil {
				t.Fatal(err)
			}
			_, err := BuildPodSpec(testRun, testJob(), "cg", root, "/logs", "", testUID, testGID)
			if err == nil || !strings.Contains(err.Error(), "artifacts directory") || !strings.Contains(err.Error(), "is not a real directory") {
				t.Errorf("err = %v, want the artifacts directory refused as not a real directory", err)
			}
		})
	}
}
