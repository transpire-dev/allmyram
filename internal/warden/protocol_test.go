package warden

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
)

func TestUnreachable(t *testing.T) {
	_, err := Client{Socket: filepath.Join(t.TempDir(), "absent.sock")}.Status(context.Background(), "r-0000000000000000")
	if err == nil {
		t.Fatal("status through a missing socket succeeded")
	}
	if !Unreachable(err) || !Unreachable(fmt.Errorf("start the probe job: %w", err)) {
		t.Errorf("a failed dial (%v) is not Unreachable", err)
	}
	if Unreachable(errors.New("warden: image refused")) || Unreachable(nil) {
		t.Error("an answer from the warden counts as Unreachable")
	}
}

// The runner and the Mac runner read these keys off the wire.
func TestStatusJSONKeys(t *testing.T) {
	b, err := json.Marshal(StatusResponse{Usage: Usage{MemoryPeak: 1, MemoryCurrent: 2, CPUUsec: 3}})
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]float64{"MemoryPeak": 1, "MemoryCurrent": 2, "CPUUsec": 3} {
		if got, ok := m[key]; !ok || got != want {
			t.Errorf("%s = %v (present %v) in %s, want %v at the top level", key, got, ok, b, want)
		}
	}
}
