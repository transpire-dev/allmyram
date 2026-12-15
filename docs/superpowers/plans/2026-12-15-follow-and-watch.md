# Follow and watch Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The sink streams each runner's heartbeats, run ends and quiet spells to the laptop on a `follow` command, and `allmyram watch` turns that stream and the laptop's own ledger into JSON-line events a viewer applies by key.

**Architecture:** `sink.Store.Append` hands each decoded batch, after the write, to a `sink.Hub` that keeps every runner's latest heartbeat in memory and sends lines to at most 8 followers through small queues, dropping any that fall behind. On the laptop, `owner.Laptop.FollowSink` holds one stream through the tunnel holder; `hoard.Watch` folds its lines and the ledger lines an fsnotify loop reads into whole `Health` and `Run` objects, the shapes `hoard --json` and `runs --json` already print.

**Tech Stack:** Go 1.27, `golang.org/x/crypto/ssh` (sshsrv, client), OTLP protobufs (as `sink.Store` decodes them), `github.com/fsnotify/fsnotify` v1.10.1 (new).

**Spec:** [docs/superpowers/specs/2026-12-15-hoard-events-design.md](../specs/2026-12-15-hoard-events-design.md), filling part 3 of [the hoard app design](../specs/2026-12-14-hoard-app-design.md).

## Global Constraints

- Every `watch` event carries a whole object in a shape [hoard-json.md](../../reference/hoard-json.md) defines; no deltas, nothing to replay.
- Watch times: UTC, RFC 3339, exactly nine fractional digits and `Z` (`hoard.Time`). Follow lines use `sinkquery.Time` (integer nanoseconds), as the query rows do.
- Fields may be added, never renamed; readers ignore unknown event types and fields.
- Runner states as in the reference: `up` within 60 s of a heartbeat by the sink's clock, then `quiet`, or `lost` with a run in flight; null for the first 60 s of a sink that has not heard from the runner.
- `watch` backs off 1, 2, 4 … 30 s, resets on a snapshot, and exits only when its output closes or it is interrupted.
- The sink's store never waits for a follower. Queue per follower; one that falls behind is dropped. At most 8 followers; the ninth is refused in words.
- An older sink: `disconnected` with "the sink is too old to follow; upgrade it", retried slowly (5 minutes, `hoard.TooOldRetry`).
- `watch` never prompts for the owner key and does not hold the day-key lock while the stream is open.
- Job output and usage totals are not in the stream.
- Degrade, don't refuse. No hardening against stacked faults or operator typos. TDD; no mocks of the thing under test.
- Host names in code, tests and docs: `alpha`, `bravo`, `charlie`; the sink is `collector`.
- Commit subjects `subsystem: imperative summary`, ending with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`; push the branch after each commit.
- Not in this plan: `allmyram serve`, the Mac app.

## Review Focus

1. **A runner or laptop whose clock is off.** States must go by the sink's clock (heartbeat time against `received` or the snapshot's `time`), never the laptop's. Test: `TestPictureGoesByTheSinkClock` (Task 5).
2. **The week turns while `watch` runs.** The first `Append` of a week compresses older plain files (renameio temp file, rename to `.zst`, remove the plain file); a sink ending cached for last week can recreate a plain file. No line lost, none reread. Test: `TestWatchAcrossAWeekTurn` (Task 4).
3. **Two `watch` processes on one laptop** (a terminal and, later, `serve`). Each holds its own stream and may save the same sink ending; `runs` must still show one ended run. Test: `TestTwoWatchesShareALedger` (Task 8).
4. **A sink without DuckDB.** `follow` needs none. Test: `TestFollowWorksWithoutDuckDB` (Task 6).
5. **A laptop that sleeps.** The stream must end within one keepalive timeout of waking and reconnect. Test: `TestFollowEndsWhenKeepalivesGoUnanswered` (Task 7); the trial (Task 10) checks a real sleep.

### The ledger loop's six limits

| Spec limit | Test | Task |
|---|---|---|
| It cannot feed itself | `TestWatchNeverWritesWhatItReads` | 8 |
| An idle `watch` does nothing | `TestWatchIdleMakesNoReadsOrWakeups` | 4 |
| A burst is one read | `TestWatchBurstIsOneRead` | 4 |
| It reads only what is new | `TestWatchReadsOnlyWhatIsNew`, `TestTailReadsOnlyNewBytes` | 4 |
| An error does not spin | `TestWatchUnreadableFileIsRetriedOnTheNextChangeOnly` | 4 |
| One watch, added once | `TestWatchAddsOneWatchAndLeaksNothing`, `TestWatchCreatesAMissingLedgerDirectoryPrivately`, `TestWatchCannotBeAddedIsAnError` | 4 |

The limits bind the ledger loop. The stream has its own wake-ups: the client's SSH keepalive every 15 s (`client.go`, `keepaliveEvery`) and the sink's events. The trial measures them (see Questions).

## Decisions taken here, from the code

- **Contract in one task, two packages.** Follow lines go in `internal/sinkquery` (the laptop–sink contract package, whose `Time` and `RunEnd` they reuse). Watch events go in `internal/hoard`, beside `Health` and `Run`, which they carry. One package for both would make `internal/sink` import `hoard`, and through it `owner`, `client`, `runner` and `warden`. See Questions.
- **Reference pages.** Watch events: a new section of `hoard-json.md`, because they are made of that page's objects and a viewer should need one page. Follow lines: a new section of `sink-queries.md`, the page for the sink's commands.
- **Day key and Touch ID.** `owner.Laptop.QuerySink` calls `RefreshClientCert`, which takes the day-key lock through `laptopdir.Dir.LockDayKey(ctx)`, never asks the agent, and releases the lock when it returns (`defer unlock()`), before `client.Load` dials. `FollowSink` does the same with a 10 s lock wait (`followLockWait`). The client it loads has no `Refresh` or `SignHost`, so nothing during the stream can prompt or take the lock. A busy lock is `laptopdir.ErrDayKeyBusy`, which `watch` prints as `disconnected`.
- **Tunnel holder.** Sinks are holder members (`tunnel/ids.go`, the `cfg.Sinks` loop). The holder counts open local connections per destination (`dest.streams`) and closes a tailcat Client only when it has had none for `clientIdle` (`reapIdle`), and exits only when `holdsNothing`. So one open `follow` connection keeps the Client and the holder alive, as `attach` does. Task 2 confirms it.
- **Sleep.** `client.handshake` starts `keepalive` on every connection (15 s, 15 s timeout), so a stream that died in sleep ends within about 30 s of waking.
- **Ending a stuck follower.** An `ssh.Channel` write to a client that does not read blocks until the channel closes. `sshsrv.Session` gains `Close`, so the hub can end a dropped follower's session.
- **Unheard runners after a sink restart.** The laptop, not the sink, turns them from null to `quiet`, with one timer at `sink_started + 60 s` per snapshot. The sink knows only runners it has heard from.
- **Repeated failures.** `disconnected` is printed when the stream is lost and again only when the reason's words change.

## Version skew

| Laptop | Sink | What it sees | Test |
|---|---|---|---|
| new | v0.1.2 or current main (no `follow`) | `follow` gets "unknown command", exit 127; `watch` prints `disconnected` with `sink "collector": the sink is too old to follow; upgrade it`, retries every 5 min, and still prints ledger `run` events | `TestFollowOlderSink` (7), `TestFollowSinkOlderSink` (7), `TestWatchOlderSinkRetriesSlowly` (8); trial step 1 |
| v0.1.2 or main | new | Nothing changes: it never sends `follow`; `query` and `runner-list` answer as before, and the stored files are byte for byte the same | `TestAppendWithAHubWritesTheSameLines` (3), the existing `sink_test.go` tests (6); trial step 3 |

## Waves

Tasks in one wave can run in parallel worktrees; each owns the files listed for it, and no two tasks in a wave share a file. A wave starts when the one before it has merged.

| Wave | Tasks | Files owned |
|---|---|---|
| 1 | 1 Contract | `internal/sinkquery/follow.go`, `follow_test.go`; `internal/hoard/events.go`, `events_test.go`, `fake_test.go`; `docs/reference/hoard-json.md`, `sink-queries.md` |
| 1 | 2 Spikes | `spike/fsnotify_ledger/main.go`; `go.mod`, `go.sum`; `internal/tunnel/integration_test.go`; `docs/experiments/40-ledger-watch-and-quiet-stream.md`, `docs/experiments/index.md`; `zensical.toml` |
| 2 | 3 Sink hub | `internal/sink/follow.go`, `follow_test.go`, `store.go`, `store_test.go` |
| 2 | 4 Ledger loop | `internal/ledger/tail.go`, `tail_test.go`, `watch.go`, `watch_test.go` |
| 2 | 5 Picture | `internal/hoard/picture.go`, `picture_test.go`, `health.go`, `runs.go` |
| 3 | 6 Sink command | `internal/sshsrv/server.go`, `server_test.go`; `cmd/allmyram/sink.go`, `sink_test.go` |
| 3 | 7 Laptop follows | `internal/client/sink.go`, `sink_test.go`; `internal/owner/sink.go`, `sink_test.go`, `manage_test.go` |
| 4 | 8 Watch | `internal/hoard/watch.go`, `watch_test.go`, `hoard.go` |
| 5 | 9 Command | `cmd/allmyram/watch.go`, `watch_test.go`, `main.go`; `docs/reference/cli.md`; `CHANGELOG.md` |
| 6 | 10 Trial | `docs/acceptance/follow-and-watch.md`, `docs/superpowers/index.md` |

Task 4 needs Task 2's results before it starts; Task 7 needs Task 2's tunnel result and Task 3's `Hub`.

---

### Task 1: The contract

**Files:**
- Create: `internal/sinkquery/follow.go`, `internal/sinkquery/follow_test.go`
- Create: `internal/hoard/events.go`, `internal/hoard/events_test.go`
- Modify: `internal/hoard/fake_test.go`
- Modify: `docs/reference/sink-queries.md` (new section `follow`), `docs/reference/hoard-json.md` (new section "Events: `allmyram watch`")

**Interfaces:**
- Consumes: `sinkquery.Time`, `sinkquery.RunEnd`; `hoard.Time`, `Health`, `RunnerHealth`, `Run`.
- Produces (no task may add fields to these):

```go
// package sinkquery
const (
	FollowCommand      = "follow"
	MaxFollowers       = 8
	FollowQueueLines   = 64      // each follower's queue
	MaxFollowLineBytes = 1 << 20 // the longest line the laptop reads
	QuietAfter         = 60 * time.Second
)
const (FollowSnapshot = "snapshot"; FollowHeartbeat = "heartbeat"; FollowRunEnd = "run_end"; FollowRunnerQuiet = "runner_quiet")
var (
	ErrFollowUnsupported = errors.New("the sink is too old to follow; upgrade it")
	ErrTooManyFollowers  = errors.New("follow: the sink already serves 8 followers, the most it takes")
	ErrFellBehind        = errors.New("follow: this follower fell behind and was dropped; reconnect for a new snapshot")
)
type FollowLine struct {
	Type        string       `json:"type"`
	Time        *Time        `json:"time,omitempty"`         // snapshot: the sink's clock as it sent it
	SinkStarted *Time        `json:"sink_started,omitempty"` // snapshot
	Runners     []Heartbeat  `json:"runners,omitempty"`      // snapshot; absent when none
	Heartbeat   *Heartbeat   `json:"heartbeat,omitempty"`
	RunEnd      *RunEnd      `json:"run_end,omitempty"`
	Quiet       *RunnerQuiet `json:"runner_quiet,omitempty"`
}
type Heartbeat struct {
	Runner             string         `json:"runner"`
	Time               Time           `json:"time"`     // the heartbeat's own, by the runner's clock
	Received           Time           `json:"received"` // the sink's clock when the batch arrived
	UptimeSeconds      float64        `json:"uptime_seconds"`
	HoardableBytes     *int64         `json:"hoardable_bytes"` // null when the heartbeat had no host reading
	IdleCores          *float64       `json:"idle_cores"`
	MemoryPressureSome *float64       `json:"memory_pressure_some"`
	CPUPressureSome    *float64       `json:"cpu_pressure_some"`
	ActiveRuns         []HeartbeatRun `json:"active_runs"` // [] when none
}
type HeartbeatRun struct {
	RunID       string  `json:"run_id"`
	MemoryBytes int64   `json:"memory_bytes"`
	CPUSeconds  float64 `json:"cpu_seconds"`
}
type RunnerQuiet struct {
	Runner        string `json:"runner"`
	LastHeartbeat Time   `json:"last_heartbeat"`
}
func DecodeFollowLine(b []byte) (FollowLine, error) // an unknown type is no error

// package hoard
const (EventSnapshot = "snapshot"; EventRunner = "runner"; EventRun = "run"; EventDisconnected = "disconnected"; EventConnected = "connected")
type Event struct {
	Type   string        `json:"type"`
	Time   Time          `json:"time"` // the laptop's clock when it printed the event
	Health *Health       `json:"health,omitempty"`
	Runner *RunnerHealth `json:"runner,omitempty"`
	Run    *Run          `json:"run,omitempty"`
	Error  string        `json:"error,omitempty"`
}
// fake_test.go: fakeLaptop gains `follow func(ctx context.Context, line func([]byte) error) error`
// and FollowSink (nil follow returns ErrNoSink), and the helper
func followWith(lines ...sinkquery.FollowLine) func(ctx context.Context, line func([]byte) error) error // sends each, then waits for ctx
```

- [ ] **Step 1: Write the failing tests**

`follow_test.go`:
- `TestFollowLinesMarshalAsWritten`: a table of one line of each type, each marshalled and compared to a literal string, then decoded back equal. The heartbeat literal:
  `{"type":"heartbeat","heartbeat":{"runner":"alpha","time":1765807620250000000,"received":1765807620400000000,"uptime_seconds":3600,"hoardable_bytes":8589934592,"idle_cores":2.5,"memory_pressure_some":0.1,"cpu_pressure_some":0,"active_runs":[{"run_id":"r-0000000000000001","memory_bytes":1048576,"cpu_seconds":12.5}]}}`
  The snapshot literal has `time`, `sink_started` and one runner; `run_end` carries a whole `RunEnd` row; `runner_quiet` is `{"type":"runner_quiet","runner_quiet":{"runner":"bravo","last_heartbeat":1765807560000000000}}`.
- `TestFollowSnapshotWithNoRunners`: `{"type":"snapshot","time":…,"sink_started":…}` decodes with `len(Runners) == 0`; a snapshot with none marshals without `runners`.
- `TestHeartbeatWithNoRunsSaysEmptyList`: `ActiveRuns: []HeartbeatRun{}` marshals `"active_runs":[]`; `HoardableBytes: nil` marshals `"hoardable_bytes":null`.
- `TestDecodeFollowLineKeepsAnUnknownType`: `{"type":"later","x":1}` gives `Type == "later"`, nil error; `not json` gives an error.
- `TestFollowErrorWords`: each of the three errors' text equals the literal above.

`events_test.go`:
- `TestEventsMarshalAsWritten`: one event of each type at `time` `2026-12-15T14:07:00.250000000Z`, compared to literals, such as `{"type":"disconnected","time":"2026-12-15T14:07:00.250000000Z","error":"the laptop has no sink"}` and `{"type":"connected","time":"2026-12-15T14:07:00.250000000Z"}`.
- `TestEventObjectsAreTheReferenceShapes`: the `health`, `runner` and `run` members of marshalled events are byte for byte `json.Marshal` of the same `Health`, `RunnerHealth` and `Run`.
- `TestQuietAfterAgrees`: `QuietAfter == sinkquery.QuietAfter`.

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/sinkquery ./internal/hoard -run 'Follow|Heartbeat|Event|QuietAfter'`
Expected: FAIL, undefined names.

- [ ] **Step 3: Implement the types above; add `FollowSink` and `followWith` to `fake_test.go`**

- [ ] **Step 4: Write the reference sections**

`sink-queries.md`, "`follow`": who may run it (as `query`), no arguments, the four line types with every field, the literal examples from the tests, the 8-follower limit and its refusal text, the queue and dropping, and that a laptop reconnects for a new snapshot. `hoard-json.md`, "Events: `allmyram watch`": the spec's event table and notes in reference voice, the rule that a viewer replaces by key, and one literal line of each type. Link each section from the other.

- [ ] **Step 5: Run the tests and the docs build**

Run: `go test ./internal/sinkquery ./internal/hoard && just docs-build`
Expected: PASS; the build prints no warning.

- [ ] **Step 6: Commit** `sinkquery, hoard: define the follow lines and the watch events`

### Task 2: Spikes: fsnotify on both systems, and a quiet stream through the holder

**Files:**
- Create: `spike/fsnotify_ledger/main.go`, `docs/experiments/40-ledger-watch-and-quiet-stream.md`
- Modify: `go.mod`, `go.sum`, `internal/tunnel/integration_test.go`, `docs/experiments/index.md`, `zensical.toml`

**Interfaces:** Produces the dependency `github.com/fsnotify/fsnotify v1.10.1` and the findings Tasks 4 and 7 read.

- [ ] **Step 1: Add the dependency and read its documentation for v1.10.1**

Run: `go get github.com/fsnotify/fsnotify@v1.10.1 && go doc github.com/fsnotify/fsnotify`
Note what it says about kqueue (one descriptor per file in a watched directory), `Chmod` events, and `WatchList`.

- [ ] **Step 2: Write the spike program**

`go run ./spike/fsnotify_ledger DIR` adds one watch on DIR and logs each event (op, name, time since the case started) through these cases, each in its own fresh week file: one 200-byte `O_APPEND` write to an existing file; 100 such writes in a loop; a new file made with `O_CREATE|O_EXCL` and written; a compression as `ledger.compressWeek` does it (renameio pending file, `CloseAtomicallyReplace`, remove the plain file); `chmod 0200` then an append; ten idle seconds. It prints, before and after, `len(WatchList())` and the open descriptors (`os.ReadDir("/dev/fd")`).

- [ ] **Step 3: Run it on the laptop (macOS, kqueue) and on the Linux test host (inotify)**

Run on the laptop: `go run ./spike/fsnotify_ledger "$(mktemp -d)"`. For Linux, build with `GOOS=linux GOARCH=amd64 go build -o /tmp/fsn ./spike/fsnotify_ledger`, copy it to `/tmp` on the Linux test host, run it in a fresh `mktemp -d`, and remove both.

- [ ] **Step 4: Write the tunnel test**

`TestHolderKeepsAQuietStreamOpenToASink` in `integration_test.go`, with `TUNNEL_TEST_CLIENT_IDLE=1s` and `TUNNEL_TEST_MIN_LIFE=500ms`: an echo server listed under `sinks` as `collector` (extend `writeConfig` with a sinks map); `Dial` it, echo one line, send nothing for 5 s, echo another line on the same connection. Assert both echoes match, and the holder log has no `idle, closing client` before the connection closes. After `Close`, `waitFor` the holder to exit.

Run: `go test -tags integration -run TestHolderKeepsAQuietStreamOpenToASink -v ./internal/tunnel` (it needs the internet).

- [ ] **Step 5: Record the results**

The experiment page holds a table per system (case, events seen, ops, count, descriptors before and after), the tunnel result, and these decisions:

| Finding | Changes |
|---|---|
| An append to a file in the watched directory gives no event on either system | STOP: the spec's single directory watch cannot work; bring it to Gavin before Task 4 |
| kqueue holds one descriptor per file in the directory | Task 4's leak test checks descriptors over appends and failed reads only, and `TestWatchAcrossAWeekTurn` expects exactly one more for each new file on darwin, none on linux |
| `chmod` gives an event | Task 4's loop ignores events whose only op is `Chmod` |
| One append gives several events | none: the 100 ms gathering absorbs them; the burst test stays |
| The quiet stream is cut, or the holder closes its Client while it is open | STOP: Task 7 cannot rely on the holder; bring it to Gavin |

Add the page to `docs/experiments/index.md` and `zensical.toml`.

- [ ] **Step 6: Run `just docs-build`; commit** `experiments: watch the ledger directory and hold a quiet stream to the sink`

### Task 3: The sink's hub

**Files:**
- Create: `internal/sink/follow.go`, `internal/sink/follow_test.go`
- Modify: `internal/sink/store.go` (`StoreOptions.Hub`; `Append` calls `observe` after a successful write, outside `s.mu`), `internal/sink/store_test.go`

**Interfaces:**
- Consumes: Task 1's `sinkquery` follow names.
- Produces:

```go
type HubOptions struct {
	Now          func() time.Time // nil: time.Now; its reading in NewHub is sink_started
	QuietAfter   time.Duration    // 0: sinkquery.QuietAfter
	QueueLines   int              // 0: sinkquery.FollowQueueLines
	MaxFollowers int              // 0: sinkquery.MaxFollowers
}
func NewHub(o HubOptions) *Hub
func (h *Hub) Run(ctx context.Context) // sends runner_quiet; one timer, armed for the earliest due runner
func (h *Hub) Serve(ctx context.Context, w io.WriteCloser) error
// StoreOptions gains: Hub *Hub // nil: no follow stream
```

`Serve` writes the snapshot, then queued lines, one JSON object a line. It returns `ErrTooManyFollowers` at once when 8 are served, nil when ctx ends, and `ErrFellBehind` after closing `w` when its queue was full at a send. Taking the snapshot and joining the followers happen under one lock, so no line is missed or repeated. `observe(runner, kind string, msg proto.Message)` reads each `ResourceMetrics` holding `allmyram.runner.uptime` as one heartbeat, at its points' `TimeUnixNano`. It keeps the newest per runner; an older one, from a resent backlog, changes nothing and sends nothing. The run gauges are `allmyram.run.memory` and `allmyram.run.cpu_time` by `run_id`. A run end is a log record whose `event.name` attribute is `allmyram.run.end`, read as `sink.sql`'s `run_ends` reads it: a zero `created` or `finished` becomes nil. Sends never block: a full queue drops that follower.

- [ ] **Step 1: Write the failing tests** (batches built with `telemetry.HeartbeatMetrics` and `telemetry.RunEndLog`; the clock fixed)

- `TestHubSnapshotFirstThenHeartbeat`: the first line is a snapshot with `sink_started` equal to the hub's start and no runners. After `Append("alpha","metrics",…)` with two runs, the next line is a heartbeat for `alpha` with `time` the heartbeat's `At`, `received` the clock, `hoardable_bytes`, and both runs' memory and CPU.
- `TestHubSnapshotHoldsTheLatestHeartbeatOfEachRunner`: `alpha` twice and `bravo` once give two runners, `alpha`'s newer.
- `TestHubBacklogBatchGivesTheNewestHeartbeat`: one batch of two concatenated heartbeats gives one line, the newer.
- `TestHubIgnoresAnOlderHeartbeat`: newer, then older, gives one line; the snapshot keeps the newer.
- `TestHubHeartbeatWithoutHostHasNullHoardable`: `NoHost` gives `HoardableBytes == nil` and `ActiveRuns` `[]`.
- `TestHubRunEnd`: a run end gives a `run_end` equal, field by field, to the `sinkquery.RunEnd` the `runs` query documents; with `Created` zero, `Created == nil`.
- `TestHubIgnoresJobOutput`: a `JobOutputLog` batch gives no line.
- `TestHubMatchesTheQueries` (skips without `sinktest.DuckDB`): the same batches through `Querier` give `runners`, `active` and `runs` rows equal to the hub's heartbeat and run-end fields.
- `TestHubRunnerQuiet`: with `QuietAfter` 100 ms and `Run` going, a heartbeat, then exactly one `runner_quiet` with its time within 500 ms; another heartbeat gives a heartbeat line, then quiet again.
- `TestHubRefusesTheNinthFollower`: eight `Serve`s open, the ninth returns `ErrTooManyFollowers` at once; after one ends, a new one is served.
- `TestAppendNeverWaitsForAFollower`: `Serve` writes to a `net.Pipe` end that nobody reads. 1000 heartbeat `Append`s each take under 50 ms and all together under 2 s; `Serve` returns `ErrFellBehind`; the pipe's other end reads EOF. A second follower that reads gets its snapshot and every later line.
- `TestAppendWithAHubWritesTheSameLines` (`store_test.go`): the same batches into two stores, one with a hub, give identical files.

- [ ] **Step 2: Run them to see them fail**: `go test ./internal/sink -run 'TestHub|TestAppend'` → FAIL, undefined names.
- [ ] **Step 3: Implement `follow.go` and the `Append` hook**
- [ ] **Step 4: Run them to see them pass**: `go test ./internal/sink` → PASS.
- [ ] **Step 5: Commit** `sink: keep each runner's latest heartbeat and feed followers`

### Task 4: Reading what the ledger gains

**Files:**
- Create: `internal/ledger/tail.go`, `tail_test.go`, `watch.go`, `watch_test.go`

**Interfaces:**
- Consumes: Task 2's dependency and findings; `Ledger`, `Line`, `Ledger.Append`.
- Produces:

```go
type NewLines struct {
	Lines   []Line
	Skipped int
	Unread  []string // files that could not be read; tried again on the next change
}
func (l *Ledger) Tail() *Tail         // starts at each plain week file's present size
func (t *Tail) ReadNew() NewLines     // one directory listing, then only grown plain files, from their offsets
const Settle = 100 * time.Millisecond // notifications gathered before one read
func (l *Ledger) StartWatch() (*Watcher, error) // creates the directory 0700 if missing, adds one fsnotify watch on it, then Tail
func (w *Watcher) Run(ctx context.Context, got func(NewLines)) // until ctx ends; closes the fsnotify watcher
```

`ReadNew` skips `.zst` files. It forgets a plain file that is gone, reads one smaller than its offset from 0 (compressed and then recreated), and stops each file at its last newline, holding back a partial line. Unexported counters for the tests: `Tail.opens`, `Tail.bytesRead`, `Watcher.wakeups` (loop iterations), `Watcher.passes` (calls to `ReadNew`). `Run` has no ticker. The first event arms one `Settle` timer, and events while it is armed only wake the loop. Events whose only op is `Chmod` are ignored if Task 2 found them. An error from fsnotify's `Errors` channel counts as a change. `StartWatch` that fails leaves no watcher or descriptor open.

- [ ] **Step 1: Write the failing tests**

`tail_test.go`: `TestTailStartsAtTheEnd`; `TestTailReadsOnlyNewBytes` (1 MiB of lines, one appended: `bytesRead` is that line's length); `TestTailHoldsBackAPartialLine`; `TestTailReadsANewWeekFromTheStart`; `TestTailForgetsARemovedFileAndReadsARecreatedOneFromTheStart`; `TestTailIgnoresCompressedFiles`; `TestTailUnreadableFileKeepsItsPlace` (`chmod 0200`, append: the file is in `Unread` with no lines; `chmod 0600`: the next `ReadNew` gives both lines); `TestTailCountsSkippedLines`.

`watch_test.go`, each with `Run` in a goroutine:
- `TestWatchIdleMakesNoReadsOrWakeups`: 3 s with no change gives `wakeups == 0`, `passes == 0`, `opens == 0`.
- `TestWatchBurstIsOneRead`: 100 runs' submit, started and ended lines (300) appended in a loop that must finish within `Settle/2` (fail saying so if not) give one call of `got` with 300 lines and `passes == 1`.
- `TestWatchReadsOnlyWhatIsNew`: 1 MiB already in the file, three lines appended: `bytesRead` equals their bytes.
- `TestWatchUnreadableFileIsRetriedOnTheNextChangeOnly`: `chmod 0200` and one append give one pass. 2 s more give no pass. `chmod 0600` and another append give both lines.
- `TestWatchAddsOneWatchAndLeaksNothing`: `len(WatchList()) == 1` after start. After 200 appends and 50 failed reads, the descriptor count in `/dev/fd` equals the count after start, and `WatchList` is still 1.
- `TestWatchCreatesAMissingLedgerDirectoryPrivately`: no `ledger/`; `StartWatch` makes it 0700; the first `Append` of a week arrives through `got`.
- `TestWatchCannotBeAddedIsAnError`: `ledger` is a regular file; `StartWatch` errors and the descriptor count is unchanged.
- `TestWatchAcrossAWeekTurn`: a ledger clock at the last 100 ms of an ISO week; lines before and after the turn (the turn compresses the old week) arrive once each. Descriptors follow Task 2's finding.
- `TestWatchStopsWithItsContext`: `Run` returns after cancel; descriptors are back to their count before `StartWatch`.

- [ ] **Step 2: Run them to see them fail**: `go test ./internal/ledger -run 'TestTail|TestWatch'` → FAIL.
- [ ] **Step 3: Implement `tail.go` and `watch.go`**
- [ ] **Step 4: Run them to see them pass, on both systems**: `go test ./internal/ledger` on the laptop, then `just test-linux-unit HOST ./internal/ledger` (HOST the Linux test host). Both PASS.
- [ ] **Step 5: Commit** `ledger: read what is appended, when the directory changes`

### Task 5: The picture: lines in, events out

**Files:**
- Create: `internal/hoard/picture.go`, `internal/hoard/picture_test.go`
- Modify: `internal/hoard/health.go` (extract `healthOf`, `runnerState`), `internal/hoard/runs.go` (extract `liveRun`; `fillFigures` takes `now`)

**Interfaces:**
- Consumes: Task 1's types; `sinkEndLine`, `ledger.Runs`, `owner.Expiries`.
- Produces (package-internal, for Task 8):

```go
func healthOf(ex owner.Expiries, now time.Time, sink SinkStatus, rows []sinkquery.Runner, active []sinkquery.ActiveRun, unheard RunnerState) Health
func runnerState(ageSeconds float64, activeRuns int) RunnerState
func liveRun(r Run, a *sinkquery.ActiveRun) Run // running or unknown with live, unless ended
func fillFigures(r *Run, now time.Time)
func newPicture(ex owner.Expiries, sinkName string, lines []ledger.Line, known map[string]bool, ledgerWhole bool) *picture
func (p *picture) setExpiries(ex owner.Expiries)
func (p *picture) follow(l sinkquery.FollowLine, now time.Time) (events []Event, save []ledger.Line)
func (p *picture) ledgerLines(lines []ledger.Line, now time.Time) []Event
func (p *picture) settleDue() (time.Time, bool) // laptop time when unheard runners become quiet
func (p *picture) settle(now time.Time) []Event
```

`Health` calls `healthOf` with `unheard` `RunnerQuiet`. A snapshot calls it with `Sink` answered and `unheard` `""` while `time − sink_started < QuietAfter`. Ages are the snapshot's `time` minus each heartbeat's `time`, or a heartbeat's `received` minus its `time`. A `run` event is the run as `Runs` would give it: the folded ledger run, `liveRun` with the runner's latest reading, then `fillFigures`. `Elsewhere` is set when the run ID is neither in the lines nor in `known` and `ledgerWhole`. `save` holds `sinkEndLine(e)` for a `run_end` of a ledger run with no sink ending and a `Finished` time, as `cacheEndings` does. A run from elsewhere gets its ended event and no save. `ledgerLines` has no way to write.

- [ ] **Step 1: Write the failing tests**

- `TestPictureSnapshotIsHealth`: `alpha` heard 10 s before the snapshot's `time`, `bravo` not heard, `sink_started` an hour before. The snapshot's `Health`, as JSON, equals `Hoard.Health` over a `fakeLaptop` answering the same rows; `bravo` is `quiet`.
- `TestPictureYoungSinkLeavesUnheardRunnersNull`: `sink_started` 10 s before. `bravo`'s state is null, and `settleDue` is 50 s after `now`. `settle` then gives one `runner` event, `bravo` `quiet`; `settleDue` is then false.
- `TestPictureGoesByTheSinkClock`: the laptop's `now` 1 h ahead of the sink does not change `alpha` from `up`.
- `TestPictureHeartbeatGivesARunnerEvent`: `alpha` `up` with its `active_runs` and its `host_cert` from `ex`.
- `TestPictureHeartbeatFirstListingARunGivesARunEvent`: the ledger has `submit` and `started` for `r-0000000000000001`. The first heartbeat listing it gives a `run` event `running`, with `live`, the ledger's `submit`, and `duration_seconds` = `now − started`. A second heartbeat gives only a `runner` event.
- `TestPictureRunFromElsewhere`: an unknown run ID gives `elsewhere` true; with `ledgerWhole` false, it is absent.
- `TestPictureRunEndIsSavedOnceAndShown`: a `run_end` for a ledger run gives a `run` event `ended`, `end.from` `sink`, and one save line equal to `sinkEndLine`. Folding that save and sending the same `run_end` again gives the event and no save. A run from elsewhere gives the event and no save. A `run_end` with nil `Finished` gives neither.
- `TestPictureRunnerQuietMakesRunsUnknown`: `alpha` listing r1, then `runner_quiet`, gives a `runner` event `lost` and a `run` event `unknown` with `live.seen` the last heartbeat.
- `TestPictureLedgerBatchGivesOneEventPerRun`: 300 lines for 100 runs give 100 `run` events.
- `TestPictureLedgerSubmitShowsNoReply`: a lone `submit` gives `no_reply`.
- `TestPictureLedgerSinkEndingIsShown`: a from-sink `ended` line gives a `run` event `ended`.
- `TestPictureIgnoresUnknownLines`: type `later` gives no event.

- [ ] **Step 2: Run them to see them fail**: `go test ./internal/hoard -run TestPicture` → FAIL.
- [ ] **Step 3: Extract `healthOf`, `runnerState`, `liveRun` and `fillFigures`; run `go test ./internal/hoard`; every existing test passes unchanged**
- [ ] **Step 4: Implement `picture.go`; run `go test ./internal/hoard`** → PASS.
- [ ] **Step 5: Commit** `hoard: turn the sink's lines and the ledger's into events`

### Task 6: The sink serves `follow`

**Files:**
- Modify: `internal/sshsrv/server.go` (`Session.Close`), `internal/sshsrv/server_test.go`
- Modify: `cmd/allmyram/sink.go`, `cmd/allmyram/sink_test.go`

**Interfaces:**
- Consumes: `sink.NewHub`, `Hub.Run`, `Hub.Serve`, `StoreOptions.Hub` (Task 3).
- Produces:

```go
// sshsrv.Session gains:
Close() error // closes the session's channel: a Write blocked on a client that does not read returns
func sinkCommands(ctx context.Context, runnersPath string, pool *sink.Pool, hub *sink.Hub, log *slog.Logger, query queryFunc, limits queryLimits) map[string]sshsrv.Handler
```

`serveSink` makes the hub before the store, starts `go hub.Run(ctx)`, and passes it in `StoreOptions` and `sinkCommands`. The `follow` handler refuses arguments (`usage: follow`) and calls `hub.Serve(ctx, w)`, where `w` writes to `s.Stdout()` and closes with `s.Close()`. It logs `follower joined` and `follower left` with the client key ID and the reason. `follow` is not in `sinkOneAtATime`.

- [ ] **Step 1: Write the failing tests**

- `TestSessionCloseEndsABlockedWrite` (sshsrv): a handler writes until it blocks on a client that does not read; `Close` from another goroutine makes the write return an error, and the session ends.
- `TestFollowOverSSH`: `newSinkSSH` with a hub and store. The first line of `follow` is a snapshot; after `store.Append` of a heartbeat for `alpha`, the next line is its heartbeat.
- `TestFollowTakesNoArguments`: `follow x` gives exit 1 and stderr `usage: follow`.
- `TestFollowNinthIsRefusedOverSSH`: with eight open, the ninth exits 1 with stderr `ErrTooManyFollowers`' text.
- `TestFollowerThatNeverReadsIsDroppedOverSSH`: a session that never reads stdout. 2000 heartbeat `Append`s each take under 50 ms; the session ends within 5 s; the log has `follower left` with `fell behind`.
- `TestFollowWorksWithoutDuckDB`: a `Querier` whose DuckDB path does not exist; `follow` serves a snapshot and a heartbeat.
- Every existing `sink_test.go` test passes with the hub argument added. This is the old-laptop check.

- [ ] **Step 2: Run them to see them fail**: `go test ./internal/sshsrv ./cmd/allmyram -run 'SessionClose|Follow'` → FAIL.
- [ ] **Step 3: Implement**
- [ ] **Step 4: Run them to see them pass**: `go test ./internal/sshsrv ./cmd/allmyram` → PASS.
- [ ] **Step 5: Commit** `sink: serve follow`

### Task 7: The laptop follows the sink

**Files:**
- Modify: `internal/client/sink.go`, `internal/client/sink_test.go`
- Modify: `internal/owner/sink.go`, `internal/owner/sink_test.go`, `internal/owner/manage_test.go` (`runnerNet.sinkFollow sshsrv.Handler`, registered as `follow` by `addSink`)

**Interfaces:**
- Consumes: Task 1's names; Task 3's `Hub` (test only); Task 2's tunnel finding.
- Produces:

```go
func (c *Client) Follow(ctx context.Context, line func([]byte) error) error // always non-nil
var followLockWait = 10 * time.Second // owner: the longest FollowSink waits for the day-key lock
func (l *Laptop) FollowSink(ctx context.Context, line func([]byte) error) error
```

`Follow` refuses a client that is not a sink's before dialling, and runs `follow` on one connection made with `connect`, so with its keepalive. It calls `line` for each stdout line up to `MaxFollowLineBytes`; a longer line is an error naming the cap. It returns `line`'s error at once, closing the connection. Exit 127 becomes `fmt.Errorf("%s: %w", c.member(), sinkquery.ErrFollowUnsupported)`. Another exit is a refusal carrying the sink's stderr; a cancelled ctx gives the sink's name and ctx's error; a lost connection gives `lost the connection to sink "collector": …`. `FollowSink` is `QuerySink`'s preamble (`CurrentSink`, then `RefreshClientCert` under a `followLockWait` timeout, then `client.Load` with no `Refresh` or `SignHost`), then `Follow` on the caller's ctx.

- [ ] **Step 1: Write the failing tests**

client:
- `TestFollowDeliversEachLine`: a handler writes three lines, then waits; `line` gets the three in order; a cancel returns an error wrapping `context.Canceled`.
- `TestFollowOlderSink`: no `follow` command gives `errors.Is(err, sinkquery.ErrFollowUnsupported)` and the text `sink "collector": the sink is too old to follow; upgrade it`.
- `TestFollowRefusalCarriesTheSinksWords`: the handler returns `ErrTooManyFollowers`; the error has its words and is not `ErrFollowUnsupported`.
- `TestFollowStopsWhenLineFails`: `line` returns `errStop`; `Follow` returns `errStop` and the handler's ctx ends.
- `TestFollowOnARunner`: refused, no dial.
- `TestFollowLineTooLong`: a 2 MiB line gives an error naming 1 MiB.
- `TestFollowEndsWhenKeepalivesGoUnanswered`: with the rig's keepalive shortened, as the existing keepalive tests do, a sink that stops answering ends `Follow` within twice the timeout.

owner:
- `TestFollowSinkCarriesAStoredHeartbeat`: `sinkFollow` serves a real `sink.Hub` attached to a `sink.Store`. After `store.Append` of `alpha`'s heartbeat, `FollowSink` gets a snapshot, then that heartbeat.
- `TestFollowSinkNeverAsksTheAgent`: with the day key expired, the error names `renew-day-key`, `signsDuring` counts 0, and the sink is not dialled.
- `TestFollowSinkGivesUpWhileTheDayKeyIsLocked`: with `followLockWait` 200 ms and the lock held, it returns within 2 s with `laptopdir.ErrDayKeyBusy`, no dial; once released, it streams.
- `TestFollowSinkHoldsNoDayKeyLockWhileStreaming`: after the snapshot arrives, `l.Dir.LockDayKey` with a 100 ms ctx succeeds.
- `TestFollowSinkWithoutSink`: "the laptop has no sink", no dial.
- `TestFollowSinkOlderSink`: wraps `ErrFollowUnsupported`.

- [ ] **Step 2: Run them to see them fail**: `go test ./internal/client ./internal/owner -run Follow` → FAIL.
- [ ] **Step 3: Implement**
- [ ] **Step 4: Run them to see them pass**: `go test ./internal/client ./internal/owner` → PASS.
- [ ] **Step 5: Commit** `client, owner: follow the sink without prompting`

### Task 8: `hoard.Watch`

**Files:**
- Create: `internal/hoard/watch.go`, `internal/hoard/watch_test.go`
- Modify: `internal/hoard/hoard.go` (`Laptop` gains `FollowSink(ctx context.Context, line func([]byte) error) error`; `Hoard` gains `retryMin`, `retryMax`, `tooOldRetry`, set by `New`)

**Interfaces:**
- Consumes: `picture` (5), `Ledger.StartWatch`, `Watcher.Run`, `NewLines` (4), `owner.Laptop.FollowSink` (7), `sinkquery.DecodeFollowLine` (1).
- Produces:

```go
const (
	FollowRetryMin = time.Second
	FollowRetryMax = 30 * time.Second
	TooOldRetry    = 5 * time.Minute
)
// Watch sends events to out until ctx ends (nil) or out fails (its error). warn gets one line
// when the ledger cannot be watched, and one when a sink ending cannot be saved.
func (h *Hoard) Watch(ctx context.Context, out func(Event) error, warn io.Writer) error
```

Order at start:
1. `Expiries`; an error is returned, as `Health` returns it.
2. `StartWatch`; on failure, warn once and go on.
3. One `ledger.Read(time.Time{})`. The picture keeps the last 8 days of lines and every run ID as `known`; `ledgerWhole` means no error, no skipped line and no unread file.
4. The stream goroutine: `FollowSink` in a loop, with the backoff and `TooOldRetry`. It sends decoded lines, and the end of each attempt, to the main loop.

One goroutine owns the picture and calls `out`. It emits `connected` before a snapshot that follows a `disconnected`. It re-reads `Expiries` at each snapshot, keeping the last one on failure. It arms one timer from `settleDue`. It appends each `save` line with `ledger.Append`; `ErrCompress` is no failure. `disconnected` carries `ErrNoSink`'s, `ErrDayKeyBusy`'s or the stream's words, printed once per change of words. A decode error ends the attempt.

- [ ] **Step 1: Write the failing tests** (`fakeLaptop` with `followWith`; `retryMin` 10 ms, `retryMax` 80 ms, `tooOldRetry` 500 ms)

- `TestWatchFirstSnapshot`: the first event is `snapshot`, with no `connected` before it.
- `TestWatchDisconnectedThenConnectedThenSnapshot`: a first attempt failing with "boom" gives `disconnected` (its error has "boom"), then `connected`, then `snapshot`.
- `TestWatchBacksOffAndResetsOnSnapshot`: gaps between failed attempts double from 10 ms to the 80 ms cap; after a snapshot, the next gap is 10 ms again.
- `TestWatchOlderSinkRetriesSlowly`: `ErrFollowUnsupported` gives `disconnected` whose error has `the sink is too old to follow; upgrade it`; the second attempt comes no sooner than 500 ms.
- `TestWatchSaysDisconnectedOncePerReason`: five failures with the same words give one event; a new reason gives a second.
- `TestWatchWithNoSinkShowsLedgerRuns`: no sink gives `disconnected` `the laptop has no sink`. An `Append` of a `submit` then gives a `run` event `no_reply`.
- `TestWatchDayKeyBusy`: an error wrapping `laptopdir.ErrDayKeyBusy` gives `disconnected` with its words, then later attempts.
- `TestWatchNeverWritesWhatItReads`: a snapshot, then `run_end` for ledger run r1. The ledger gains exactly one from-sink `ended` line. Two `run` events for r1 arrive, one from the stream and one from the readback. After 2 s more, there are no further lines in the ledger and no further events.
- `TestTwoWatchesShareALedger`: two `Watch`es on one directory, each sent the same `run_end`, leave at most two sink lines. `h.Runs` lists r1 once, `ended`.
- `TestWatchGoesOnWithoutTheLedger`: with `ledger` a regular file, `warn` holds exactly one line naming the ledger, and sink events still arrive.
- `TestWatchSettlesAYoungSink`: a young snapshot, then a `runner` event `quiet` for the unheard runner once it is due.
- `TestWatchReturnsWhenOutputFails`: `out` returns `errClosed`; `Watch` returns `errClosed` within 1 s, and the follow ctx is done.
- `TestWatchStopsWithItsContext`: returns nil; the descriptor count is back to its count before.

- [ ] **Step 2: Run them to see them fail**: `go test ./internal/hoard -run 'TestWatch|TestTwoWatches'` → FAIL.
- [ ] **Step 3: Implement**
- [ ] **Step 4: Run them to see them pass**: `go test ./internal/hoard` → PASS; then `just test-race RUNNER 3 16 "./internal/hoard ./internal/sink ./internal/ledger"` → PASS.
- [ ] **Step 5: Commit** `hoard: watch the sink and the ledger`

### Task 9: `allmyram watch`

**Files:**
- Create: `cmd/allmyram/watch.go`, `cmd/allmyram/watch_test.go`
- Modify: `cmd/allmyram/main.go` (usage line under the laptop's commands, after `hoard`; `case "watch"`), `docs/reference/cli.md`, `CHANGELOG.md`

**Interfaces:**
- Consumes: `hoard.Watch`, `hoard.Event` (8, 1); `openHoard` (`runs.go`).
- Produces:

```go
func runWatch(args []string, stdout, stderr io.Writer) int // 0 on SIGINT, SIGTERM or a closed output; 1 when the laptop's files cannot be read; 2 usage
func watchPrinter(w io.Writer) func(hoard.Event) error     // one compact JSON object and a newline per event
```

Flags: `--config` only. The help says it prints events as JSON lines, never prompts, holds one stream to the sink, and keeps trying while the sink cannot be reached.

- [ ] **Step 1: Write the failing tests**: `TestWatchUsage` (`watch extra` gives 2; `-h` mentions that it never prompts); `TestWatchPrinterWritesOneLinePerEvent`; `TestWatchExitsZeroWhenItsOutputCloses` (a writer returning `syscall.EPIPE`); `TestWatchOnABareDirectory` (as `TestHoardOnABareDirectory` has `hoard`); `TestUsageListsWatch`.
- [ ] **Step 2: Run them to see them fail**: `go test ./cmd/allmyram -run Watch` → FAIL.
- [ ] **Step 3: Implement; write the docs**

`cli.md`: a row in "On the laptop", and a section `allmyram watch` linking to the events section of `hoard-json.md`. It says what the command reads, the backoff, the too-old retry, that it never prompts, that it takes the day-key lock only to refresh the client certificate before each connection, and that it exits only when its output closes or it is interrupted. `CHANGELOG.md` Unreleased: under "The client", `allmyram watch`; under "The sink", `follow`, with the 8-follower limit, and the note that it needs no DuckDB and that older laptops are unaffected.

- [ ] **Step 4: Run `go test ./... && go vet ./... && just docs-build`** → PASS, no warnings.
- [ ] **Step 5: Commit** `allmyram: add watch`

### Task 10: Trial on real machines

**Files:**
- Create: `docs/acceptance/follow-and-watch.md`
- Modify: `docs/superpowers/index.md` (link the page; mark part 3 built)

The machines: `alpha` (the Linux test host, also running the sink `collector`), `bravo` (the desktop runner), `charlie` (the Mac runner). Build the client from this branch into a scratch directory; leave the installed client alone. Record every command, time and result; no real host name goes on the page.

- [ ] **Step 1: New laptop, old sink.** Before the sink is upgraded, run `watch` for 6 minutes. Expect one `disconnected` with "too old", a second attempt after 5 minutes, and a ledger `run` event for a job started meanwhile.
- [ ] **Step 2: STOP. Gavin upgrades the sink on `alpha` to this branch, or gives the go-ahead to.**
- [ ] **Step 3: Old laptop, new sink.** The installed v0.1.2 client's `hoard` and `runs`, and `sink-query runners` from a main build, answer as before.
- [ ] **Step 4: Events.** `watch > events.jsonl`. Check: a snapshot first; a `runner` event about every 30 s for each up runner. A job on `alpha`: its ledger `run` event within 1 s, `running` from the next heartbeat, `ended` from both sides. Record the delays.
- [ ] **Step 5: Idle ten minutes.** With no jobs, read `ps -o time= -p PID` and `top -l 1 -pid PID -stats pid,time,idlew` at the start and after ten minutes. Pass: under 1 s of CPU. Record the wake-ups per second against their expected sources: keepalive every 15 s, runner events every 30 s.
- [ ] **Step 6: A hundred jobs at once.** Use a scratch config directory holding copies of `client.json` and `owner.pub` only, with no private keys. `watch --config` on it prints `disconnected`, which this step does not need; if it asks for more, record what and copy only public files. Append 300 ready-made lines (submit, started and ended for 100 keys) with one shell redirect into its `ledger/` week file. Expect 100 `run` events within 1 s and the CPU time it took. Delete the scratch directory afterwards.
- [ ] **Step 7: STOP. With Gavin's go-ahead, restart the sink under a watching laptop** (`sudo systemctl restart allmyram-sink` on `alpha`). Expect `disconnected` within about 30 s, then `connected` and a snapshot with a new `sink_started`. Unheard runners are null, then `up` with their next heartbeat, or `quiet` at 60 s.
- [ ] **Step 8: Sleep and wake.** Gavin sleeps the laptop for at least 2 minutes. Expect `disconnected` within about 30 s of waking, then `connected` and a snapshot; a job then still shows its ledger event.
- [ ] **Step 9: Touch ID.** Through the whole trial, no prompt comes from `watch`. With Gavin at the laptop, start `allmyram renew-day-key` and leave its prompt up. `watch`, reconnecting meanwhile, prints `disconnected` with the day-key-busy words; after he answers, it reconnects.
- [ ] **Step 10: Write the page; run `just docs-build`; commit** `acceptance: follow and watch on the laptop, three runners and the sink`

## Questions for Gavin

1. **Should the contract live in one package?** I was asked for one package; the plan uses two (follow lines in `sinkquery`, events in `hoard`). One package would make the sink import the laptop's `hoard`, and through it `client`, `runner` and `warden`. Recommendation: two packages, both written in Task 1. The plan proceeds on that.
2. **Is the SSH keepalive every 15 s acceptable for an always-on `watch`?** "An idle `watch` does nothing" binds the ledger loop, and the loop's test holds it to zero wake-ups. But the stream wakes for the client's keepalive, which is also what notices a stream lost in sleep. Recommendation: keep 15 s, as `attach` uses, and decide from the trial's numbers in step 5. A longer interval for `follow` alone would be a one-line change in `client.Follow`.

---

## Pre-flight rulings (2026-12-15)

A scan of the plan before building found the points below. Where one names your task, it overrides your brief.

- **Task 3 (hub): who closes a dropped follower.** `Store.Append`'s path (the hub's `observe`) never closes or writes to a follower's writer; it only does a non-blocking send to the follower's queue and, when the queue is full, marks the follower dropped (a non-blocking signal). The follower's own goroutine (inside `Hub.Serve`) sees the mark, writes nothing more, closes its writer and returns `sinkquery.ErrFellBehind`. The store-never-waits test uses a writer whose `Write` blocks forever AND whose `Close` blocks forever, and asserts `Append` stays bounded.
- **Task 3: the quiet timer's clock.** A runner's `runner_quiet` is due at the latest `received` (the hub's own clock) plus `QuietAfter`. The reading kept for a runner is the one with the greatest heartbeat `time`; any arriving heartbeat, even an older one from a resent backlog, moves the quiet timer, since it shows the runner is alive.
- **Task 5 (picture): what a snapshot does to runs.** After the `snapshot` event, the picture also emits a `run` event for each run the snapshot newly lists as active, and for each run the picture held as `running` or `unknown` that the snapshot no longer lists: that run's event has no `live` and the state the reference gives a run with no ending (`started` for this laptop's own; a run from elsewhere is sent once more with state `ended` and no `end`, so a viewer drops it). The picture also returns the IDs of those vanished runs to its caller. Test: `TestPictureSnapshotSettlesRunsThatVanished`.
- **Task 8 (watch): runs that ended while disconnected.** For the vanished run IDs the picture returns after a snapshot, `watch` asks the sink's `runs` query once (through the `Laptop` seam's `QuerySink`, the IDs in one request, a 10 s budget) and feeds each ending it gets to the picture as if a `run_end` line had arrived, so the usual `run` event is sent and the ending cached. If the query fails (no DuckDB, busy, too old), nothing more happens; the runs stay as the snapshot left them. Test: `TestWatchAsksForEndingsMissedWhileDisconnected` and `TestWatchMissedEndingsQueryFailureIsQuiet`.
- **Task 7 (laptop follows): no dependence on Task 6.** Its tests that serve a real `Hub` over an sshsrv session wrap the session's `Stdout` in a writer with a no-op `Close`; do not use or add `Session.Close` (Task 6 owns internal/sshsrv).
- **Task 5: `healthOf`** also takes the sink's host certificate (a `Cert`), since `Health.Sink.HostCert` needs it. `fillFigures` becomes a free function taking `now` (it was a method on `runsQuery`); update its caller in runs.go.
- **Task 5: a snapshot-made `Health.Time`** is the laptop's clock when the snapshot arrived.
- **Tasks 5 and 8: a ledger line seen twice** (once in the starting read, once from the tail) changes nothing and sends no second event. Test in Task 5: `TestPictureRepeatedLedgerLineChangesNothing`. The starting read covers the last 8 days.
- **Task 8: no sink.** `owner`'s "the laptop has no sink" error is matched by its text, as `QuerySink`'s is today; do not test `errors.Is(err, hoard.ErrNoSink)` on it.
- **Task 8 tests** set `fakeLaptop.follow` directly with their own closures when they need a follow that fails or records attempts; `fake_test.go` is not edited after Task 1. A helper that counts open file descriptors goes in the task's own test file.
- **Task 2 (spikes):** reproduce the steps of the ledger's compression with renameio; do not import the unexported `compressWeek`.
- **All tasks: the commit trailer** names the model that did the work, whatever the plan's Global Constraints line says.
### Added after Task 1 (2026-12-15)

- **A run's identity for a viewer** is its `key` when it has one (every run this laptop sent has one from the start, before any `run_id`), else its `run_id` (a run from elsewhere). The picture (Task 5) holds runs by that identity and, when a sink line names a `run_id` the ledger knows, uses the ledger run's `key`. A `no_reply` run therefore has an identity and is replaced in place when its `run_id` arrives.
- **Task 3 (hub): a run that has ended is not listed.** When a `run_end` arrives, the hub removes that run from the runner's kept reading, and for 120 seconds ignores it in any heartbeat that still lists it (metrics and logs travel in separate batches, so a heartbeat written before the end can arrive after it). The snapshot's `active_runs` is thus what the `active` query would give. Test: `TestHubDropsARunThatEndedFromLaterHeartbeats`.
- **Task 5 (picture): the same on the laptop.** A heartbeat or snapshot that lists a run the picture knows has ended does not bring it back. A run listed by a runner the snapshot shows `lost` gets its `run` event in state `unknown`.
- **Tasks 5 and 8: which runs are asked about after a snapshot.** Every run of this laptop's from the last 8 days that the picture holds without an ending (`started`, `running` or `unknown`) and that the snapshot does not list as active, including one that was never seen running. Task 8 asks in batches of at most 500 IDs (`sinkquery`'s limit), one request after another.
