// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package sink

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"sync"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	"google.golang.org/protobuf/proto"

	"allmyram.org/internal/hostmetrics"
	"allmyram.org/internal/sinkquery"
)

// endedRunKept is how long the hub remembers that a run ended, so that a
// heartbeat written before the end but arriving after it (metrics and logs
// travel in separate batches) does not list the run again.
const endedRunKept = 120 * time.Second

// HubOptions configures NewHub.
type HubOptions struct {
	Now          func() time.Time // nil: time.Now; its reading in NewHub is sink_started
	QuietAfter   time.Duration    // 0: sinkquery.QuietAfter
	QueueLines   int              // 0: sinkquery.FollowQueueLines
	MaxFollowers int              // 0: sinkquery.MaxFollowers
	Log          *slog.Logger     // nil: slog.Default()
}

// Hub keeps each runner's latest heartbeat and feeds the sink's followers
// what the store hears, as sinkquery.FollowLines. The store hands it each
// batch it wrote; the hub never makes the store wait: every follower has a
// queue, and one whose queue is full is dropped.
type Hub struct {
	now          func() time.Time
	started      time.Time
	quietAfter   time.Duration
	queueLines   int
	maxFollowers int
	log          *slog.Logger

	// wake tells Run that a runner's quiet time moved.
	wake chan struct{}

	mu        sync.Mutex
	runners   map[string]*runnerReading
	ended     map[string]time.Time // run ID → when its end arrived, by the hub's clock
	followers map[*hubFollower]struct{}
	// unmarshalled holds the line types the hub could not marshal and has
	// logged, so it logs each once.
	unmarshalled map[string]bool
}

// runnerReading is what the hub keeps of one runner.
type runnerReading struct {
	latest sinkquery.Heartbeat // the heartbeat with the greatest time
	// heard is when the hub last heard any heartbeat from the runner, even
	// an older one: runner_quiet is due at heard plus QuietAfter.
	heard time.Time
	quiet bool // runner_quiet was sent since heard
}

// hubFollower is one Serve's place among the followers.
type hubFollower struct {
	queue chan []byte
	// dropped is closed, under the hub's lock, when the queue was full at a
	// send. The follower's own goroutine closes its writer.
	dropped chan struct{}
}

// NewHub returns a hub with no runners and no followers, started now.
func NewHub(o HubOptions) *Hub {
	h := &Hub{
		now: o.Now, quietAfter: o.QuietAfter, queueLines: o.QueueLines, maxFollowers: o.MaxFollowers,
		wake:         make(chan struct{}, 1),
		runners:      map[string]*runnerReading{},
		ended:        map[string]time.Time{},
		followers:    map[*hubFollower]struct{}{},
		unmarshalled: map[string]bool{},
		log:          o.Log,
	}
	if h.log == nil {
		h.log = slog.Default()
	}
	if h.now == nil {
		h.now = time.Now
	}
	if h.quietAfter == 0 {
		h.quietAfter = sinkquery.QuietAfter
	}
	if h.queueLines == 0 {
		h.queueLines = sinkquery.FollowQueueLines
	}
	if h.maxFollowers == 0 {
		h.maxFollowers = sinkquery.MaxFollowers
	}
	h.started = h.now().UTC()
	return h
}

// Run sends runner_quiet for each runner not heard from for QuietAfter,
// once until it is heard from again. It keeps one timer, armed for the
// earliest due runner, and returns when ctx ends.
func (h *Hub) Run(ctx context.Context) {
	timer := time.NewTimer(0)
	timer.Stop()
	defer timer.Stop()
	for {
		h.mu.Lock()
		next, ok := h.sendQuietLocked()
		h.mu.Unlock()
		var fire <-chan time.Time
		if ok {
			timer.Reset(next.Sub(h.now()))
			fire = timer.C
		}
		select {
		case <-ctx.Done():
			return
		case <-h.wake:
		case <-fire:
		}
		timer.Stop()
	}
}

// sendQuietLocked sends runner_quiet for every runner now due and returns
// when the next one is due, if any is.
func (h *Hub) sendQuietLocked() (next time.Time, ok bool) {
	now := h.now()
	sent := sinkquery.Time{Time: now.UTC()}
	for _, r := range h.runners {
		if r.quiet {
			continue
		}
		due := r.heard.Add(h.quietAfter)
		if !due.After(now) {
			r.quiet = true
			h.sendLocked(sinkquery.FollowLine{Type: sinkquery.FollowRunnerQuiet, Time: &sent, Quiet: &sinkquery.RunnerQuiet{
				Runner: r.latest.Runner, LastHeartbeat: r.latest.Time}})
			continue
		}
		if !ok || due.Before(next) {
			next, ok = due, true
		}
	}
	return next, ok
}

// Serve feeds one follower: the snapshot, then each line as the hub hears
// it, one JSON object a line, to w. It returns ErrTooManyFollowers at once,
// leaving w alone, when MaxFollowers are already served. Otherwise it closes
// w before it returns: nil when ctx ends, ErrFellBehind when the follower's
// queue was full at a send, or the error of a write that failed or of a
// snapshot that could not be marshalled.
func (h *Hub) Serve(ctx context.Context, w io.WriteCloser) error {
	f := &hubFollower{queue: make(chan []byte, h.queueLines), dropped: make(chan struct{})}
	// The snapshot is taken and the follower joins under one lock, so the
	// first line queued for it is the first change after its snapshot.
	h.mu.Lock()
	if len(h.followers) >= h.maxFollowers {
		h.mu.Unlock()
		return sinkquery.ErrTooManyFollowers
	}
	snapshot, err := h.snapshotLocked()
	if err != nil {
		h.mu.Unlock()
		w.Close()
		return err
	}
	h.followers[f] = struct{}{}
	h.mu.Unlock()
	// leave gives up the follower's place. Every way out calls it before
	// closing w, so a writer whose Close leaves a Write blocked does not
	// hold the place.
	leave := func() {
		h.mu.Lock()
		delete(h.followers, f)
		h.mu.Unlock()
	}

	// The writes happen in their own goroutine so that Serve can end while
	// one is blocked on a follower that does not read: closing w ends it.
	stop := make(chan struct{})
	written := make(chan error, 1)
	go func() { written <- f.write(w, snapshot, stop) }()

	err = nil
	select {
	case <-ctx.Done():
	case <-f.dropped:
		err = sinkquery.ErrFellBehind
	case werr := <-written:
		leave()
		w.Close()
		if werr == nil {
			// The writer ends without an error only once stopped or dropped,
			// and stop is not yet closed.
			return sinkquery.ErrFellBehind
		}
		return fmt.Errorf("follow: writing to the follower: %w", werr)
	}
	leave()
	close(stop)
	w.Close()
	<-written
	return err
}

// write writes the snapshot and then each queued line to w until stop or
// the follower is dropped, or a write fails.
func (f *hubFollower) write(w io.Writer, snapshot []byte, stop <-chan struct{}) error {
	if _, err := w.Write(snapshot); err != nil {
		return err
	}
	for {
		select {
		case <-stop:
			return nil
		case <-f.dropped:
			return nil
		case line := <-f.queue:
			// A follower dropped while this line waited writes nothing more.
			select {
			case <-f.dropped:
				return nil
			default:
			}
			if _, err := w.Write(line); err != nil {
				return err
			}
		}
	}
}

func (h *Hub) followerCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.followers)
}

// snapshotLocked is the snapshot line: every runner's latest heartbeat.
func (h *Hub) snapshotLocked() ([]byte, error) {
	now := sinkquery.Time{Time: h.now().UTC()}
	started := sinkquery.Time{Time: h.started}
	l := sinkquery.FollowLine{Type: sinkquery.FollowSnapshot, Time: &now, SinkStarted: &started}
	for _, r := range h.runners {
		l.Runners = append(l.Runners, r.latest)
	}
	slices.SortFunc(l.Runners, func(a, b sinkquery.Heartbeat) int { return cmp.Compare(a.Runner, b.Runner) })
	return h.marshalLocked(l)
}

// sendLocked queues l for every follower. It never blocks: a follower whose
// queue is full is dropped and gives up its place.
func (h *Hub) sendLocked(l sinkquery.FollowLine) {
	if len(h.followers) == 0 {
		return
	}
	b, err := h.marshalLocked(l)
	if err != nil {
		return
	}
	for f := range h.followers {
		select {
		case f.queue <- b:
		default:
			delete(h.followers, f)
			close(f.dropped)
		}
	}
}

// marshalFollowLine is json.Marshal for a follow line; a test replaces it.
var marshalFollowLine = func(l sinkquery.FollowLine) ([]byte, error) { return json.Marshal(l) }

// marshalLocked is l as one line. It cannot fail with the values the hub
// keeps, but if it does the line is skipped, never the store's append
// failed: the error is logged once for each type of line and returned.
func (h *Hub) marshalLocked(l sinkquery.FollowLine) ([]byte, error) {
	b, err := marshalFollowLine(l)
	if err != nil {
		if !h.unmarshalled[l.Type] {
			h.unmarshalled[l.Type] = true
			h.log.Error("follow: skipping a line that cannot be marshalled", "type", l.Type, "err", err)
		}
		return nil, fmt.Errorf("follow: marshalling a %s line: %w", l.Type, err)
	}
	return append(b, '\n'), nil
}

// observe takes in a batch the store wrote for runner: kind "metrics" or
// "logs", msg the MetricsData or LogsData it wrote.
func (h *Hub) observe(runner, kind string, msg proto.Message) {
	switch kind {
	case "metrics":
		if d, ok := msg.(*metricspb.MetricsData); ok {
			h.observeHeartbeats(runner, d)
		}
	case "logs":
		if d, ok := msg.(*logspb.LogsData); ok {
			h.observeRunEnds(runner, d)
		}
	}
}

// observeHeartbeats keeps the newest heartbeat in d, if it is newer than
// the one kept, and tells the followers. Any heartbeat, even an older one
// from a resent backlog, puts off runner_quiet.
func (h *Hub) observeHeartbeats(runner string, d *metricspb.MetricsData) {
	var newest *sinkquery.Heartbeat
	for _, rm := range d.ResourceMetrics {
		if hb, ok := readHeartbeat(runner, rm); ok && (newest == nil || hb.Time.After(newest.Time.Time)) {
			newest = &hb
		}
	}
	if newest == nil {
		return
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	// now keeps its monotonic reading, so a step of the wall clock does not
	// move a quiet time; only what is sent is made UTC.
	now := h.now()
	newest.Received = sinkquery.Time{Time: now.UTC()}
	h.forgetEndsLocked(now)
	newest.ActiveRuns = slices.DeleteFunc(newest.ActiveRuns, func(r sinkquery.HeartbeatRun) bool {
		_, ended := h.ended[r.RunID]
		return ended
	})

	r, known := h.runners[runner]
	if !known {
		r = &runnerReading{}
		h.runners[runner] = r
	}
	r.heard, r.quiet = now, false
	select {
	case h.wake <- struct{}{}:
	default:
	}
	if known && !newest.Time.After(r.latest.Time.Time) {
		return
	}
	r.latest = *newest
	h.sendLocked(sinkquery.FollowLine{Type: sinkquery.FollowHeartbeat, Heartbeat: newest})
}

// forgetEndsLocked forgets the runs that ended more than endedRunKept ago.
func (h *Hub) forgetEndsLocked(now time.Time) {
	for id, at := range h.ended {
		if now.Sub(at) > endedRunKept {
			delete(h.ended, id)
		}
	}
}

// observeRunEnds tells the followers of each run end in d and takes the run
// out of its runner's kept heartbeat.
func (h *Hub) observeRunEnds(runner string, d *logspb.LogsData) {
	var ends []sinkquery.RunEnd
	for _, rl := range d.ResourceLogs {
		for _, sl := range rl.ScopeLogs {
			for _, rec := range sl.LogRecords {
				if e, ok := readRunEnd(runner, rec); ok {
					ends = append(ends, e)
				}
			}
		}
	}
	if len(ends) == 0 {
		return
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.now()
	h.forgetEndsLocked(now)
	for _, e := range ends {
		h.ended[e.RunID] = now
		// Every runner's, as active does: a run ID is the run's wherever
		// it is listed.
		for _, r := range h.runners {
			// In place: every line made from this slice was marshalled
			// when it was made, under the lock, so nothing else holds it.
			r.latest.ActiveRuns = slices.DeleteFunc(r.latest.ActiveRuns,
				func(run sinkquery.HeartbeatRun) bool { return run.RunID == e.RunID })
		}
		h.sendLocked(sinkquery.FollowLine{Type: sinkquery.FollowRunEnd, RunEnd: &e})
	}
}

// readHeartbeat reads rm as a heartbeat if it holds allmyram.runner.uptime,
// at that point's time, as sink.sql's runners and active read it.
func readHeartbeat(runner string, rm *metricspb.ResourceMetrics) (sinkquery.Heartbeat, bool) {
	hb := sinkquery.Heartbeat{Runner: runner, ActiveRuns: []sinkquery.HeartbeatRun{}}
	found := false
	runs := map[string]*sinkquery.HeartbeatRun{}
	cpu := map[string]float64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			points := m.GetGauge().GetDataPoints()
			if len(points) == 0 {
				continue
			}
			switch m.Name {
			case "allmyram.runner.uptime":
				found = true
				hb.Time = sinkquery.Time{Time: time.Unix(0, int64(points[0].TimeUnixNano)).UTC()}
				hb.UptimeSeconds = finiteOrZero(pointValue(points[0]))
			case "allmyram.host.memory.hoardable":
				v := pointInt(points[0])
				hb.HoardableBytes = &v
			case "allmyram.host.memory.available_for_jobs":
				v := pointInt(points[0])
				hb.AvailableForJobsBytes = &v
			case "allmyram.host.cpu.idle_cores":
				hb.IdleCores = finite(pointValue(points[0]))
			case "allmyram.host.memory.pressure":
				hb.MemoryPressureSome = someWindow(points)
			case "allmyram.host.memory.pressure_level":
				hb.MemoryPressureLevel = pressureLevel(pointValue(points[0]))
			case "allmyram.host.cpu.pressure":
				hb.CPUPressureSome = someWindow(points)
			case "allmyram.run.memory":
				for _, p := range points {
					if id, ok := stringAttr(p.Attributes, "run_id"); ok {
						runs[id] = &sinkquery.HeartbeatRun{RunID: id, MemoryBytes: pointInt(p)}
					}
				}
			case "allmyram.run.cpu_time":
				for _, p := range points {
					if id, ok := stringAttr(p.Attributes, "run_id"); ok {
						cpu[id] = finiteOrZero(pointValue(p))
					}
				}
			}
		}
	}
	if !found {
		return sinkquery.Heartbeat{}, false
	}
	// As active does: a run is listed when it has a memory reading.
	for id, r := range runs {
		r.CPUSeconds = cpu[id]
		hb.ActiveRuns = append(hb.ActiveRuns, *r)
	}
	slices.SortFunc(hb.ActiveRuns, func(a, b sinkquery.HeartbeatRun) int { return cmp.Compare(a.RunID, b.RunID) })
	return hb, true
}

// pressureLevel is the word for a Mac's memory pressure level, as sink.sql's
// runners gives it, or nil for a value that is no level: anything but
// exactly 1, 2 or 4.
func pressureLevel(v float64) *string {
	l := hostmetrics.PressureLevel(v)
	if float64(l) != v {
		return nil
	}
	switch l {
	case hostmetrics.PressureNormal, hostmetrics.PressureWarn, hostmetrics.PressureCritical:
		w := l.String()
		return &w
	}
	return nil
}

// someWindow is the value of the point whose window is "some", if any.
func someWindow(points []*metricspb.NumberDataPoint) *float64 {
	for _, p := range points {
		if w, _ := stringAttr(p.Attributes, "window"); w == "some" {
			return finite(pointValue(p))
		}
	}
	return nil
}

// finite is v, or nil when it is NaN or infinite, which JSON cannot carry:
// a reading that is no number is no reading.
func finite(v float64) *float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	return &v
}

func finiteOrZero(v float64) float64 {
	if f := finite(v); f != nil {
		return *f
	}
	return 0
}

func pointValue(p *metricspb.NumberDataPoint) float64 {
	if v, ok := p.Value.(*metricspb.NumberDataPoint_AsInt); ok {
		return float64(v.AsInt)
	}
	return p.GetAsDouble()
}

func pointInt(p *metricspb.NumberDataPoint) int64 {
	if v, ok := p.Value.(*metricspb.NumberDataPoint_AsInt); ok {
		return v.AsInt
	}
	return int64(p.GetAsDouble())
}

// readRunEnd reads rec as run_ends in sink.sql does, if its event.name
// attribute is allmyram.run.end.
func readRunEnd(runner string, rec *logspb.LogRecord) (sinkquery.RunEnd, bool) {
	attrs := map[string]*commonpb.AnyValue{}
	for _, kv := range rec.Attributes {
		if _, seen := attrs[kv.Key]; !seen {
			attrs[kv.Key] = kv.Value
		}
	}
	if name, _ := anyString(attrs["event.name"]); name != "allmyram.run.end" {
		return sinkquery.RunEnd{}, false
	}
	e := sinkquery.RunEnd{Runner: runner}
	e.RunID, _ = anyString(attrs["run_id"])
	e.Reason, _ = anyString(attrs["reason"])
	if v, ok := anyInt(attrs["exit_code"]); ok {
		e.ExitCode = int(v)
	}
	e.Created = anyTime(attrs["created"])
	e.Finished = anyTime(attrs["finished"])
	e.MemoryPeakBytes, _ = anyInt(attrs["memory_peak"])
	e.MemoryLimitBytes, _ = anyInt(attrs["memory_limit"])
	e.UsedGiBMinutes, _ = anyFloat(attrs["used_gib_minutes"])
	e.ReservedGiBMinutes, _ = anyFloat(attrs["reserved_gib_minutes"])
	e.CoreMinutes, _ = anyFloat(attrs["core_minutes"])
	if v, ok := anyInt(attrs["tmp_peak"]); ok {
		e.TmpPeakBytes = &v
	}
	if v, ok := anyInt(attrs["overlay_peak"]); ok {
		e.OverlayPeakBytes = &v
	}
	if v, ok := anyInt(attrs["artifact_files"]); ok {
		e.ArtifactFiles = &v
	}
	if v, ok := anyInt(attrs["artifact_bytes"]); ok {
		e.ArtifactBytes = &v
	}
	return e, true
}

func stringAttr(attrs []*commonpb.KeyValue, k string) (string, bool) {
	for _, kv := range attrs {
		if kv.Key == k {
			return anyString(kv.Value)
		}
	}
	return "", false
}

// anyString is v as text, as sink.sql's attr gives it.
func anyString(v *commonpb.AnyValue) (string, bool) {
	switch x := v.GetValue().(type) {
	case *commonpb.AnyValue_StringValue:
		return x.StringValue, true
	case *commonpb.AnyValue_IntValue:
		return strconv.FormatInt(x.IntValue, 10), true
	case *commonpb.AnyValue_DoubleValue:
		return strconv.FormatFloat(x.DoubleValue, 'g', -1, 64), true
	}
	return "", false
}

func anyInt(v *commonpb.AnyValue) (int64, bool) {
	switch x := v.GetValue().(type) {
	case *commonpb.AnyValue_IntValue:
		return x.IntValue, true
	case *commonpb.AnyValue_DoubleValue:
		return int64(x.DoubleValue), true
	case *commonpb.AnyValue_StringValue:
		n, err := strconv.ParseInt(x.StringValue, 10, 64)
		return n, err == nil
	}
	return 0, false
}

func anyFloat(v *commonpb.AnyValue) (float64, bool) {
	switch x := v.GetValue().(type) {
	case *commonpb.AnyValue_DoubleValue:
		return finiteOrZero(x.DoubleValue), true
	case *commonpb.AnyValue_IntValue:
		return float64(x.IntValue), true
	case *commonpb.AnyValue_StringValue:
		f, err := strconv.ParseFloat(x.StringValue, 64)
		return finiteOrZero(f), err == nil
	}
	return 0, false
}

// anyTime reads an RFC 3339 time. A missing one, one that does not parse,
// and the zero time a runner that never set it sends are nil.
func anyTime(v *commonpb.AnyValue) *sinkquery.Time {
	s, ok := anyString(v)
	if !ok {
		return nil
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil || t.IsZero() {
		return nil
	}
	return &sinkquery.Time{Time: t.UTC()}
}
