//go:build linux

package helper

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"allmyram/internal/job"
)

// socketPair returns the two ends of a connected unix socket pair.
func socketPair(t *testing.T) (*net.UnixConn, *net.UnixConn) {
	t.Helper()
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	conns := make([]*net.UnixConn, 2)
	for i, fd := range fds {
		f := os.NewFile(uintptr(fd), "socketpair")
		c, err := net.FileConn(f)
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		conns[i] = c.(*net.UnixConn)
		t.Cleanup(func() { c.Close() })
	}
	return conns[0], conns[1]
}

func TestPeerUIDRefused(t *testing.T) {
	a, _ := socketPair(t)
	me := uint32(os.Getuid())
	if err := checkPeer(a, me); err != nil {
		t.Errorf("own uid refused: %v", err)
	}
	err := checkPeer(a, me+1)
	if err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Errorf("other uid: err = %v, want a refusal", err)
	}
}

// startServer runs Serve against a CRI socket that does not exist, so any
// request that got as far as calling CRI would fail with a dial error.
// logBuffer collects the server's log lines; handlers log from their own goroutines.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func startServer(t *testing.T) (Client, ServerConfig, *logBuffer) {
	t.Helper()
	dir := t.TempDir()
	logs := &logBuffer{}
	cfg := ServerConfig{
		Socket:        filepath.Join(dir, "helper.sock"),
		CRISocket:     filepath.Join(dir, "no-such-containerd.sock"),
		CgroupRoot:    filepath.Join(dir, "cgroup"),
		StagingRoot:   filepath.Join(dir, "staging"),
		WorkspaceRoot: filepath.Join(dir, "workspaces"),
		LogRoot:       filepath.Join(dir, "logs"),
		AllowedUID:    uint32(os.Getuid()),
		RunnerUID:     int64(os.Getuid()),
		RunnerGID:     int64(os.Getgid()),
		Logger:        slog.New(slog.NewTextHandler(logs, nil)),
	}
	for _, d := range []string{cfg.CgroupRoot, cfg.StagingRoot, cfg.WorkspaceRoot, cfg.LogRoot} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, cfg) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Serve: %v", err)
		}
	})
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(cfg.Socket); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("helper socket never appeared")
		}
		time.Sleep(10 * time.Millisecond)
	}
	return Client{Socket: cfg.Socket}, cfg, logs
}

func TestRequestValidation(t *testing.T) {
	client, cfg, logs := startServer(t)
	good := job.Job{Image: "docker.io/library/alpine:3.20", Command: []string{"true"},
		Limits: job.Limits{MemoryBytes: 256 << 20, CPUMillis: 1000, Pids: 512}}
	const run = "r-0123456789abcdef"
	if err := os.Mkdir(filepath.Join(cfg.StagingRoot, run), 0o755); err != nil {
		t.Fatal(err)
	}
	withImage := func(ref string) job.Job { j := good; j.Image = ref; return j }
	withServiceImage := func(ref string) job.Job {
		j := good
		j.Services = []job.Service{{Name: "db", Image: ref}}
		return j
	}
	noCPU := good
	noCPU.Limits.CPUMillis = 0

	cases := []struct {
		name string
		req  CreateRequest
		want string
	}{
		{"bad run id", CreateRequest{RunID: "r-XYZ", Job: good}, "not of the form"},
		{"path in run id", CreateRequest{RunID: "../r-0123456789abcdef", Job: good}, "not of the form"},
		{"invalid job", CreateRequest{RunID: run, Job: noCPU}, "limits must all be positive"},
		{"localhost registry", CreateRequest{RunID: run, Job: withImage("localhost:5000/x:1")}, "is this host"},
		{"loopback registry", CreateRequest{RunID: run, Job: withImage("127.0.0.1:5000/x:1")}, "not globally routable"},
		{"private registry", CreateRequest{RunID: run, Job: withImage("10.1.2.3/x:1")}, "not globally routable"},
		{"ipv6 loopback registry", CreateRequest{RunID: run, Job: withImage("[::1]:5000/x:1")}, "not globally routable"},
		{"service from lan registry", CreateRequest{RunID: run, Job: withServiceImage("192.168.1.5:5000/db:1")}, "not globally routable"},
	}
	ctx := context.Background()
	for _, c := range cases {
		_, err := client.Create(ctx, c.req)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want one containing %q", c.name, err, c.want)
		}
	}
	if _, err := os.Stat(filepath.Join(cfg.StagingRoot, run)); err != nil {
		t.Errorf("a refused request moved the staged workspace: %v", err)
	}
	if err := client.Stop(ctx, "r-../../etc"); err == nil || !strings.Contains(err.Error(), "not of the form") {
		t.Errorf("Stop with a bad run id: err = %v", err)
	}
	if _, err := client.Status(ctx, "r-../../etc"); err == nil || !strings.Contains(err.Error(), "not of the form") {
		t.Errorf("Status with a bad run id: err = %v", err)
	}
	// Each refused Create and Stop is logged once, and nothing reached CRI.
	got := logs.String()
	if n := strings.Count(got, "create failed"); n != len(cases) {
		t.Errorf("%d 'create failed' log lines, want %d:\n%s", n, len(cases), got)
	}
	if n := strings.Count(got, "stop failed"); n != 1 {
		t.Errorf("%d 'stop failed' log lines, want 1:\n%s", n, got)
	}
	if strings.Contains(got, "no-such-containerd.sock") {
		t.Errorf("a refused request reached CRI:\n%s", got)
	}
}

func TestIsGlobal(t *testing.T) {
	cases := map[string]bool{
		"1.1.1.1":          true,
		"8.8.8.8":          true,
		"2606:4700::1111":  true,
		"::ffff:8.8.8.8":   true,
		"10.0.0.1":         false,
		"172.16.0.1":       false,
		"192.168.1.1":      false,
		"127.0.0.1":        false,
		"169.254.1.1":      false,
		"100.64.0.1":       false,
		"0.0.0.0":          false,
		"0.1.2.3":          false,
		"224.0.0.1":        false,
		"240.0.0.1":        false,
		"255.255.255.255":  false,
		"192.0.2.1":        false,
		"198.18.0.1":       false,
		"198.51.100.1":     false,
		"203.0.113.1":      false,
		"::":               false,
		"::1":              false,
		"fe80::1":          false,
		"fd00::1":          false,
		"ff02::1":          false,
		"2001:db8::1":      false,
		"::ffff:10.0.0.1":  false,
		"::ffff:127.0.0.1": false,
	}
	for s, want := range cases {
		if got := isGlobal(netip.MustParseAddr(s)); got != want {
			t.Errorf("isGlobal(%s) = %v, want %v", s, got, want)
		}
	}
}

func TestRegistryHost(t *testing.T) {
	cases := map[string]string{
		"alpine":                        "docker.io",
		"alpine:3.20":                   "docker.io",
		"library/alpine:3.20":           "docker.io",
		"docker.io/library/alpine:3.20": "docker.io",
		"ghcr.io/owner/img@sha256:abcd": "ghcr.io",
		"localhost/img":                 "localhost",
		"localhost:5000/img":            "localhost",
		"registry.lan:5000/a/b:1":       "registry.lan",
		"10.0.0.5:5000/img":             "10.0.0.5",
		"[fd00::1]:5000/img":            "fd00::1",
		"Upper/img":                     "Upper",
	}
	for ref, want := range cases {
		if got := registryHost(ref); got != want {
			t.Errorf("registryHost(%q) = %q, want %q", ref, got, want)
		}
	}
}

func TestEnterLeafCgroup(t *testing.T) {
	service := t.TempDir()
	self := filepath.Join(service, "helper")
	jobs := filepath.Join(service, "jobs")
	if err := enterLeafCgroup(self, jobs, 4242); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		filepath.Join(self, "cgroup.procs"):              "4242",
		filepath.Join(service, "cgroup.subtree_control"): "+cpu +memory +pids",
		filepath.Join(jobs, "cgroup.subtree_control"):    "+cpu +memory +pids",
	}
	for f, v := range want {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Errorf("%s: %v", f, err)
			continue
		}
		if string(b) != v {
			t.Errorf("%s = %q, want %q", f, b, v)
		}
	}
}

func TestCgroupParent(t *testing.T) {
	got, err := cgroupParent("/sys/fs/cgroup/allmyram/r-0123456789abcdef")
	if err != nil || got != "/allmyram/r-0123456789abcdef" {
		t.Errorf("cgroupParent = %q, %v", got, err)
	}
	if _, err := cgroupParent("/tmp/r-0123456789abcdef"); err == nil {
		t.Error("a path outside the cgroup mount was accepted")
	}
}
