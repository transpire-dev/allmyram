// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hostinstall

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func bothRoles() Record {
	return Record{
		Runner:     &RunnerRecord{Name: "smaug", GPU: "auto"},
		Sink:       &SinkRecord{Name: "smaug"},
		AutoUpdate: true,
	}
}

func TestUninstallBothRoles(t *testing.T) {
	p, err := planUninstall(bothRoles(), "", false)
	if err != nil {
		t.Fatal(err)
	}
	want := UninstallPlan{Runner: true, Sink: true, Shared: true, Keep: Record{AutoUpdate: true}, DataDir: libDir}
	if !reflect.DeepEqual(p, want) {
		t.Errorf("plan = %+v, want %+v", p, want)
	}
}

func TestUninstallRunnerKeepsSink(t *testing.T) {
	p, err := planUninstall(bothRoles(), RoleRunner, false)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Runner || p.Sink || p.Shared {
		t.Errorf("plan = %+v, want the runner only and nothing shared", p)
	}
	if p.Keep.Sink == nil || p.Keep.Runner != nil {
		t.Errorf("Keep = %+v, want the sink kept and the runner dropped", p.Keep)
	}
}

func TestUninstallSinkKeepsRunner(t *testing.T) {
	p, err := planUninstall(bothRoles(), RoleSink, false)
	if err != nil {
		t.Fatal(err)
	}
	if p.Runner || !p.Sink || p.Shared || p.Keep.Runner == nil || p.Keep.Sink != nil {
		t.Errorf("plan = %+v, want the sink only, the runner kept", p)
	}
}

func TestUninstallOnlyRoleIsShared(t *testing.T) {
	p, err := planUninstall(Record{Runner: &RunnerRecord{Name: "a"}}, RoleRunner, false)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Shared {
		t.Errorf("removing the only role must remove what it shared: %+v", p)
	}
}

func TestPurgeRunnerKeepsRecord(t *testing.T) {
	p, err := planUninstall(bothRoles(), RoleRunner, true)
	if err != nil {
		t.Fatal(err)
	}
	if !p.PurgeRunner || p.PurgeSink || p.PurgeShared {
		t.Errorf("plan = %+v, want PurgeRunner alone", p)
	}
	if p.Keep.Sink == nil {
		t.Error("the sink's entry must stay in the record")
	}
}

func TestPurgeLastRoleIsShared(t *testing.T) {
	p, err := planUninstall(Record{Sink: &SinkRecord{Name: "a"}}, "", true)
	if err != nil {
		t.Fatal(err)
	}
	if !p.PurgeSink || !p.PurgeShared || p.PurgeRunner {
		t.Errorf("plan = %+v, want PurgeSink and PurgeShared", p)
	}
}

func TestUninstallRoleErrors(t *testing.T) {
	runnerOnly := Record{Runner: &RunnerRecord{Name: "a"}}
	for _, c := range []struct {
		r    Record
		role Role
		want string
	}{
		{runnerOnly, RoleSink, "no sink installed"},
		{Record{Sink: &SinkRecord{}}, RoleRunner, "no runner installed"},
		{runnerOnly, "gpu", "unknown role"},
	} {
		_, err := planUninstall(c.r, c.role, false)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("role %q: err = %v, want it to say %q", c.role, err, c.want)
		}
	}
}

const sampleMountinfo = `22 28 0:21 / /sys rw,nosuid shared:7 - sysfs sysfs rw
40 28 0:35 / /run/allmyram rw - tmpfs tmpfs rw
41 40 0:36 / /run/allmyram/containerd/io.containerd.runtime.v2.task/k8s.io/abc/rootfs rw - overlay overlay rw
42 40 0:37 / /run/allmyram/containerd/x\040y rw - tmpfs tmpfs rw
43 28 0:38 / /run/allmyram-warden rw - tmpfs tmpfs rw
44 28 0:39 / /var/lib/allmyram/containerd rw - ext4 /dev/sda1 rw
45 28 0:40 / /run/containerd/s rw - tmpfs tmpfs rw
`

func TestMountPointsUnescapes(t *testing.T) {
	got := mountPoints(sampleMountinfo)
	if len(got) != 7 || got[3] != "/run/allmyram/containerd/x y" {
		t.Errorf("mountPoints = %q", got)
	}
}

func TestMountsUnderIsDeepestFirstAndInsideOnly(t *testing.T) {
	got := mountsUnder("/run/allmyram", mountPoints(sampleMountinfo))
	want := []string{
		"/run/allmyram/containerd/io.containerd.runtime.v2.task/k8s.io/abc/rootfs",
		"/run/allmyram/containerd/x y",
		"/run/allmyram",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("mountsUnder = %q, want %q", got, want)
	}
	if got := mountsUnder("/var/lib/allmyram/containerd", mountPoints(sampleMountinfo)); len(got) != 1 {
		t.Errorf("a mount at the root itself must be listed: %q", got)
	}
	if got := mountsUnder("/run/allmyram/containerd", mountPoints(sampleMountinfo)); len(got) != 2 {
		t.Errorf("only mounts below containerd: %q", got)
	}
}

func TestUninstallEmptyRecordIsNothingInstalled(t *testing.T) {
	_, err := planUninstall(Record{}, "", false)
	if !errors.Is(err, ErrNothingInstalled) {
		t.Errorf("err = %v, want ErrNothingInstalled", err)
	}
	// An interrupted install may have left files before writing the record.
	if err == nil || !strings.Contains(err.Error(), "--purge removes anything an interrupted install left") {
		t.Errorf("err = %v, want it to point at --purge", err)
	}
}

func TestPurgeEmptyRecordPurgesEverything(t *testing.T) {
	p, err := planUninstall(Record{}, "", true)
	if err != nil {
		t.Fatal(err)
	}
	want := UninstallPlan{Runner: true, Sink: true, Shared: true, PurgeRunner: true, PurgeSink: true, PurgeShared: true, DataDir: libDir}
	if !reflect.DeepEqual(p, want) {
		t.Errorf("plan = %+v, want %+v", p, want)
	}
}

// An uninstall that keeps data keeps the data directory in the record; a
// purge of the runner finds it there and drops it.
func TestUninstallRunnerKeepsTheDataDir(t *testing.T) {
	r := Record{Runner: &RunnerRecord{Name: "a"}, DataDir: "/tank/allmyram"}
	p, err := planUninstall(r, RoleRunner, false)
	if err != nil {
		t.Fatal(err)
	}
	if p.DataDir != "/tank/allmyram" || p.Keep.DataDir != "/tank/allmyram" || p.Keep.Runner != nil {
		t.Errorf("plan data dir %q, kept record %+v", p.DataDir, p.Keep)
	}
	p, err = planUninstall(r, RoleRunner, true)
	if err != nil {
		t.Fatal(err)
	}
	if p.DataDir != "/tank/allmyram" || p.Keep.DataDir != "" {
		t.Errorf("purge: plan data dir %q, kept record data dir %q; want the purge to find it and the record to forget it", p.DataDir, p.Keep.DataDir)
	}
}

// After a plain uninstall the runner is gone but its data directory is still
// in the record, for the purge that follows.
func TestPurgeAfterUninstallFindsTheDataDir(t *testing.T) {
	p, err := planUninstall(Record{DataDir: "/tank/allmyram"}, "", true)
	if err != nil {
		t.Fatal(err)
	}
	if p.DataDir != "/tank/allmyram" || !p.PurgeRunner {
		t.Errorf("plan %+v, want a runner purge that knows /tank/allmyram", p)
	}
}

func TestUninstallPlanDefaultDataDir(t *testing.T) {
	p, err := planUninstall(bothRoles(), RoleRunner, false)
	if err != nil {
		t.Fatal(err)
	}
	if p.DataDir != libDir {
		t.Errorf("plan data dir %q, want %q", p.DataDir, libDir)
	}
}

// A runner uninstalled without purge on a host that still has a sink: a
// later purge of every role still finds the runner's data directory.
func TestPurgeWithASinkLeftFindsTheDataDir(t *testing.T) {
	r := Record{Sink: &SinkRecord{Name: "a"}, DataDir: "/tank/allmyram"}
	p, err := planUninstall(r, "", true)
	if err != nil {
		t.Fatal(err)
	}
	if !p.PurgeRunner || p.Keep.DataDir != "" {
		t.Errorf("plan %+v, want the runner's leftovers purged", p)
	}
	p, err = planUninstall(r, RoleSink, true)
	if err != nil {
		t.Fatal(err)
	}
	if p.PurgeRunner || p.Keep.DataDir != "/tank/allmyram" {
		t.Errorf("a sink-only purge plan %+v must leave the runner's data directory recorded", p)
	}
}
