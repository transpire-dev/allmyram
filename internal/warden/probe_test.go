// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package warden

import (
	"os"
	"strings"
	"testing"
)

func TestInstallProbeWritesAnExecutableFileAndReplacesIt(t *testing.T) {
	root := t.TempDir()
	// An earlier file that lost its execute bits must not pass them on.
	if err := os.WriteFile(ProbeFile(root), []byte("broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{"first build", "second build, longer"} {
		if err := installProbe(root, []byte(body)); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(ProbeFile(root))
		if err != nil || string(got) != body {
			t.Fatalf("probe file = %q, %v; want %q", got, err, body)
		}
		fi, err := os.Stat(ProbeFile(root))
		if err != nil {
			t.Fatal(err)
		}
		// Every job's uid must be able to run it, whatever the umask.
		if fi.Mode().Perm() != 0o755 {
			t.Errorf("probe file mode = %v, want 0755", fi.Mode().Perm())
		}
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Errorf("workspace root holds %d entries after installing, want only the probe file", len(entries))
	}
}

// A build without a probe must not leave an older build's probe to be
// mounted into jobs: the probe is always the warden's own version.
func TestInstallProbeWithNoBinaryRemovesAStaleFile(t *testing.T) {
	root := t.TempDir()
	if err := installProbe(root, []byte("old")); err != nil {
		t.Fatal(err)
	}
	if err := installProbe(root, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(ProbeFile(root)); !os.IsNotExist(err) {
		t.Errorf("probe file still there: %v", err)
	}
	if err := installProbe(root, nil); err != nil {
		t.Errorf("nothing to remove: %v", err)
	}
}

func TestPodSpecMountsTheProbeInTheJobsContainerOnly(t *testing.T) {
	root, _ := workspaceDirs(t)
	if err := installProbe(root, []byte("probe")); err != nil {
		t.Fatal(err)
	}
	spec, err := BuildPodSpec(testRun, testJob(), "cg", root, "/logs", "", testUID, testGID)
	if err != nil {
		t.Fatal(err)
	}
	var found int
	for _, m := range spec.Main.Mounts {
		if m.ContainerPath == ProbeMount {
			found++
			if m.HostPath != ProbeFile(root) || !m.Readonly {
				t.Errorf("probe mount = %+v, want a read-only mount of %s", m, ProbeFile(root))
			}
		}
	}
	if found != 1 {
		t.Errorf("main has %d probe mounts, want 1", found)
	}
	for _, s := range spec.Services {
		for _, m := range s.Mounts {
			if m.ContainerPath == ProbeMount {
				t.Errorf("service %s mounts the probe", s.Metadata.Name)
			}
		}
	}
}

// A pad can't be mounted where the probe is: a file can't be mounted over
// a directory, so the job's container would not start.
func TestPadsCannotTakeTheProbesPath(t *testing.T) {
	j := padJob()
	j.Pads[0].Path = ProbeMount
	if err := j.Validate(); err == nil || !strings.Contains(err.Error(), "reserved") {
		t.Errorf("Validate = %v, want the probe's path reserved", err)
	}
}

func TestPodSpecRefusesAProbeThatIsNotARegularFile(t *testing.T) {
	root, _ := workspaceDirs(t)
	if err := os.Symlink("/etc/passwd", ProbeFile(root)); err != nil {
		t.Fatal(err)
	}
	_, err := BuildPodSpec(testRun, testJob(), "cg", root, "/logs", "", testUID, testGID)
	if err == nil || !strings.Contains(err.Error(), "probe file") {
		t.Errorf("err = %v, want a symlinked probe file refused", err)
	}
}
