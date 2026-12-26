// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hostinstall

import (
	"os"
	"path/filepath"
	"testing"
)

func TestIOWeightWorks(t *testing.T) {
	const qosOff = "259:0 enable=0 ctrl=auto rpct=0.00 rlat=0 wpct=0.00 wlat=0 min=1.00 max=10000.00\n"
	const qosOn = "8:0 enable=0 ctrl=auto\n259:0 enable=1 ctrl=user rpct=95.00 rlat=5000 wpct=95.00 wlat=5000 min=50.00 max=150.00\n"
	tests := []struct {
		name       string
		schedulers []string // one per disk
		qos        *string  // nil: the kernel has no io.cost
		want       bool
	}{
		{"no disks, no io.cost", nil, nil, false},
		{"none and mq-deadline, io.cost empty", []string{"[none] mq-deadline \n", "none [mq-deadline] \n"}, new(string), false},
		{"bfq offered, not in use", []string{"[mq-deadline] kyber bfq none\n"}, nil, false},
		{"one disk on bfq", []string{"[none] mq-deadline \n", "mq-deadline kyber [bfq] none\n"}, nil, true},
		{"io.cost listed but off", []string{"[none]\n"}, ptr(qosOff), false},
		{"io.cost on for one disk", []string{"[none]\n"}, ptr(qosOn), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sys := t.TempDir()
			for i, s := range tt.schedulers {
				dir := filepath.Join(sys, "block", string(rune('a'+i)), "queue")
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "scheduler"), []byte(s), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if tt.qos != nil {
				dir := filepath.Join(sys, "fs/cgroup")
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "io.cost.qos"), []byte(*tt.qos), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if got := ioWeightWorks(sys); got != tt.want {
				t.Errorf("ioWeightWorks = %v, want %v", got, tt.want)
			}
		})
	}
}

func ptr(s string) *string { return &s }
