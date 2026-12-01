// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package skew tells a laptop how far a runner's clock is from its own, so a
// certificate refused because one clock is wrong is explained as that. The
// runner states its time in the SSH banner it sends before authentication,
// and in its join hello.
package skew

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// WarnBeyond is the gap past which the laptop warns, well inside the
// trust.Skew that certificates allow.
const WarnBeyond = time.Minute

const bannerPrefix = "allmyram-time "

// Banner is the SSH banner a runner sends: its time in Unix seconds and its
// own clock's offset from true time, as far as it knows it.
func Banner(now time.Time, off Offset) string {
	return bannerPrefix + strconv.FormatInt(now.Unix(), 10) + " offset " + off.bannerField() + "\n"
}

// ParseBanner reads the time and offset from a banner Banner made.
func ParseBanner(b string) (time.Time, Offset, bool) {
	rest, ok := strings.CutPrefix(b, bannerPrefix)
	if !ok {
		return time.Time{}, Offset{}, false
	}
	rest, ok = strings.CutSuffix(rest, "\n")
	if !ok {
		return time.Time{}, Offset{}, false
	}
	fields := strings.Split(rest, " ")
	if len(fields) != 3 || fields[1] != "offset" {
		return time.Time{}, Offset{}, false
	}
	secs, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil || secs < 0 {
		return time.Time{}, Offset{}, false
	}
	off, ok := parseBannerField(fields[2])
	if !ok {
		return time.Time{}, Offset{}, false
	}
	return time.Unix(secs, 0), off, true
}

// Gap is how far the peer's clock, stated at peer in whole seconds, is ahead
// of this machine's clock reading now. now is cut to whole seconds too, so the
// gap is exact for a clock off by whole seconds.
func Gap(peer, now time.Time) time.Duration {
	return peer.Sub(now.Truncate(time.Second))
}

// Beyond reports whether gap, either way, exceeds limit.
func Beyond(gap, limit time.Duration) bool {
	return gap > limit || gap < -limit
}

// Describe says how far peer's clock is from this laptop's: gap is the peer's
// time minus the laptop's, rounded to the second.
func Describe(peer string, gap time.Duration) string {
	gap = gap.Round(time.Second)
	switch {
	case gap > 0:
		return fmt.Sprintf("%s's clock is %v ahead of this laptop's", peer, gap)
	case gap < 0:
		return fmt.Sprintf("%s's clock is %v behind this laptop's", peer, -gap)
	}
	return fmt.Sprintf("%s's clock reads the same as this laptop's", peer)
}
