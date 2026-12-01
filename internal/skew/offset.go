// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package skew

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// OffsetKind says what is known about a machine's clock.
type OffsetKind int

const (
	// Unknown: not measured, NTP off, or the last query failed.
	Unknown OffsetKind = iota
	// OSSynced: the operating system reports it keeps the clock in sync.
	OSSynced
	// Measured: an NTP query measured Fast.
	Measured
)

// Offset is what a machine knows of its own clock against true time.
type Offset struct {
	Kind OffsetKind
	// Fast is how far the clock runs ahead of true time (negative when it
	// is slow). Set only when Kind is Measured.
	Fast time.Duration
	// At is when the offset was found, by the machine's own clock.
	At time.Time
}

// correct reports whether the clock is known to be right: kept by the OS, or
// measured within WarnBeyond of true time.
func (o Offset) correct() bool {
	return o.Kind == OSSynced || (o.Kind == Measured && !Beyond(o.Fast, WarnBeyond))
}

// wrong reports whether the clock is measured to be more than WarnBeyond off.
func (o Offset) wrong() bool { return o.Kind == Measured && Beyond(o.Fast, WarnBeyond) }

// String describes the offset for a person, as `allmyram info` shows it.
func (o Offset) String() string {
	switch o.Kind {
	case OSSynced:
		return "synchronised by the OS"
	case Measured:
		return fastOrSlow(o.Fast) + " by NTP"
	}
	return "unknown"
}

// fastOrSlow says "7m0s fast" or "2s slow".
func fastOrSlow(d time.Duration) string {
	d = d.Round(time.Second)
	if d < 0 {
		return fmt.Sprintf("%v slow", -d)
	}
	return fmt.Sprintf("%v fast", d)
}

func (o Offset) bannerField() string {
	switch o.Kind {
	case OSSynced:
		return "os"
	case Measured:
		return strconv.FormatInt(o.Fast.Milliseconds(), 10) + "ms"
	}
	return "unknown"
}

func parseBannerField(f string) (Offset, bool) {
	switch f {
	case "unknown":
		return Offset{}, true
	case "os":
		return Offset{Kind: OSSynced}, true
	}
	ms, ok := strings.CutSuffix(f, "ms")
	if !ok {
		return Offset{}, false
	}
	n, err := strconv.ParseInt(ms, 10, 64)
	// A duration holds about 292 years; a larger offset is no measurement.
	const maxMS = math.MaxInt64 / int64(time.Millisecond)
	if err != nil || n > maxMS || n < -maxMS {
		return Offset{}, false
	}
	return Offset{Kind: Measured, Fast: time.Duration(n) * time.Millisecond}, true
}

// Explain says how far peer's clock is from this laptop's (gap is the peer's
// time minus the laptop's) and, from what each machine knows of its own
// clock, which is wrong. fixOn names the machine whose clock to set right:
// peer, "this laptop", "both machines", or "whichever machine is wrong" when
// neither offset settles it.
func Explain(peer string, gap time.Duration, peerOff, ownOff Offset) (what, fixOn string) {
	what = Describe(peer, gap)
	verdict := func(o Offset) string {
		switch {
		case o.Kind == OSSynced:
			return "kept by its OS"
		case o.correct():
			return "correct"
		}
		return fastOrSlow(o.Fast)
	}
	known := func(o Offset) bool { return o.correct() || o.wrong() }
	switch {
	case peerOff.wrong() && ownOff.wrong():
		return fmt.Sprintf("%s; %s's clock is %s and this laptop's is %s", what, peer, verdict(peerOff), verdict(ownOff)), "both machines"
	case peerOff.wrong() && known(ownOff):
		return fmt.Sprintf("%s; %s's clock is %s and this laptop's is %s", what, peer, verdict(peerOff), verdict(ownOff)), peer
	case ownOff.wrong() && known(peerOff):
		return fmt.Sprintf("%s; this laptop's clock is %s and %s's is %s", what, verdict(ownOff), peer, verdict(peerOff)), "this laptop"
	case peerOff.wrong():
		return fmt.Sprintf("%s; %s's clock is %s", what, peer, verdict(peerOff)), peer
	case ownOff.wrong():
		return fmt.Sprintf("%s; this laptop's clock is %s", what, verdict(ownOff)), "this laptop"
	case peerOff.correct() && !known(ownOff):
		return fmt.Sprintf("%s; %s's clock is %s", what, peer, verdict(peerOff)), "this laptop"
	case ownOff.correct() && !known(peerOff):
		return fmt.Sprintf("%s; this laptop's clock is %s", what, verdict(ownOff)), peer
	}
	return what, "whichever machine is wrong"
}
