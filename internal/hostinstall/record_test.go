// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hostinstall

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestRecordRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "install.json")
	want := Record{
		Runner:     &RunnerRecord{Name: "r1", GPU: "auto"},
		Sink:       &SinkRecord{Name: "s1", OwnerKey: "ssh-ed25519 AAAA owner"},
		AutoUpdate: true,
	}
	if err := WriteRecord(path, want); err != nil {
		t.Fatal(err)
	}
	got, err := ReadRecord(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o644 {
		t.Fatalf("mode %v, want 0644", fi.Mode().Perm())
	}
}

func TestReadRecordMissingIsEmpty(t *testing.T) {
	got, err := ReadRecord(filepath.Join(t.TempDir(), "absent.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, Record{}) {
		t.Fatalf("got %+v, want zero Record", got)
	}
}

func TestReadRecordRejectsGarbage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "install.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadRecord(path); err == nil {
		t.Fatal("want an error for malformed JSON")
	}
}

func TestRecordKeepsOtherRole(t *testing.T) {
	runner := &RunnerRecord{Name: "r1", GPU: "off"}
	sink := &SinkRecord{Name: "s1"}

	withSink := Record{Sink: sink, AutoUpdate: true}
	got := withSink.MergeRole(RoleRunner, runner, nil)
	if got.Runner != runner || got.Sink != sink || !got.AutoUpdate {
		t.Fatalf("runner merge lost the sink or auto_update: %+v", got)
	}

	withRunner := Record{Runner: runner}
	got = withRunner.MergeRole(RoleSink, nil, sink)
	if got.Runner != runner || got.Sink != sink {
		t.Fatalf("sink merge lost the runner: %+v", got)
	}
	if withRunner.Sink != nil {
		t.Fatal("MergeRole modified its receiver")
	}
}

func TestRecordKeepsTheDataDirWithoutARunner(t *testing.T) {
	path := filepath.Join(t.TempDir(), "install.json")
	in := Record{DataDir: "/tank/allmyram"}
	if err := WriteRecord(path, in); err != nil {
		t.Fatal(err)
	}
	got, err := ReadRecord(path)
	if err != nil || got != in {
		t.Errorf("read %+v (%v), want %+v", got, err, in)
	}
	if b, _ := os.ReadFile(path); strings.Contains(string(b), "data_dir") != true {
		t.Errorf("the record does not name data_dir:\n%s", b)
	}
	// The default is left out.
	if err := WriteRecord(path, Record{}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); strings.Contains(string(b), "data_dir") {
		t.Errorf("an empty data dir is written:\n%s", b)
	}
}
