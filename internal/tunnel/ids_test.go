// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package tunnel

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"allmyram.org/internal/laptopdir"
	"allmyram.org/internal/transport"
)

// shortHome makes a HOME short enough for a Unix socket path (macOS allows
// about 104 bytes, and t.TempDir is longer than that there) and points HOME at
// it, so the tunnel's run directory is under it.
func shortHome(t *testing.T) string {
	t.Helper()
	home, err := os.MkdirTemp("/tmp", fmt.Sprintf("tun%d-", os.Getpid()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	t.Setenv("HOME", home)
	return home
}

// writeConfig writes a client.json in dir naming the runners (name to
// address), with a tailcat key in keyFile beside it (made on first use), and
// returns its path.
func writeConfig(t *testing.T, dir, keyFile string, runners map[string]string) string {
	t.Helper()
	return writeConfigWithSinks(t, dir, keyFile, runners, nil)
}

// writeConfigWithSinks is writeConfig with sinks (name to address) as well.
func writeConfigWithSinks(t *testing.T, dir, keyFile string, runners, sinks map[string]string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := transport.ClientPublicKey(filepath.Join(dir, keyFile)); err != nil {
		t.Fatal(err)
	}
	cfg := laptopdir.Config{Runners: map[string]laptopdir.RunnerEntry{}, TailcatKey: filepath.Join(dir, keyFile)}
	for name, addr := range runners {
		cfg.Runners[name] = laptopdir.RunnerEntry{Address: addr}
	}
	if len(sinks) > 0 {
		cfg.Sinks = map[string]laptopdir.SinkEntry{}
		for name, addr := range sinks {
			cfg.Sinks[name] = laptopdir.SinkEntry{Address: addr}
		}
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "client.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

var hex16 = regexp.MustCompile(`^[0-9a-f]{16}$`)

func TestIDsNameNeitherMemberNorAddress(t *testing.T) {
	home := shortHome(t)
	cfg := writeConfig(t, filepath.Join(home, "c"), "tc.json", map[string]string{"smaug": "tcpSECRETADDRESS1", "mini": "tcpSECRETADDRESS2"})
	s, err := Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !hex16.MatchString(s.KID) {
		t.Errorf("kid %q is not 16 hex", s.KID)
	}
	seen := map[string]bool{}
	for _, m := range s.Members {
		if !hex16.MatchString(m.ID) || seen[m.ID] {
			t.Errorf("member id %q is not 16 hex or repeats", m.ID)
		}
		seen[m.ID] = true
		p := s.SocketPath(m)
		for _, secret := range []string{"smaug", "mini", "SECRET"} {
			if strings.Contains(p, secret) {
				t.Errorf("socket path %s contains %q", p, secret)
			}
		}
		if filepath.Dir(p) != s.Dir {
			t.Errorf("socket %s is not in %s", p, s.Dir)
		}
	}
	if len(s.Members) != 2 {
		t.Errorf("got %d members, want 2", len(s.Members))
	}
}

func TestMemberIDChangesWithAddress(t *testing.T) {
	home := shortHome(t)
	dir := filepath.Join(home, "c")
	id := func(addr string) string {
		cfg := writeConfig(t, dir, "tc.json", map[string]string{"smaug": addr})
		s, err := Load(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return s.Members[0].ID
	}
	if a, b := id("tcpAAAA"), id("tcpBBBB"); a == b {
		t.Errorf("re-addressed member kept id %s", a)
	}
	if a, b := id("tcpAAAA"), id("tcpAAAA"); a != b {
		t.Errorf("same member got ids %s and %s", a, b)
	}
}

func TestSameKeyTwoConfigsShareDirNotSockets(t *testing.T) {
	home := shortHome(t)
	one := writeConfig(t, filepath.Join(home, "one"), "tc.json", map[string]string{"smaug": "tcpAAAA"})
	two := filepath.Join(home, "two")
	if err := os.MkdirAll(two, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(home, "one", "tc.json"), filepath.Join(two, "tc.json")); err != nil {
		t.Fatal(err)
	}
	twoCfg := writeConfig(t, two, "tc.json", map[string]string{"smaug": "tcpAAAA"})
	a, err := Load(one)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Load(twoCfg)
	if err != nil {
		t.Fatal(err)
	}
	if a.KID != b.KID || a.Dir != b.Dir {
		t.Errorf("one key gave directories %s and %s", a.Dir, b.Dir)
	}
	if a.Members[0].ID == b.Members[0].ID {
		t.Error("two configs gave one member the same socket id")
	}
}

func TestTwoKeysTwoDirs(t *testing.T) {
	home := shortHome(t)
	a, err := Load(writeConfig(t, filepath.Join(home, "a"), "tc.json", map[string]string{"smaug": "tcpAAAA"}))
	if err != nil {
		t.Fatal(err)
	}
	b, err := Load(writeConfig(t, filepath.Join(home, "b"), "tc.json", map[string]string{"smaug": "tcpAAAA"}))
	if err != nil {
		t.Fatal(err)
	}
	if a.KID == b.KID || a.Dir == b.Dir || a.Members[0].ID == b.Members[0].ID {
		t.Errorf("two keys share a directory or id: %s %s", a.Dir, b.Dir)
	}
}

func TestRunDirIsPrivate(t *testing.T) {
	home := shortHome(t)
	cfg := writeConfig(t, filepath.Join(home, "c"), "tc.json", map[string]string{"smaug": "tcpAAAA"})
	s, err := Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureDir(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(s.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Errorf("%s has mode %v, want 0700", s.Dir, info.Mode().Perm())
	}
	if err := os.Chmod(s.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureDir(); err == nil || !strings.Contains(err.Error(), "0700") {
		t.Errorf("a directory others may enter gave %v, want a refusal naming 0700", err)
	}
}

func TestRunDirRefusesSymlink(t *testing.T) {
	home := shortHome(t)
	cfg := writeConfig(t, filepath.Join(home, "c"), "tc.json", map[string]string{"smaug": "tcpAAAA"})
	s, err := Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	elsewhere := filepath.Join(home, "elsewhere")
	if err := os.MkdirAll(elsewhere, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(s.Dir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, s.Dir); err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureDir(); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Errorf("a symlinked directory gave %v, want a refusal", err)
	}
}

func TestSocketPathTooLongIsRefused(t *testing.T) {
	home := shortHome(t)
	long := filepath.Join(home, strings.Repeat("x", 90))
	t.Setenv("HOME", long)
	cfg := writeConfig(t, filepath.Join(home, "c"), "tc.json", map[string]string{"smaug": "tcpAAAA"})
	s, err := Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CheckSocketPaths(); err == nil || !strings.Contains(err.Error(), "too long") {
		t.Errorf("a %d-byte socket path gave %v", len(s.SocketPath(s.Members[0])), err)
	}
}

func TestNameInRunnersAndSinksIsRefused(t *testing.T) {
	home := shortHome(t)
	dir := filepath.Join(home, "c")
	path := writeConfig(t, dir, "tc.json", map[string]string{"both": "tcpAAAA"})
	data, _ := os.ReadFile(path)
	var cfg laptopdir.Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	cfg.Sinks = map[string]laptopdir.SinkEntry{"both": {Address: "tcpAAAA"}}
	data, _ = json.Marshal(cfg)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "both a runner and a sink") {
		t.Errorf("Load gave %v", err)
	}
}

// The client reads tailcat.json beside the config path it was given, even
// when that is a symlink; so must the tunnel.
func TestKeyBesideASymlinkedConfigIsTheClients(t *testing.T) {
	home := shortHome(t)
	real := writeConfig(t, filepath.Join(home, "real"), "other.json", map[string]string{"smaug": "tcpAAAA"})
	// writeConfig named the key explicitly; drop that, so the default applies.
	data, _ := os.ReadFile(real)
	var cfg laptopdir.Config
	json.Unmarshal(data, &cfg)
	cfg.TailcatKey = ""
	data, _ = json.Marshal(cfg)
	os.WriteFile(real, data, 0o600)
	linkDir := filepath.Join(home, "link")
	os.MkdirAll(linkDir, 0o700)
	// The key the client finds beside the symlink, and another beside the target.
	if _, err := transport.ClientPublicKey(filepath.Join(home, "real", "tailcat.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := transport.ClientPublicKey(filepath.Join(linkDir, "tailcat.json")); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(linkDir, "client.json")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	s, err := Load(link)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(linkDir, "tailcat.json"); s.KeyPath != want {
		t.Errorf("key path %s, want %s (beside the symlink, as the client reads it)", s.KeyPath, want)
	}
	real, _ = filepath.EvalSymlinks(real) // /tmp is itself a link on a Mac
	if s.ConfigPath != real {
		t.Errorf("config path %s, want the real path %s", s.ConfigPath, real)
	}
}

func TestSymlinkThenDotDotIsResolvedAsTheKernelDoes(t *testing.T) {
	home := shortHome(t)
	real := writeConfig(t, filepath.Join(home, "b"), "tc.json", map[string]string{"smaug": "tcpAAAA"})
	os.MkdirAll(filepath.Join(home, "b", "sub"), 0o700)
	os.MkdirAll(filepath.Join(home, "a"), 0o700)
	if err := os.Symlink(filepath.Join(home, "b", "sub"), filepath.Join(home, "a", "link")); err != nil {
		t.Fatal(err)
	}
	// Not filepath.Join, which would clean "link/.." away before the kernel did.
	s, err := Load(filepath.Join(home, "a", "link") + "/../client.json")
	if err != nil {
		t.Fatal(err)
	}
	real, _ = filepath.EvalSymlinks(real) // /tmp is itself a link on a Mac
	if s.ConfigPath != real {
		t.Errorf("config path %s, want %s", s.ConfigPath, real)
	}
}
