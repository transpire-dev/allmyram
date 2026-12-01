// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package skew

import (
	"testing"
	"time"
)

// TestQueryNTPRealServer asks the default server once (it needs the
// internet). A machine's clock more than an hour off would make this fail
// for the right reason.
func TestQueryNTPRealServer(t *testing.T) {
	fast, err := QueryNTP(DefaultNTPServer)
	if err != nil {
		t.Fatalf("QueryNTP(%q): %v", DefaultNTPServer, err)
	}
	if Beyond(fast, time.Hour) {
		t.Errorf("this machine's clock is %v off, which is not believable", fast)
	}
}
