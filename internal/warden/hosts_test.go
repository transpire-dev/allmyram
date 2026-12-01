// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package warden

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestHostsFile(t *testing.T) {
	if got, want := HostsFile("/var/lib/allmyram/workspaces", testRun), filepath.Join("/var/lib/allmyram/workspaces", testRun+".hosts"); got != want {
		t.Errorf("HostsFile = %q, want %q", got, want)
	}
}

// hostsLines is the hosts file for names: each on both loopback addresses,
// one name per line.
func hostsLines(names ...string) string {
	var b strings.Builder
	for _, n := range names {
		b.WriteString("127.0.0.1 " + n + "\n::1 " + n + "\n")
	}
	return b.String()
}

// One name per line: musl reads /etc/hosts through a 512-byte line buffer,
// so a line naming every alias could be cut short.
func TestHostsContent(t *testing.T) {
	j := testJob()
	j.Services[0].Aliases = []string{"postgres", "pg.internal"}
	j.Services[1].Aliases = []string{"redis"}
	j.Aliases = []string{"app"}
	want := hostsLines("localhost", testRun, "db", "cache", "postgres", "pg.internal", "redis", "app")
	if got := string(hostsContent(testRun, j)); got != want {
		t.Errorf("hosts file:\n%s\nwant:\n%s", got, want)
	}
}

func TestHostsContentWithoutServices(t *testing.T) {
	j := testJob()
	j.Services = nil
	want := hostsLines("localhost", testRun)
	if got := string(hostsContent(testRun, j)); got != want {
		t.Errorf("hosts file:\n%s\nwant:\n%s", got, want)
	}
}

// The hosts file is a regular file every container's user can read, even
// under a umask that would narrow its mode, and is never written over.
func TestWriteHostsFile(t *testing.T) {
	old := syscall.Umask(0o077)
	t.Cleanup(func() { syscall.Umask(old) })
	root := t.TempDir()
	j := testJob()
	if err := writeHostsFile(root, testRun, j); err != nil {
		t.Fatal(err)
	}
	hosts := HostsFile(root, testRun)
	got, err := os.ReadFile(hosts)
	if err != nil || string(got) != string(hostsContent(testRun, j)) {
		t.Errorf("hosts file = %q, %v; want %q", got, err, hostsContent(testRun, j))
	}
	if fi, err := os.Lstat(hosts); err != nil || fi.Mode() != 0o644 {
		t.Errorf("hosts file mode = %v, %v; want a regular file with mode 0644", fi.Mode(), err)
	}
	if err := writeHostsFile(root, testRun, j); err == nil || !errors.Is(err, fs.ErrExist) {
		t.Errorf("second write: err = %v, want it to refuse an existing file", err)
	}
}

// failingHostsFile is a hosts file whose write, chmod or close fails.
type failingHostsFile struct {
	*os.File
	failWrite, failChmod, failClose bool
}

var errHostsFake = errors.New("fake: no space left")

func (f failingHostsFile) Write(p []byte) (int, error) {
	if f.failWrite {
		return 0, errHostsFake
	}
	return f.File.Write(p)
}

func (f failingHostsFile) Chmod(m fs.FileMode) error {
	if f.failChmod {
		return errHostsFake
	}
	return f.File.Chmod(m)
}

func (f failingHostsFile) Close() error {
	err := f.File.Close()
	if f.failClose {
		return errHostsFake
	}
	return err
}

// A failed write leaves no hosts file behind, so a retry of the same run
// can create it.
func TestWriteHostsFileFailureLeavesNothing(t *testing.T) {
	for name, f := range map[string]failingHostsFile{
		"write": {failWrite: true},
		"chmod": {failChmod: true},
		"close": {failClose: true},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			err := writeHostsFileVia(root, testRun, testJob(), func(file *os.File) hostsFileHandle {
				f.File = file
				return f
			})
			if !errors.Is(err, errHostsFake) {
				t.Fatalf("err = %v, want the %s failure", err, name)
			}
			if _, err := os.Lstat(HostsFile(root, testRun)); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("hosts file left behind (lstat err %v)", err)
			}
			if err := writeHostsFile(root, testRun, testJob()); err != nil {
				t.Errorf("retry: %v", err)
			}
		})
	}
}

func TestRemoveHostsFile(t *testing.T) {
	root := t.TempDir()
	if err := writeHostsFile(root, testRun, testJob()); err != nil {
		t.Fatal(err)
	}
	for range 2 { // the second finds it gone, which is fine
		if err := removeHostsFile(root, testRun); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Lstat(HostsFile(root, testRun)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("hosts file still there (lstat err %v)", err)
	}
}
