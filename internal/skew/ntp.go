// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package skew

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math/rand/v2"
	"os"
	"sync"
	"time"

	"github.com/beevik/ntp"
	"github.com/google/renameio/v2"
)

// DefaultNTPServer is the server asked when the ntp_server setting is empty.
//
// pool.ntp.org is acceptable only while allmyram is tested at small scale.
// The NTP Pool does not allow software that ships to the public to default
// to it: before broad release, request a vendor zone at
// https://manage.ntppool.org/manage/vendor, set this to it, and query its
// four numbered names ({0,1,2,3}.<vendor>.pool.ntp.org), picking one at
// random per query and trying another on failure.
const DefaultNTPServer = "pool.ntp.org"

// NTPServer resolves an ntp_server setting: "" means DefaultNTPServer, "off"
// means no queries (the result is ""), anything else names the server.
func NTPServer(setting string) string {
	switch setting {
	case "":
		return DefaultNTPServer
	case "off":
		return ""
	}
	return setting
}

// QueryFunc measures how far this machine's clock runs ahead of server's
// (negative when it is slow).
type QueryFunc func(server string) (fast time.Duration, err error)

// queryTimeout bounds one NTP query, so a laptop that asks while explaining
// a refusal is not held up long.
const queryTimeout = 3 * time.Second

// QueryNTP is the QueryFunc that asks server over NTP, refusing a response
// that is not fit to set a clock by (a kiss of death among them:
// ntp.ErrKissOfDeath).
func QueryNTP(server string) (time.Duration, error) {
	resp, err := ntp.QueryWithOptions(server, ntp.QueryOptions{Timeout: queryTimeout})
	if err != nil {
		return 0, err
	}
	if err := resp.Validate(); err != nil {
		return 0, err
	}
	// ClockOffset is what to add to the local clock to correct it.
	return -resp.ClockOffset, nil
}

// The runner's schedule. It checks at start and then every CheckEvery give
// or take CheckJitter, so runners started together do not ask at once, and
// never sends more than MaxQueriesPerHour queries in any hour, whatever
// asks for them.
const (
	CheckEvery        = 6 * time.Hour
	CheckJitter       = time.Hour
	MaxQueriesPerHour = 4
)

// RunnerClock keeps what a runner knows of its own clock, for the banner it
// sends clients. Set the fields before use.
type RunnerClock struct {
	// Server is the NTP server to ask; "" never asks (NTP is off).
	Server string
	Query  QueryFunc
	// KernelSynced reports whether the kernel keeps the clock in sync; nil
	// where that cannot be read. A clock it keeps is not queried on
	// schedule.
	KernelSynced func() (bool, error)
	Now          func() time.Time
	// Log gets a line each time what the runner knows of its clock changes:
	// kept by the OS, a measured offset, a failed query, a kiss of death.
	// nil logs nothing.
	Log *slog.Logger

	mu       sync.Mutex
	offset   Offset
	queries  []time.Time // queries sent in the last hour
	kissed   bool        // the server sent a kiss of death since the last scheduled check
	querying bool
	state    string // the last state logged
}

// Offset is the runner's latest knowledge of its clock.
func (c *RunnerClock) Offset() Offset {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.offset
}

// Run checks the clock now and then on schedule until ctx is done.
func (c *RunnerClock) Run(ctx context.Context) {
	for {
		c.Scheduled()
		t := time.NewTimer(nextCheck())
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

func nextCheck() time.Duration {
	return CheckEvery - CheckJitter + rand.N(2*CheckJitter+1)
}

// Scheduled is the scheduled check: the kernel's word when it keeps the
// clock, else an NTP query. It lifts a kiss of death's pause.
func (c *RunnerClock) Scheduled() {
	c.mu.Lock()
	c.kissed = false
	c.mu.Unlock()
	c.check(false)
}

// Disagreed measures the clock in the background, even when the kernel says
// it keeps it, because a client's certificate was refused in a way that
// looks like the two clocks disagree. The banner then tells the next
// attempt which clock is wrong.
func (c *RunnerClock) Disagreed() { go c.check(true) }

// check updates the offset. Unless forced, a kernel that keeps the clock is
// trusted without a query. A query is skipped (leaving the offset as it was)
// while one is under way, after a kiss of death, or past the hourly limit.
func (c *RunnerClock) check(forced bool) {
	if !forced && c.KernelSynced != nil {
		if synced, err := c.KernelSynced(); err == nil && synced {
			c.set(Offset{Kind: OSSynced, At: c.Now()}, "os", "the clock is kept in sync by the OS")
			return
		}
	}
	if c.Server == "" {
		if !forced {
			c.set(Offset{}, "off", "the clock's offset is unknown: the OS does not keep it in sync and ntp_server is off")
		}
		return
	}
	now := c.Now()
	c.mu.Lock()
	recent := c.queries[:0]
	for _, q := range c.queries {
		if now.Sub(q) < time.Hour {
			recent = append(recent, q)
		}
	}
	c.queries = recent
	if c.querying || c.kissed || len(c.queries) >= MaxQueriesPerHour {
		c.mu.Unlock()
		return
	}
	c.querying = true
	c.queries = append(c.queries, now)
	c.mu.Unlock()

	fast, err := c.Query(c.Server)

	c.mu.Lock()
	c.querying = false
	kissed := errors.Is(err, ntp.ErrKissOfDeath)
	c.kissed = c.kissed || kissed
	c.mu.Unlock()
	switch {
	case kissed:
		c.set(Offset{}, "kiss", "the NTP server sent a kiss of death; no more queries until the next scheduled check",
			"server", c.Server)
	case err != nil:
		c.set(Offset{}, "failed", "the NTP query failed; the clock's offset is unknown", "server", c.Server, "err", err)
	default:
		off := Offset{Kind: Measured, Fast: fast, At: now}
		c.set(off, "measured "+fastOrSlow(fast), "measured the clock's offset over NTP", "offset", fastOrSlow(fast), "server", c.Server)
	}
}

// set records o, logging msg with attrs when state differs from the last
// one logged: what the runner knows of its clock changed.
func (c *RunnerClock) set(o Offset, state, msg string, attrs ...any) {
	c.mu.Lock()
	c.offset = o
	changed := state != c.state
	c.state = state
	c.mu.Unlock()
	if changed && c.Log != nil {
		c.Log.Info(msg, attrs...)
	}
}

// LaptopCacheFor is how long the laptop keeps a measurement (or a failure)
// before it asks again.
const LaptopCacheFor = time.Hour

// laptopRecord is the laptop's cached measurement, as JSON.
type laptopRecord struct {
	Measured bool  `json:"measured"`
	FastNS   int64 `json:"fast_ns,omitempty"`
	At       int64 `json:"at"`
}

// LaptopOffset is the laptop's clock against server, from the cache at path
// when it was taken within LaptopCacheFor of now, else from a new query,
// which it records whether or not it succeeds. With server "" (NTP off) it
// is Unknown and nothing is asked or recorded.
//
// macOS keeps its clock in sync in practice, and x/sys offers no
// unprivileged way to ask it whether it does (no Adjtimex on darwin), so the
// laptop asks NTP only when it disagrees with a runner.
func LaptopOffset(path, server string, query QueryFunc, now time.Time) Offset {
	if server == "" {
		return Offset{}
	}
	if o, at, ok := readLaptopRecord(path); ok && now.Sub(at) < LaptopCacheFor && !now.Before(at) {
		return o
	}
	rec := laptopRecord{At: now.Unix()}
	off := Offset{}
	if fast, err := query(server); err == nil {
		rec.Measured, rec.FastNS = true, int64(fast)
		off = Offset{Kind: Measured, Fast: fast, At: time.Unix(now.Unix(), 0)}
	}
	if data, err := json.Marshal(rec); err == nil {
		// A cache that cannot be written only means asking again next time.
		_ = renameio.WriteFile(path, append(data, '\n'), 0o600)
	}
	return off
}

// ReadLaptopOffset returns the last check LaptopOffset recorded at path,
// without asking, and when it was made: a Measured offset, or Unknown when
// that check failed. ok is false when there is no record.
func ReadLaptopOffset(path string) (off Offset, at time.Time, ok bool) {
	return readLaptopRecord(path)
}

// readLaptopRecord reads the record at path: the offset it holds (Unknown
// for a failed query) and when it was taken.
func readLaptopRecord(path string) (Offset, time.Time, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Offset{}, time.Time{}, false
	}
	var rec laptopRecord
	if err := json.Unmarshal(b, &rec); err != nil {
		return Offset{}, time.Time{}, false
	}
	at := time.Unix(rec.At, 0)
	if !rec.Measured {
		return Offset{}, at, true
	}
	return Offset{Kind: Measured, Fast: time.Duration(rec.FastNS), At: at}, at, true
}
