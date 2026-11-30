package warden

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestHostsFile(t *testing.T) {
	if got, want := HostsFile("/var/lib/allmyram/workspaces", testRun), filepath.Join("/var/lib/allmyram/workspaces", testRun+".hosts"); got != want {
		t.Errorf("HostsFile = %q, want %q", got, want)
	}
}

func TestHostsContent(t *testing.T) {
	j := testJob()
	j.Services[0].Aliases = []string{"postgres", "pg.internal"}
	j.Services[1].Aliases = []string{"redis"}
	j.Aliases = []string{"app"}
	names := "localhost " + testRun + " db cache postgres pg.internal redis app"
	want := "127.0.0.1 " + names + "\n::1 " + names + "\n"
	if got := string(hostsContent(testRun, j)); got != want {
		t.Errorf("hosts file:\n%s\nwant:\n%s", got, want)
	}
}

func TestHostsContentWithoutServices(t *testing.T) {
	j := testJob()
	j.Services = nil
	want := "127.0.0.1 localhost " + testRun + "\n::1 localhost " + testRun + "\n"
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
