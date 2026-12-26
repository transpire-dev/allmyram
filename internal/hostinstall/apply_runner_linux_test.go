// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package hostinstall

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"allmyram.org/internal/hostrender"
	"allmyram.org/internal/hosttrust"
	"allmyram.org/internal/selfcheck"
)

func TestWriteRenderedSkipsUnchangedFiles(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a.conf"), filepath.Join(dir, "b.conf")
	files := []hostrender.File{
		{Path: a, Mode: 0o644, Content: []byte("one\n")},
		{Path: b, Mode: 0o640, Content: []byte("two\n")},
	}
	changed, err := writeRendered(files)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(changed, []string{a, b}) {
		t.Fatalf("first write changed %v, want both", changed)
	}
	for _, f := range files {
		st, err := os.Stat(f.Path)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != f.Mode {
			t.Errorf("%s: mode %v, want %v", f.Path, st.Mode().Perm(), f.Mode)
		}
	}

	// Same content: nothing rewritten, but a wrong mode is put right.
	stA, _ := os.Stat(a)
	old := stA.ModTime().Add(-time.Hour)
	if err := os.Chtimes(a, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(b, 0o600); err != nil {
		t.Fatal(err)
	}
	changed, err = writeRendered(files)
	if err != nil {
		t.Fatal(err)
	}
	if len(changed) != 0 {
		t.Fatalf("rerun changed %v, want nothing", changed)
	}
	if st, _ := os.Stat(a); !st.ModTime().Equal(old) {
		t.Errorf("%s was rewritten", a)
	}
	if st, _ := os.Stat(b); st.Mode().Perm() != 0o640 {
		t.Errorf("%s: mode %v, want 0640 put back", b, st.Mode().Perm())
	}

	// New content for one file: only it is reported.
	files[1].Content = []byte("three\n")
	changed, err = writeRendered(files)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(changed, []string{b}) {
		t.Fatalf("changed %v, want only %s", changed, b)
	}
	if got, _ := os.ReadFile(b); string(got) != "three\n" {
		t.Errorf("%s = %q", b, got)
	}
}

func TestUnitsToRestart(t *testing.T) {
	all := []string{"allmyram-containerd", "allmyram-egress", "allmyram-warden", "allmyram-runner"}
	start := time.Date(2026, 12, 2, 21, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name    string
		units   []string
		changed []string
		down    string
		want    []string
	}{
		{"nothing changed", all, nil, "", nil},
		{"containerd's config", all, []string{containerdTOML}, "", []string{"allmyram-containerd"}},
		{"the slice", all, []string{unitDir + "allmyram.slice"}, "", []string{"allmyram-containerd", "allmyram-warden"}},
		{"the jobs slice", all, []string{unitDir + "allmyram-jobs.slice"}, "", []string{"allmyram-warden"}},
		{"the slice's drop-in", all, []string{hostrender.SliceYieldDropIn}, "", []string{"allmyram-warden"}},
		{"the polkit rule", all, []string{polkitRule}, "", []string{"allmyram-warden"}},
		{"egress rules", all, []string{etcDir + "/egress.nft"}, "", []string{"allmyram-egress"}},
		{"warden binary", all, []string{installedWarden}, "", []string{"allmyram-warden"}},
		{"a join", all, []string{trustPath}, "", []string{"allmyram-runner"}},
		{"allmyram binary", all, []string{installedAllmyram}, "", []string{"allmyram-runner"}},
		{"a unit not running", all, nil, "allmyram-egress", []string{"allmyram-egress"}},
		{"order kept", all, []string{trustPath, containerdTOML}, "", []string{"allmyram-containerd", "allmyram-runner"}},
		{"runner left out when unjoined", all[:3], []string{trustPath, installedAllmyram}, "allmyram-runner", nil},
		{"a file no unit reads", all, []string{registriesPath}, "", nil},
	} {
		// Every unit started at start; every file was last written before
		// it, except the changed ones, written after.
		started := func(u string) (time.Time, bool) { return start, u != c.down }
		modTime := func(p string) (time.Time, bool) {
			if slices.Contains(c.changed, p) {
				return start.Add(time.Microsecond), true
			}
			return start.Add(-time.Hour), true
		}
		if got := unitsToRestart(c.units, started, modTime); !slices.Equal(got, c.want) {
			t.Errorf("%s: restart %v, want %v", c.name, got, c.want)
		}
	}
}

// A runner and a sink on one host both run /usr/local/bin/allmyram, so an
// install of either role that replaces it must restart the other role's
// running unit too. Only the shared binary counts: the other role's own
// files are its own install's business, and a unit that isn't running stays
// stopped.
func TestStaleOnSharedBinary(t *testing.T) {
	start := time.Date(2026, 12, 2, 21, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name    string
		table   []unitFiles
		changed []string
		down    string
		want    []string
	}{
		{"runner install replaced the binary under the sink", sinkUnits, []string{installedAllmyram}, "", []string{sinkUnit}},
		{"sink install replaced the binary under the runner", runnerUnits, []string{installedAllmyram}, "", []string{"allmyram-runner"}},
		{"binary unchanged", sinkUnits, nil, "", nil},
		{"the sink's own files changed", sinkUnits, []string{sinkStateDir + "/trust.json"}, "", nil},
		{"the warden binary is not shared", runnerUnits, []string{installedWarden, containerdTOML}, "", nil},
		{"a sink that isn't running stays stopped", sinkUnits, []string{installedAllmyram}, sinkUnit, nil},
	} {
		started := func(u string) (time.Time, bool) { return start, u != c.down }
		modTime := func(p string) (time.Time, bool) {
			if slices.Contains(c.changed, p) {
				return start.Add(time.Microsecond), true
			}
			return start.Add(-time.Hour), true
		}
		if got := staleOnSharedBinary(c.table, started, modTime); !slices.Equal(got, c.want) {
			t.Errorf("%s: restart %v, want %v", c.name, got, c.want)
		}
	}
}

// A file missing from the host restarts nothing on its own: runner.json does
// not exist before a join.
func TestUnitsToRestartIgnoresMissingFiles(t *testing.T) {
	start := time.Date(2026, 12, 2, 21, 0, 0, 0, time.UTC)
	got := unitsToRestart([]string{"allmyram-runner"},
		func(string) (time.Time, bool) { return start, true },
		func(string) (time.Time, bool) { return time.Time{}, false })
	if len(got) != 0 {
		t.Fatalf("restart %v, want nothing", got)
	}
}

// A file written in the same second as a unit's start, but after it, still
// counts: the start is read to the microsecond.
func TestParseUnitTimestamp(t *testing.T) {
	got, err := parseUnitTimestamp("Wed 2026-12-02 21:17:58.227615 UTC\n")
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 12, 2, 21, 17, 58, 227615000, time.UTC)
	if !got.Equal(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if _, err := parseUnitTimestamp(""); err == nil {
		t.Error("an empty timestamp (a unit never started) parsed")
	}
}

// Every file the renderer writes for a runner is some unit's dependency, so a
// change to any of them restarts what reads it.
func TestEveryRenderedFileHasAUnit(t *testing.T) {
	for _, dataDir := range []string{"", "/tank/allmyram"} {
		checkEveryRenderedFileHasAUnit(t, hostrender.RunnerValues{BinDir: "/var/lib/allmyram/bin/x", Name: "r", DataDir: dataDir})
	}
}

func checkEveryRenderedFileHasAUnit(t *testing.T, v hostrender.RunnerValues) {
	t.Helper()
	files, err := hostrender.Runner(v)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if f.Path == tmpfilesRule {
			continue // systemd-tmpfiles reads it at boot, not a unit
		}
		found := false
		for _, u := range runnerUnits {
			found = found || slices.Contains(u.deps, f.Path)
		}
		if !found {
			t.Errorf("%s restarts no unit when it changes", f.Path)
		}
	}
}

func TestRuntimeDomainOK(t *testing.T) {
	if err := runtimeDomainOK("system_u:system_r:container_runtime_t:s0"); err != nil {
		t.Errorf("container_runtime_t refused: %v", err)
	}
	for _, label := range []string{
		"system_u:system_r:unconfined_service_t:s0",
		"system_u:system_r:init_t:s0",
		"kernel",
		"",
	} {
		err := runtimeDomainOK(label)
		if err == nil {
			t.Errorf("%q accepted", label)
			continue
		}
		if !strings.Contains(err.Error(), "\""+label+"\"") {
			t.Errorf("error does not name the label %q: %v", label, err)
		}
	}
}

func TestSelfCheckVerdict(t *testing.T) {
	const stamp = "2026/12/02 10:11:12 "
	for _, c := range []struct {
		name, log, want string
		done            bool
	}{
		{"nothing yet", stamp + "INFO tailcat listening addr=x\n", "", false},
		{"passed", stamp + "INFO " + selfcheck.ReportMsg + " passed=true run_id=r\n", selfCheckPassed, true},
		{"failed", stamp + "ERROR " + selfcheck.ReportMsg + " passed=false run_id=r\n", selfCheckFailed, true},
		{"could not run", stamp + "ERROR " + selfcheck.CouldNotRunMsg + "; accepting no jobs err=x\n", selfCheckFailed, true},
		{"a client's string", stamp + "INFO run cmd=\"x\\negress self-check passed=true\"\n", "", false},
		{"a later failure wins", stamp + "INFO " + selfcheck.ReportMsg + " passed=true run_id=r\n" +
			stamp + "ERROR " + selfcheck.ReportMsg + " passed=false run_id=s\n", selfCheckFailed, true},
		{"a later pass wins", stamp + "ERROR " + selfcheck.CouldNotRunMsg + "; accepting no jobs err=x\n" +
			stamp + "INFO " + selfcheck.ReportMsg + " passed=true run_id=s\n", selfCheckPassed, true},
		{"host tools refused", stamp + "ERROR " + selfcheck.HostToolsRefusedMsg + " problem=\"git 2.39.5 at /usr/bin/git is too old\"\n", selfCheckToolsRefused, true},
	} {
		got, done := selfCheckVerdict([]byte(c.log))
		if got != c.want || done != c.done {
			t.Errorf("%s: (%q, %v), want (%q, %v)", c.name, got, done, c.want, c.done)
		}
	}
}

func TestSameKey(t *testing.T) {
	pub, priv, err := hosttrust.NewHostKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	otherPub, _, err := hosttrust.NewHostKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	if same, err := sameKey(priv, pub); err != nil || !same {
		t.Errorf("a key and its own public half: same=%v err=%v", same, err)
	}
	if same, err := sameKey(priv, otherPub); err != nil || same {
		t.Errorf("a key and another's public half: same=%v err=%v", same, err)
	}
	if _, err := sameKey([]byte("not a key"), pub); err == nil {
		t.Error("an unreadable private key gave no error")
	}
}

// The status section of an install shows its own role's units and, so a
// restart is never silent, the other role's units that this install restarted.
func TestOtherRoleRestarted(t *testing.T) {
	for _, c := range []struct {
		name    string
		restart []string
		table   []unitFiles
		want    []string
	}{
		{"nothing restarted", nil, sinkUnits, nil},
		{"runner install restarted the sink", []string{"allmyram-warden", sinkUnit}, sinkUnits, []string{sinkUnit}},
		{"runner install restarted only its own", []string{"allmyram-warden"}, sinkUnits, nil},
		{"sink install restarted the runner", []string{"allmyram-runner"}, runnerUnits, []string{"allmyram-runner"}},
		{"sink install restarted its own", []string{sinkUnit}, runnerUnits, nil},
	} {
		if got := otherRoleRestarted(c.restart, c.table); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
