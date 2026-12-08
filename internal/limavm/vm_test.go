// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package limavm

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// testTmp is where tests make their Lima homes and other scratch
// directories: $ALLMYRAM_TEST_TMPDIR, or /tmp. t.TempDir is too long under
// macOS's /var/folders for Lima's sockets, and so is a long
// ALLMYRAM_TEST_TMPDIR (New says so).
func testTmp() string {
	if d := os.Getenv("ALLMYRAM_TEST_TMPDIR"); d != "" {
		return d
	}
	return "/tmp"
}

func testConfig(t *testing.T) Config {
	t.Helper()
	root, err := os.MkdirTemp(testTmp(), "limavm")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if os.Getenv("KEEPVM") == "" {
			os.RemoveAll(root)
		}
	})
	return Config{
		Limactl:  "/opt/homebrew/bin/limactl",
		Home:     filepath.Join(root, "lima"),
		ShareDir: filepath.Join(root, "vm-share"),
		BinDir:   filepath.Join(root, "bin"),
		Image:    filepath.Join(root, "allmyram-vm.raw"),
		CPUs:     4,
		Memory:   "8GiB",
		// Stands in for vmimage.SHA512.
		ImageSHA512: strings.Repeat("5a", 64),
	}
}

func mustNew(t *testing.T, cfg Config) *VM {
	t.Helper()
	v, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return v
}

func TestRenderIsDeterministic(t *testing.T) {
	cfg := testConfig(t)
	a, hashA, err := mustNew(t, cfg).Render()
	if err != nil {
		t.Fatal(err)
	}
	b, hashB, err := mustNew(t, cfg).Render()
	if err != nil {
		t.Fatal(err)
	}
	if string(a) != string(b) || hashA != hashB {
		t.Error("same config rendered differently")
	}

	for name, change := range map[string]func(*Config){
		"Memory": func(c *Config) { c.Memory = "4GiB" },
		"Image":  func(c *Config) { c.Image = filepath.Join(filepath.Dir(c.Image), "allmyram-vm-2.raw") },
		// A new pin, even one whose raw has the same name.
		"ImageSHA512": func(c *Config) { c.ImageSHA512 = strings.Repeat("a5", 64) },
	} {
		changed := cfg
		change(&changed)
		_, hashC, err := mustNew(t, changed).Render()
		if err != nil {
			t.Fatal(err)
		}
		if hashC == hashA {
			t.Errorf("a different %s kept the same hash", name)
		}
	}

	text := string(a)
	if n := strings.Count(text, "mountPoint:"); n != 1 {
		t.Errorf("rendered template has %d mounts, want exactly the share", n)
	}
	for _, want := range []string{
		"vmType: vz",
		"plain: false",
		"mountType: virtiofs",
		`memory: "8GiB"`,
		"cpus: 4",
		"mountPoint: /var/lib/allmyram/share",
		"writable: true",
		"guestSocket: /run/allmyram-warden/warden.sock",
		"ignore: true",
		// The pinned image only: nothing for Lima to download.
		"images:\n- location: \"" + cfg.Image + "\"\n  arch: aarch64\n",
		// The image's /usr is read-only, /usr/local with it.
		"guestInstallPrefix: /var/usrlocal\n",
		// Job data is on its own disk, so the root disk is the OS's.
		"\ndisk: 20GiB\n",
		// The image formats and mounts the data disk itself, before the
		// warden starts; Lima's own boot script would mount it only after.
		"additionalDisks:\n- name: allmyram-data\n  format: false\n  mount: false\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("rendered template lacks %q", want)
		}
	}
	if !strings.Contains(text, "\n# sha512 of the pinned image's .raw.zst: "+cfg.ImageSHA512+"\n") {
		t.Errorf("rendered template lacks the image's sha512 %s", cfg.ImageSHA512)
	}
	if !strings.Contains(text, cfg.ShareDir) {
		t.Errorf("rendered template lacks the share's host path %q", cfg.ShareDir)
	}
	if !strings.Contains(text, filepath.Join(cfg.Home, "warden.sock")) {
		t.Error("rendered template lacks the warden socket's host path")
	}
	// The image is the whole OS: no base template to merge, nothing to
	// provision at boot.
	for _, key := range []string{"base:", "provision:"} {
		if strings.Contains(text, key) {
			t.Errorf("rendered template has %q", key)
		}
	}
	if strings.Contains(text, cfg.BinDir) {
		t.Error("BinDir is copied into the share, not mounted")
	}
	// The socket forward must come before the rule that ignores every port.
	if strings.Index(text, "guestSocket:") > strings.Index(text, "ignore: true") {
		t.Error("the ignore-all rule precedes the warden socket forward")
	}
	// The image finds the data disk at its PCI slot, which is the first
	// extra disk's: another disk could take that slot.
	if disks := additionalDisks(text); !slices.Equal(disks, []string{"- name: allmyram-data"}) {
		t.Errorf("additionalDisks entries %q, want allmyram-data alone", disks)
	}
	if strings.Contains(text, "blockDevices") {
		t.Error("rendered template has blockDevices, which would add a disk")
	}
	// Only Lima 2.3.0 is verified: the data disk's slot, the vz stop line
	// and the disk lock are its. The runner's preflight checks limactl
	// against the same constant.
	if MinimumLimaVersion != "2.3.0" || !strings.Contains(text, "\nminimumLimaVersion: "+MinimumLimaVersion+"\n") {
		t.Errorf("rendered template does not require Lima %s, or MinimumLimaVersion is not 2.3.0", MinimumLimaVersion)
	}
}

// additionalDisks returns the first line of each entry of the template's
// top-level additionalDisks list.
func additionalDisks(text string) []string {
	var entries []string
	in := false
	for _, line := range strings.Split(text, "\n") {
		switch {
		case line == "additionalDisks:":
			in = true
		case !in, strings.HasPrefix(line, "#"), strings.HasPrefix(line, "  "):
		case strings.HasPrefix(line, "- "):
			entries = append(entries, line)
		default:
			in = false
		}
	}
	return entries
}

func TestNewRefusesSharedHomes(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(*Config){
		"relative limactl":  func(c *Config) { c.Limactl = "limactl" },
		"owner's .lima":     func(c *Config) { c.Home = filepath.Join(home, ".lima") },
		"inside .lima":      func(c *Config) { c.Home = filepath.Join(home, ".lima", "x") },
		"relative home":     func(c *Config) { c.Home = "lima" },
		"empty home":        func(c *Config) { c.Home = "" },
		"relative share":    func(c *Config) { c.ShareDir = "share" },
		"no cpus":           func(c *Config) { c.CPUs = 0 },
		"no memory":         func(c *Config) { c.Memory = "" },
		"relative image":    func(c *Config) { c.Image = "allmyram-vm.raw" },
		"no image":          func(c *Config) { c.Image = "" },
		"no image sha512":   func(c *Config) { c.ImageSHA512 = "" },
		"short sha512":      func(c *Config) { c.ImageSHA512 = strings.Repeat("5a", 32) },
		"non-hex sha512":    func(c *Config) { c.ImageSHA512 = strings.Repeat("5z", 64) },
		"upper-case sha512": func(c *Config) { c.ImageSHA512 = strings.Repeat("5A", 64) },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := testConfig(t)
			mutate(&cfg)
			if _, err := New(cfg); err == nil {
				t.Error("New accepted it")
			}
		})
	}
	if _, err := New(testConfig(t)); err != nil {
		t.Errorf("New refused a good config: %v", err)
	}
}

func TestNewRefusesLongHome(t *testing.T) {
	cfg := testConfig(t)
	cfg.Home = "/tmp/" + strings.Repeat("a", 90)
	_, err := New(cfg)
	if err == nil || !strings.Contains(err.Error(), "too long") {
		t.Errorf("err = %v, want a path-too-long error", err)
	}
}

// Lima's longest socket under Home, ssh.sock with OpenSSH's 17-byte suffix,
// must fit macOS's 104-byte sun_path with its NUL: Home may be 68 bytes.
func TestCheckHome(t *testing.T) {
	for n, ok := range map[int]bool{60: true, 68: true, 69: false, 90: false} {
		home := "/tmp/" + strings.Repeat("a", n-len("/tmp/"))
		if err := CheckHome(home); (err == nil) != ok {
			t.Errorf("CheckHome of a %d-byte home: %v, want ok %v", n, err, ok)
		} else if err != nil && !strings.Contains(err.Error(), "too long") {
			t.Errorf("CheckHome of a %d-byte home: %v, want a path-too-long error", n, err)
		}
	}
}

func TestLimactlEnv(t *testing.T) {
	t.Setenv("LIMA_HOME", "/somewhere/else")
	t.Setenv("LIMA_INSTANCE", "default")
	t.Setenv("ALLMYRAM_TEST_MARKER", "kept")
	cfg := testConfig(t)
	v := mustNew(t, cfg)

	cmd := v.command(context.Background(), "list", "--json")
	var want []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "LIMA_HOME=") && !strings.HasPrefix(kv, "LIMA_INSTANCE=") {
			want = append(want, kv)
		}
	}
	want = append(want, "LIMA_HOME="+cfg.Home)
	slices.Sort(want)
	got := slices.Clone(cmd.Env)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("env = %v, want %v", got, want)
	}
	if cmd.Path != cfg.Limactl {
		t.Errorf("path = %q, want %q", cmd.Path, cfg.Limactl)
	}
}

func TestWardenSocket(t *testing.T) {
	cfg := testConfig(t)
	if got, want := mustNew(t, cfg).WardenSocket(), filepath.Join(cfg.Home, "warden.sock"); got != want {
		t.Errorf("WardenSocket = %q, want %q", got, want)
	}
}

func TestParseState(t *testing.T) {
	cases := []struct {
		name    string
		out     string
		want    State
		wantErr bool
	}{
		{"none", "", Absent, false},
		{"running", `{"name":"allmyram","status":"Running","vmType":"vz"}` + "\n", Running, false},
		{"stopped", `{"name":"allmyram","status":"Stopped"}` + "\n", Stopped, false},
		{"other instance only", `{"name":"default","status":"Running"}` + "\n", Absent, false},
		{"among others", `{"name":"default","status":"Running"}` + "\n" + `{"name":"allmyram","status":"Stopped"}` + "\n", Stopped, false},
		{"broken", `{"name":"allmyram","status":"Broken"}` + "\n", Broken, false},
		{"garbage", "not json\n", "", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := parseState([]byte(c.out))
			if (err != nil) != c.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, c.wantErr)
			}
			if got != c.want {
				t.Errorf("state = %q, want %q", got, c.want)
			}
		})
	}
}

func TestParseGateway(t *testing.T) {
	// The output of `ip -4 route show default` in the VM (experiment 18).
	addr, err := parseGateway([]byte("default via 192.168.5.2 dev eth0 proto dhcp src 192.168.5.15 metric 100\n"))
	if err != nil {
		t.Fatal(err)
	}
	if addr.String() != "192.168.5.2" {
		t.Errorf("gateway = %v", addr)
	}
	for _, bad := range []string{"", "default dev eth0\n", "default via nonsense dev eth0\n", "default via ::1 dev eth0\n"} {
		if _, err := parseGateway([]byte(bad)); err == nil {
			t.Errorf("parseGateway(%q) succeeded", bad)
		}
	}
}

func TestParseDiskList(t *testing.T) {
	// The output of `limactl disk list --json` (Lima 2.3.0).
	ours := `{"name":"allmyram-data","size":107374182400,"format":"raw","dir":"/x/_disks/allmyram-data","instance":"","instanceDir":"","mountPoint":"/mnt/lima-allmyram-data"}` + "\n"
	other := `{"name":"other","size":1,"format":"raw"}` + "\n"
	cases := []struct {
		name    string
		out     string
		want    bool
		wantErr bool
	}{
		{"none", "", false, false},
		{"ours", ours, true, false},
		{"other only", other, false, false},
		{"among others", other + ours, true, false},
		{"garbage", "not json\n", false, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := parseDiskList([]byte(c.out))
			if (err != nil) != c.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, c.wantErr)
			}
			if got != c.want {
				t.Errorf("exists = %v, want %v", got, c.want)
			}
		})
	}
}

func TestPrepareShareCopiesBinDirFresh(t *testing.T) {
	cfg := testConfig(t)
	if err := os.MkdirAll(filepath.Join(cfg.BinDir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(p, s string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(p, []byte(s), mode); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(cfg.BinDir, "allmyram"), "#!/bin/bash\n", 0o755)
	write(filepath.Join(cfg.BinDir, "sub", "x.conf"), "x", 0o644)
	// A leftover from an earlier create must not survive.
	if err := os.MkdirAll(filepath.Join(cfg.ShareDir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(cfg.ShareDir, "bin", "stale"), "old", 0o644)

	if err := mustNew(t, cfg).prepareShare(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(cfg.ShareDir, "bin", "stale")); !os.IsNotExist(err) {
		t.Errorf("stale file survived: %v", err)
	}
	fi, err := os.Stat(filepath.Join(cfg.ShareDir, "bin", "allmyram"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o755 {
		t.Errorf("allmyram mode = %v, want 0755", fi.Mode().Perm())
	}
	if b, err := os.ReadFile(filepath.Join(cfg.ShareDir, "bin", "sub", "x.conf")); err != nil || string(b) != "x" {
		t.Errorf("sub/x.conf = %q, %v", b, err)
	}
}
