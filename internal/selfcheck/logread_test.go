// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package selfcheck

import (
	"strings"
	"testing"
)

const ts = "2026/12/05 10:00:00 "

func TestWriteSummaryPassMarksOnly(t *testing.T) {
	log := ts + `INFO egress self-check passed=true run_id=r-1 pod_ip=10.0.0.2
` + ts + `INFO egress self-check result run_id=r-1 check="proxy to a Tailscale address" expected=200 outcome=200 ok=true
` + ts + `INFO egress self-check result run_id=r-1 check="direct TCP to host address canary" expected=blocked outcome=blocked ok=true
`
	var b strings.Builder
	WriteSummary(&b, []byte(log))
	want := "✓ proxy to a Tailscale address\n✓ direct TCP to host address canary\n"
	if b.String() != want {
		t.Errorf("got\n%s\nwant\n%s", b.String(), want)
	}
}

func TestWriteSummaryFailureShowsDetail(t *testing.T) {
	log := ts + `ERROR egress self-check passed=false run_id=r-2 pod_ip=10.0.0.2
` + ts + `ERROR egress self-check result run_id=r-2 check="proxy to localhost" expected=403 outcome=403 ok=true detail=ignored
` + ts + `ERROR egress self-check result run_id=r-2 check="direct TCP to LAN gateway" expected=blocked outcome=connected ok=false detail="192.168.1.1:80 connected\nsecond line"
` + ts + `ERROR egress self-check result run_id=r-2 check="proxy to a Tailscale address" expected=200 outcome=missing ok=false detail=""
`
	var b strings.Builder
	WriteSummary(&b, []byte(log))
	want := "✓ proxy to localhost\n" +
		"✗ direct TCP to LAN gateway: expected blocked, got connected (192.168.1.1:80 connected\nsecond line)\n" +
		"✗ proxy to a Tailscale address: expected 200, got missing\n"
	if b.String() != want {
		t.Errorf("got\n%s\nwant\n%s", b.String(), want)
	}
}

// Only the last report counts, and a client's string logged as a value is
// not a check line.
func TestWriteSummaryLastReportOnly(t *testing.T) {
	log := ts + `ERROR egress self-check passed=false run_id=r-1 pod_ip=x
` + ts + `ERROR egress self-check result run_id=r-1 check="old" expected=blocked outcome=connected ok=false
` + ts + `INFO run submitted cmd="x run_id=r-2 check=bogus ok=false"
` + ts + `INFO egress self-check passed=true run_id=r-2 pod_ip=x
` + ts + `INFO egress self-check result run_id=r-2 check="new" expected=blocked outcome=blocked ok=true
`
	var b strings.Builder
	WriteSummary(&b, []byte(log))
	if b.String() != "✓ new\n" {
		t.Errorf("got %q", b.String())
	}
}

// A runner of the previous version logged detail for passing checks too;
// the summary still shows a bare mark.
func TestWriteSummaryOlderRunnerLog(t *testing.T) {
	log := ts + `INFO egress self-check passed=true run_id=r-1 pod_ip=x
` + ts + `INFO egress self-check result run_id=r-1 check=c expected=blocked outcome=blocked ok=true detail="a very long list"
`
	var b strings.Builder
	WriteSummary(&b, []byte(log))
	if b.String() != "✓ c\n" {
		t.Errorf("got %q", b.String())
	}
}

func TestWriteSummaryOtherErrorLines(t *testing.T) {
	log := ts + `ERROR egress self-check could not run; accepting no jobs err="warden down"
` + ts + `INFO tailcat listening addr=x
` + ts + `ERROR start-up egress self-check failed err="boom"
`
	var b strings.Builder
	WriteSummary(&b, []byte(log))
	want := ts + `ERROR egress self-check could not run; accepting no jobs err="warden down"` + "\n" +
		ts + `ERROR start-up egress self-check failed err="boom"` + "\n"
	if b.String() != want {
		t.Errorf("got\n%s\nwant\n%s", b.String(), want)
	}
}
