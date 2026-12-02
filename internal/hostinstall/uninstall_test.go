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
	want := UninstallPlan{Runner: true, Sink: true, Shared: true, Keep: Record{AutoUpdate: true}}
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
	want := UninstallPlan{Runner: true, Sink: true, Shared: true, PurgeRunner: true, PurgeSink: true, PurgeShared: true}
	if !reflect.DeepEqual(p, want) {
		t.Errorf("plan = %+v, want %+v", p, want)
	}
}
