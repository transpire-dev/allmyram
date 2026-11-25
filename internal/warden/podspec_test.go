package warden

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	runtimeapi "k8s.io/cri-api/pkg/apis/runtime/v1"

	"allmyram/internal/job"
)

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

// workspaceDirs makes a workspace root holding a workspace for testRun, with symlinks resolved.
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

func assertNoUnconfined(t *testing.T, who string, profiles ...*runtimeapi.SecurityProfile) {
	t.Helper()
	for _, p := range profiles {
		if p != nil && p.ProfileType == runtimeapi.SecurityProfile_Unconfined {
			t.Errorf("%s: unconfined security profile", who)
		}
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

func TestServicesBeforeMain(t *testing.T) {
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
	}
	if !slices.Equal(got, want) {
		t.Errorf("mounts = %+v, want %+v", got, want)
	}
	for _, s := range spec.Services {
		if len(s.Mounts) != 0 {
			t.Errorf("service %s has mounts %v", s.Metadata.Name, s.Mounts)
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

// The runner keeps owning the pad directories it staged and can rewrite
// anything inside them, and the pads' path components above them, while a pod
// is being built. Each pad mount source must therefore be an entry directly in
// the warden-owned workspace root, as the workspace is, so that no component
// of it can be swapped for a symlink by the runner. The mount sources are the
// same whether or not the runner has tampered with a staged pads directory.
func TestPodSpecPadMountsAreDirectlyInWorkspaceRoot(t *testing.T) {
	root, _ := workspaceDirs(t)
	padDirs(t, root, "go", "apt")
	staged := filepath.Join(t.TempDir(), testRun+".pads")
	if err := os.Symlink("/", staged); err != nil { // the runner's rewrite
		t.Fatal(err)
	}
	spec, err := BuildPodSpec(testRun, padJob(), "cg", root, "/logs", "", testUID, testGID)
	if err != nil {
		t.Fatal(err)
	}
	if len(spec.Main.Mounts) != 3 {
		t.Fatalf("mounts = %v, want the workspace and two pads", spec.Main.Mounts)
	}
	for _, m := range spec.Main.Mounts {
		if filepath.Dir(m.HostPath) != root {
			t.Errorf("mount %s comes from %q, not directly from the workspace root %q", m.ContainerPath, m.HostPath, root)
		}
	}
}
