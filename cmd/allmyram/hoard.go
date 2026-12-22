// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"allmyram.org/internal/client"
	"allmyram.org/internal/hoard"
	"allmyram.org/internal/sinkquery"
)

// runHoard shows the health of every runner, the sink and the laptop's keys.
func runHoard(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("hoard", fmt.Sprintf("to see the health of the hoard: a verdict (ok, attention or wrong) with what is wrong, worst first; each runner's state (up, quiet: asleep or off, or lost: quiet with a run in flight), its last heartbeat, the memory left for new jobs and the total it lends, runs in flight, as the sink knows them, with a line for each of this laptop's that has run well past the same command's usual time, and the host certificates, the day key and the client certificate, as the laptop's own files say. It asks the sink for at most %s and never prompts.", hoard.SinkBudget), stderr)
	configPath := configFlag(fs)
	asJSON := fs.Bool("json", false, "print the health as one JSON object")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	h, err := openHoard(*configPath)
	if err == nil {
		var health hoard.Health
		if health, err = h.Health(context.Background()); err == nil {
			code := printHoard(stdout, health, *asJSON, time.Now())
			if code != 0 {
				fmt.Fprintln(stderr, "allmyram hoard: could not write the output")
			}
			return code
		}
	}
	fmt.Fprintf(stderr, "allmyram hoard: %v\n", err)
	return 1
}

// printHoard writes h as one JSON object, or as its verdict with a line for
// each of its problems, then a table of the runners, a line for the sink and
// one for the laptop. now decides which heartbeats were today.
func printHoard(stdout io.Writer, h hoard.Health, asJSON bool, now time.Time) int {
	if asJSON {
		if err := json.NewEncoder(stdout).Encode(h); err != nil {
			return 1
		}
		return 0
	}
	verdict := "hoard: " + h.Verdict + "\n"
	for _, p := range h.Problems {
		verdict += "  " + p.Level + ": " + displayText(p.Text) + "\n"
	}
	if _, err := io.WriteString(stdout, verdict); err != nil {
		return 1
	}
	tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "RUNNER\tSTATE\tHEARTBEAT\tHOARDABLE\tTOTAL\tRUNS\tHOST CERT")
	for _, r := range h.Runners {
		state, beat, runs := "unknown", "-", "-"
		switch r.State {
		case hoard.RunnerUp:
			state, runs = string(r.State), "idle"
			if r.LastHeartbeat != nil {
				beat = r.LastHeartbeat.Local().Format("15:04:05")
			}
			if n := len(r.ActiveRuns); n > 0 {
				runs = fmt.Sprintf("%d running", n)
			}
		case hoard.RunnerQuiet:
			state, beat = string(r.State), "asleep or off, "+lastSeenText(r.LastHeartbeat, now)
		case hoard.RunnerLost:
			state, beat = string(r.State), lastSeenText(r.LastHeartbeat, now)
			runs = fmt.Sprintf("%d unknown", len(r.ActiveRuns))
			if r.LastHeartbeat != nil {
				runs += " since " + r.LastHeartbeat.Local().Format("15:04")
			}
		}
		// HOARDABLE is what is left for new jobs; TOTAL is all the runner
		// lends, counting what its jobs hold. A runner too old to say what
		// is left shows - there, and the verdict says why.
		hoardable, total := "-", "-"
		if r.AvailableForJobsBytes != nil {
			hoardable = client.FormatBytes(*r.AvailableForJobsBytes)
		}
		if r.HoardableBytes != nil {
			total = client.FormatBytes(*r.HoardableBytes)
		}
		cells := []string{r.Name, state, beat, hoardable, total, runs, certText(r.HostCert, now)}
		for i := range cells {
			cells[i] = displayText(cells[i])
		}
		fmt.Fprintln(tw, strings.Join(cells, "\t"))
	}
	sinkLine := "sink: none"
	if s := h.Sink; s.Asked {
		sink := "sink"
		if s.Name != "" {
			sink += " " + s.Name
		}
		said := "answered"
		switch {
		case s.DayKeyBusy:
			said = "could not be asked: " + s.Error
		case !s.Answered:
			said = "did not answer: " + s.Error
		}
		sinkLine = displayText(fmt.Sprintf("%s: %s; host certificate %s", sink, said, certText(s.HostCert, now)))
	}
	if err := tw.Flush(); err != nil {
		return 1
	}
	// Runs past their usual time come under the table that counts them,
	// apart from the verdict: they are worth knowing, and not a problem.
	notes := make([]string, 0, len(h.Notes))
	for _, n := range h.Notes {
		notes = append(notes, displayText(n.Text))
	}
	// A sink that did not answer says so in its own line below.
	if h.NotesLedgerUnread {
		notes = append(notes, "run times not compared with the usual: the laptop's ledger could not be read whole")
	}
	for _, n := range notes {
		if _, err := fmt.Fprintln(stdout, n); err != nil {
			return 1
		}
	}
	if _, err := fmt.Fprintln(stdout, sinkLine); err != nil {
		return 1
	}
	if _, err := fmt.Fprintf(stdout, "laptop: day key %s; client certificate %s\n", certText(h.Laptop.DayKey, now), certText(h.Laptop.ClientCert, now)); err != nil {
		return 1
	}
	return 0
}

// lastSeenText is "last seen 15:04", with the date when it was not today
// (by now), or "not seen in 7 days" when the sink has no heartbeat.
func lastSeenText(beat *hoard.Time, now time.Time) string {
	if beat == nil {
		return "not seen in 7 days"
	}
	at := beat.Local()
	if y, m, d := at.Date(); now.Local().Year() != y || now.Local().Month() != m || now.Local().Day() != d {
		return "last seen " + at.Format("2006-01-02 15:04")
	}
	return "last seen " + at.Format("15:04")
}

// certText is when a certificate ends, as describeExpiry says it, or "not
// seen yet".
func certText(c hoard.Cert, now time.Time) string {
	if c.Expires == nil {
		return "not seen yet"
	}
	return describeExpiry(c.Expires.Time, now)
}

// runSinkQuery sends the sink one of its named queries, checked first, and
// prints the rows it answers with as they came.
func runSinkQuery(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := newFlagSetWithArgs("sink-query", "NAME [ARG...]", fmt.Sprintf("to run one of the sink's named queries and print its rows, one JSON object a line, as the sink sent them: runners, active, runs [HOURS] (with the run IDs on stdin, one a line), usage HOURS, or output RUN [STDOUT_OFFSET STDERR_OFFSET [HOURS]]. It gives the sink %s and never prompts.", hoard.SinkQueryBudget), stderr)
	configPath := configFlag(fs)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	req, err := sinkquery.Parse(fs.Args(), stdin)
	if err != nil {
		fmt.Fprintf(stderr, "allmyram sink-query: %v\n", err)
		return 2
	}
	h, err := openHoard(*configPath)
	if err != nil {
		fmt.Fprintf(stderr, "allmyram sink-query: %v\n", err)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), hoard.SinkQueryBudget)
	defer cancel()
	rows, err := h.SinkQuery(ctx, req)
	if err != nil {
		fmt.Fprintf(stderr, "allmyram sink-query: %s\n", hoard.SinkQueryErrorText(err))
		return 1
	}
	if _, err := stdout.Write(rows); err != nil {
		fmt.Fprintf(stderr, "allmyram sink-query: %v\n", err)
		return 1
	}
	return 0
}
