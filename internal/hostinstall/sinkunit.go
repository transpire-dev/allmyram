// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hostinstall

import (
	"errors"
	"fmt"
	"strings"
)

// sinkNameFromUnit returns the --name of the allmyram sink in unit's
// ExecStart=, with systemd's %H read as hostname and %% as a percent sign. A
// unit installed by hand names the sink %H; one rendered by install names it
// outright. A unit with no ExecStart= naming the sink, or a specifier other
// than %H, is an error: the name is what the sink's host certificate says, so
// guessing it would leave a service that cannot start.
func sinkNameFromUnit(unit []byte, hostname string) (string, error) {
	sawExec := false
	for _, line := range strings.Split(string(unit), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "ExecStart=") {
			continue
		}
		sawExec = true
		fields := strings.Fields(line)
		for i, w := range fields {
			var v string
			switch {
			case w == "--name" && i+1 < len(fields):
				v = fields[i+1]
			case strings.HasPrefix(w, "--name="):
				v = strings.TrimPrefix(w, "--name=")
			default:
				continue
			}
			return expandUnitSpecifiers(v, hostname)
		}
	}
	if !sawExec {
		return "", errors.New("the unit has no ExecStart=")
	}
	return "", errors.New("the unit's ExecStart= has no --name")
}

func expandUnitSpecifiers(v, hostname string) (string, error) {
	var b strings.Builder
	for i := 0; i < len(v); i++ {
		if v[i] != '%' {
			b.WriteByte(v[i])
			continue
		}
		i++
		switch {
		case i < len(v) && v[i] == 'H':
			b.WriteString(hostname)
		case i < len(v) && v[i] == '%':
			b.WriteByte('%')
		default:
			return "", fmt.Errorf("--name %q uses a systemd specifier other than %%H, so the sink's name cannot be told from the unit; pass --name", v)
		}
	}
	return b.String(), nil
}
