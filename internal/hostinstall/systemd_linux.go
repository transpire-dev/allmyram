// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package hostinstall

import (
	"bytes"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"
)

// restartUnits reloads systemd's unit files, enables every unit in enable and
// restarts the units in restart in one transaction, so each restarts once, in
// dependency order: containerd, egress, then the warden (Type=notify: started
// once its socket takes connections), then the runner. On failure it prints
// the last 10 journal lines of each unit it restarted.
func restartUnits(enable, restart []string, stderr io.Writer) error {
	if err := run("systemctl", "daemon-reload"); err != nil {
		return err
	}
	if len(enable) > 0 {
		if err := run("systemctl", append([]string{"enable", "--quiet"}, enable...)...); err != nil {
			return err
		}
	}
	if len(restart) == 0 {
		return nil
	}
	if err := run("systemctl", append([]string{"restart"}, restart...)...); err != nil {
		for _, u := range restart {
			journalTail(u, 10, stderr)
		}
		return fmt.Errorf("restarting %s failed: %w", strings.Join(restart, " "), err)
	}
	return nil
}

// unitActive reports whether unit is active.
func unitActive(unit string) bool {
	return exec.Command("systemctl", "is-active", "--quiet", unit).Run() == nil
}

// unitStartedAt is when unit's current start began, false when it is not
// active or systemd does not say. That is InactiveExitTimestamp, when it left
// the inactive state and before it ran anything, so a file replaced while the
// unit was still starting counts as newer. The time is systemd's realtime
// stamp, to the microsecond, so it compares with file mtimes; the monotonic
// one would need converting, and stops while the host sleeps.
func unitStartedAt(unit string) (time.Time, bool) {
	if !unitActive(unit) {
		return time.Time{}, false
	}
	out, err := exec.Command("systemctl", "show", "--timestamp=us+utc", "-p", "InactiveExitTimestamp", "--value", unit).Output()
	if err != nil {
		return time.Time{}, false
	}
	t, err := parseUnitTimestamp(string(out))
	return t, err == nil
}

// parseUnitTimestamp parses systemctl's --timestamp=us+utc form, such as
// "Wed 2026-12-02 21:17:58.227615 UTC".
func parseUnitTimestamp(s string) (time.Time, error) {
	return time.Parse("Mon 2006-01-02 15:04:05.000000 MST", strings.TrimSpace(s))
}

// unitState is systemctl is-active's word for unit: active, inactive,
// failed and so on.
func unitState(unit string) string {
	out, _ := exec.Command("systemctl", "is-active", unit).Output()
	if s := strings.TrimSpace(string(out)); s != "" {
		return s
	}
	return "unknown"
}

// unitProperty is one property of unit, as systemctl show -p prints it.
func unitProperty(unit, prop string) (string, error) {
	var stderr bytes.Buffer
	cmd := exec.Command("systemctl", "show", "-p", prop, "--value", unit)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("systemctl show -p %s %s: %w: %s", prop, unit, err, bytes.TrimSpace(stderr.Bytes()))
	}
	return strings.TrimSpace(string(out)), nil
}

// journalTail writes the last n lines of unit's journal to w.
func journalTail(unit string, n int, w io.Writer) {
	cmd := exec.Command("journalctl", "-u", unit, "-n", fmt.Sprint(n), "--no-pager")
	cmd.Stdout, cmd.Stderr = w, w
	_ = cmd.Run() // best effort: the restart's own error is what fails install
}
