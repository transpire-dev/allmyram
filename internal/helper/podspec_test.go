package helper

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	runtimeapi "k8s.io/cri-api/pkg/apis/runtime/v1"

	"allmyram/internal/job"
)

const (
	testUID = 1500
	testGID = 1501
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

// workspaceDirs makes a workspace root and a workspace inside it, with symlinks resolved.
func workspaceDirs(t *testing.T) (root, workspace string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	workspace = filepath.Join(root, "run1")
	if err := os.Mkdir(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	return root, workspace
}

func build(t *testing.T, j job.Job) (PodSpec, string, string) {
	t.Helper()
	root, ws := workspaceDirs(t)
	spec, err := BuildPodSpec("r-abc", j, "allmyram.slice/run-r-abc", ws, root, "/var/log/allmyram/r-abc", testUID, testGID)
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

	if got := spec.Sandbox.Linux.CgroupParent; got != "allmyram.slice/run-r-abc" {
		t.Errorf("CgroupParent = %q", got)
	}
	if got := spec.Sandbox.Labels[LabelRunID]; got != "r-abc" {
		t.Errorf("run-id label = %q", got)
	}
	sb := spec.Sandbox.Linux.SecurityContext
	if sb == nil || sb.Privileged {
		t.Fatalf("sandbox security context = %v", sb)
	}
	assertPodNamespaces(t, "sandbox", sb.NamespaceOptions)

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
		for _, m := range c.Mounts {
			if c != spec.Main {
				t.Errorf("%s: has mount %v; only main may", c.Metadata.Name, m)
			}
		}
	}

	if len(spec.Main.Mounts) != 1 {
		t.Fatalf("main mounts = %v", spec.Main.Mounts)
	}
	m := spec.Main.Mounts[0]
	if m.HostPath != ws || m.ContainerPath != "/workspace" {
		t.Errorf("main mount = %s -> %s", m.HostPath, m.ContainerPath)
	}
}

func assertPodNamespaces(t *testing.T, who string, o *runtimeapi.NamespaceOption) {
	t.Helper()
	if o == nil {
		t.Errorf("%s: no namespace options", who)
		return
	}
	if o.Network != runtimeapi.NamespaceMode_POD || o.Pid != runtimeapi.NamespaceMode_POD || o.Ipc != runtimeapi.NamespaceMode_POD {
		t.Errorf("%s: namespaces net=%v pid=%v ipc=%v, want all POD", who, o.Network, o.Pid, o.Ipc)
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
	for _, c := range spec.Services {
		s := c.Linux.SecurityContext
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
	if want := "localhost,127.0.0.1,::1,db,cache"; env["NO_PROXY"] != want {
		t.Errorf("NO_PROXY = %q, want %q", env["NO_PROXY"], want)
	}
	if env["FOO"] != "bar" {
		t.Errorf("job env not passed through: %v", env)
	}
	if want := "/workspace/sub/dir"; spec.Main.WorkingDir != want {
		t.Errorf("WorkingDir = %q, want %q", spec.Main.WorkingDir, want)
	}
	if spec.Main.Image.Image != "golang:1.27" || strings.Join(spec.Main.Command, " ") != "go test ./..." {
		t.Errorf("image/command = %v %v", spec.Main.Image, spec.Main.Command)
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

func TestPodSpecRefusesWorkspaceOutsideRoot(t *testing.T) {
	root, ws := workspaceDirs(t)
	outside, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	// A sibling whose name starts with the root's name must not pass a prefix check.
	sibling := root + "-sibling"
	if err := os.Mkdir(sibling, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(sibling) })

	cases := map[string]string{
		"elsewhere":       outside,
		"dotdot":          filepath.Join(ws, "..", "..", filepath.Base(outside)),
		"symlink escape":  filepath.Join(root, "escape"),
		"sibling prefix":  sibling,
		"the root itself": root,
		"missing":         filepath.Join(root, "nope"),
	}
	for name, workspace := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := BuildPodSpec("r-abc", testJob(), "cg", workspace, root, "/logs", testUID, testGID)
			if err == nil {
				t.Fatalf("workspace %s was accepted", workspace)
			}
		})
	}
}

func TestPodSpecMountsResolvedWorkspace(t *testing.T) {
	root, ws := workspaceDirs(t)
	link := filepath.Join(root, "link")
	if err := os.Symlink(ws, link); err != nil {
		t.Fatal(err)
	}
	spec, err := BuildPodSpec("r-abc", testJob(), "cg", link, root, "/logs", testUID, testGID)
	if err != nil {
		t.Fatal(err)
	}
	if got := spec.Main.Mounts[0].HostPath; got != ws {
		t.Errorf("HostPath = %q, want resolved %q", got, ws)
	}
}

func TestPodSpecRefusesInvalidJob(t *testing.T) {
	root, ws := workspaceDirs(t)
	j := testJob()
	j.Env = map[string]string{"http_proxy": "http://evil"}
	want := j.Validate()
	if want == nil {
		t.Fatal("test job should be invalid")
	}
	_, err := BuildPodSpec("r-abc", j, "cg", ws, root, "/logs", testUID, testGID)
	if err == nil || err.Error() != want.Error() {
		t.Errorf("err = %v, want %v", err, want)
	}
}

func TestServicesBeforeMain(t *testing.T) {
	spec, _, _ := build(t, testJob())
	if spec.Sandbox.LogDirectory != "/var/log/allmyram/r-abc" {
		t.Errorf("LogDirectory = %q", spec.Sandbox.LogDirectory)
	}
	if spec.Services[0].Metadata.Name != "db" || spec.Services[1].Metadata.Name != "cache" {
		t.Errorf("service order = %s, %s", spec.Services[0].Metadata.Name, spec.Services[1].Metadata.Name)
	}
	if spec.Services[0].LogPath != "db.log" || spec.Services[1].LogPath != "cache.log" || spec.Main.LogPath != "main.log" {
		t.Errorf("log paths = %q %q %q", spec.Services[0].LogPath, spec.Services[1].LogPath, spec.Main.LogPath)
	}
	if md := spec.Sandbox.Metadata; md.Name != "r-abc" || md.Uid != "r-abc" || md.Namespace != "allmyram" {
		t.Errorf("sandbox metadata = %v", md)
	}
}
