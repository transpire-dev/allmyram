// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"fmt"
	"io"

	"allmyram.org/internal/laptopdir"
	"allmyram.org/internal/owner"
)

// runSetupState prints the laptop's SetupState as one JSON object, read from
// its files alone: it never contacts an ssh-agent, so Hoard can call it at any
// time.
func runSetupState(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("setup-state", "to print, as one JSON object, whether this laptop is set up and what it trusts: set_up, owner_fingerprint, owner_agent_socket (as written in client.json, empty when unset), and the names of its runners and sinks (arrays, empty when none). It reads files only, and never asks the owner key for anything. Hoard reads it.", stderr)
	configPath := configFlag(fs)
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	path := *configPath
	if path == "" {
		var err error
		if path, err = laptopdir.DefaultConfigPath(); err != nil {
			fmt.Fprintf(stderr, "allmyram setup-state: %v\n", err)
			return 1
		}
	}
	state, err := owner.ReadSetupState(path)
	if err != nil {
		fmt.Fprintf(stderr, "allmyram setup-state: %v\n", err)
		return 1
	}
	if err := json.NewEncoder(stdout).Encode(state); err != nil {
		fmt.Fprintf(stderr, "allmyram setup-state: %v\n", err)
		return 1
	}
	return 0
}
