// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"flag"
	"os"
	"testing"
)

var observe = flag.Bool("observe", false, "run the spike's cases (about 15 s) and print what the watcher saw")

// TestObserveLedgerWatch runs the spike where only a test binary may run, on
// the Linux test host through `just test-linux-unit HOST ./spike/fsnotify_ledger
// -observe`. The directory is made under the working directory, which the
// recipe puts inside its own temporary directory, and removed afterwards. It
// asserts nothing beyond the cases running: the output is the result.
func TestObserveLedgerWatch(t *testing.T) {
	if !*observe {
		t.Skip("pass -observe to run the spike")
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(wd, "ledger-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	if err := run(dir, os.Stdout); err != nil {
		t.Fatal(err)
	}
}
