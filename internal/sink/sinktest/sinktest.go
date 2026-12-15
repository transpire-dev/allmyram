// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package sinktest finds the DuckDB CLI for tests. It is an ordinary
// package so that the tests of internal/sink and cmd/allmyram share it.
package sinktest

import (
	"flag"
	"os/exec"
	"testing"
)

// The test flag -duckdb, registered when a test binary imports this package.
var duckDBFlag = flag.String("duckdb", "", "the DuckDB CLI the tests run; default duckdb on the PATH")

// DuckDB is -duckdb's value, else duckdb found on the PATH; else it skips t
// with the reason.
func DuckDB(t testing.TB) string {
	t.Helper()
	if *duckDBFlag != "" {
		return *duckDBFlag
	}
	path, err := exec.LookPath("duckdb")
	if err != nil {
		t.Skipf("no DuckDB CLI: none on the PATH and no -duckdb flag (%v)", err)
	}
	return path
}
