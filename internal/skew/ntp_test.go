package skew

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/beevik/ntp"
)

// fakeNTP stands in for an NTP server: it answers each query with fast, or
// fails with err, and counts the queries per server.
type fakeNTP struct {
	mu      sync.Mutex
	fast    time.Duration
	err     error
	queries []string
}

func (f *fakeNTP) query(server string) (time.Duration, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queries = append(f.queries, server)
	return f.fast, f.err
}

func (f *fakeNTP) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.queries)
}

// fakeKernel is a kernel clock-state read.
type fakeKernel struct {
	synced bool
	reads  int
}

func (k *fakeKernel) read() (bool, error) { k.reads++; return k.synced, nil }

// runnerClock is a RunnerClock at a settable time.
func runnerClock(f *fakeNTP, k *fakeKernel) (*RunnerClock, *time.Time) {
	now := time.Unix(1764000000, 0)
	c := &RunnerClock{Server: "time.example.org", Query: f.query, Now: func() time.Time { return now }}
	if k != nil {
		c.KernelSynced = k.read
	}
	return c, &now
}

func TestRunnerClockTrustsAGovernedKernel(t *testing.T) {
	f, k := &fakeNTP{fast: time.Minute}, &fakeKernel{synced: true}
	c, _ := runnerClock(f, k)
	c.Scheduled()
	if got := c.Offset(); got.Kind != OSSynced {
		t.Errorf("offset %+v, want synchronised by the OS", got)
	}
	if f.count() != 0 {
		t.Errorf("queried NTP %d times although the kernel keeps the clock", f.count())
	}
	// Sync lost: the next scheduled check measures.
	k.synced = false
	c.Scheduled()
	if got := c.Offset(); got.Kind != Measured || got.Fast != time.Minute {
		t.Errorf("offset %+v, want measured 1m fast", got)
	}
	if k.reads != 2 {
		t.Errorf("read the kernel state %d times, want 2", k.reads)
	}
}

func TestRunnerClockWithoutKernelCheckMeasures(t *testing.T) {
	f := &fakeNTP{fast: -2 * time.Second}
	c, now := runnerClock(f, nil)
	c.Scheduled()
	if got := c.Offset(); got.Kind != Measured || got.Fast != -2*time.Second || !got.At.Equal(*now) {
		t.Errorf("offset %+v, want measured 2s slow at %v", got, *now)
	}
	if len(f.queries) != 1 || f.queries[0] != "time.example.org" {
		t.Errorf("queries %q", f.queries)
	}
}

// A disagreement with a laptop measures even when the kernel says the clock
// is kept.
func TestRunnerClockDisagreementMeasures(t *testing.T) {
	f, k := &fakeNTP{fast: 7 * time.Minute}, &fakeKernel{synced: true}
	c, _ := runnerClock(f, k)
	c.Scheduled()
	c.check(true)
	if got := c.Offset(); got.Kind != Measured || got.Fast != 7*time.Minute {
		t.Errorf("offset %+v, want measured 7m fast", got)
	}
}

// Disagreed measures in the background, so a refusal is not held up.
func TestRunnerClockDisagreedRunsInTheBackground(t *testing.T) {
	f := &fakeNTP{fast: 7 * time.Minute}
	c, _ := runnerClock(f, &fakeKernel{synced: true})
	c.Disagreed()
	deadline := time.Now().Add(5 * time.Second)
	for c.Offset().Kind != Measured {
		if time.Now().After(deadline) {
			t.Fatal("Disagreed never measured")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestRunnerClockRateLimit(t *testing.T) {
	f := &fakeNTP{fast: time.Second}
	c, now := runnerClock(f, nil)
	for range 6 {
		c.check(true)
	}
	c.Scheduled()
	if f.count() != MaxQueriesPerHour {
		t.Errorf("queried %d times in a minute, want at most %d", f.count(), MaxQueriesPerHour)
	}
	*now = now.Add(time.Hour)
	c.check(true)
	if f.count() != MaxQueriesPerHour+1 {
		t.Errorf("queried %d times, want one more an hour later", f.count())
	}
}

// A kiss of death stops queries until the next scheduled check.
func TestRunnerClockKissOfDeath(t *testing.T) {
	f := &fakeNTP{err: fmt.Errorf("query: %w", ntp.ErrKissOfDeath)}
	c, now := runnerClock(f, nil)
	c.Scheduled()
	if got := c.Offset(); got.Kind != Unknown {
		t.Errorf("offset %+v after a kiss of death, want unknown", got)
	}
	*now = now.Add(2 * time.Hour)
	c.check(true)
	if f.count() != 1 {
		t.Errorf("queried %d times after a kiss of death, want 1", f.count())
	}
	f.err = nil
	c.Scheduled()
	if f.count() != 2 || c.Offset().Kind != Measured {
		t.Errorf("the next scheduled check made %d queries, offset %+v", f.count()-1, c.Offset())
	}
}

func TestRunnerClockFailureIsUnknown(t *testing.T) {
	f := &fakeNTP{fast: time.Second}
	c, _ := runnerClock(f, nil)
	c.Scheduled()
	f.err = errors.New("no route to host")
	c.Scheduled()
	if got := c.Offset(); got.Kind != Unknown {
		t.Errorf("offset %+v after a failed query, want unknown", got)
	}
}

func TestRunnerClockOff(t *testing.T) {
	f := &fakeNTP{fast: time.Second}
	c, _ := runnerClock(f, &fakeKernel{synced: false})
	c.Server = ""
	c.Scheduled()
	c.check(true)
	if f.count() != 0 || c.Offset().Kind != Unknown {
		t.Errorf("with NTP off: %d queries, offset %+v", f.count(), c.Offset())
	}
	c.KernelSynced = (&fakeKernel{synced: true}).read
	c.Scheduled()
	if c.Offset().Kind != OSSynced {
		t.Errorf("with NTP off and a governed kernel: offset %+v", c.Offset())
	}
}

func TestRunnerClockSchedule(t *testing.T) {
	for range 100 {
		d := nextCheck()
		if d < CheckEvery-CheckJitter || d > CheckEvery+CheckJitter {
			t.Fatalf("next check in %v, want %v ± %v", d, CheckEvery, CheckJitter)
		}
	}
	f := &fakeNTP{fast: time.Second}
	c, _ := runnerClock(f, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.Run(ctx); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for f.count() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("Run did not check at start")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	<-done
}

func TestLaptopOffsetCachedForAnHour(t *testing.T) {
	path := filepath.Join(t.TempDir(), "clock-offset.json")
	f := &fakeNTP{fast: -7 * time.Minute}
	now := time.Unix(1764000000, 0)
	if _, ok := ReadLaptopOffset(path); ok {
		t.Fatal("read an offset before any was measured")
	}
	got := LaptopOffset(path, "time.example.org", f.query, now)
	if got.Kind != Measured || got.Fast != -7*time.Minute || !got.At.Equal(now) {
		t.Fatalf("offset %+v", got)
	}
	f.fast = time.Second
	if got := LaptopOffset(path, "time.example.org", f.query, now.Add(59*time.Minute)); got.Fast != -7*time.Minute || f.count() != 1 {
		t.Errorf("within the hour: offset %+v after %d queries, want the cached one after 1", got, f.count())
	}
	cached, ok := ReadLaptopOffset(path)
	if !ok || cached.Fast != -7*time.Minute || !cached.At.Equal(now) {
		t.Errorf("ReadLaptopOffset = %+v, %v", cached, ok)
	}
	if got := LaptopOffset(path, "time.example.org", f.query, now.Add(time.Hour)); got.Fast != time.Second || f.count() != 2 {
		t.Errorf("after the hour: offset %+v after %d queries", got, f.count())
	}
}

// A failed query is cached too, as unknown, so it is not repeated within the
// hour.
func TestLaptopOffsetFailureCached(t *testing.T) {
	path := filepath.Join(t.TempDir(), "clock-offset.json")
	f := &fakeNTP{err: errors.New("timeout")}
	now := time.Unix(1764000000, 0)
	if got := LaptopOffset(path, "time.example.org", f.query, now); got.Kind != Unknown {
		t.Errorf("offset %+v, want unknown", got)
	}
	LaptopOffset(path, "time.example.org", f.query, now.Add(time.Minute))
	if f.count() != 1 {
		t.Errorf("queried %d times within the hour, want 1", f.count())
	}
}

func TestLaptopOffsetOff(t *testing.T) {
	path := filepath.Join(t.TempDir(), "clock-offset.json")
	f := &fakeNTP{fast: time.Second}
	if got := LaptopOffset(path, "", f.query, time.Now()); got.Kind != Unknown || f.count() != 0 {
		t.Errorf("with NTP off: offset %+v after %d queries", got, f.count())
	}
	if _, ok := ReadLaptopOffset(path); ok {
		t.Error("recorded an offset with NTP off")
	}
}
