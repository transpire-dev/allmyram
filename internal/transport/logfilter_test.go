package transport

import (
	"strings"
	"testing"
)

func TestFilterTailcatLog(t *testing.T) {
	const addr = "tailcat:ABCDEFGHIJKLMNOP.secretpart"
	const nodeKey = "nodekey:87bf5ca6c1d2e3f4a5b6c7d8e9f0a1b2c3d4e5f60718293a4b5c6d7e8f901234"
	const discoKey = "discokey:2420aabbccddeeff00112233445566778899aabbccddeeff0011223344556677"

	tests := []struct {
		name    string
		line    string
		dropped bool
		want    string // exact output when kept
	}{
		{
			name:    "NetworkMap dump",
			line:    `NetworkMap: {"Cached":false,"SelfNode":{"Key":"` + nodeKey + `","DiscoKey":"` + discoKey + `"},"NodeKey":"` + nodeKey + `"}`,
			dropped: true,
		},
		{
			name:    "v1 magicsock line",
			line:    "[v1] magicsock: disco: node " + nodeKey + " d:2420 changed from discokey:aaaa to " + discoKey,
			dropped: true,
		},
		{
			name:    "v2 line after a component prefix",
			line:    "wg: [v2] Routine: receive incoming IPv4 - started",
			dropped: true,
		},
		{
			name: "derp connected with node key",
			line: "magicsock: adding connection to derp-9 for home-keep-alive; peer " + nodeKey + " connected",
			want: "magicsock: adding connection to derp-9 for home-keep-alive; peer nodekey:87bf… connected",
		},
		{
			name: "disco key",
			line: "peer " + discoKey + " seen",
			want: "peer discokey:2420… seen",
		},
		{
			name: "full address",
			line: "dialing " + addr + " now",
			want: "dialing tailcat:ABCD… now",
		},
		{
			name: "ordinary warning",
			line: "magicsock: derp-9 write error: broken pipe",
			want: "magicsock: derp-9 write error: broken pipe",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, keep := filterTailcatLog(tt.line, addr)
			if tt.dropped {
				if keep {
					t.Fatalf("kept %q", got)
				}
				return
			}
			if !keep {
				t.Fatal("dropped a line that should be kept")
			}
			if got != tt.want {
				t.Errorf("got  %q\nwant %q", got, tt.want)
			}
			for _, secret := range []string{addr, nodeKey, discoKey} {
				if strings.Contains(got, secret) {
					t.Errorf("output still contains %q", secret)
				}
			}
		})
	}
}

func TestFilterTailcatLogWithoutKnownAddress(t *testing.T) {
	got, keep := filterTailcatLog("peer nodekey:87bf5ca6c1d2 up", "")
	if !keep || got != "peer nodekey:87bf… up" {
		t.Errorf("got %q, %v", got, keep)
	}
}
