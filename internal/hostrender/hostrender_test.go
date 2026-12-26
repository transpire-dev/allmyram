// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hostrender

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"allmyram.org/internal/components"
	"allmyram.org/internal/warden"
)

var update = flag.Bool("update", false, "rewrite the golden files in testdata")

var runnerValues = RunnerValues{
	BinDir:     "/var/lib/allmyram/bin/0123456789ab",
	WardenGID:  990,
	RunnerUID:  991,
	RunnerGID:  992,
	Name:       "smaug",
	Registries: []string{"ghcr.io"},
}

var imageValues = Images["mac"]

// checkGolden compares each file with testdata/<dir>/<base name of its path>
// and fails on a golden file no rendered file matches. With -update it
// rewrites the directory instead.
func checkGolden(t *testing.T, dir string, files []File) {
	t.Helper()
	golden := filepath.Join("testdata", dir)
	if *update {
		if err := os.RemoveAll(golden); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(golden, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if err := os.WriteFile(filepath.Join(golden, path.Base(f.Path)), f.Content, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	seen := map[string]bool{}
	for _, f := range files {
		base := path.Base(f.Path)
		if seen[base] {
			t.Errorf("two rendered files are named %s", base)
		}
		seen[base] = true
		want, err := os.ReadFile(filepath.Join(golden, base))
		if err != nil {
			t.Errorf("%s: %v (run go test ./internal/hostrender -update)", f.Path, err)
			continue
		}
		if string(want) != string(f.Content) {
			t.Errorf("%s differs from %s/%s (run go test ./internal/hostrender -update, then read the diff)\n--- got ---\n%s", f.Path, golden, base, f.Content)
		}
	}
	entries, err := os.ReadDir(golden)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !seen[e.Name()] {
			t.Errorf("%s/%s matches no rendered file", golden, e.Name())
		}
	}
}

func paths(files []File) []string {
	var p []string
	for _, f := range files {
		p = append(p, f.Path)
	}
	sort.Strings(p)
	return p
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func mustRunner(t *testing.T) []File {
	t.Helper()
	files, err := Runner(runnerValues)
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func mustSink(t *testing.T) []File {
	t.Helper()
	files, err := Sink(SinkValues{Name: "nas"})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func mustMac(t *testing.T) []File {
	t.Helper()
	files, err := MacImage(imageValues)
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func allRendered(t *testing.T) []File {
	t.Helper()
	var all []File
	all = append(all, mustRunner(t)...)
	all = append(all, mustSink(t)...)
	all = append(all, mustMac(t)...)
	return all
}

func TestRunnerMatchesGolden(t *testing.T) {
	files := mustRunner(t)
	checkGolden(t, "runner", files)
	want := []string{
		"/etc/allmyram/cni/05-allmyram-egress.conflist",
		"/etc/allmyram/containerd/config.toml",
		"/etc/allmyram/containerd/runsc.toml",
		"/etc/allmyram/egress.nft",
		"/etc/allmyram/runner.json",
		"/etc/allmyram/warden.json",
		"/etc/polkit-1/rules.d/50-allmyram.rules",
		"/etc/systemd/system/allmyram-containerd.service",
		"/etc/systemd/system/allmyram-containerd.service.d/50-egress-proxy.conf",
		"/etc/systemd/system/allmyram-egress.service",
		"/etc/systemd/system/allmyram-jobs.slice",
		"/etc/systemd/system/allmyram-runner.service",
		"/etc/systemd/system/allmyram-warden.service",
		"/etc/systemd/system/allmyram.slice",
		"/etc/systemd/system/allmyram.slice.d/50-yield-to-host.conf",
		"/etc/tmpfiles.d/allmyram-cni.conf",
	}
	if got := paths(files); !equalStrings(got, want) {
		t.Errorf("runner files = %v, want %v", got, want)
	}
	for _, f := range files {
		wantMode, wantGroup := os.FileMode(0o644), ""
		if f.Path == "/etc/allmyram/runner.json" {
			wantMode, wantGroup = 0o640, "allmyram-runner"
		}
		if f.Mode != wantMode || f.Group != wantGroup {
			t.Errorf("%s: mode %o group %q, want %o %q", f.Path, f.Mode, f.Group, wantMode, wantGroup)
		}
	}
}

// The runner's unit sets its PATH to systemd's own fixed PATH for system
// services (systemd.exec(5), $PATH), which allmyram-warden install checks git
// on: the unit and the check can't disagree.
func TestRunnerUnitSetsThePATHInstallChecks(t *testing.T) {
	if RunnerPATH != "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin" {
		t.Errorf("RunnerPATH = %q, want systemd's fixed PATH", RunnerPATH)
	}
	for _, f := range mustRunner(t) {
		if f.Path == "/etc/systemd/system/allmyram-runner.service" {
			if !strings.Contains(string(f.Content), "\nEnvironment=PATH="+RunnerPATH+"\n") {
				t.Errorf("the runner's unit does not set PATH=%s:\n%s", RunnerPATH, f.Content)
			}
			return
		}
	}
	t.Error("no runner unit rendered")
}

func TestSinkMatchesGolden(t *testing.T) {
	files := mustSink(t)
	checkGolden(t, "sink", files)
	if got, want := paths(files), []string{"/etc/systemd/system/allmyram-sink.service"}; !equalStrings(got, want) {
		t.Errorf("sink files = %v, want %v", got, want)
	}
	if !strings.Contains(string(files[0].Content), "--name nas ") {
		t.Errorf("the sink unit does not carry --name nas:\n%s", files[0].Content)
	}
}

func TestMacImageMatchesGolden(t *testing.T) {
	files := mustMac(t)
	checkGolden(t, "mac", files)
	want := []string{
		"etc/allmyram/cni/05-allmyram-egress.conflist",
		"etc/allmyram/containerd/config.toml",
		"etc/allmyram/containerd/runsc.toml",
		"etc/allmyram/egress.nft",
		"etc/polkit-1/rules.d/50-allmyram.rules",
		"usr/lib/systemd/system/allmyram-containerd.service",
		"usr/lib/systemd/system/allmyram-containerd.service.d/50-egress-proxy.conf",
		"usr/lib/systemd/system/allmyram-egress.service",
		"usr/lib/systemd/system/allmyram-jobs.slice",
		"usr/lib/systemd/system/allmyram-proxy.service",
		"usr/lib/systemd/system/allmyram-warden.service",
		"usr/lib/systemd/system/allmyram.slice",
	}
	if got := paths(files); !equalStrings(got, want) {
		t.Errorf("mac files = %v, want %v", got, want)
	}
	for _, f := range files {
		if f.Mode != 0o644 || f.Group != "" {
			t.Errorf("%s: mode %o group %q, want 644 and root", f.Path, f.Mode, f.Group)
		}
	}
}

var hostPaths = []string{"/run/containerd", "/var/lib/containerd", "/etc/containerd", "/etc/cni", "/opt/cni", "/usr/lib/cni"}

func TestNoHostPathInRendered(t *testing.T) {
	for _, f := range allRendered(t) {
		content := string(f.Content)
		if path.Base(f.Path) == "allmyram-containerd.service" {
			// The BindPaths= targets are the one place the host's names
			// appear: they are where the unit's own view puts allmyram's.
			var kept []string
			for _, line := range strings.Split(content, "\n") {
				if !strings.HasPrefix(line, "BindPaths=") {
					kept = append(kept, line)
				}
			}
			content = strings.Join(kept, "\n")
		}
		for _, p := range hostPaths {
			if strings.Contains(content, p) {
				t.Errorf("%s names the host path %s", f.Path, p)
			}
		}
	}
}

func TestContainerdUnitBinds(t *testing.T) {
	for _, f := range mustRunner(t) {
		if path.Base(f.Path) != "allmyram-containerd.service" {
			continue
		}
		for _, want := range []string{
			"BindPaths=/var/lib/allmyram/cni:/var/lib/cni /run/allmyram/containerd/shim-sockets:/run/containerd/s\n",
			// The bind sources must exist before systemd sets up the unit's mount namespace.
			"StateDirectory=allmyram/cni\n",
			"RuntimeDirectory=allmyram/containerd/shim-sockets\n",
			"ExecStart=/var/lib/allmyram/bin/0123456789ab/containerd --config /etc/allmyram/containerd/config.toml\n",
			"Environment=PATH=/var/lib/allmyram/bin/0123456789ab:/usr/sbin:/usr/bin:/sbin:/bin\n",
			"Slice=allmyram.slice\n",
			// Stopping or restarting containerd must leave the shims and jobs running.
			"KillMode=process\n",
			"RuntimeDirectoryPreserve=yes\n",
			"OOMScoreAdjust=-999\n",
			"Delegate=yes\n",
			"TasksMax=infinity\n",
			"Restart=always\n",
			"LimitNPROC=infinity\n",
			"LimitCORE=infinity\n",
		} {
			if !strings.Contains(string(f.Content), want) {
				t.Errorf("the containerd unit lacks %q", want)
			}
		}
		if strings.Contains(string(f.Content), "KillMode=mixed") {
			t.Error("KillMode=mixed kills every shim when containerd stops")
		}
		return
	}
	t.Fatal("no containerd unit rendered")
}

// containerd pulls as root on the host's network, and follows a registry's
// redirects wherever they point; through the egress proxy a redirect to a
// private address is refused as a job's request would be. No NO_PROXY the
// host's manager sets may exempt one. The Mac VM's containerd pulls the same
// way, through the proxy in the VM.
func TestContainerdPullsThroughEgressProxy(t *testing.T) {
	if ContainerdProxyDropIn != "/etc/systemd/system/allmyram-containerd.service.d/50-egress-proxy.conf" {
		t.Errorf("ContainerdProxyDropIn = %s, not a drop-in of allmyram-containerd.service", ContainerdProxyDropIn)
	}
	if MacContainerdProxyDropIn != "usr/lib/systemd/system/allmyram-containerd.service.d/50-egress-proxy.conf" {
		t.Errorf("MacContainerdProxyDropIn = %s, not a drop-in of the image's allmyram-containerd.service", MacContainerdProxyDropIn)
	}
	want := "\n[Service]\nEnvironment=HTTP_PROXY=" + warden.ProxyURL + " HTTPS_PROXY=" + warden.ProxyURL +
		"\nUnsetEnvironment=NO_PROXY no_proxy\n"
	for _, c := range []struct {
		name  string
		files []File
		path  string
	}{
		{"runner", mustRunner(t), ContainerdProxyDropIn},
		{"mac", mustMac(t), MacContainerdProxyDropIn},
	} {
		i := slices.IndexFunc(c.files, func(f File) bool { return f.Path == c.path })
		if i < 0 {
			t.Errorf("%s: no containerd proxy drop-in rendered at %s", c.name, c.path)
			continue
		}
		f := c.files[i]
		if !strings.HasSuffix(string(f.Content), want) || f.Mode != 0o644 || f.Group != "" {
			t.Errorf("%s: the containerd drop-in, mode %o group %q, does not end %q:\n%s", c.name, f.Mode, f.Group, want, f.Content)
		}
	}
}

func TestNoTemplateSyntaxLeft(t *testing.T) {
	for _, f := range allRendered(t) {
		for _, s := range []string{"{{", "}}", "@SHARE@"} {
			if strings.Contains(string(f.Content), s) {
				t.Errorf("%s still holds %q", f.Path, s)
			}
		}
	}
}

var bareContainerdUnit = regexp.MustCompile(`(^|[^-\w])containerd\.service`)

func TestUnitsNameOwnContainerd(t *testing.T) {
	for _, f := range allRendered(t) {
		if !strings.HasSuffix(f.Path, ".service") {
			continue
		}
		// Comments may cite upstream's containerd.service; directives may not name it.
		var directives []string
		for _, line := range strings.Split(string(f.Content), "\n") {
			if !strings.HasPrefix(line, "#") {
				directives = append(directives, line)
			}
		}
		if bareContainerdUnit.MatchString(strings.Join(directives, "\n")) {
			t.Errorf("%s names containerd.service, the host's unit", f.Path)
		}
	}
	// The units that depend on containerd name allmyram's.
	for _, f := range append(mustRunner(t), mustMac(t)...) {
		switch path.Base(f.Path) {
		case "allmyram-warden.service":
			for _, want := range []string{"Requires=allmyram-containerd.service allmyram-egress.service\n", "After=allmyram-containerd.service allmyram-egress.service allmyram-jobs.slice\n"} {
				if !strings.Contains(string(f.Content), want) {
					t.Errorf("%s lacks %q", f.Path, want)
				}
			}
		case "allmyram-proxy.service":
			for _, want := range []string{"After=allmyram-egress.service allmyram-containerd.service\n", "InaccessiblePaths=/run/allmyram/containerd\n", "--pods /var/lib/allmyram/share/pods --host-networks /var/lib/allmyram/share/host-networks\n"} {
				if !strings.Contains(string(f.Content), want) {
					t.Errorf("%s lacks %q", f.Path, want)
				}
			}
		}
	}
}

func TestWardenJSONParses(t *testing.T) {
	for _, f := range mustRunner(t) {
		if f.Path != "/etc/allmyram/warden.json" {
			continue
		}
		cfg, err := warden.ParseConfig(f.Content)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.CRISocket != ContainerdSocket {
			t.Errorf("CRISocket = %q, want %q", cfg.CRISocket, ContainerdSocket)
		}
		if cfg.AllowedUID != 991 || cfg.RunnerUID != 991 || cfg.RunnerGID != 992 {
			t.Errorf("uids = %d %d %d, want 991 991 992", cfg.AllowedUID, cfg.RunnerUID, cfg.RunnerGID)
		}
		if len(cfg.Registries) != 1 || cfg.Registries[0] != "ghcr.io" {
			t.Errorf("Registries = %v, want [ghcr.io]", cfg.Registries)
		}
		return
	}
	t.Fatal("no warden.json rendered")
}

// A nil Registries leaves the key out, so the warden uses its default list;
// an empty one writes [], which allows no registry.
func TestWardenJSONRegistries(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   []string
		want []string
		nil_ bool
	}{
		{"absent", nil, nil, true},
		{"empty", []string{}, []string{}, false},
		{"two", []string{"ghcr.io", "registry.example:5000"}, []string{"ghcr.io", "registry.example:5000"}, false},
	} {
		v := runnerValues
		v.Registries = tc.in
		files, err := Runner(v)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if f.Path != "/etc/allmyram/warden.json" {
				continue
			}
			cfg, err := warden.ParseConfig(f.Content)
			if err != nil {
				t.Fatalf("%s: %v\n%s", tc.name, err, f.Content)
			}
			if (cfg.Registries == nil) != tc.nil_ || !equalStrings(cfg.Registries, tc.want) {
				t.Errorf("%s: Registries = %#v, want %#v", tc.name, cfg.Registries, tc.want)
			}
		}
	}
}

// runner.LoadConfig also reads the trust file the config names, which only
// exists on a joined host, so this checks only that the file is JSON naming
// the runner.
func TestRunnerJSONNamesRunner(t *testing.T) {
	for _, f := range mustRunner(t) {
		if f.Path != "/etc/allmyram/runner.json" {
			continue
		}
		var cfg struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(f.Content, &cfg); err != nil {
			t.Fatal(err)
		}
		if cfg.Name != "smaug" {
			t.Errorf("name = %q, want smaug", cfg.Name)
		}
		return
	}
	t.Fatal("no runner.json rendered")
}

// Digest hashes each file's path, mode, group and content in path order, so
// the order files come in doesn't matter and a change to any one of the four
// does.
func TestDigest(t *testing.T) {
	a := File{Path: "etc/a", Mode: 0o644, Content: []byte("one")}
	b := File{Path: "usr/b", Mode: 0o640, Group: "allmyram-runner", Content: []byte("two")}
	want := sha256.Sum256([]byte("etc/a\x00644\x00\x00one\x00usr/b\x00640\x00allmyram-runner\x00two\x00"))
	if got := Digest([]File{b, a}); got != hex.EncodeToString(want[:]) {
		t.Errorf("Digest = %s, want %x", got, want)
	}
	base := Digest([]File{a, b})
	for name, changed := range map[string]File{
		"path":    {Path: "etc/c", Mode: a.Mode, Content: a.Content},
		"mode":    {Path: a.Path, Mode: 0o600, Content: a.Content},
		"group":   {Path: a.Path, Mode: a.Mode, Group: "allmyram-share", Content: a.Content},
		"content": {Path: a.Path, Mode: a.Mode, Content: []byte("One")},
	} {
		if Digest([]File{changed, b}) == base {
			t.Errorf("a change of %s leaves the digest as it was", name)
		}
	}
}

// Every VM image in the components file has the values its files are
// rendered with, and no values name an image the file lacks.
func TestImagesMatchComponentsFile(t *testing.T) {
	f, err := components.Load()
	if err != nil {
		t.Fatal(err)
	}
	for name := range f.Images {
		if _, ok := Images[name]; !ok {
			t.Errorf("the components file's image %s has no entry in Images", name)
		}
	}
	for name := range Images {
		if _, ok := f.Images[name]; !ok {
			t.Errorf("Images has %s, which the components file lacks", name)
		}
	}
}

// The warden starts a slice per job through systemd, so it owns no cgroup of
// its own and containerd and runsc place pods through systemd.
func TestJobSliceSettings(t *testing.T) {
	has := func(files []File, base, want string) {
		t.Helper()
		for _, f := range files {
			if path.Base(f.Path) == base {
				if !strings.Contains(string(f.Content), want) {
					t.Errorf("%s lacks %q", f.Path, want)
				}
				return
			}
		}
		t.Errorf("no %s rendered", base)
	}
	lacks := func(files []File, base, bad string) {
		t.Helper()
		for _, f := range files {
			if path.Base(f.Path) == base && strings.Contains(string(f.Content), bad) {
				t.Errorf("%s still has %q", f.Path, bad)
			}
		}
	}
	for _, files := range [][]File{mustRunner(t), mustMac(t)} {
		has(files, "config.toml", "SystemdCgroup = true\n")
		has(files, "runsc.toml", `systemd-cgroup = "true"`+"\n")
		has(files, "50-allmyram.rules", `/^allmyram-jobs-r_[0-9a-f]{16}\.slice$/`)
		has(files, "50-allmyram.rules", `subject.user == "allmyram-warden"`)
		has(files, "50-allmyram.rules", "org.freedesktop.systemd1.manage-units")
		has(files, "allmyram-warden.service", "Wants=allmyram-jobs.slice\n")
		has(files, "allmyram-warden.service", "After=allmyram-containerd.service allmyram-egress.service allmyram-jobs.slice\n")
		for _, bad := range []string{"Delegate=", "DelegateSubgroup=", "KillMode="} {
			lacks(files, "allmyram-warden.service", bad)
		}
	}
	has(mustRunner(t), "runner.json", `"jobs_cgroup": "/sys/fs/cgroup/allmyram.slice/allmyram-jobs.slice"`)
	has(mustRunner(t), "runner.json", `"warden_cgroup": "/sys/fs/cgroup/allmyram.slice/allmyram-warden.service"`)
}

// cniCacheRule removes the egress network's cached CNI results at boot only
// (the "!"), so a containerd restart keeps the live ones.
const cniCacheRule = "r! /var/lib/allmyram/cni/results/allmyram-egress-*\n"

// A power loss can leave a result file 0 bytes, which makes containerd unable
// to remove the pod. The rule must stay in step with the one the Mac VM image
// carries in its own tmpfiles.d file.
func TestCNICacheRule(t *testing.T) {
	var got []byte
	for _, f := range mustRunner(t) {
		if f.Path == "/etc/tmpfiles.d/allmyram-cni.conf" {
			got = f.Content
			if f.Mode != 0o644 || f.Group != "" {
				t.Errorf("%s: mode %o group %q, want 644 and root", f.Path, f.Mode, f.Group)
			}
		}
	}
	if !strings.Contains("\n"+string(got), "\n"+cniCacheRule) {
		t.Errorf("the runner's tmpfiles rule lacks %q:\n%s", cniCacheRule, got)
	}
	image, err := os.ReadFile("../../deploy/vmimage/feature/allmyram/file.include/usr/lib/tmpfiles.d/allmyram.conf")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains("\n"+string(image), "\n"+cniCacheRule) {
		t.Errorf("the Mac VM image's tmpfiles.d/allmyram.conf lacks %q", cniCacheRule)
	}
}

func renderedAt(t *testing.T, files []File, path string) string {
	t.Helper()
	for _, f := range files {
		if f.Path == path {
			return string(f.Content)
		}
	}
	t.Fatalf("%s not rendered", path)
	return ""
}

// An empty DataDir is the default one: nothing changes for an install that
// never names it.
func TestDefaultDataDirIsTheNamedDefault(t *testing.T) {
	named := runnerValues
	named.DataDir = "/var/lib/allmyram"
	files, err := Runner(named)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := Digest(files), Digest(mustRunner(t)); got != want {
		t.Error("naming the default data directory changes the rendered files")
	}
}

func TestRunnerDataDirMovesJobData(t *testing.T) {
	v := runnerValues
	v.DataDir = "/tank/allmyram"
	files, err := Runner(v)
	if err != nil {
		t.Fatal(err)
	}

	var rc struct {
		StateDir      string `json:"state_dir"`
		RepoDir       string `json:"repo_dir"`
		PadsRoot      string `json:"pads_root"`
		ArtifactsRoot string `json:"artifacts_root"`
		StagingRoot   string `json:"staging_root"`
		WorkspaceRoot string `json:"workspace_root"`
	}
	if err := json.Unmarshal([]byte(renderedAt(t, files, "/etc/allmyram/runner.json")), &rc); err != nil {
		t.Fatal(err)
	}
	// Run records and pushed repos stay where a full data disk cannot stop
	// them being saved; everything the floor protects moves.
	want := rc
	want.StateDir, want.RepoDir = "/var/lib/allmyram/runner/state", "/var/lib/allmyram/runner/repos"
	want.PadsRoot, want.StagingRoot, want.WorkspaceRoot = "/tank/allmyram/runner/pads", "/tank/allmyram/staging", "/tank/allmyram/warden/workspaces"
	want.ArtifactsRoot = "/tank/allmyram/runner/artifacts"
	if rc != want {
		t.Errorf("runner.json paths = %+v, want %+v", rc, want)
	}

	wc, err := warden.ParseConfig([]byte(renderedAt(t, files, "/etc/allmyram/warden.json")))
	if err != nil {
		t.Fatal(err)
	}
	if wc.StagingRoot != "/tank/allmyram/staging" || wc.WorkspaceRoot != "/tank/allmyram/warden/workspaces" || wc.LogRoot != "/tank/allmyram/warden/logs" {
		t.Errorf("warden.json roots = %q %q %q", wc.StagingRoot, wc.WorkspaceRoot, wc.LogRoot)
	}

	runsc := renderedAt(t, files, "/etc/allmyram/containerd/runsc.toml")
	if !strings.Contains(runsc, "\n  overlay2 = \"root:dir=/tank/allmyram/warden/overlay\"\n") {
		t.Errorf("runsc.toml does not put the root overlay in the data directory:\n%s", runsc)
	}

	// The units name /var/lib/allmyram; drop-ins add the data directory,
	// whole, because each ReadWritePaths= entry is its own bind mount and the
	// rename between staging and the workspaces must stay inside one.
	for path, lines := range map[string][]string{
		WardenDataDirDropIn: {
			"RequiresMountsFor=/tank/allmyram\n",
			"ReadWritePaths=/tank/allmyram\n",
			"InaccessiblePaths=/tank/allmyram/runner\n",
		},
		RunnerDataDirDropIn: {
			"RequiresMountsFor=/tank/allmyram\n",
			"ReadWritePaths=/tank/allmyram\n",
		},
	} {
		got := renderedAt(t, files, path)
		for _, line := range lines {
			if !strings.Contains(got, line) {
				t.Errorf("%s lacks %q", path, line)
			}
		}
	}
}

// A host that keeps the default has the units as they were: no data
// directory drop-ins.
func TestDefaultDataDirHasNoDropIns(t *testing.T) {
	for _, f := range mustRunner(t) {
		if f.Path == WardenDataDirDropIn || f.Path == RunnerDataDirDropIn {
			t.Errorf("a default data directory renders the drop-in %s", f.Path)
		}
	}
}

// A floor is written to runner.json as data_free_floor_bytes; none leaves the
// key out, so the runner's default applies.
func TestRunnerDataFreeFloor(t *testing.T) {
	read := func(floor int64) map[string]any {
		t.Helper()
		v := runnerValues
		v.DataFreeFloorBytes = floor
		files, err := Runner(v)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(renderedAt(t, files, "/etc/allmyram/runner.json")), &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	if got := read(5368709120)["data_free_floor_bytes"]; got != float64(5368709120) {
		t.Errorf("data_free_floor_bytes = %v, want 5368709120", got)
	}
	if got, present := read(0)["data_free_floor_bytes"]; present {
		t.Errorf("no floor given, but data_free_floor_bytes = %v", got)
	}
}
