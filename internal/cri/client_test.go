package cri

import (
	"strings"
	"testing"
)

// statusConfig is the shape of a verbose CRI Status's info["config"], cut
// down from containerd 1.7.24 (smaug) and 2.4.2 (the Bazzite desktop),
// which both report it this way.
const statusConfig = `{"containerd": {"defaultRuntimeName": "runc", "runtimes": {
	"runc": {"runtimeType": "io.containerd.runc.v2"},
	"runsc-gpu": {"runtimeType": "io.containerd.runsc.v1", "options": {"ConfigPath": "/etc/containerd/runsc-gpu.toml"}}
}}}`

func TestRuntimeTypeFromInfo(t *testing.T) {
	info := map[string]string{"config": statusConfig}
	for handler, want := range map[string]string{"runc": "io.containerd.runc.v2", "runsc-gpu": "io.containerd.runsc.v1"} {
		if got, err := runtimeTypeFromInfo(info, handler); err != nil || got != want {
			t.Errorf("%s: %q, %v; want %q", handler, got, err, want)
		}
	}
	if _, err := runtimeTypeFromInfo(info, "nvidia"); err == nil || !strings.Contains(err.Error(), `"nvidia"`) {
		t.Errorf("unknown handler: err = %v, want one naming it", err)
	}
	if _, err := runtimeTypeFromInfo(map[string]string{}, "runc"); err == nil {
		t.Error("missing config accepted")
	}
	if _, err := runtimeTypeFromInfo(map[string]string{"config": "{"}, "runc"); err == nil {
		t.Error("unparsable config accepted")
	}
}
