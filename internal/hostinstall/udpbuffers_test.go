// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hostinstall

import (
	"reflect"
	"testing"
)

func TestPlanUDPBuffers(t *testing.T) {
	const low, high = 212992, 16 << 20
	tests := []struct {
		name       string
		facts      UDPBufferFacts
		raise, set []string
	}{
		{"both below the target",
			UDPBufferFacts{Live: map[string]int64{rmemMax: low, wmemMax: 4194304}},
			[]string{rmemMax, wmemMax}, []string{rmemMax, wmemMax}},
		{"both at the target, no drop-in",
			UDPBufferFacts{Live: map[string]int64{rmemMax: udpBufferTarget, wmemMax: udpBufferTarget}},
			nil, nil},
		{"both above the target",
			UDPBufferFacts{Live: map[string]int64{rmemMax: high, wmemMax: high}},
			nil, nil},
		{"read low, write high",
			UDPBufferFacts{Live: map[string]int64{rmemMax: low, wmemMax: high}},
			[]string{rmemMax}, []string{rmemMax}},
		{"read high, write low",
			UDPBufferFacts{Live: map[string]int64{rmemMax: high, wmemMax: low}},
			[]string{wmemMax}, []string{wmemMax}},
		// After a reboot the drop-in is what holds the limits at the target;
		// a rerun keeps it rather than reading the target as the host's own.
		{"at the target from our drop-in",
			UDPBufferFacts{Live: map[string]int64{rmemMax: udpBufferTarget, wmemMax: udpBufferTarget},
				InDropIn: map[string]bool{rmemMax: true, wmemMax: true}},
			nil, []string{rmemMax, wmemMax}},
		// Something else now sets the limits higher: the drop-in goes.
		{"above the target with our drop-in",
			UDPBufferFacts{Live: map[string]int64{rmemMax: high, wmemMax: high},
				InDropIn: map[string]bool{rmemMax: true, wmemMax: true}},
			nil, nil},
	}
	for _, tc := range tests {
		got := planUDPBuffers(tc.facts)
		if !reflect.DeepEqual(got.Raise, tc.raise) || !reflect.DeepEqual(got.Set, tc.set) {
			t.Errorf("%s: raise %v set %v, want raise %v set %v", tc.name, got.Raise, got.Set, tc.raise, tc.set)
		}
	}
}

// Both roles plan the limits: the runner and the sink each talk over tailcat.
func TestPlanInstallRaisesUDPBuffersForBothRoles(t *testing.T) {
	f := goodFacts()
	f.UDPBuffers = UDPBufferFacts{Live: map[string]int64{rmemMax: 212992, wmemMax: 212992}}
	f.SudoUser = "gavin"
	for _, in := range []Inputs{runnerInputs(), {Role: RoleSink, RoleGiven: true}} {
		p, err := PlanInstall(in, f, nil)
		if err != nil {
			t.Fatalf("%s: %v", in.Role, err)
		}
		if want := []string{rmemMax, wmemMax}; !reflect.DeepEqual(p.UDPBuffers.Raise, want) {
			t.Errorf("%s: raise %v, want %v", in.Role, p.UDPBuffers.Raise, want)
		}
	}
}

func TestUDPBufferDropInContent(t *testing.T) {
	got := string(udpBufferDropInContent([]string{rmemMax, wmemMax}))
	want := `# Written by allmyram-warden install, removed by allmyram-warden uninstall.
# tailcat asks for 7340032-byte UDP socket buffers; without CAP_NET_ADMIN the
# kernel caps them at these limits.
net.core.rmem_max = 7340032
net.core.wmem_max = 7340032
`
	if got != want {
		t.Errorf("content:\n%s\nwant:\n%s", got, want)
	}
	f := parseUDPBufferDropIn([]byte(got))
	if !f[rmemMax] || !f[wmemMax] || len(f) != 2 {
		t.Errorf("parsed %v, want both limits", f)
	}
	if f := parseUDPBufferDropIn(udpBufferDropInContent([]string{wmemMax})); f[rmemMax] || !f[wmemMax] {
		t.Errorf("parsed %v, want only %s", f, wmemMax)
	}
}
