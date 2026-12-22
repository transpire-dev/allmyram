// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"allmyram.org/job"
)

func TestMacOSOnlyConfig(t *testing.T) {
	t.Parallel()
	trust := writeTrustFile(t, t.TempDir(), validTrustFile(t))
	base := `{"name":"mac","backend":"macos","repo_dir":"/r","host_key":"/hk","trust_file":"` + trust + `","state_dir":"/state"`
	good := base + `,"tart":"/tools/tart"`
	config, err := LoadConfig(writeConfig(t, good+`}`))
	if err != nil {
		t.Fatal(err)
	}
	if config.Backend != BackendMacOS || config.Tart != "/tools/tart" || config.StagingRoot != "/state/macos-staging" || config.Limactl != "" || config.WardenSocket != "" || config.VMCPUs != 0 || config.ProxyListen != "" {
		t.Fatalf("native configuration: %+v", config)
	}
	path := filepath.Join(t.TempDir(), "saved.json")
	if err := WriteConfig(path, config); err != nil {
		t.Fatal(err)
	}
	if got, err := LoadConfig(path); err != nil || got.Tart != config.Tart || got.StagingRoot != config.StagingRoot {
		t.Fatalf("round trip: %+v %v", got, err)
	}
	for key, body := range map[string]string{
		"tart":          base,
		"limactl":       good + `,"limactl":"/tool"`,
		"vm_memory":     good + `,"vm_memory":"8GiB"`,
		"proxy_listen":  good + `,"proxy_listen":"localhost:80"`,
		"pads_root":     good + `,"pads_root":"/pads"`,
		"warden_socket": good + `,"warden_socket":"/warden"`,
		"jobs_cgroup":   good + `,"jobs_cgroup":"cgroup"`,
	} {
		if _, err := LoadConfig(writeConfig(t, body+`}`)); err == nil || !strings.Contains(err.Error(), key) {
			t.Errorf("expected refusal naming %s, got %v", key, err)
		}
	}
}

func TestMacOSOnlyAdmission(t *testing.T) {
	t.Parallel()
	r := New(Config{Backend: BackendMacOS, StateDir: t.TempDir()}, nil)
	defer r.Close()
	r.SetEgressReady(true)
	if _, err := r.Submit(t.Context(), SubmitRequest{Job: testJob()}); err == nil || !strings.Contains(err.Error(), "macOS") {
		t.Fatalf("Linux job: %v", err)
	}
	if err := r.reserveNative(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := r.reserveNative(t.Context()); err == nil {
		t.Fatal("accepted concurrent native guest")
	}
	r.releaseNative()
	if err := r.reserveNative(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.releaseNative()
}

func TestMacOSOnlyRejectsStaleLinuxState(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"probe", "damaged", "active", "pending"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			r := New(Config{Backend: BackendMacOS, StateDir: dir, StagingRoot: dir}, nil)
			defer r.Close()
			var logs bytes.Buffer
			r.SetLog(slog.New(slog.NewTextHandler(&logs, nil)))
			r.store.Log = r.log
			id := job.NewRunID()
			switch kind {
			case "probe":
				if err := r.TrackProbe(id); err != nil {
					t.Fatal(err)
				}
			case "damaged":
				if err := os.MkdirAll(r.store.Dir, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(r.store.Dir, id+".json"), []byte("{"), 0600); err != nil {
					t.Fatal(err)
				}
			default:
				state := Running
				if kind == "pending" {
					state = Exited
				}
				if err := r.store.Put(Record{RunID: id, Job: testJob(), State: state, TeardownPending: kind == "pending"}); err != nil {
					t.Fatal(err)
				}
			}
			if err := r.Reconcile(t.Context()); err == nil || !strings.Contains(err.Error(), "Lima") {
				t.Fatalf("expected remediation, got %v", err)
			}
			if kind == "damaged" && !strings.Contains(logs.String(), "unreadable run record") {
				t.Fatal(logs.String())
			}
		})
	}
}
