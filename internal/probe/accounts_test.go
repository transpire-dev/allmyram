// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux || darwin

package probe

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestReadAccounts(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	passwd := write("passwd", "root:x:0:0::/root:/bin/sh\n")
	empty := write("empty", "")
	big := write("big", strings.Repeat("x", MaxAccountFileBytes+1))
	exact := write("exact", strings.Repeat("y", MaxAccountFileBytes))
	link := filepath.Join(dir, "link")
	if err := os.Symlink("passwd", link); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "missing")

	tests := []struct {
		name    string
		path    string
		want    string
		wantOK  bool // false: the file is absent (nil)
		wantErr bool // the file is there but unusable
	}{
		{"a regular file", passwd, "root:x:0:0::/root:/bin/sh\n", true, false},
		{"a symlink is followed as the container would", link, "root:x:0:0::/root:/bin/sh\n", true, false},
		{"an empty file is present", empty, "", true, false},
		{"a file of exactly the limit", exact, strings.Repeat("y", MaxAccountFileBytes), true, false},
		{"a file over the limit is an error, not a shorter file", big, "", false, true},
		{"a missing file is absent", missing, "", false, false},
		{"a directory is an error", dir, "", false, true},
		{"a fifo is an error and does not hang the reader", fifo, "", false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			type result struct {
				b   []byte
				err error
			}
			done := make(chan result, 1)
			go func() { b, err := readAccountFile(tt.path); done <- result{b, err} }()
			select {
			case r := <-done:
				got := r.b
				if (r.err != nil) != tt.wantErr {
					t.Errorf("err = %v, want error %v", r.err, tt.wantErr)
				}
				if (got != nil) != tt.wantOK || string(got) != tt.want {
					t.Errorf("got %q (nil %v), want %q (present %v)", got, got == nil, tt.want, tt.wantOK)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("readAccountFile hung")
			}
		})
	}
}

// The accounts command prints one JSON object: a file the image lacks is
// null, an empty one is "", and bytes are base64, so nothing in a file can
// look like framing.
func TestAccountsCommand(t *testing.T) {
	var out, errb strings.Builder
	if code := Main([]string{"accounts"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	var a Accounts
	dec := json.NewDecoder(strings.NewReader(out.String()))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil {
		t.Fatalf("stdout is not an Accounts object: %v\n%s", err, out.String())
	}
	// This host's own files stand in for the image's; whatever they hold, the
	// command reports exactly them.
	for path, got := range map[string][]byte{"/etc/passwd": a.Passwd, "/etc/group": a.Group} {
		want, err := os.ReadFile(path)
		if err != nil {
			if got != nil {
				t.Errorf("%s is absent here but reported as %q", path, got)
			}
			continue
		}
		if string(got) != string(want) {
			t.Errorf("%s reported as %q, want %q", path, got, want)
		}
	}
}

func TestAccountsTakesNoArguments(t *testing.T) {
	code, _, stderr := runProbe(t, "accounts", "/etc/shadow")
	if code != 2 || !strings.Contains(stderr, "accounts") {
		t.Errorf("exit %d, stderr %q; want a usage error", code, stderr)
	}
}

// A file that is there but unusable is reported with its error and does not
// stop the other from being read, whichever side it is on.
func TestReadAccountsReportsEachFileOnItsOwn(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good")
	if err := os.WriteFile(good, []byte("g\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	through := filepath.Join(good, "x") // a path through a file: ENOTDIR
	for _, bad := range []string{dir, through} {
		a := readAccounts(bad, good)
		if a.Passwd != nil || a.PasswdError == "" || string(a.Group) != "g\n" || a.GroupError != "" {
			t.Errorf("bad passwd %s: %+v", bad, a)
		}
		a = readAccounts(good, bad)
		if a.Group != nil || a.GroupError == "" || string(a.Passwd) != "g\n" || a.PasswdError != "" {
			t.Errorf("bad group %s: %+v", bad, a)
		}
	}
	if a := readAccounts(filepath.Join(dir, "none"), good); a.Passwd != nil || a.PasswdError != "" || string(a.Group) != "g\n" {
		t.Errorf("missing passwd: %+v", a)
	}
}
