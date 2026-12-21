// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hoard

import (
	"fmt"
	"time"
)

// The verdicts of Health: how the hoard is, in one word.
const (
	VerdictOK        = "ok"
	VerdictAttention = "attention" // something will go wrong if left, or cannot be seen
	VerdictWrong     = "wrong"     // something is wrong now
)

// Problem is one thing wrong with the hoard, or needing attention.
type Problem struct {
	Level string `json:"level"` // VerdictWrong or VerdictAttention
	Text  string `json:"text"`  // a sentence for a person; never parse it
}

// CertWarning is how close to its end a host certificate must be for the
// hoard to need attention. Host certificates last 30 days and are renewed
// by any owner command that reaches the member with under 10 days left, so
// one this close has not been reached for a while.
const CertWarning = 7 * 24 * time.Hour

// judge is h's verdict and its problems, worst first: every problem that
// makes it wrong (a runner lost, then a host certificate ended), then every
// one that needs attention (a host certificate within CertWarning of its
// end, then an up runner whose memory left for new jobs is unknown because
// it or the sink is older, then the sink not answering), runners before the sink. problems is
// [] when there are none.
//
// A quiet runner is not a problem: one that sleeps when idle, like a
// desktop, is quiet most of the day. The laptop's day key and client
// certificate do not count either: they last a day. A new day key takes
// the owner key's signature, which its agent may ask the owner to approve, from
// `allmyram renew-day-key` or a command such as `run`; the
// queries only re-sign the client certificate from a valid one. A query an
// expired day key stops shows as the sink not answering, in words that name
// renew-day-key.
func judge(h Health) (verdict string, problems []Problem) {
	now := h.Time.Time
	var wrong, attention []string
	cert := func(whose string, c Cert) {
		switch {
		case c.Expires == nil:
		case !c.Expires.After(now):
			wrong = append(wrong, fmt.Sprintf("%s certificate expired %s", whose, c.Expires.UTC().Format("2006-01-02 15:04 MST")))
		case c.Expires.Sub(now) <= CertWarning:
			attention = append(attention, fmt.Sprintf("%s certificate expires %s", whose, daysText(*c.DaysLeft)))
		}
	}
	for _, r := range h.Runners {
		if r.State == RunnerLost {
			n := len(r.ActiveRuns)
			runs := fmt.Sprintf("%d runs", n)
			if n == 1 {
				runs = "1 run"
			}
			seen := ", not seen in 7 days"
			if r.LastHeartbeat != nil {
				seen = " when " + seenText(*r.LastHeartbeat, now)
			}
			wrong = append(wrong, fmt.Sprintf("%s is lost, with %s in flight%s", r.Name, runs, seen))
		}
	}
	for _, r := range h.Runners {
		cert(r.Name+"'s", r.HostCert)
	}
	if h.Sink.Name != "" {
		cert("the sink "+h.Sink.Name+"'s", h.Sink.HostCert)
	}
	for _, r := range h.Runners {
		if r.State == RunnerUp && r.HoardableBytes != nil && r.AvailableForJobsBytes == nil {
			attention = append(attention, "how much memory "+r.Name+" has left for new jobs is unknown: it or the sink runs an older allmyram")
		}
	}
	if s := h.Sink.SinkStatus; s.Asked && !s.Answered {
		said := "did not answer"
		if s.DayKeyBusy {
			said = "could not be asked"
		}
		attention = append(attention, fmt.Sprintf("the sink %s: %s", said, s.Error))
	}
	problems = []Problem{}
	for _, text := range wrong {
		problems = append(problems, Problem{Level: VerdictWrong, Text: text})
	}
	for _, text := range attention {
		problems = append(problems, Problem{Level: VerdictAttention, Text: text})
	}
	verdict = VerdictOK
	if len(problems) > 0 {
		verdict = problems[0].Level
	}
	return verdict, problems
}

// daysText is when a certificate with days whole days left ends, in words.
func daysText(days int) string {
	switch days {
	case 0:
		return "within a day"
	case 1:
		return "in 1 day"
	}
	return fmt.Sprintf("in %d days", days)
}

// seenText is "last seen 14:02 UTC", with the date when beat is not on
// now's day, in UTC.
func seenText(beat Time, now time.Time) string {
	at := beat.UTC()
	if y, m, d := at.Date(); now.UTC().Year() != y || now.UTC().Month() != m || now.UTC().Day() != d {
		return "last seen " + at.Format("2006-01-02 15:04 MST")
	}
	return "last seen " + at.Format("15:04 MST")
}
