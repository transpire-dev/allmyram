// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hostinstall

import (
	"fmt"
	"strings"
)

// tailcat's magicsock asks for udpBufferTarget bytes for each UDP socket and
// direction (its socketBufferSize). It first tries SO_RCVBUFFORCE and
// SO_SNDBUFFORCE, which need CAP_NET_ADMIN; allmyram's services never get that
// capability, since it could rewrite the runner's egress rules. The ordinary
// SO_RCVBUF and SO_SNDBUF it falls back to are capped by the kernel at
// net.core.rmem_max and net.core.wmem_max, so install raises those limits to
// the target and never lowers them: they are the host's, shared with
// everything else on it.
const (
	udpBufferTarget = 7 << 20
	rmemMax         = "net.core.rmem_max"
	wmemMax         = "net.core.wmem_max"
	// udpBufferDropIn keeps the limits across reboots. 90 sorts after the
	// distributions' own defaults (50-default.conf and the like), so it takes
	// effect, and before 99-sysctl.conf, the owner's /etc/sysctl.conf, so a
	// limit the owner sets there still wins.
	udpBufferDropIn = "/etc/sysctl.d/90-allmyram-udp-buffers.conf"
)

// udpBufferLimits are the limits install raises, in the drop-in's order.
var udpBufferLimits = []string{rmemMax, wmemMax}

// UDPBufferFacts are the host's UDP buffer limits as they stand, and which of
// them allmyram's drop-in sets.
type UDPBufferFacts struct {
	Live     map[string]int64
	InDropIn map[string]bool
}

// UDPBufferPlan says which limits install raises now and which the drop-in
// sets. An empty Set means the drop-in goes.
type UDPBufferPlan struct {
	Raise, Set []string
}

// planUDPBuffers raises every limit below the target. The drop-in sets those,
// and keeps a limit it already set that stands at exactly the target: after a
// reboot the drop-in is what put it there.
func planUDPBuffers(f UDPBufferFacts) UDPBufferPlan {
	var p UDPBufferPlan
	for _, k := range udpBufferLimits {
		live := f.Live[k]
		if live < udpBufferTarget {
			p.Raise = append(p.Raise, k)
		}
		if live < udpBufferTarget || (live == udpBufferTarget && f.InDropIn[k]) {
			p.Set = append(p.Set, k)
		}
	}
	return p
}

// udpBufferDropInContent is the drop-in that sets limits to the target.
func udpBufferDropInContent(limits []string) []byte {
	var b strings.Builder
	b.WriteString("# Written by allmyram-warden install, removed by allmyram-warden uninstall.\n")
	fmt.Fprintf(&b, "# tailcat asks for %d-byte UDP socket buffers; without CAP_NET_ADMIN the\n", udpBufferTarget)
	b.WriteString("# kernel caps them at these limits.\n")
	for _, k := range limits {
		fmt.Fprintf(&b, "%s = %d\n", k, udpBufferTarget)
	}
	return []byte(b.String())
}

// parseUDPBufferDropIn says which limits the drop-in's text sets.
func parseUDPBufferDropIn(b []byte) map[string]bool {
	set := map[string]bool{}
	for _, line := range strings.Split(string(b), "\n") {
		key, _, ok := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		if ok && !strings.HasPrefix(key, "#") {
			set[key] = true
		}
	}
	return set
}
