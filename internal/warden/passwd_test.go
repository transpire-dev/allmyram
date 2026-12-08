// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package warden

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"allmyram.org/internal/probe"
	"allmyram.org/job"
)

const (
	debianPasswd = "root:x:0:0:root:/root:/bin/bash\nnobody:x:65534:65534:nobody:/nonexistent:/usr/sbin/nologin\n"
	debianGroup  = "root:x:0:\nnogroup:x:65534:\n"
)

func TestWithJobAccount(t *testing.T) {
	tests := []struct {
		name                        string
		passwd, group               string
		hasPasswd, hasGroup         bool
		wantPasswd, wantGroup       string // "" with the want* flag false: no file
		wantPasswdSet, wantGroupSet bool
	}{
		{
			name: "adds the uid and gid to the image's own entries", passwd: debianPasswd, group: debianGroup,
			hasPasswd: true, hasGroup: true,
			wantPasswd: debianPasswd + "allmyram-job:x:986:985:allmyram job:/tmp:/bin/sh\n", wantPasswdSet: true,
			wantGroup: debianGroup + "allmyram-job:x:985:\n", wantGroupSet: true,
		},
		{
			name: "a file with no final newline gets one before the new line", passwd: "root:x:0:0:root:/root:/bin/sh", group: "root:x:0:",
			hasPasswd: true, hasGroup: true,
			wantPasswd: "root:x:0:0:root:/root:/bin/sh\nallmyram-job:x:986:985:allmyram job:/tmp:/bin/sh\n", wantPasswdSet: true,
			wantGroup: "root:x:0:\nallmyram-job:x:985:\n", wantGroupSet: true,
		},
		{
			name:   "an image that already names the uid and gid is left alone",
			passwd: debianPasswd + "node:x:986:985::/home/node:/bin/bash\n", group: debianGroup + "node:x:985:\n",
			hasPasswd: true, hasGroup: true,
		},
		{
			name: "only the missing half is added", passwd: debianPasswd + "node:x:986:985::/home/node:/bin/bash\n", group: debianGroup,
			hasPasswd: true, hasGroup: true,
			wantGroup: debianGroup + "allmyram-job:x:985:\n", wantGroupSet: true,
		},
		{
			name: "a taken name gets the uid appended", passwd: debianPasswd + "allmyram-job:x:5:5::/:/bin/sh\n", group: debianGroup + "allmyram-job:x:5:\n",
			hasPasswd: true, hasGroup: true,
			wantPasswd: debianPasswd + "allmyram-job:x:5:5::/:/bin/sh\nallmyram-job-986:x:986:985:allmyram job:/tmp:/bin/sh\n", wantPasswdSet: true,
			wantGroup: debianGroup + "allmyram-job:x:5:\nallmyram-job-985:x:985:\n", wantGroupSet: true,
		},
		{
			name:   "both names taken adds nothing to passwd",
			passwd: "allmyram-job:x:5:5::/:/bin/sh\nallmyram-job-986:x:6:6::/:/bin/sh\n", group: "node:x:985:\n",
			hasPasswd: true, hasGroup: true,
		},
		{
			name: "an image with no passwd or group gets files of just the new line", hasPasswd: false, hasGroup: false,
			wantPasswd: "allmyram-job:x:986:985:allmyram job:/tmp:/bin/sh\n", wantPasswdSet: true,
			wantGroup: "allmyram-job:x:985:\n", wantGroupSet: true,
		},
		{
			name: "an image with a passwd and no group", passwd: debianPasswd, hasPasswd: true,
			wantPasswd: debianPasswd + "allmyram-job:x:986:985:allmyram job:/tmp:/bin/sh\n", wantPasswdSet: true,
			wantGroup: "allmyram-job:x:985:\n", wantGroupSet: true,
		},
		{
			name: "an empty passwd gets just the new line", passwd: "", group: "", hasPasswd: true, hasGroup: true,
			wantPasswd: "allmyram-job:x:986:985:allmyram job:/tmp:/bin/sh\n", wantPasswdSet: true,
			wantGroup: "allmyram-job:x:985:\n", wantGroupSet: true,
		},
		{
			name: "malformed lines and comments are not entries", passwd: "# 986\n::986\nbroken\nx:x:notanumber:1\n" + debianPasswd, group: "",
			hasPasswd:  true,
			wantPasswd: "# 986\n::986\nbroken\nx:x:notanumber:1\n" + debianPasswd + "allmyram-job:x:986:985:allmyram job:/tmp:/bin/sh\n", wantPasswdSet: true,
			wantGroup: "allmyram-job:x:985:\n", wantGroupSet: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var passwd, group []byte
			if tt.hasPasswd {
				passwd = []byte(tt.passwd)
			}
			if tt.hasGroup {
				group = []byte(tt.group)
			}
			gotPasswd, gotGroup := withJobAccount(passwd, group, 986, 985)
			if (gotPasswd != nil) != tt.wantPasswdSet || string(gotPasswd) != tt.wantPasswd {
				t.Errorf("passwd = %q (nil %v), want %q (file %v)", gotPasswd, gotPasswd == nil, tt.wantPasswd, tt.wantPasswdSet)
			}
			if (gotGroup != nil) != tt.wantGroupSet || string(gotGroup) != tt.wantGroup {
				t.Errorf("group = %q (nil %v), want %q (file %v)", gotGroup, gotGroup == nil, tt.wantGroup, tt.wantGroupSet)
			}
		})
	}
}

func TestParseAccounts(t *testing.T) {
	enc := func(a probe.Accounts) []byte {
		b, err := json.Marshal(a)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	got, err := parseAccounts(enc(probe.Accounts{Passwd: []byte(debianPasswd), Group: []byte(debianGroup)}))
	if err != nil || string(got.passwd) != debianPasswd || string(got.group) != debianGroup {
		t.Errorf("both: %+v, %v", got, err)
	}
	// Text that looks like framing is just content.
	odd := "root:x:0:0\n==> /etc/group <==\n"
	got, err = parseAccounts(enc(probe.Accounts{Passwd: []byte(odd)}))
	if err != nil || string(got.passwd) != odd {
		t.Errorf("framing-like content: %+v, %v", got, err)
	}
	got, err = parseAccounts(enc(probe.Accounts{Passwd: []byte{}}))
	if err != nil || got.passwd == nil || len(got.passwd) != 0 || got.group != nil {
		t.Errorf("empty passwd, no group: %+v, %v", got, err)
	}
	// One file the probe could not use does not take the other with it.
	got, err = parseAccounts(enc(probe.Accounts{Passwd: []byte(debianPasswd), GroupError: "not a regular file"}))
	if err != nil || string(got.passwd) != debianPasswd || got.groupErr == "" || got.passwdErr != "" {
		t.Errorf("one unusable file: %+v, %v", got, err)
	}
	// The output is the sandbox's word: a file over the limit is refused here
	// as well as by the probe.
	got, err = parseAccounts(enc(probe.Accounts{Passwd: make([]byte, probe.MaxAccountFileBytes+1), Group: []byte(debianGroup)}))
	if err != nil || got.passwd != nil || got.passwdErr == "" || string(got.group) != debianGroup {
		t.Errorf("oversized passwd: %+v, %v", got, err)
	}
	for _, bad := range []string{"", "hello\n", "{\"passwd\": 5}"} {
		if _, err := parseAccounts([]byte(bad)); err == nil {
			t.Errorf("parseAccounts(%q) succeeded", bad)
		}
	}
}

// What a container's CRI log holds for output that ended in a newline (F)
// or did not (P).
func TestReadProbeStdout(t *testing.T) {
	log := filepath.Join(t.TempDir(), "probe.log")
	const ts = "2026-12-07T16:23:02.361198572-08:00"
	body := ts + " stdout F first\n" +
		ts + " stderr F head: cannot open '/etc/group'\n" +
		ts + " stdout P root:x:0:0:\n" +
		ts + " stdout F root:/root\n" +
		ts + " stdout P last"
	if err := os.WriteFile(log, []byte(body+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := readAccountsStdout(log)
	if err != nil {
		t.Fatal(err)
	}
	if want := "first\nroot:x:0:0:root:/root\nlast"; string(got) != want {
		t.Errorf("stdout = %q, want %q", got, want)
	}
}

func TestReadProbeStdoutRefusesAHugeLog(t *testing.T) {
	log := filepath.Join(t.TempDir(), "probe.log")
	line := "2026-12-07T16:23:02.361198572-08:00 stdout F " + strings.Repeat("y", 1000) + "\n"
	if err := os.WriteFile(log, []byte(strings.Repeat(line, 4*probe.MaxAccountFileBytes/1000)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readAccountsStdout(log); err == nil {
		t.Error("a log far past what two account files could fill was read")
	}
}

func buildIn(t *testing.T, root string, j job.Job) (PodSpec, error) {
	t.Helper()
	return BuildPodSpec(testRun, j, "allmyram.slice/run-"+testRun, root, "/var/log/allmyram/"+testRun, "", testUID, testGID)
}

// Only the job's own container gets the run's passwd and group, read-only,
// over anything a pad mounts at /etc; a service keeps its image's.
func TestBuildPodSpecMountsAccountFiles(t *testing.T) {
	root, _ := workspaceDirs(t)
	for _, suffix := range []string{passwdSuffix, groupSuffix} {
		if err := os.WriteFile(accountFile(root, testRun, suffix), []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	j := testJob()
	j.Pads = []job.Pad{{Name: "etc", Path: "/etc", Scope: job.PadRepo}}
	if err := os.Mkdir(filepath.Join(root, testRun+job.PadEntrySeparator+"etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	spec, err := buildIn(t, root, j)
	if err != nil {
		t.Fatal(err)
	}
	var padAt, passwdAt, groupAt = -1, -1, -1
	for i, m := range spec.Main.Mounts {
		switch m.ContainerPath {
		case "/etc":
			padAt = i
		case passwdMount, groupMount:
			want := accountFile(root, testRun, passwdSuffix)
			if m.ContainerPath == groupMount {
				want = accountFile(root, testRun, groupSuffix)
				groupAt = i
			} else {
				passwdAt = i
			}
			if m.HostPath != want || !m.Readonly {
				t.Errorf("mount %v, want a read-only mount of %s", m, want)
			}
		}
	}
	if padAt < 0 || passwdAt < padAt || groupAt < padAt {
		t.Errorf("mount order: pad at %d, passwd at %d, group at %d; the files must come after the pad", padAt, passwdAt, groupAt)
	}
	for _, s := range spec.Services {
		for _, m := range s.Mounts {
			if m.ContainerPath == passwdMount || m.ContainerPath == groupMount {
				t.Errorf("service %s mounts %v", s.Metadata.Name, m)
			}
		}
	}
}

func TestBuildPodSpecRefusesAnAccountFileThatIsASymlink(t *testing.T) {
	root, _ := workspaceDirs(t)
	if err := os.Symlink("/etc/shadow", accountFile(root, testRun, passwdSuffix)); err != nil {
		t.Fatal(err)
	}
	if _, err := buildIn(t, root, testJob()); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("err = %v, want a refusal of the symlink", err)
	}
}
