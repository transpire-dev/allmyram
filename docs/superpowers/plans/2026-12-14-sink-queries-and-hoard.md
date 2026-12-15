# Sink queries, `runs` with the sink's figures, and `allmyram hoard` Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The sink answers five named queries over its SSH server by running DuckDB on its own files, and the laptop uses them: `allmyram runs` gains the sink's figures and live state, and `allmyram hoard` prints the health of every runner, the sink and the laptop's keys.

**Architecture:** A leaf package, `internal/sinkquery`, is the contract between the two machines: query names, argument rules, limits and row types. On the sink, `sink.Querier` runs the DuckDB CLI with the embedded `sink.sql` and a `query` command on the SSH server serves it under a time limit and a concurrency cap. On the laptop, `owner.Laptop.QuerySink` sends one query, and a new package, `internal/hoard`, holds the JSON types and all the logic behind `runs` and `hoard` (the ledger join, the filters, the runner states), so the CLI only parses flags and prints, and part 4's HTTP server will call the same two methods.

**Tech Stack:** Go 1.27. The DuckDB CLI 2.0.1 on the sink host, run as a child process (it is not a Go dependency; the Go bindings need cgo, ruled out on #pxvd). No new Go module: `encoding/json`, `os/exec`, `embed`, and what `go.mod` already has.

**Spec:** `docs/superpowers/specs/2026-12-14-hoard-app-design.md`, part 2 ("The sink answers questions") only. Read the whole document: its goals, anti-goals and constraints bind every task, and parts 3 to 5 are what these types must leave room for.

**Built on:** `wip/hoard-app-design` at `bf55e11`, which already holds part 1's final fix wave (`.superpowers/sdd/2026-12-14-ledger-and-runs/final-fix-brief.md`, items 1 to 9). This plan relies on that wave for: `ledger.Usage` and its nested types (item 6), `ledger.ReasonRefused` and keyless refused ends (item 2), `Submit.Service` and `Submit.ComposeFiles` (item 3), line times in UTC (item 4), `Read` returning `unread` file names, and `runs` re-reading every week when a listed run has no submit (item 1; Task 6 moves that logic). If any of those is reverted, stop and re-plan the task that names it.

## Global Constraints

- Named queries only. No SQL, and no text that becomes SQL, ever crosses from the laptop to the sink (decided on #pxvd: DuckDB can read and write files as the sink's user).
- The sink never learns what a job was. The laptop sends run IDs and numbers only.
- The sink's data is read where it lies. Nothing is copied to the laptop but answers.
- Degrade, don't refuse: no sink, no DuckDB, an older sink, an expired day key or an unreadable ledger each remove part of the picture and say why. None fails `runs` or `hoard`, and none can touch a job.
- No second always-on process on the sink. DuckDB runs only while a query is being answered.
- `query` is an addition. An older sink answers it with `unknown command` (exit status 127); the laptop treats that as "this sink cannot answer". No minor version bump.
- Runner states are exactly `up`, `quiet` (no heartbeat for more than two intervals; the interval is 30 seconds) and `lost` (quiet with a run in flight).
- Everything `runs` and `hoard` compute is in their `--json` output. Nothing is computed only for the table, and nothing a JSON reader needs goes only to stderr.
- Gavin's real host names, addresses and tailnet name never appear in code, tests, docs or recorded output. Use `alpha`, `bravo`, `charlie`, `delta`, `zulu`, `collector` and `yankee` (sinks) and `example.org`; call the machine "the Linux test host".
- No implementer installs anything on the sink host or uses sudo there. Task 9 says what Gavin does first and stops for him.
- Do not harden against two faults stacked together (a query that fails while the ledger is also unwritable, and the like). One fault degrades cleanly; that is the bar.
- Tests that need DuckDB find it with `sinktest.DuckDB(t)` (Task 2's `internal/sink/sinktest`, which registers the test flag `-duckdb`): the flag's value, else `duckdb` on the PATH, else a skip with a reason. On the laptop they must PASS, not SKIP. They read DuckDB's stdout only (with `AI_AGENT` set it prints a banner on stderr).
- Test first. Commit subjects are `subsystem: imperative summary`, never Conventional Commits. Every commit ends with `Co-Authored-By: Claude Fable 5.2 <noreply@anthropic.com>`. Push the work branch after each commit; never push main. After each commit read its review (`roborev job wait HEAD`) and fix or answer it before the next task.
- New Go files carry the license header (`just license-add`).

## Review Focus

1. **A sink that accepts the connection and then says nothing** (the host is up, the service is hung, or the tunnel is half-open): `runs` and `hoard` print what the laptop knows within 10 seconds and say the sink did not answer. Tests in Task 4 (`TestQueryDeadSink`) and Task 6 (`TestRunsStopsAskingWhenTheBudgetEnds`).
2. **The day key has expired and nobody is at the laptop** (an agent runs `runs` overnight): no Touch ID prompt appears; the sink's part is left out with a reason that names `allmyram renew-day-key`. Test in Task 4 (`TestQuerySinkNeverAsksTheAgent`).
3. **A query arrives while the sink is appending** (the last line of the current hour's file is half written), or a file holds a garbage line: the query answers from the whole lines. Test in Task 2 (`TestQueryTornLastLine`).
4. **The same record stored twice** (a runner re-sends a spill file after a restart, which `docs/reference/linux-runner.md` says can happen): one run end and one output frame come back, not two. Tests in Task 2 (`TestQueryRuns`, `TestQueryOutputBinaryAndDuplicate`).
5. **A sink with no telemetry yet, or metrics and no logs** (just joined; a quiet hour): every query answers with the rows it has, possibly none, and never with DuckDB's "No files found". Tests in Task 2 (`TestQueryNoFiles`, `TestQueryOnlyMetrics`).

## Decisions the design left to the builder

Each is binding on the tasks below. The ones marked **(Gavin)** are also listed under "Questions for Gavin" because they add to or bend the design.

| # | Decision | Why |
|---|---|---|
| D1 | The API's types and logic live in `internal/hoard`; the sink's wire rows live in `internal/sinkquery`. `ledger.Run` stays in `internal/ledger` and is embedded in `hoard.Run`. The since/repo/runner/state filter and the all-weeks re-read move out of `cmd/allmyram/runs.go` into `hoard.Runs`. | `ledger` must not import the API. Embedding keeps every field `runs --json` prints today under the same name. One package for logic is what lets `serve` (part 4) answer without duplicating the CLI. |
| D2 | **(Gavin)** `runs --json` prints one JSON object, `{"runs": [...], "ledger": {...}, "sink": {...}}`, not one object per line. | A list that is partial (skipped ledger lines, a sink that did not answer) must say so in the JSON; today that reaches only stderr. It is the same document `GET /v1/runs` will serve. `runs` is unreleased, so nothing breaks. |
| D3 | Arguments reach DuckDB as environment variables that a fixed prelude reads into SQL variables (`getenv`, then `set variable`), after Go has validated them. File names and settings in the prelude come from the sink's own flags and directory listing. | Nothing from the laptop is ever SQL text, validated or not. Checked on DuckDB 2.0.1: a value holding `'); select …` arrives as a string. |
| D4 | `deploy/linux/sink.sql` is the one file. A new `deploy/sinksql.go` embeds it as `deploy.SinkSQL`; the sink feeds it to DuckDB on stdin. Used by hand (`duckdb -init sink.sql`) it defaults to every file in the data directory, as today. | `go:embed` reaches only files below its package, and `deploy` already embeds `deploy/linux/`. No copy, no generation step. |
| D5 | DuckDB runs in memory with `-no-init -bail -jsonlines`, SQL on stdin, an environment of only the query's own variables, and this prelude order: read the arguments, `memory_limit`, `threads`, `temp_directory = ''`, `allowed_directories = [the data directory]`, `allowed_paths = ['/dev/null']`, `enable_external_access = false`, `lock_configuration = true`. | Defence in depth around fixed SQL: no spill to disk, no file outside the data directory, no extension download, no rc file. The order matters: `getenv` and `temp_directory` are refused once external access is off (checked). |
| D6 | **(Gavin)** Every query reads a look-back window of hourly files, chosen in Go from the directory listing: `runners` and `active` 7 days; `usage` its own hours; `runs` and `output` an optional hours hint from the laptop, else everything kept. A kind with no file in the window is read from `/dev/null`. | The store has no index, so cost is bytes scanned; reading 30 days of output to find three heartbeats is what would break any time limit. The window also removes DuckDB's "No files found" error. Consequence: a runner silent for more than 7 days has no last-heartbeat time. |
| D7 | Starting limits, in `internal/sink` and `internal/sinkquery`: 20 s per query including any wait for a slot; DuckDB `memory_limit` 256 MiB and 2 threads; 500 run IDs per `runs` query; 8,760 hours at most; 256 KiB of job output per `output` answer; 4 MiB per answer. Task 9 measures them on real data. | Small enough that the sink host does not notice; large enough for a day of runs. The design says the builder picks from measurements, so these are where measuring starts. |
| D8 | **(Gavin)** One query at a time per connection (the design), and also at most 2 at once across the sink. A query that cannot get a slot within the time limit fails with `the sink is busy`. | Each laptop command opens its own SSH connection, so the per-connection rule alone bounds nothing when ten agents run `allmyram runs` together. Two DuckDB processes of 256 MiB is the ceiling. |
| D9 | **(Gavin)** `output` takes two offsets, `STDOUT_OFFSET STDERR_OFFSET`, as the runner's `attach` does, not one. | A frame's offset counts bytes within its own stream (`crilog.Frame`), so one number cannot say where a reader is. With two, a page cut anywhere in time order resumes exactly. |
| D10 | Ages are computed on the sink (`age_seconds`, by the sink's clock at the moment it answers) and the laptop decides `up`/`quiet` from that number, never from its own clock. | The laptop's clock is the one most likely to be off or asleep. |
| D11 | **(Gavin)** `runs`, `hoard` and `sink-query` never prompt. They re-sign the client certificate from the current day key when needed and, if the day key has expired, leave the sink out with a reason. They pass no `SignHost`, so they never renew the sink's host certificate either. | They are read-only and will be run by agents and, later, by `serve` in the background. `info` already promises it never prompts. |
| D12 | **(Gavin)** A new laptop command, `allmyram sink-query NAME [ARG...]`, prints a query's rows as the sink sent them. | The design gives `usage` and `output` no CLI consumer, and the rule is that nothing is reachable only from the app. It is also the tool Task 9 measures with. |
| D13 | `runs` asks the sink by default and takes `--no-sink` to read the ledger alone. With no sink configured it says nothing on stderr; the JSON still says the sink was not asked. | Part 1 documented `runs` as needing no connection; agents and tests keep a way to get that. |
| D14 | `runs` asks about every listed run that has a run ID and no cached sink ending, in batches of 500, then asks `active` once, all inside one 10 s budget. Each answer is cached as an `ended` line with `"from": "sink"`, its time the sink's `finished`. Where a client ending and a sink ending both exist, `ledger.Runs` shows the sink's reason, exit code and usage figures and keeps the client's `state`, `detail` and largest directories. | The sink's answer for a finished run never changes, so each run is asked about until answered and never again. The merge is the design's "the sink's figures are shown", without losing the only copy of why a start failed. |
| D15 | A run is `running` when `active` lists it and its heartbeat is fresh, and `unknown` when its runner is quiet. An active run in no ledger week is listed with `"elsewhere": true`; one in an older ledger week is this laptop's and is simply outside `--since`. | The design's "unknown since 14:02, not running", made a state so that `--state` and part 3 can use it. |
| D16 | The sink's unit and the installer are not changed. `--duckdb` defaults to `duckdb` on the sink's PATH, and systemd's PATH for services includes `/usr/local/bin`, so the set-up step is one binary at `/usr/local/bin/duckdb`. The sink logs a warning at start when it finds none, and looks again on every query. | No flag to render, nothing to migrate, and installing DuckDB later needs no restart. Task 9 confirms the PATH claim on the real unit. |
| D17 | An older sink is detected by the command's exit status, 127, which `sshsrv` gives only to an unknown command; the laptop wraps it as `sinkquery.ErrUnsupported` (defined in Task 1 so that `hoard` and its tests need nothing from Task 4). A sink without DuckDB exits 1 with one line, which the laptop shows as the reason. | The status is already part of `sshsrv`'s behaviour and of `client.refusalError`; no text matching. |
| D18 | Row decoding ignores fields it does not know, and SQL casts every column to a concrete type and formats times as RFC 3339 UTC. | A newer sink can add a column without breaking an older laptop. DuckDB prints a `sum()` as a JSON string and a timestamp with a space unless told otherwise (checked). |
| D19 | `hoard` lists the runners in `client.json`. A runner the sink has data for and the laptop does not list is left out. Its exit status is 0 whenever it printed. | The laptop is the authority on what the hoard is. An overall "needs attention / wrong" verdict is part 5's, and is an additive field then. |

## File Structure

| File | Responsibility | Task |
|---|---|---|
| `internal/sinkquery/sinkquery.go` (new) | query names, limits, `Request` with its parsing and validation, row types, `Decode`, `ErrUnsupported` | 1 |
| `internal/hoard/hoard.go` (new) | `Hoard`, the `Laptop` interface it reads through, `SinkStatus` and `sinkStatus`, `QuietAfter`, `SinkBudget` | 1 |
| `internal/hoard/fake_test.go` (new) | `fakeLaptop`, the one fake `Laptop` every `hoard` test uses | 1 |
| `internal/runner/runner.go` | export `DefaultHeartbeatInterval` | 1 |
| `deploy/linux/sink.sql`, `deploy/sinksql.go` (new) | the views and `api_*` macros; the embedded copy | 2 |
| `internal/sink/query.go` (new) | `Querier`: file windows, the prelude, running DuckDB | 2 |
| `internal/sink/sinktest/sinktest.go` (new) | `DuckDB(t)` and the `-duckdb` test flag, for the tests of every package | 2 |
| `cmd/allmyram/sink.go`, `internal/sshsrv/server.go`, `internal/sshsrv/trust.go` | the `query` command, `--duckdb`, the two concurrency rules | 3 |
| `docs/reference/sink-queries.md` (new), `docs/how-to/collect-telemetry-with-a-sink.md`, `docs/reference/linux-runner.md`, `zensical.toml` | the sink's side of the docs | 3 |
| `internal/client/sink.go`, `internal/owner/sink.go`, `internal/owner/laptop.go`, `internal/owner/manage_test.go`, `internal/hoard/open.go` (new) | `Client.Query`, `Laptop.QuerySink`, `Laptop.RefreshClientCert`, the rig's sink, `hoard.Open` | 4 |
| `internal/ledger/ledger.go`, `internal/ledger/runs.go`, `internal/client/client.go` | `FromSink`, `End.Sink`, the merge in `Runs` | 5 |
| `internal/hoard/runs.go` (new) | `Run`, `RunList`, `RunsFilter`, `(*Hoard).Runs` | 6 |
| `internal/hoard/health.go` (new) | `Health` and its parts, `(*Hoard).Health` | 7 |
| `cmd/allmyram/runs.go`, `cmd/allmyram/hoard.go` (new), `cmd/allmyram/main.go`, `internal/client/client.go`, `internal/client/usage.go`, `docs/reference/cli.md`, `docs/reference/hoard-json.md` (new), `docs/how-to/collect-telemetry-with-a-sink.md`, `zensical.toml`, `CHANGELOG.md` | the three commands, `client.FormatBytes`, and the laptop's side of the docs | 8 |
| `docs/acceptance/sink-queries-and-hoard.md` (new), `docs/superpowers/index.md` | the trial on real machines | 9 |

## What can run in parallel

Each task is built in its own worktree on a branch off `wip/hoard-app-design` (`wip/hoard-p2-t1` and so on) and merged back, as part 1's were. A task starts once the tasks it depends on are merged.

| Wave | Tasks | Depends on | Files it alone edits in its wave |
|---|---|---|---|
| 1 | 1 | nothing | `internal/sinkquery/`, `internal/hoard/hoard*.go`, `internal/hoard/fake_test.go`, `internal/runner/runner.go` |
| 2 | 2 | 1 | `deploy/linux/sink.sql`, `deploy/sinksql.go`, `internal/sink/query*.go`, `internal/sink/sinktest/` |
| 2 | 4 | 1 | `internal/client/sink*.go`, `internal/owner/sink*.go`, `internal/owner/laptop*.go`, `internal/owner/manage_test.go`, `internal/hoard/open.go` |
| 2 | 5 | nothing | `internal/ledger/`, `internal/client/client.go` (two string literals) |
| 2 | 7 | 1 | `internal/hoard/health*.go` |
| 3 | 3 | 2 | `cmd/allmyram/sink*.go`, `internal/sshsrv/`, the sink docs, `zensical.toml` |
| 3 | 6 | 1, 4, 5 | `internal/hoard/runs*.go` |
| 4 | 8 | 3, 4, 6, 7 | `cmd/allmyram/runs*.go`, `cmd/allmyram/hoard*.go`, `cmd/allmyram/main.go`, `internal/client/client.go` and `usage.go` (`FormatBytes`), the laptop docs, the sink how-to's `sink-query` check, `zensical.toml`, `CHANGELOG.md` |
| 5 | 9 | 8 | `docs/acceptance/`, `docs/superpowers/index.md` |

Four people can work in wave 2 and two in wave 3. No file is edited by two tasks of one wave. Tasks 4 and 5 both touch package `internal/client` but different files. Tasks 4 and 7 both add a file to package `internal/hoard` (`open.go`, `health.go`) and edit none of Task 1's. Tasks 6 and 7 only read `hoard.go` and `fake_test.go` and test against Task 1's `fakeLaptop`; the error an older sink gives is Task 1's `sinkquery.ErrUnsupported`. That is why Task 7 does not wait for Task 4. Task 6 lists Task 4 as a dependency only because wave 3 follows it anyway. `zensical.toml` is edited by Task 3 and then by Task 8, never at the same time. No single test runs the whole chain from `allmyram hoard` to DuckDB, because the laptop's rig lives in `internal/owner` and the `query` command in `cmd/allmyram`; the chain is covered in three overlapping pieces (Tasks 3, 4 and 6/7) and end to end by Task 9.

---

### Task 1: The contract: query names, rows and the laptop's seam

**Files:**
- Create: `internal/sinkquery/sinkquery.go`, `internal/hoard/hoard.go` (the package's skeleton: the seam, `SinkStatus` and the one function that fills it)
- Modify: `internal/runner/runner.go` (rename `defaultHeartbeatInterval` to `DefaultHeartbeatInterval`, with a comment that `hoard.QuietAfter` depends on it)
- Test: `internal/sinkquery/sinkquery_test.go`, `internal/hoard/hoard_test.go`, `internal/hoard/fake_test.go` (the fake `Laptop` that Tasks 6 and 7 use as it is)

**Interfaces:**
- Consumes: `laptopdir.Dir`, `owner.Info`, `runner.DefaultHeartbeatInterval`.
- Produces:

```go
package sinkquery

const (
	Runners = "runners"
	Runs    = "runs"
	Active  = "active"
	Usage   = "usage"
	Output  = "output"
)

const (
	MaxRunIDs      = 500       // in one runs query
	MaxHours       = 8760
	MaxOutputBytes = 256 << 10 // of job output in one output answer
	MaxAnswerBytes = 4 << 20   // of any answer
)

// Request is one query. The wire form is the words of Args after "query",
// with Stdin on standard input:
//
//	runners
//	active
//	runs [HOURS]                                       run IDs on stdin, one per line
//	usage HOURS
//	output RUN [STDOUT_OFFSET STDERR_OFFSET [HOURS]]
type Request struct {
	Name   string
	RunIDs []string // runs: the runs asked about; output: the one run
	// Hours is usage's window. For runs and output it is how far back the
	// sink reads, 0 meaning everything it keeps.
	Hours                      int
	StdoutOffset, StderrOffset int64 // output
}

func ValidRunID(s string) bool                              // ^r-[0-9a-f]{16}$, as job.NewRunID makes them
func Parse(args []string, stdin io.Reader) (Request, error) // the sink's side; reads stdin only for runs
func (r Request) Validate() error                           // every rule Parse enforces
func (r Request) Args() []string                            // the laptop's side
func (r Request) Stdin() []byte                             // run IDs, one per line, for runs; else nil
func Decode[T any](rows []byte) ([]T, error)                // JSON lines; unknown fields are ignored

// ErrUnsupported means the sink is older than its query command: it
// answered `query` with exit status 127. The laptop's client wraps it.
var ErrUnsupported = errors.New("the sink is too old to answer queries; upgrade it")

type Runner struct {
	Runner             string    `json:"runner"`
	LastHeartbeat      time.Time `json:"last_heartbeat"`
	AgeSeconds         float64   `json:"age_seconds"` // by the sink's clock when it answered
	UptimeSeconds      float64   `json:"uptime_seconds"`
	HoardableBytes     *int64    `json:"hoardable_bytes"` // null when no heartbeat in the window read the host
	IdleCores          *float64  `json:"idle_cores"`
	MemoryPressureSome *float64  `json:"memory_pressure_some"`
	CPUPressureSome    *float64  `json:"cpu_pressure_some"`
}

type RunEnd struct {
	Runner             string    `json:"runner"`
	RunID              string    `json:"run_id"`
	Reason             string    `json:"reason"`
	ExitCode           int       `json:"exit_code"`
	Created            time.Time `json:"created"`
	Finished           time.Time `json:"finished"`
	MemoryPeakBytes    int64     `json:"memory_peak_bytes"`
	MemoryLimitBytes   int64     `json:"memory_limit_bytes"`
	UsedGiBMinutes     float64   `json:"used_gib_minutes"` // 0 means unknown, as sink.sql says
	ReservedGiBMinutes float64   `json:"reserved_gib_minutes"`
	CoreMinutes        float64   `json:"core_minutes"`
	TmpPeakBytes       *int64    `json:"tmp_peak_bytes"` // null when no probe measured it
	OverlayPeakBytes   *int64    `json:"overlay_peak_bytes"`
}

type ActiveRun struct {
	Runner      string    `json:"runner"`
	RunID       string    `json:"run_id"`
	Seen        time.Time `json:"seen"` // the runner's latest heartbeat, which listed it
	AgeSeconds  float64   `json:"age_seconds"`
	MemoryBytes int64     `json:"memory_bytes"`
	CPUSeconds  float64   `json:"cpu_seconds"`
}

type UsageRow struct {
	Runner           string   `json:"runner"`
	Jobs             int64    `json:"jobs"`
	HoardableGiBHours *float64 `json:"hoardable_gib_hours"` // null with no heartbeat in the window
	UsedGiBHours     float64  `json:"used_gib_hours"`
	ReservedGiBHours float64  `json:"reserved_gib_hours"`
	UsedOfHoardable  *float64 `json:"used_of_hoardable"`
	IdleCoreHours    *float64 `json:"idle_core_hours"`
	UsedCoreHours    float64  `json:"used_core_hours"`
	UsedOfIdleCPU    *float64 `json:"used_of_idle_cpu"`
}

type OutputFrame struct {
	Stream string    `json:"stream"` // "stdout" or "stderr"
	Offset int64     `json:"offset"` // bytes of this stream before the frame
	Bytes  int64     `json:"bytes"`  // the frame's length as the job wrote it; the next offset is Offset+Bytes
	Time   time.Time `json:"time"`
	Text   string    `json:"text"`   // as sink.sql's job_output gives it
	Binary bool      `json:"binary"` // the frame was not UTF-8; Text is an escaped rendering
	More   bool      `json:"more"`   // the same on every row: frames remain past this answer
}
```

```go
package hoard

// QuietAfter is how long without a heartbeat makes a runner quiet: more than
// two intervals.
const QuietAfter = 2 * runner.DefaultHeartbeatInterval

// SinkBudget is all the time Runs and Health give the sink, connecting included.
const SinkBudget = 10 * time.Second

// Laptop is what a Hoard reads the laptop's keys and reaches the sink
// through. *owner.Laptop is the real one (QuerySink arrives with Task 4).
type Laptop interface {
	CurrentSink() (string, error) // "" when the laptop has no sink
	QuerySink(ctx context.Context, req sinkquery.Request) ([]byte, error)
	Info(ctx context.Context) (owner.Info, error)
}

type Hoard struct{ /* dir laptopdir.Dir; laptop Laptop; now func() time.Time; budget time.Duration */ }

func New(dir laptopdir.Dir, laptop Laptop) *Hoard

// SinkStatus says whether the sink's part of an answer is there.
type SinkStatus struct {
	Name string `json:"name,omitempty"` // "" when the laptop has no sink
	// Asked is false when nothing was tried: the caller said not to, or the
	// laptop has no sink. A reader warns only when Asked and not Answered.
	Asked    bool   `json:"asked"`
	Answered bool   `json:"answered"`
	Error    string `json:"error,omitempty"` // why not, in words; set whenever Answered is false
}

// SinkQuery sends one query to the laptop's sink. With no sink it returns ErrNoSink.
func (h *Hoard) SinkQuery(ctx context.Context, req sinkquery.Request) ([]byte, error)

var ErrNoSink = errors.New("the laptop has no sink")

// sinkStatus is the one place a SinkStatus is filled from how a caller's
// queries ended: err is nil when every one answered, else the first failure
// (a caller may wrap it to add words, such as how many runs were left
// unasked). ErrNoSink gives Asked false; context.DeadlineExceeded gives
// "the sink did not answer within 10s" (h.budget); any other error, a failed
// CurrentSink included, gives Asked true and its text.
func (h *Hoard) sinkStatus(name string, err error) SinkStatus
```

```go
// fake_test.go, package hoard: the one fake Laptop of the package's tests.
type fakeLaptop struct {
	sink    string // CurrentSink's answer
	sinkErr error
	info    owner.Info
	infoErr error
	// answer answers each query; nil answers every query with no rows.
	answer func(ctx context.Context, req sinkquery.Request) ([]byte, error)

	mu    sync.Mutex
	asked []sinkquery.Request // every request QuerySink was given, in order
}

func (f *fakeLaptop) requests() []sinkquery.Request

// newTestHoard is a Hoard over f and a laptop directory in t.TempDir()
// (mode 0700; tests reach it as h.dir), with the clock fixed at now and
// budget SinkBudget. Tests set h.budget to shorten it.
func newTestHoard(t *testing.T, f *fakeLaptop, now time.Time) *Hoard
```

- [ ] **Step 1: Write the failing tests.**

  In `internal/sinkquery/sinkquery_test.go`:
  - `TestParse`: a table of accepted forms and the `Request` each gives: `runners`; `active`; `runs` with stdin `r-0000000000000001\n\nr-0000000000000002\nr-0000000000000001\n` (two IDs, the blank line ignored, the repeated ID kept once); `runs 48`; `usage 24`; `output r-0000000000000001`; `output r-0000000000000001 10 20`; `output r-0000000000000001 10 20 48`. `runs` with empty stdin is accepted with `RunIDs` nil.
  - `TestParseRefuses`: each of these returns an error whose text starts `query: ` and is one line: no arguments; `nope`; `runners x`; `usage`; `usage abc`; `usage 0`; `usage 8761`; `usage 24 x`; `runs -1`; `runs` with stdin `r-123\n`; `runs` with stdin `r-0000000000000001'; select 1\n`; `runs` with 501 IDs; `output`; `output R-0000000000000001`; `output r-0000000000000001 5` (one offset); `output r-0000000000000001 -1 0`.
  - `TestParseReadsNoMoreThanItNeeds`: `runs` with a 10 MiB stdin of valid IDs returns the too-many-IDs error having read less than 64 KiB (a counting reader); `runners` reads nothing from stdin.
  - `TestArgsAndStdinRoundTrip`: for every accepted `Request` above, `Parse(r.Args(), bytes.NewReader(r.Stdin()))` equals `r`.
  - `TestValidateMatchesParse`: a `Request` built by hand with a bad run ID, 501 IDs, a negative offset, an unknown name or hours of 9000 fails `Validate`.
  - `TestDecode`: two lines decode to two `RunEnd`s, a line with an extra field `"new_column": 1` decodes, a `null` `tmp_peak_bytes` is a nil pointer, a time `2026-12-14T22:02:00.123456Z` is that instant, an empty answer gives no rows and no error, and `not json` is an error.

  In `internal/hoard/hoard_test.go`:
  - `TestQuietAfterIsTwoIntervals`: `QuietAfter == 60*time.Second`.
  - `TestSinkQueryWithoutASink`: a fake `Laptop` whose `CurrentSink` returns `""`: `SinkQuery` returns `ErrNoSink` and `QuerySink` was not called.
  - `TestSinkQueryValidatesFirst`: a `Request` with a bad run ID returns an error and `QuerySink` was not called.
  - `TestSinkStatus`: nil gives `{Name: "collector", Asked: true, Answered: true}`; `ErrNoSink` gives `{Asked: false, Answered: false, Error: "the laptop has no sink"}` and no name; `context.DeadlineExceeded`, also wrapped, gives `Asked` true and an error that says the sink did not answer within the budget; `fmt.Errorf("%w; 100 runs were not asked about", sinkquery.ErrUnsupported)` gives `Asked` true and that whole text.

  `fake_test.go` holds `fakeLaptop` and `newTestHoard` only; the two `TestSinkQuery…` tests use them. Tasks 6 and 7 use the fake as it is and do not edit this file.

- [ ] **Step 2: Run them and see them fail**

  Run: `go test ./internal/sinkquery/ ./internal/hoard/`
  Expected: FAIL, neither package builds.

- [ ] **Step 3: Implement `sinkquery.go` and `hoard.go`** to the interfaces above. `Parse` reads stdin through an `io.LimitReader` of `MaxRunIDs*20 + 1024` bytes plus one, so a flood is refused, not read. Offsets are `int64`, hours `1..MaxHours`. In `runner.go` only the constant's name changes.

- [ ] **Step 4: Run the tests**

  Run: `go test -race ./internal/sinkquery/ ./internal/hoard/ ./internal/runner/`
  Expected: PASS.

- [ ] **Step 5: Commit**

  ```bash
  just license-add && git add internal/sinkquery internal/hoard internal/runner/runner.go
  git commit -m "sinkquery: name the sink's queries, their arguments and their rows"
  ```

---

### Task 2: `sink.sql` answers the five queries, and the sink runs it

**Files:**
- Modify: `deploy/linux/sink.sql`
- Create: `deploy/sinksql.go`, `internal/sink/query.go`, `internal/sink/sinktest/sinktest.go`
- Test: `internal/sink/query_test.go`

**Interfaces:**
- Consumes: Task 1's `sinkquery.Request`, `Validate`, the row types (their JSON tags are the column names and types the SQL must produce), `MaxOutputBytes`, `MaxAnswerBytes`; `telemetry.HeartbeatMetrics`, `RunEndLog`, `JobOutputLog` and `sink.OpenStore(...).Append` to write test data the way a runner and the sink do.
- Produces:

```go
package deploy

// SinkSQL is deploy/linux/sink.sql: the views and queries the sink runs
// DuckDB with, and the file an operator reads the data with by hand.
//
//go:embed linux/sink.sql
var SinkSQL string
```

```go
// Package sinktest finds the DuckDB CLI for tests. It is an ordinary
// package so that the tests of internal/sink and cmd/allmyram share it.
package sinktest

// The test flag -duckdb, registered when a test binary imports this package.
var duckDBFlag = flag.String("duckdb", "", "the DuckDB CLI the tests run; default duckdb on the PATH")

// DuckDB is -duckdb's value, else duckdb found on the PATH; else it skips t
// with the reason.
func DuckDB(t testing.TB) string
```

```go
package sink

const (
	QueryTimeLimit       = 20 * time.Second // a query's whole life on the sink, waiting included
	QueryMemoryMiB       = 256              // DuckDB's memory_limit
	QueryThreads         = 2
	MaxConcurrentQueries = 2
)

// ErrNoDuckDB means the DuckDB CLI could not be found or run.
var ErrNoDuckDB = errors.New("DuckDB is not installed where the sink can run it")

// Querier answers named queries by running the DuckDB CLI over the
// telemetry files, with deploy.SinkSQL.
type Querier struct {
	Dir    string           // the telemetry directory
	DuckDB string           // a path, or a name to find on the PATH; "" means "duckdb"
	Now    func() time.Time // nil means time.Now
}

// Run answers req with JSON lines. It obeys ctx: when ctx ends, DuckDB is
// killed and ctx's error returned. A missing DuckDB wraps ErrNoDuckDB.
func (q *Querier) Run(ctx context.Context, req sinkquery.Request) ([]byte, error)

// CheckDuckDB reports whether the DuckDB CLI can be found; its error wraps ErrNoDuckDB.
func (q *Querier) CheckDuckDB() error
```

  In `sink.sql`, new or changed:

  - The views read `getvariable('metrics_files')` and `getvariable('logs_files')`, lists that default to `[sink_dir || '/metrics-*.jsonl']` and `[sink_dir || '/logs-*.jsonl']` when unset, and pass `ignore_errors = true` to `read_json`.
  - `job_output` gains `bytes` (the frame's length as the job wrote it) and `binary`.
  - View `active`: the runs with an `allmyram.run.memory` point in each runner's latest heartbeat and no row in `run_ends`, with the heartbeat's time and the run's memory and CPU readings.
  - Table macros `api_runners()`, `api_active()`, `api_runs(ids)`, `api_usage(hours)` and `api_output(run, stdout_offset, stderr_offset, max_bytes)`, each selecting exactly the columns of its Task 1 row type, every column cast to a concrete type, every time as `strftime(timezone('UTC', t), '%Y-%m-%dT%H:%M:%S.%fZ')`. `api_runs` and `api_output` return one row for a record stored twice. `api_output` returns frames at or past each stream's offset in time order, cut where their `bytes` would pass `max_bytes` but never to fewer than one frame.
  - The header comment gains `from active;` and one line saying the `api_*` macros are what `allmyram sink` serves.

  The existing `runners`, `jobs(hours)`, `usage(hours)` and other views keep their columns.

- [ ] **Step 1: Write the failing tests** in `internal/sink/query_test.go`. Every test that runs DuckDB gets its path from `sinktest.DuckDB(t)`, written first. A helper writes telemetry into `t.TempDir()` through a real `Store` whose clock the test sets, with records from the `telemetry` builders. Rows are decoded with `sinkquery.Decode`. Use the run IDs `r-0000000000000001` and up.

  - `TestQueryRunners`: `alpha` with a heartbeat 10 s ago (hoardable 40 GiB, uptime 1 h) and an older one (hoardable 10 GiB); `bravo` with one 5 min ago. Two rows, `alpha` first. `alpha`: `last_heartbeat` equals the newer heartbeat's time to the microsecond, `5 < age_seconds < 60`, `hoardable_bytes == 40<<30`, `uptime_seconds == 3600`. `bravo`: `290 < age_seconds < 400`.
  - `TestQueryRunnersWithoutAHostReading`: a runner whose only heartbeat has `NoHost`: one row, `hoardable_bytes` nil, `uptime_seconds` set.
  - `TestQueryActive`: `alpha`'s latest heartbeat lists runs 1 and 2; an earlier one listed run 3; a run end exists for run 2. One row: run 1, with the latest heartbeat's memory and CPU readings and `seen` equal to its time.
  - `TestQueryRuns`: run ends for runs 1 (with `Discarded` peaks), 2 (without) and 3; run 1's end stored twice. Asking for 1, 2 and `r-00000000000000ff` gives two rows; run 1's row has every field of the `telemetry.RunEnd` written (reason, exit code, `created`, `finished`, peaks, the three minute figures), run 2's `tmp_peak_bytes` is nil.
  - `TestQueryRunsWithNoIDs`: a `runs` request with no IDs answers with no rows and never starts DuckDB (`DuckDB` set to a path that does not exist).
  - `TestQueryUsage`: in the last hour `alpha` has two heartbeats of 60 hoardable GiB-minutes and 30 idle core-minutes each, and one run end of 30 used GiB-minutes, 60 reserved, 15 core-minutes. `usage 1` gives `jobs 1`, `hoardable_gib_hours 2`, `used_gib_hours 0.5`, `reserved_gib_hours 1`, `used_of_hoardable 0.25`, `idle_core_hours 1`, `used_core_hours 0.25`, `used_of_idle_cpu 0.25`.
  - `TestQueryOutput`: frames, in time order, stdout 0 `hello\n`, stderr 0 `oops\n`, stdout 6 `world\n`. From offsets 0 and 0: three rows in that order, `bytes` 6, 5, 6, `more` false. From stdout 6 and stderr 5: one row, `world\n`.
  - `TestQueryOutputPages`: five stdout frames of 100 KiB. The first answer has two frames and `more` true; asking again from the last frame's `offset + bytes` continues; three answers give all five frames once each, the last with `more` false.
  - `TestQueryOutputBinaryAndDuplicate`: a frame of `\xff\xfe\x00` and a text frame stored twice. Two rows; the first has `binary` true and `bytes` 3; the answer is valid UTF-8.
  - `TestQueryNoFiles`: an empty directory. All five queries (with `usage 24`, `runs` for one ID, `output` for one run) return no rows and no error.
  - `TestQueryOnlyMetrics`: heartbeats and no log file. `usage 1` has `alpha`'s row with `jobs 0`; `active` lists the heartbeat's runs.
  - `TestQueryTornLastLine`: after a good heartbeat, append `{"resourceMetrics":[{"reso` with no newline to the metrics file, and a line `not json` to the logs file. `runners` and `runs` still answer with the good rows.
  - `TestQueryReadsOnlyItsWindow`: a heartbeat from `bravo` in a file whose hour is 10 days ago. `runners` has no `bravo` row. A run end 50 hours ago: `runs` with `Hours: 48` has no row for it, with `Hours: 0` it has.
  - `TestQueryRefusesAnInvalidRequest`: a `Request` with the run ID `x'); select 1; --` returns `Validate`'s error and never starts DuckDB.
  - `TestPreludeLocksDuckDBDown`: through the unexported function that runs the prelude and then given SQL, `select count(*) from read_csv('/etc/hosts')` fails with DuckDB's "disabled by configuration"; `select current_setting('threads')` is 2, `current_setting('temp_directory')` is empty, and `current_setting('memory_limit')` names 256 MiB.
  - `TestQueryNoDuckDB`: `DuckDB: "/nonexistent/duckdb"`. `errors.Is(err, ErrNoDuckDB)`, and the text is one line holding the path and `--duckdb`. `CheckDuckDB` returns the same.
  - `TestQueryStopsWithItsContext`: `DuckDB` is a script in `t.TempDir()`, `#!/bin/sh` then `exec /bin/sleep 30` (the `exec`, so that no child outlives the killed process and holds its stdout, and the full path, since DuckDB's environment has no `PATH`); a context of 100 ms. `Run` returns `context.DeadlineExceeded` within 3 s and the script's process is gone.
  - `TestQueryRefusesAnOversizedAnswer`: with the unexported answer cap set to 1 KiB, a `runs` answer of 50 rows is an error that says the answer was too large, not a truncated answer.
  - `TestSinkSQLByHand`: DuckDB given `set variable sink_dir = '<dir>';` and then `deploy.SinkSQL` and `from runners; from jobs(24); from usage(24); from active;` exits 0 with the test data's runner in the output. This is the documented by-hand use, with no file lists set.
  - `TestMeasureRealData`: skipped unless the test flag `-sink-data DIR` is given. Against DIR, read-only, with the production limits, it runs `runners`, `active`, `usage 24`, `usage 720`, `runs` for the 500 newest run IDs in DIR (found with one extra DuckDB call through the same prelude) with `Hours` 0 and then 24, and `output` for the newest run from 0 and 0. For each it logs with `t.Logf`: wall time, DuckDB's peak resident memory (`ProcessState.SysUsage()`), rows, answer bytes, and the count and total size of the files read. It fails only if a query returns an error.

- [ ] **Step 2: Run them and see them fail**

  Run: `go test ./internal/sink/ -run 'TestQuery|TestPrelude|TestSinkSQL'`
  Expected: FAIL, `Querier` and `deploy.SinkSQL` are undefined.

- [ ] **Step 3: Change `deploy/linux/sink.sql` and add `deploy/sinksql.go`** as the Interfaces block says. Check by hand that `duckdb -init deploy/linux/sink.sql` still starts against an empty `sink_dir` set first, since the README and the how-to promise it.

- [ ] **Step 4: Implement `internal/sink/query.go`.**

  - `Run` validates, then lists `Dir` once and picks each kind's files by the hour in their names (`fileHour`): `runners` and `active` the last 168 hours of both kinds; `usage` the last `Hours + 1` of both; `runs` and `output` the last `Hours + 1` of logs, or all of them when `Hours` is 0. A kind with no file in the window becomes `['/dev/null']`. A `runs` request with no IDs returns no rows without starting DuckDB.
  - It starts `DuckDB -no-init -bail -jsonlines` with `exec.CommandContext`, a `WaitDelay`, and an environment of only `ALLMYRAM_QUERY_RUN_IDS` (comma-joined), `ALLMYRAM_QUERY_HOURS`, `ALLMYRAM_QUERY_STDOUT_OFFSET`, `ALLMYRAM_QUERY_STDERR_OFFSET` and `ALLMYRAM_QUERY_MAX_BYTES`. Stdin is the prelude (decision D5, in that order, then `set variable sink_dir`, `metrics_files` and `logs_files` with each name written as a single-quoted SQL string by one helper that doubles quotes), then `deploy.SinkSQL`, then the one statement for the query, such as `from api_runs(getvariable('q_run_ids'));`.
  - Stdout is buffered up to `MaxAnswerBytes`; past that the process is killed and the answer is an error. On a non-zero exit the error is `DuckDB failed: ` and the first line of its stderr, cut to 300 bytes. `exec.ErrNotFound`, a missing file and a permission error on the binary wrap `ErrNoDuckDB` as `DuckDB is not installed where the sink can run it (looked for "<path>"): put the DuckDB CLI on the sink's PATH or start the sink with --duckdb PATH`.

- [ ] **Step 5: Run the tests**

  Run: `go test -race -v ./internal/sink/ ./deploy/`
  Expected: PASS. On the laptop the only `--- SKIP` line is `TestMeasureRealData`.

- [ ] **Step 6: Run them on Linux**, where the sink runs.

  Run: `just test-linux-unit HOST ./internal/sink "-test.run TestQuery|TestPrelude|TestSinkSQL -test.v -duckdb PATH"`, with HOST the Linux test host and PATH what `ssh HOST which duckdb` prints.
  Expected: PASS, none skipped.

- [ ] **Step 7: Commit**

  ```bash
  just license-add && git add deploy internal/sink
  git commit -m "sink: answer the five named queries with DuckDB and the embedded sink.sql"
  ```

---

### Task 3: The sink's `query` command

**Files:**
- Modify: `cmd/allmyram/sink.go` (`runSink`: the `--duckdb` flag; `serveSink`: build the `Querier`, warn when DuckDB is missing; `sinkCommands`: the `query` command)
- Modify: `internal/sshsrv/server.go` (`Config.OneAtATime`), `internal/sshsrv/trust.go` (the slot on `liveConn`, which is defined there)
- Modify: `docs/how-to/collect-telemetry-with-a-sink.md`, `docs/reference/linux-runner.md`, `zensical.toml`
- Create: `docs/reference/sink-queries.md`
- Test: `cmd/allmyram/sink_test.go`, `internal/sshsrv/server_test.go`

**Interfaces:**
- Consumes: `sinkquery.Parse`; `sink.Querier`, `sink.ErrNoDuckDB`, `sink.QueryTimeLimit`, `sink.MaxConcurrentQueries`, `sinktest.DuckDB` (Task 2).
- Produces:

```go
package sshsrv

type Config struct {
	// ...
	// OneAtATime names commands of which one connection runs one at a time:
	// a second waits for the first to end, or for its own session to close.
	OneAtATime []string
}
```

```go
package main

// queryFunc answers one validated query with JSON lines.
type queryFunc func(ctx context.Context, req sinkquery.Request) ([]byte, error)

// sinkCommands also serves:
//
//	query NAME [ARG...]   a named query over the telemetry; rows as JSON lines
//
// A query has limit to wait for one of sink.MaxConcurrentQueries slots and run.
func sinkCommands(ctx context.Context, runnersPath string, pool *sink.Pool, log *slog.Logger, query queryFunc, limit time.Duration) map[string]sshsrv.Handler
```

  `allmyram sink` gains `--duckdb PATH`: "the DuckDB CLI the sink runs to answer the laptop's queries; a path, or a name found on the PATH. Without it the sink still collects, and queries fail saying so". Default `duckdb`.

  What `query` prints on stderr, each one line, exit status 1:

  | Case | Line |
  |---|---|
  | bad arguments | `Parse`'s error, which starts `query: ` |
  | no DuckDB | `query: ` and `Querier`'s `ErrNoDuckDB` text |
  | no slot within the limit | `query: the sink is busy with other queries; try again` |
  | the limit ended while DuckDB ran | `query NAME: took longer than 20s, so the sink stopped it` (the limit as given) |
  | anything else | `query NAME: ` and the error |

- [ ] **Step 1: Write the failing tests.**

  In `internal/sshsrv/server_test.go`, with the file's existing server helper:
  - `TestOneAtATimePerConnection`: a command `slow` in `OneAtATime` whose handler counts how many of itself are running and blocks on a channel. Two sessions on one connection: the count never passes 1, and the second runs once the first is released. Two connections: the count reaches 2. A command not in the list runs alongside `slow` on the same connection.
  - `TestOneAtATimeWaiterCanLeave`: while one `slow` runs, a second session on the connection asks for `slow` and closes; its handler never runs.

  In `cmd/allmyram/sink_test.go` (`newSinkSSH` gains a `queryFunc` and a limit; a second helper opens another connection to the same server):
  - `TestQueryCommandRunsTheQuery`: the func records its `Request` and returns `{"a":1}\n`. `query usage 24` gives exit 0, that stdout, and `Request{Name: "usage", Hours: 24}`. `query runs 48` with two IDs on stdin gives those IDs and `Hours: 48`.
  - `TestQueryCommandRefusesBadArguments`: `query`, `query nope` and `query runs` with stdin `r-123\n` each exit 1 with one stderr line starting `query: `, and the func is not called.
  - `TestQueryCommandWithoutDuckDB`: the func returns an error wrapping `sink.ErrNoDuckDB`. Exit 1; stderr is exactly one line, and it contains `DuckDB is not installed` and `--duckdb`.
  - `TestQueryCommandLimitsConcurrency`: the func blocks on a channel. Three connections each send `query runners`: at most two are inside the func at once, and the third enters when one is released.
  - `TestQueryCommandSaysBusy`: a limit of 200 ms and both slots held. A third query exits 1 with `the sink is busy` within 2 s.
  - `TestQueryCommandTimeLimit`: a limit of 200 ms and a func that waits for its context. Exit 1 with `took longer than 200ms`.
  - `TestQueryCommandLogsTheQuery`: after one query the sink's log has a line with the query's name, the client's key ID and a duration, and no run ID.
  - `TestQueryOverSSHWithDuckDB` (DuckDB from `sinktest.DuckDB(t)`): `sinkCommands` with a real `Querier` over a directory holding one heartbeat from `alpha`. `query runners` over SSH returns one line that decodes to a `sinkquery.Runner` named `alpha`.
  - `TestSinkWarnsWhenDuckDBIsMissing`: the function `serveSink` calls at start, given a `Querier` with a path that does not exist, logs one warning naming `--duckdb`; with a real DuckDB it logs none.
  - `TestSinkUsage` (existing): `allmyram sink -h` also names `--duckdb`.

- [ ] **Step 2: Run them and see them fail**

  Run: `go test ./internal/sshsrv/ ./cmd/allmyram/ -run 'OneAtATime|TestQuery|TestSink'`
  Expected: FAIL: `OneAtATime` and the `query` command do not exist.

- [ ] **Step 3: Implement `Config.OneAtATime`** in `internal/sshsrv/server.go`: a one-slot channel on `liveConn` (in `trust.go`), taken in `runCommand` (or `serveSession`) for a listed command and released when its handler returns; waiting ends when the session's context does.

- [ ] **Step 4: Implement the command and the flag** in `cmd/allmyram/sink.go`. `serveSink` gains the DuckDB path, builds `&sink.Querier{Dir: storeOpts.Dir, DuckDB: path}`, logs `CheckDuckDB`'s error as a warning (it does not stop the sink), passes `querier.Run` and `sink.QueryTimeLimit` to `sinkCommands`, and sets `OneAtATime: []string{"query"}`. The handler: `Parse`, a `context.WithTimeout` of the limit, a slot from a channel of `sink.MaxConcurrentQueries`, the func, one `Write` of the answer.

- [ ] **Step 5: Run the tests**

  Run: `go test -race ./internal/sshsrv/ ./cmd/allmyram/`
  Expected: PASS.

- [ ] **Step 6: Write the sink's docs.**

  - `docs/reference/sink-queries.md` (new, added to the Reference list in `zensical.toml` after "Linux runner"): what `query` is and who may run it (any client whose certificate chains to the owner key, as for `runner-list`); the five wire forms; each query's row fields, from Task 1's types, with units and which are null when; the look-back windows of D6; the limits of D7 and D8 and the five error lines; that an older sink answers `unknown command`; that the sink reads only its data directory and never writes; `--duckdb` and that DuckDB 2.0.1 is the version tested.
  - `docs/how-to/collect-telemetry-with-a-sink.md`: a new section before "Read the telemetry", "Let the laptop ask the sink": put the DuckDB CLI where the `allmyram-sink` user can run it, for example `sudo install -m 0755 duckdb /usr/local/bin/duckdb`; no restart is needed; what the laptop shows until then. (The check from the laptop, `allmyram sink-query runners`, is added by Task 8, once that command exists.) "Read the telemetry" gains `from active;`.
  - `docs/reference/linux-runner.md`: in the sink's files table, a row for `/usr/local/bin/duckdb` (root; optional; the DuckDB CLI the sink runs for the laptop's queries; `allmyram-warden install` does not install it). In the services table, the sink's row says it also answers the laptop's queries.

- [ ] **Step 7: Build the docs and commit**

  ```bash
  just test && just vet && just docs-build
  just license-add && git add cmd/allmyram internal/sshsrv docs/reference docs/how-to zensical.toml
  git commit -m "sink: serve named queries to the laptop, one at a time per connection"
  ```

---

### Task 4: The laptop asks the sink

**Files:**
- Modify: `internal/client/sink.go` (`Query`)
- Modify: `internal/owner/sink.go` (`QuerySink`), `internal/owner/laptop.go` (`RefreshClientCert`)
- Create: `internal/hoard/open.go`
- Test: `internal/client/sink_test.go`, `internal/owner/sink_test.go`, `internal/owner/laptop_test.go`, `internal/owner/manage_test.go` (the rig's `addSink`, which lives there)

**Interfaces:**
- Consumes: `sinkquery.Request` (`Validate`, `Args`, `Stdin`), `sinkquery.ErrUnsupported` (Task 1); `client.call`, `client.refusalError` and its `status`, `client.member`; `owner.Laptop.CurrentSink`, `CurrentDayKey`, `command`, `Dial`, `ClockOffset`, `signClientCert`; `hoard.New`, `hoard.Laptop` (Task 1).
- Produces:

```go
package client

// Query runs one named query on the sink and returns its rows as JSON
// lines. It fails before dialling for a request that does not validate or a
// client that is not a sink's. It obeys ctx throughout. Its errors name the
// sink once (`sink "collector": ...`); an older sink's wraps
// sinkquery.ErrUnsupported.
func (c *Client) Query(ctx context.Context, req sinkquery.Request) ([]byte, error)
```

```go
package owner

// RefreshClientCert makes the client certificate follow the current day
// key, as EnsureClientCert does, but never asks the owner key for anything:
// a missing or expired day key is an error that names `allmyram renew-day-key`.
func (l *Laptop) RefreshClientCert() error

// QuerySink runs one named query on the runners' sink (see CurrentSink).
// It never prompts and never renews the sink's host certificate. It adds no
// prefix of its own: Query and client.Load already name the sink.
func (l *Laptop) QuerySink(ctx context.Context, req sinkquery.Request) ([]byte, error)
```

```go
package hoard

// Open is the Hoard of the laptop whose client config is configPath.
func Open(configPath string) (*Hoard, error) // owner.Open, then New(l.Dir, l)
```

- [ ] **Step 1: Write the failing tests.**

  In `internal/client/sink_test.go` (`serveSink` gains an optional `map[string]sshsrv.Handler`):
  - `TestQuerySendsTheRequest`: a `query` handler that writes its arguments and stdin back as one JSON line. `Query` of `Request{Name: "runs", Hours: 48, RunIDs: two IDs}` returns arguments `["runs","48"]` and a stdin of the two IDs, one per line.
  - `TestQueryOlderSink`: a sink with no `query` command. `errors.Is(err, sinkquery.ErrUnsupported)`, and the text is `sink "collector": the sink is too old to answer queries; upgrade it`.
  - `TestQueryRefusalIsNotOldAge`: a handler that returns `query: DuckDB is not installed where the sink can run it`. The error is not `sinkquery.ErrUnsupported` and contains that line.
  - `TestQueryOnARunner`: `Query` on a client loaded for a runner fails with `is not a sink` and dials nothing.
  - `TestQueryInvalidRequest`: a request with a bad run ID fails and dials nothing.
  - `TestQueryDeadSink`: the sink entry's address is a listener that accepts and never writes. With a context of 300 ms, `Query` returns an error within 3 s.

  In `internal/owner/laptop_test.go`:
  - `TestRefreshClientCertNeverAsksTheAgent`: a laptop with 20 hours on its day key and its client certificate file removed. `RefreshClientCert` returns nil, the certificate is back and valid, and `wantSigns(t, agent, 0)` beyond the set-up's own.
  - `TestRefreshClientCertWithAnExpiredDayKey`: the laptop's clock moved past the day key's end. The error contains `allmyram renew-day-key` (as `laptopdir.Command` spells it for this config), and the agent signed nothing more.

  In `internal/owner/sink_test.go` (the rig's `addSink`, in `manage_test.go`, gains a `query` handler the test supplies):
  - `TestQuerySinkReachesTheSink`: the handler answers `usage 24` with one row. `QuerySink` returns it, having dialled no runner.
  - `TestQuerySinkWithoutSink`: no sink joined. `QuerySink` returns an error saying the laptop has no sink, and dials nothing.
  - `TestQuerySinkNeverAsksTheAgent`: the day key expired. `QuerySink` fails with `renew-day-key`, dials nothing, and the agent signed nothing.
  - `TestQuerySinkDoesNotRenewTheHostCert`: the sink's host certificate has 5 days left (under `client.HostRenewBefore`). After `QuerySink` the sink still presents the same certificate.
  - `TestQuerySinkOlderSink`: the rig's sink has no `query`. `errors.Is(err, sinkquery.ErrUnsupported)`, and `collector` appears in the text once.

- [ ] **Step 2: Run them and see them fail**

  Run: `go test ./internal/client/ ./internal/owner/ -run 'TestQuery|TestRefreshClientCert'`
  Expected: FAIL: `Query`, `QuerySink` and `RefreshClientCert` are undefined.

- [ ] **Step 3: Implement `Client.Query`** in `internal/client/sink.go`: the role check `SendRunnerList` makes, `req.Validate()`, then `c.call(ctx, "query "+strings.Join(req.Args(), " "), bytes.NewReader(req.Stdin()))`. A `refusalError` with status 127 becomes `fmt.Errorf("%s: %w", c.member(), sinkquery.ErrUnsupported)`; other errors are returned as `call` gives them, already naming the sink.

- [ ] **Step 4: Implement `RefreshClientCert` and `QuerySink`** in `internal/owner`. `RefreshClientCert` is `CurrentDayKey` (which already loads the day key under its lock and never prompts), its error wrapped as `fmt.Errorf("%w (or run %s)", err, l.command("renew-day-key"))`, then `signClientCert` with `owner.pub` and the laptop's clock; it never calls `makeDayKey`, and no second day-key loader is written. (Signing outside `CurrentDayKey`'s lock is safe: a renewal racing it only means the next call re-signs.) `QuerySink` is `SyncSink`'s shape: `CurrentSink`, `RefreshClientCert`, `client.Load` with `Options{Warn: l.warn(), Dial: l.Dial, LaptopOffset: l.ClockOffset}` and no `SignHost`, then `Query`. It returns `Query`'s and `client.Load`'s errors as they are, since they name the sink; with no sink it returns `the laptop has no sink`.

- [ ] **Step 5: Add `internal/hoard/open.go`** with `Open`, and a compile-time check `var _ Laptop = (*owner.Laptop)(nil)`.

- [ ] **Step 6: Run the tests**

  Run: `go test -race ./internal/client/ ./internal/owner/ ./internal/hoard/`
  Expected: PASS.

- [ ] **Step 7: Commit**

  ```bash
  just license-add && git add internal/client internal/owner internal/hoard/open.go
  git commit -m "client: run a named query on the sink, without prompting"
  ```

---

### Task 5: The ledger keeps the sink's endings

**Files:**
- Modify: `internal/ledger/ledger.go` (`FromClient`, `FromSink`, `End.Sink`, `SinkEnd`), `internal/ledger/runs.go` (the merge)
- Modify: `internal/client/client.go` (the two `From: "client"` literals become `ledger.FromClient`)
- Test: `internal/ledger/ledger_test.go`, `internal/ledger/runs_test.go`

**Interfaces:**
- Consumes: `Line`, `End`, `Usage`, `Runs`.
- Produces:

```go
// Who recorded an ending.
const (
	FromClient = "client" // this laptop saw the run end
	FromSink   = "sink"   // the sink's run-end record, cached by `allmyram runs`
)

type End struct {
	// ... the fields it has ...
	// Sink holds what only the sink's record has. Set when From is FromSink.
	Sink *SinkEnd `json:"sink,omitempty"`
}

// SinkEnd is the part of the sink's run-end record that Usage has no place for.
type SinkEnd struct {
	Created            time.Time `json:"created"`
	Finished           time.Time `json:"finished"`
	MemoryLimitBytes   int64     `json:"memory_limit_bytes"`
	UsedGiBMinutes     float64   `json:"used_gib_minutes"`
	ReservedGiBMinutes float64   `json:"reserved_gib_minutes"`
	CoreMinutes        float64   `json:"core_minutes"`
}
```

  `Runs` changes one rule. Among a run's `ended` lines it takes the earliest from the sink and the earliest from anything else. With only one of them, that is the run's `End` and `Ended`, as today. With both, `End` is the sink's (`from`, `reason`, `exit_code`, `sink`, and `usage`'s memory peak, CPU seconds and discarded peaks) with the client's `state`, `detail`, `detail_truncated` and `usage.discarded.largest` and `largest_truncated` kept; when the sink line has no discarded peaks, the client's recorded `usage.discarded` is kept whole, peaks included. `Ended` is the sink line's time.

- [ ] **Step 1: Write the failing tests.**

  - `TestSinkEndLineRoundTrips` (`ledger_test.go`): append an `ended` line with `From: FromSink` and a `Sink`; the file's line contains `"from":"sink"` and `"sink":{`, and `Read` returns an equal line. A client line's JSON has no `sink` key.
  - `TestRunsSinkEndAlone`: submit, started and a keyless sink `ended` line give `StateEnded` with `End.From == FromSink` and `Ended` equal to the line's time.
  - `TestRunsPrefersTheSinkEnd`: a client end (`state "Exited"`, `Error`, exit 3, detail `boom`, peak 100 bytes, a `largest` directory) and a sink end (`Error`, exit 3, peak 200 bytes, tmp and overlay peaks, a `Sink`). `End.From` is `FromSink`; the peak is 200; `State` is `Exited`; `Detail` is `boom`; the `largest` directory is kept; `End.Sink` is set; `Ended` is the sink line's time. The same holds with the sink line's time before the client's and after it. A sink end with no discarded peaks against a client end with tmp 10, overlay 20 and a `largest` directory keeps the client's 10, 20 and directory.
  - `TestRunsKeepsTheFirstSinkEnd`: two sink lines for one run; the earlier one's figures win.
  - `TestRunsMergeLeavesTheLinesAlone`: after `Runs`, the `End` values in the caller's lines are unchanged (the merge works on a copy).
  - The existing `TestRunsKeepsTheFirstEnd` still passes: two client lines, the earlier wins.

- [ ] **Step 2: Run them and see them fail**

  Run: `go test ./internal/ledger/`
  Expected: FAIL: `FromSink` and `SinkEnd` are undefined.

- [ ] **Step 3: Implement** the constants, the types and the merge. Update the comment on `End.From`, and the two literals in `internal/client/client.go`.

- [ ] **Step 4: Run the tests**

  Run: `go test -race ./internal/ledger/ ./internal/client/ ./cmd/allmyram/`
  Expected: PASS.

- [ ] **Step 5: Commit**

  ```bash
  git add internal/ledger internal/client/client.go
  git commit -m "ledger: keep the sink's ending of a run and prefer its figures"
  ```

---

### Task 6: `hoard.Runs`: the ledger joined with the sink

**Files:**
- Create: `internal/hoard/runs.go`
- Test: `internal/hoard/runs_test.go`

**Interfaces:**
- Consumes: Task 1's `Hoard`, `Laptop`, `SinkStatus`, `sinkStatus`, `SinkQuery`, `QuietAfter`, `SinkBudget`, `sinkquery.Decode`, `RunEnd`, `ActiveRun`, `MaxRunIDs`, `MaxHours`, `ErrUnsupported`, and `fakeLaptop`/`newTestHoard` in tests; Task 5's `ledger.FromSink`, `SinkEnd` and merging `Runs`; `ledger.Open`, `Read`, `Append`.
- Produces:

```go
// The states a run can have beyond the ledger's no_reply, started and ended.
const (
	StateRunning = "running" // the sink's latest heartbeat from its runner lists it
	StateUnknown = "unknown" // it was running when its runner went quiet
)

// Run is one run as the API gives it: the ledger's fields, flat, and what
// the sink adds.
type Run struct {
	ledger.Run
	// Elsewhere is set for a run the sink knows and this laptop's ledger
	// does not: it was sent from another machine, so it has no submit.
	Elsewhere bool  `json:"elsewhere,omitempty"`
	Live      *Live `json:"live,omitempty"` // for running and unknown
	// DurationSeconds is how long the run took: end.sink.finished minus
	// end.sink.created when the sink's ending has them, else ended minus
	// started; for a running run, the Hoard's clock minus started. Absent
	// otherwise.
	DurationSeconds *float64 `json:"duration_seconds,omitempty"`
	// MemoryBytes is end.usage.memory_peak_bytes when the run has an ending
	// with usage, else live.memory_bytes for a running or unknown run.
	// Absent otherwise.
	MemoryBytes *int64 `json:"memory_bytes,omitempty"`
}

// Live is a run's reading in its runner's latest heartbeat.
type Live struct {
	Seen        time.Time `json:"seen"`
	AgeSeconds  float64   `json:"age_seconds"`
	MemoryBytes int64     `json:"memory_bytes"`
	CPUSeconds  float64   `json:"cpu_seconds"`
}

// RunList is `runs --json`, and later GET /v1/runs.
type RunList struct {
	Runs   []Run        `json:"runs"` // newest first; [] when empty, never null
	Ledger LedgerStatus `json:"ledger"`
	Sink   SinkStatus   `json:"sink"`
}

// LedgerStatus says what of the ledger could not be used.
type LedgerStatus struct {
	// Error is why the ledger could not be read at all (its directory cannot
	// be listed); the list then holds only what the sink gave.
	Error        string   `json:"error,omitempty"`
	SkippedLines int      `json:"skipped_lines"`
	UnreadFiles  []string `json:"unread_files"`         // [] when none
	CacheError   string   `json:"cache_error,omitempty"` // a sink ending could not be written back
}

// RunsFilter picks runs. The zero value lists every run.
type RunsFilter struct {
	Since   time.Time // runs whose earliest time is at or after it
	RepoKey string    // snapshot.RepoKey of the repo
	Runner  string
	State   string // one of the five states
	NoSink  bool   // read the ledger alone
}

// Runs lists the laptop's runs with the sink's figures and live state. It
// never fails: a ledger that cannot be read is in the list's Ledger, a sink
// that cannot answer in its Sink.
func (h *Hoard) Runs(ctx context.Context, f RunsFilter) RunList
```

  The order of work, which the tests pin:

  1. Read the ledger from `Since`'s week, fold, keep runs whose `Earliest()` is not before `Since`; if a kept run has no submit, read every week and do it again (the rule now in `cmd/allmyram/runs.go`). If the ledger directory cannot be listed, `Ledger.Error` says why and the work goes on with no lines: no `runs` request is sent, `active` is still asked, and its rows are listed with `Elsewhere` false (the ledger cannot say where they came from).
  2. Apply `Runner` and `RepoKey`.
  3. Unless `NoSink`, under one `SinkBudget` deadline: ask `runs` for every kept run with a run ID whose `End` is nil or not from the sink, newest first, `MaxRunIDs` at a time, each batch with `Hours` the whole hours from that batch's oldest run's earliest time to now, rounded up, plus one; when that would exceed `sinkquery.MaxHours`, `Hours` is 0 (everything the sink keeps). After a batch fails, no further `runs` batch is sent. Append each answer to the ledger as a keyless `ended` line (run ID, the row's runner, time the row's `finished`, `End` from the row: `From: FromSink`, reason, exit code, `Usage` with the memory peak, `core_minutes * 60` as CPU seconds and the two discarded peaks when the row has them, and `Sink`). Then fold again from the lines plus the new ones.
  4. Ask `active` once, also when a `runs` batch failed (but not after the budget has ended, nor with no sink or `NoSink`). A kept run it lists becomes `running`, or `unknown` when the row's `age_seconds` is over `QuietAfter`, with `Live` set; a run that has an ending stays `ended`. A row for a run ID in none of the lines read: read every week if not yet done; if still in none, add a `Run` with the row's runner and run ID, `Elsewhere` true, and that state; it passes `Runner`, never passes `RepoKey`, and sorts by `Live.Seen`.
  5. Apply `State`. Fill `DurationSeconds` and `MemoryBytes` by the rules on `Run`. Sort newest first.
  6. `Sink` is `{Asked: false, Answered: false, Error: "not asked (--no-sink)"}` with `NoSink`; otherwise it is `h.sinkStatus(name, err)` (Task 1), with err the first failure, wrapped as `%w; N runs were not asked about` when some `runs` batches were answered before it, or nil. A `CurrentSink` that fails (a laptop directory with no `owner.pub`) is such a failure. Rows already answered are kept and cached.

- [ ] **Step 1: Write the failing tests** in `internal/hoard/runs_test.go`, with Task 1's `fakeLaptop` and `newTestHoard` as they are (sink `collector`, `answer` set per test, `requests()` checked). The ledger is a real one in `t.TempDir()`, written with `ledger.Open(dir).Append` at explicit times; the `Hoard`'s clock is fixed.

  - `TestRunsLedgerAlone`: `NoSink`. Three runs (ended, started, no reply) come back as part 1 listed them; `Sink` is `{Asked: false, Answered: false, Error: "not asked (--no-sink)"}`; the fake was asked nothing.
  - `TestRunsFilters`: `Runner`, `State` (each of the five), `RepoKey` and `Since` each keep the right runs. A run with no submit never matches a `RepoKey`.
  - `TestRunsSpanningWeeks`: submit and started lines in last week's file two days ago and an ended line in this week's an hour ago. `Since` three days ago lists it once with its submit; `Since` 24 hours ago does not list it. (Build the files with explicit times, independent of the weekday.)
  - `TestRunsGetsAnEndingFromTheSink`: a `started` run; the sink's `runs` answers with its end (exit 3, `Error`, peak 200 bytes, 2 core-minutes). The run is `ended`, `End.From` is `sink`, `exit_code` 3, `usage.cpu_seconds` 120, `End.Sink.CoreMinutes` 2. The ledger now holds an `ended` line with `"from":"sink"` whose time is the row's `finished`. A second `Runs` sends no `runs` request for it.
  - `TestRunsShowsTheSinkFiguresWhereBothExist`: a run the client saw end with peak 100 and detail `boom`; the sink says peak 200. The list shows 200 and `boom`.
  - `TestRunsAsksOnlyWhatItMust`: a no-reply run, a refused submit, a run with a cached sink ending and one `started` run submitted 50 hours ago. The one `runs` request holds only the last run's ID and `Hours: 51`. With that run submitted 400 days ago instead, `Hours` is 0.
  - `TestRunsAsksInBatches`: 1,200 started runs. Three `runs` requests of 500, 500 and 200 IDs, newest first, then one `active`.
  - `TestRunsMarksRunningAndUnknown`: `active` lists run A with `age_seconds` 10 and run B with 600; run C is `started` and not listed. A is `running` with `Live` filled, B is `unknown`, C stays `started`. A run with `age_seconds` exactly 60 is `running`.
  - `TestRunsEndedBeatsActive`: a run the sink has an ending for and that `active` still lists is `ended`.
  - `TestRunsListsARunFromElsewhere`: `active` lists `r-00000000000000ee` on `bravo`, in no ledger file. It is listed with `Elsewhere` true, `Runner` `bravo`, `State` `running`, no `Submit`. With `Runner: "alpha"` it is not listed; with a `RepoKey` it is not listed.
  - `TestRunsOlderRunOfThisLaptopIsNotElsewhere`: a run submitted three weeks ago, in an older week's file, still in `active`. With `Since` 24 hours ago it is not listed at all.
  - `TestRunsDegradesWhenTheSinkCannotAnswer`: for each of `sinkquery.ErrUnsupported`, an error reading `query: DuckDB is not installed where the sink can run it`, and `context.DeadlineExceeded`: every ledger run is listed as the ledger has it, `Sink.Asked` is true, `Sink.Answered` is false, `Sink.Error` contains the reason, and the ledger gained no line.
  - `TestRunsKeepsWhatWasAnsweredBeforeAFailure`: 600 runs; the first `runs` batch answers and the second fails. The 500 have sink endings and are cached; `Sink.Answered` is false and `Sink.Error` says 100 runs were not asked about; the requests are `runs`, `runs`, then `active`, whose rows are applied.
  - `TestRunsNoSinkConfigured`: the fake's `CurrentSink` returns `""`. `Sink` is `{Asked: false, Answered: false, Error: "the laptop has no sink"}` with no name.
  - `TestRunsStopsAskingWhenTheBudgetEnds`: the fake's `QuerySink` blocks until its context ends; the `Hoard`'s budget is 100 ms. `Runs` returns within 2 s with every ledger run and a `Sink.Error` that says the sink did not answer within 100ms (`sinkStatus`'s wording).
  - `TestRunsWithAnUnwritableLedger`: the ledger directory is made read-only after the lines are written. The sink's ending is shown all the same, and `Ledger.CacheError` is set.
  - `TestRunsWithAnUnreadableLedger`: the ledger directory is mode 000; `active` lists one run. `Runs` returns that run with `Elsewhere` false, `Ledger.Error` set, and no `runs` request was sent.
  - `TestRunsDurationAndMemory`: an ended run with a sink ending (created and finished 12 minutes apart, peak 33,344,716) has `duration_seconds` 720 and `memory_bytes` 33344716; an ended run with only a client ending uses `ended - started`; a running run started 2 minutes before the clock with a live reading of 1 MiB has 120 and 1048576; an unknown run has no duration and its live memory; a no-reply run has neither.
  - `TestRunsReportsSkippedAndUnread`: a garbage line and an unreadable `.zst` file give `Ledger.SkippedLines == 1` and the file's name in `UnreadFiles`.
  - `TestRunListJSON`: a list with one run marshals with the run's ledger fields at the top level of the run object (`key`, `run_id`, `runner`, `state`, `submit`, `end`), `"runs":[]` and `"unread_files":[]` when empty, no `elsewhere` or `live` key on a plain ended run, and `duration_seconds` and `memory_bytes` on it when it has them.

- [ ] **Step 2: Run them and see them fail**

  Run: `go test ./internal/hoard/ -run 'TestRuns|TestRunList'`
  Expected: FAIL: `Runs` is undefined.

- [ ] **Step 3: Implement `internal/hoard/runs.go`** in the order above.

- [ ] **Step 4: Run the tests**

  Run: `go test -race ./internal/hoard/`
  Expected: PASS.

- [ ] **Step 5: Commit**

  ```bash
  just license-add && git add internal/hoard/runs.go internal/hoard/runs_test.go
  git commit -m "hoard: join the ledger's runs with the sink's endings and live state"
  ```

---

### Task 7: `hoard.Health`: runners, the sink and the laptop's keys

**Files:**
- Create: `internal/hoard/health.go`
- Test: `internal/hoard/health_test.go`

**Interfaces:**
- Consumes: Task 1's `Hoard`, `Laptop` (its `CurrentSink` names the sink; its `Info` gives the runner names, each host certificate's expiry as `laptopdir.HostExpiries` holds it, the sink's in the `Info.Sinks` entry of that name, and the day key's and client certificate's expiry), `SinkStatus`, `sinkStatus`, `SinkQuery`, `QuietAfter`, `SinkBudget`, `sinkquery.Runner`, `ActiveRun`, `Decode`, `ErrUnsupported`, and `fakeLaptop`/`newTestHoard` in tests.
- Produces:

```go
// The states of a runner.
const (
	RunnerUp    = "up"
	RunnerQuiet = "quiet" // no heartbeat for more than QuietAfter: asleep or off
	RunnerLost  = "lost"  // quiet with a run in flight
)

// Health is `hoard --json`, and later GET /v1/hoard.
type Health struct {
	Time    time.Time      `json:"time"` // the laptop's clock when it asked
	Runners []RunnerHealth `json:"runners"` // every runner in client.json, by name
	Sink    SinkHealth     `json:"sink"`
	Laptop  LaptopHealth   `json:"laptop"`
}

type RunnerHealth struct {
	Name string `json:"name"`
	// State is absent when the sink did not answer.
	State string `json:"state,omitempty"`
	// LastHeartbeat and AgeSeconds are null when the sink has no heartbeat
	// from the runner in the last 7 days, or did not answer.
	LastHeartbeat  *time.Time `json:"last_heartbeat"`
	AgeSeconds     *float64   `json:"age_seconds"`
	HoardableBytes *int64     `json:"hoardable_bytes"`
	// ActiveRuns are the runs in the runner's latest heartbeat that have not
	// ended. For a runner that is not up they are as of LastHeartbeat:
	// unknown since then, not running.
	ActiveRuns []ActiveRun `json:"active_runs"` // [] when none
	HostCert   Cert        `json:"host_cert"`
}

type ActiveRun struct {
	RunID       string  `json:"run_id"`
	MemoryBytes int64   `json:"memory_bytes"`
	CPUSeconds  float64 `json:"cpu_seconds"`
}

// Cert is when a certificate ends, as the laptop's own files say.
type Cert struct {
	Expires  *time.Time `json:"expires"`   // null when the laptop has not seen it
	DaysLeft *int       `json:"days_left"` // whole days, rounded down; negative once it has ended
}

type SinkHealth struct {
	SinkStatus
	HostCert Cert `json:"host_cert"`
}

type LaptopHealth struct {
	DayKey     Cert `json:"day_key"`
	ClientCert Cert `json:"client_cert"`
}

// Health reports the hoard's health. Its error is only a laptop whose own
// files cannot be read; a sink that cannot answer is in Sink.
func (h *Hoard) Health(ctx context.Context) (Health, error)
```

  The sink is the one `CurrentSink` names (client.json may list more than one); its host certificate is that entry's in `Info.Sinks`. It asks `runners` and then `active` under one `SinkBudget`, and `Sink` is `h.sinkStatus(name, err)` (Task 1) with the first failure or nil. If either fails, the sink did not answer: no runner has a state, a heartbeat or active runs; certificates are filled all the same. A runner is `up` when its row's `age_seconds` is at most `QuietAfter` (60 s); otherwise, or with no row, it is `lost` when `active` has a run of its and `quiet` when not. A runner the sink has rows for and `client.json` does not list is left out.

- [ ] **Step 1: Write the failing tests** in `internal/hoard/health_test.go`, with Task 1's `fakeLaptop` and `newTestHoard` as they are (no second fake). Its `CurrentSink` returns `collector` and its `Info` the runners `alpha`, `bravo`, `charlie`, `delta`, the sinks `collector` and `yankee` (an older sink still in client.json), and expiries the test sets.

  - `TestHealthStates`: rows: `alpha` age 10; `bravo` age 600; `charlie` age 600; none for `delta`. `active` lists one run on `alpha` and one on `charlie`. States: `up`, `quiet`, `lost`, `quiet`. `alpha` and `charlie` have one active run each with its readings; `delta`'s `last_heartbeat` is null and its `active_runs` is `[]`.
  - `TestHealthTwoIntervalsExactly`: `age_seconds` 60 is `up`; 60.5 is `quiet`.
  - `TestHealthGoesByTheSinkClock`: the `Hoard`'s clock is an hour ahead of the rows' times. The states are those of `TestHealthStates`.
  - `TestHealthCertificates`: with the clock at a fixed time, a host certificate ending in 62 days and 3 hours has `days_left` 62; one ending in 5 hours has 0; one that ended 30 hours ago has -2; a runner never connected to has null `expires` and null `days_left`. The sink's host certificate (`collector`'s, not `yankee`'s) and the laptop's day key and client certificate are filled the same way from `Info`.
  - `TestHealthSinkDidNotAnswer`: `runners` fails with `fmt.Errorf("sink \"collector\": %w", sinkquery.ErrUnsupported)`. Every runner is listed with no `state` key, null heartbeat, `active_runs: []` and its certificate; `Sink` is `{Name: "collector", Asked: true, Answered: false, Error: ...}` and the error says the sink is too old.
  - `TestHealthActiveFailed`: `runners` answers and `active` fails. The same as when neither answered: no states.
  - `TestHealthNoSink`: `CurrentSink` returns `""`. `Sink.Name` is empty, `Asked` and `Answered` false, `Error` `the laptop has no sink`; the fake was asked nothing.
  - `TestHealthLeavesOutAStranger`: the sink has a row for `zulu`. No `zulu` in `Runners`.
  - `TestHealthBudget`: `QuerySink` blocks; with a budget of 100 ms `Health` returns within 2 s with certificates and no states.
  - `TestHealthJSON`: the marshalled document has `runners`, `sink` with `name`, `answered` and `host_cert` side by side, and `laptop` with `day_key` and `client_cert`.

- [ ] **Step 2: Run them and see them fail**

  Run: `go test ./internal/hoard/ -run TestHealth`
  Expected: FAIL: `Health` is undefined.

- [ ] **Step 3: Implement `internal/hoard/health.go`.**

- [ ] **Step 4: Run the tests**

  Run: `go test -race ./internal/hoard/`
  Expected: PASS.

- [ ] **Step 5: Commit**

  ```bash
  just license-add && git add internal/hoard/health.go internal/hoard/health_test.go
  git commit -m "hoard: report each runner's state, the sink and the laptop's certificates"
  ```

---

### Task 8: The commands: `runs`, `hoard` and `sink-query`

**Files:**
- Modify: `cmd/allmyram/runs.go` (flags and printing only; the logic is `hoard.Runs`)
- Create: `cmd/allmyram/hoard.go` (`runHoard`, `runSinkQuery`)
- Modify: `cmd/allmyram/main.go` (the switch and the usage text: `hoard` after `runs`, "show the health of every runner, the sink and this laptop's keys"; `sink-query` after `sync-sink`, "run one of the sink's named queries and print its rows")
- Modify: `internal/client/client.go`, `internal/client/usage.go` (rename `formatBytes` to the exported `FormatBytes` and its callers; no copy)
- Modify: `docs/reference/cli.md`, `docs/how-to/collect-telemetry-with-a-sink.md` (the `sink-query` check), `zensical.toml`, `CHANGELOG.md`
- Create: `docs/reference/hoard-json.md`
- Test: `cmd/allmyram/runs_test.go`, `cmd/allmyram/hoard_test.go`

**Interfaces:**
- Consumes: `hoard.Open`, `(*Hoard).Runs` (which returns a `RunList` and no error), `Health`, `SinkQuery`, the types of Tasks 1, 6 and 7 (`Run.DurationSeconds` and `Run.MemoryBytes` included); `sinkquery.Parse`; `describeExpiry`, `displayText`, `repoName`, `shortCommand`, `configFlag`, `parseSince` (existing, in `cmd/allmyram`); `client.FormatBytes` (this task exports it).
- Produces:

  ```
  usage: allmyram runs [--since 24h] [--repo PATH] [--runner NAME] [--state STATE] [--no-sink] [--json]
  usage: allmyram hoard [--json]
  usage: allmyram sink-query NAME [ARG...]
  ```

  **`runs`**

  - `--state` takes `no-reply`, `started`, `running`, `unknown` or `ended`.
  - `--no-sink` reads the ledger alone and makes no connection.
  - `--json` prints one `hoard.RunList` object and a newline, also when the list is empty (`"runs":[]`). The `no runs in the last ...` line goes to stderr only with the table.
  - The table's columns are `WHEN  RUNNER  STATE  RUN  TIME  MEMORY  REPO  COMMAND`. `STATE` adds `running` and `unknown since 15:04` (the run's `live.seen`, local time). `TIME` formats `duration_seconds` as `12m`, `1h04m` or `45s`, and `MEMORY` formats `memory_bytes` with `client.FormatBytes`, as `31.8 MiB`; each is `-` when the field is absent. The table computes neither: both come from `hoard.Runs`. For a run from elsewhere, `REPO` is `-` and `COMMAND` is `sent from elsewhere`.
  - When `sink.asked` is true and `sink.answered` false, one line on stderr: `allmyram runs: the sink did not answer, so this is the ledger alone: REASON`. Nothing is said with `--no-sink` or when the laptop has no sink. `ledger.cache_error` prints as `allmyram runs: could not keep the sink's endings in the ledger: REASON`, and `ledger.error` as `allmyram runs: could not read the ledger, so this is the sink alone: REASON`. The skipped-lines and unread-files lines stay as they are.
  - Exit status 0 also when degraded, empty, or the ledger could not be read (a change from part 1, where an unlistable ledger exited 1); 1 only when the laptop directory cannot be opened; 2 for a usage error.

  **`hoard`**

  - `--json` prints one `hoard.Health` object and a newline.
  - Without it, a table `RUNNER  STATE  HEARTBEAT  HOARDABLE  RUNS  HOST CERT`, then one line for the sink and one for the laptop:

    | Runner | STATE | HEARTBEAT | RUNS |
    |---|---|---|---|
    | up | `up` | the heartbeat's local time, `15:04:05` | `2 running`, or `idle` |
    | quiet | `quiet` | `asleep or off, last seen 15:04` (with the date, `2006-01-02 15:04`, when not today), or `asleep or off, not seen in 7 days` | `-` |
    | lost | `lost` | `last seen 15:04` | `1 unknown since 15:04` |
    | sink did not answer | `unknown` | `-` | `-` |

    `HOARDABLE` is `41.2 GiB` or `-`. `HOST CERT` is `describeExpiry`'s text, or `not seen yet`.

    ```
    sink collector: answered; host certificate ends 2027-03-04 09:12 PST (80d2h left)
    laptop: day key ends 2026-12-15 07:30 PST (9h12m left); client certificate ends 2026-12-15 07:30 PST (9h12m left)
    ```

    A sink that did not answer prints `sink collector: did not answer: REASON; host certificate ...`. No sink prints `sink: none`.
  - Exit 0 when it printed, 1 when the laptop's own files could not be read, 2 for a usage error.

  **`sink-query`**

  - The words after it are the sink's own (`runners`, `active`, `runs [HOURS]`, `usage HOURS`, `output RUN [STDOUT_OFFSET STDERR_OFFSET [HOURS]]`), with the run IDs for `runs` on stdin. They are checked with `sinkquery.Parse` before anything is sent. It gives the sink 30 s.
  - It prints the sink's rows as they came. Exit 0 with an answer; 1 with the reason on stderr (`allmyram sink-query: REASON`) when the sink did not answer or the laptop has none; 2 for words `Parse` refuses.

- [ ] **Step 1: Write the failing tests.** Printing is tested through two functions that take a value and writers, `printRuns(stdout, stderr io.Writer, list hoard.RunList, asJSON bool) int` and `printHoard(stdout io.Writer, h hoard.Health, asJSON bool, now time.Time) int`, so no sink is needed. Part 1's tests in `runs_test.go` drive the real command against a bare config directory; their helper adds `--no-sink`.

  In `cmd/allmyram/runs_test.go`:
  - Part 1's tests pass with `--no-sink`, with `TestRunsJSON` changed to decode one `hoard.RunList` and check `sink.error` is `not asked (--no-sink)`.
  - `TestRunsNoSinkMakesNoConnection`: with `--no-sink` and a config directory that has no `owner.pub`, `runs` lists the ledger and stderr is empty.
  - `TestRunsWithoutNoSinkOnABareDirectory`: the same directory without `--no-sink`: the ledger's rows, exit 0, and one stderr line starting `allmyram runs: the sink did not answer`.
  - `TestPrintRunsTable`: a `RunList` with an ended run (`duration_seconds` 720, `memory_bytes` 33,344,716), a running run (`duration_seconds` 120, a live reading), an unknown run seen at a fixed time with no duration, and a run from elsewhere. The rows show `12m` and `31.8 MiB`; `running` and `2m`; `unknown since`, the local `15:04` of its `seen` and `-` for its time; `sent from elsewhere` with `-` for the repo.
  - `TestPrintRunsEmptyJSON`: an empty `RunList` with `--json` prints `"runs":[]` in one object and nothing on stderr.
  - `TestPrintRunsUnreadableLedger`: a `RunList` with `Ledger.Error` set and one sink-only run prints that run, the `could not read the ledger` line, and exit 0.
  - `TestPrintRunsSaysWhenTheSinkDidNotAnswer`: `Sink{Name: "collector", Asked: true, Answered: false, Error: "sink \"collector\": the sink is too old to answer queries; upgrade it"}` gives that one stderr line and exit 0. `Sink{Asked: false, Answered: false, Error: "the laptop has no sink"}` gives no stderr line. A `CacheError` gives its line.
  - `TestPrintRunsJSON`: stdout is one JSON object that decodes to an equal `RunList`; the degraded reason is in it and stderr still has its line.
  - `TestRunsStateFlag`: `--state running` and `--state unknown` are accepted; `--state bogus` exits 2 naming the five.
  - `TestPrintRunsCleansCells`: a run from elsewhere whose runner name holds an escape character prints it as a space.

  In `cmd/allmyram/hoard_test.go`:
  - `TestPrintHoardTable`: a `Health` with an up runner (2 active runs, 44,238,372,864 hoardable bytes), a quiet one last seen at a fixed time today, a quiet one never seen, a lost one with one active run, and an answered sink. The lines contain `up`, `2 running`, `41.2 GiB`; `asleep or off, last seen` and the time; `asleep or off, not seen in 7 days`; `lost` and `1 unknown since`; `sink collector: answered`; `laptop: day key`.
  - `TestPrintHoardWhenTheSinkDidNotAnswer`: every runner's state prints as `unknown`, the certificates still print, and the sink's line is `sink collector: did not answer: ` and the reason.
  - `TestPrintHoardNoSink`: the sink's line is `sink: none`.
  - `TestPrintHoardJSON`: stdout decodes to an equal `Health`.
  - `TestHoardOnABareDirectory`: `allmyram hoard --config <bare dir>/client.json` exits 1 with a message naming what is missing.
  - `TestSinkQueryRefusesBadWords`: `sink-query nope` and `sink-query usage` exit 2 with `Parse`'s line and make no connection.
  - `TestSinkQueryWithoutASink`: against a laptop directory with no sink, exit 1 and `the laptop has no sink` on stderr.
  - `TestUsageListsHoardAndSinkQuery`: `run(nil, ...)` names both.

- [ ] **Step 2: Run them and see them fail**

  Run: `go test ./cmd/allmyram/ -run 'TestRuns|TestPrintRuns|TestPrintHoard|TestHoard|TestSinkQuery|TestUsageLists'`
  Expected: FAIL: `printRuns`, `printHoard` and the two commands do not exist.

- [ ] **Step 3: Rewrite `runRuns`** as flags, `hoard.Open`, `Runs`, `printRuns`. The fold, the all-weeks re-read and the filter leave this file. The helpers the table uses stay.

- [ ] **Step 4: Add `cmd/allmyram/hoard.go`** with `runHoard`, `printHoard` and `runSinkQuery`, and the two cases and usage lines in `main.go`. Rename `client.formatBytes` to `FormatBytes` (its callers in `client.go` and `usage.go` follow) and use it for both tables.

- [ ] **Step 5: Run the tests**

  Run: `go test -race ./cmd/allmyram/ ./internal/client/`
  Expected: PASS.

- [ ] **Step 6: Write the laptop's docs.**

  - `docs/reference/hoard-json.md` (new; in `zensical.toml`'s Reference list after "Command line"): the one place the JSON shapes are written down. `RunList` and `Run` with every field, the five run states and what each means, `elsewhere` and `live`, `duration_seconds` and `memory_bytes` with the rule each is computed by, `ledger` (its `error` included) and `sink`; `Health` with the three runner states in the design's words, what `quiet` does and does not mean ("asleep" is inferred; a quiet runner is not a problem), that a quiet runner's `active_runs` are as of its last heartbeat, `host_cert`, `days_left`, and what is null when the sink did not answer. It says the documents are what `allmyram serve` will serve, that fields may be added and none renamed, and that ages and states go by the sink's clock.
  - `docs/reference/cli.md`: rows for `hoard` and `sink-query` in the laptop's command table; the `runs` row loses "from its ledger" alone; the `## allmyram runs` section is brought up to date (the new flag, states and columns; that it now asks the sink and how long it waits; what it prints when the sink cannot answer and each reason an owner will meet: no sink, an older sink, no DuckDB, an expired day key, no answer in time; that the sink's endings are written back to the ledger; that `--json` is now one object, linking to the new page for the fields and keeping only `submit` and `end`'s own tables here). New sections `## allmyram hoard` and `## allmyram sink-query`. The `## allmyram sink` flag table gains `--duckdb`.
  - `docs/how-to/collect-telemetry-with-a-sink.md`: in "Let the laptop ask the sink" (Task 3's section), the check from the laptop, `allmyram sink-query runners`, and what its two failure lines mean.
  - `CHANGELOG.md`, under `## Unreleased`: in "The client", `runs` shows each run's duration and peak memory from the sink, whether it is still running, and runs sent from another machine; **`runs --json` is now one object, not one line per run**; `allmyram hoard`; `allmyram sink-query`; that these never prompt. A new "The sink" group: it answers the laptop's named queries, needs the DuckDB CLI on its PATH for that (`--duckdb` names another place) and collects as before without it; an older sink keeps working and the laptop says it cannot answer.

- [ ] **Step 7: Run everything**

  Run: `just test && just vet && just license-check && just docs-build`
  Expected: all pass.

- [ ] **Step 8: Commit**

  ```bash
  just license-add && git add cmd/allmyram internal/client docs/reference docs/how-to zensical.toml CHANGELOG.md
  git commit -m "cli: show the sink's figures in runs, and add hoard and sink-query"
  ```

---

### Task 9: Try it on real machines

**Files:**
- Create: `docs/acceptance/sink-queries-and-hoard.md` (the shape of `docs/acceptance/ledger-and-runs.md`; made-up host names throughout)
- Modify: `docs/superpowers/index.md` (the hoard section: part 2 is built; link the acceptance page)

**Interfaces:**
- Consumes: a scratch build of the client from this branch (`go build -o <scratch>/allmyram ./cmd/allmyram`); do not replace `~/.local/bin/allmyram`. The sink on the Linux test host, which only Gavin changes.

- [ ] **Step 1: Measure on the real data, before anything is installed.** This reads the sink's data as yourself (the installer put the owner's login in the `allmyram-sink` group) with the DuckDB in the owner's home directory. It needs no sudo and changes nothing.

  Run: `just test-linux-unit HOST ./internal/sink "-test.run TestMeasureRealData -test.v -sink-data /var/lib/allmyram-sink/data -duckdb PATH"`, with PATH what `ssh HOST which duckdb` prints. Run it three times.
  Expected: PASS, with a logged line per query. Record the table (query, files and bytes read, wall time, peak memory, rows, answer bytes) in the acceptance page.

- [ ] **Step 2: Judge the limits from the numbers.** The starting values are right when the slowest query took under a quarter of `sink.QueryTimeLimit` (5 s) and the hungriest peaked under half of `sink.QueryMemoryMiB` (128 MiB). If either is over, do not tune by guesswork: stop and bring Gavin the table and one proposal (a shorter window for the query that is over, or a higher limit, with what it costs the sink host). If a query is far under, leave the limits as they are and say so.

- [ ] **Step 3: Stop for Gavin.** Two things on the sink host are his, and both need sudo there:

  1. The DuckDB CLI where the service can run it: `sudo install -m 0755 <his duckdb> /usr/local/bin/duckdb`.
  2. The sink upgraded to a build of this branch, as "Upgrade the sink" in `docs/how-to/collect-telemetry-with-a-sink.md` says.

  Check without sudo, from the laptop: `<scratch>/allmyram sink-query runners`. An answer of JSON lines means both are done. `the sink is too old to answer queries` means the second is not; `DuckDB is not installed where the sink can run it` means the first is not. If either is not done, tell Gavin exactly which and wait. Do not do either yourself. (Before he does them, save those two outputs: they are the real-machine check of the two degraded paths, and Step 6 records them.)

- [ ] **Step 4: The queries, from the laptop.** Run `sink-query runners`, `active`, `usage 24`, `runs` (with three run IDs from `<scratch>/allmyram runs --json` on stdin) and `output RUN` for one of them, then `output` again from the offsets the last frames give until `more` is false. Time each with `time`, cold (no tunnel holder running) and warm.
  Expected: every one answers; `output`'s pages join to what `allmyram attach RUN` printed; the warm times sit near Step 1's plus a connection. Record them. Then run six `sink-query usage 720` at once: each answers or says the sink is busy; none hangs past 30 s.

- [ ] **Step 5: `runs` and `hoard`.** From a small scratch git repo, start a job that sleeps two minutes and, while it runs, run `<scratch>/allmyram runs` and `<scratch>/allmyram hoard` (and each with `--json`).
  Expected: the run is `running` with a memory figure; its runner is `up` with one run; every certificate line matches `allmyram info`. After it ends and a heartbeat has passed (about a minute): `runs` shows it ended with `TIME` and `MEMORY`, and `grep '"from":"sink"' ~/.config/allmyram/ledger/*.jsonl` shows its cached line. To see a run "sent from elsewhere", start a two-minute job with the installed client if it is still v0.1.2, which keeps no ledger, and run the scratch client's `runs` while it runs: it is listed with `sent from elsewhere` and leaves the list when it ends (question 1). If the installed client already keeps a ledger, say this was not tried; do not copy the config directory, which holds keys. If a runner is asleep or off at the time, record how `hoard` shows it (`quiet`, last seen); do not put a machine to sleep for this.

- [ ] **Step 6: The degraded paths.** `runs --no-sink` makes no connection (the tunnel's log shows none to the sink). Record Step 3's two saved outputs, and what `runs` and `hoard` printed in those two states. Ask Gavin whether he will stop the sink for a minute (`sudo systemctl stop allmyram-sink`) so `runs` and `hoard` can be seen against a sink that is down; if he would rather not, record it as not tried, covered by `TestQueryDeadSink` and `TestRunsStopsAskingWhenTheBudgetEnds`.

- [ ] **Step 7: Confirm D16 on the real unit.** `systemctl show allmyram-sink -p Environment -p ExecStart` and the sink's log (`journalctl -u allmyram-sink`, which the owner's login can read if it is in the journal group; else ask Gavin for the lines) show no DuckDB warning at start and one log line per query from Step 4.

- [ ] **Step 8: Write `docs/acceptance/sink-queries-and-hoard.md`**: each step, its result, the measurement table, the limits kept or changed and why, and what was not tried. Update `docs/superpowers/index.md`.

- [ ] **Step 9: Commit**

  ```bash
  just docs-build && git add docs/acceptance docs/superpowers/index.md
  git commit -m "acceptance: record the sink queries and hoard trial"
  ```

---

## Not in this plan

- `follow`, `allmyram watch` and the sink's in-memory table of latest heartbeats: part 3. When it lands, `runners` and `active` can be answered without DuckDB; the row types here are what it should send.
- `allmyram serve`: part 4. It calls `hoard.Runs`, `hoard.Health` and `hoard.SinkQuery`, and adds one run by ID and paging a run's whole output.
- An overall verdict for the hoard ("all well", "needs attention", "wrong") and the words for what is wrong. Part 5's menu needs it, and the anti-goal puts it in Go, so it becomes fields added to `hoard.Health` when part 5 is planned; the threshold "a certificate within days of expiry" is not yet a number.
- A runner whose `runner.json` sets `heartbeat_interval` away from 30 s. The design says 30 s on every runner; such a runner would flap between `up` and `quiet`.
- Compressing the sink's hourly files, and installing DuckDB from `allmyram-warden install`.
- Choosing a runner from history (#8yd4) and history by job kind (#t7n3). They are the other consumers #pxvd names for `runs` by ID and for each runner's recent load; `sinkquery` is where their queries go.
- The `using-allmyram` skill. It should mention `hoard` and the new `runs` once this merges; that edit has its own testing rule, so note it on kata 0nns.

## Questions for Gavin

Each has a recommendation, and the plan is written to the recommendation. An answer the other way changes only the task named.

1. **Finished runs sent from another machine.** *Answered by Gavin, 2026-12-15: a run from another machine is not part of this laptop's history, so the plan stands as written and the wider query is not built.* The design says a run the sink knows and the ledger does not is listed "with its runner and figures", but its five queries can only find such a run while it is running: `runs` answers for the IDs the laptop sends, and the laptop has no IDs for another machine's runs. As planned, a run from elsewhere is listed while `active` has it and drops out of `runs` when it ends. Recommendation: accept that for part 2, and if you want them to stay, let `runs` take the laptop's `--since` window and also return every run end inside it. That is one more branch in `api_runs` and in `hoard.Runs` (Tasks 2 and 6), about 60 lines with tests, and it means the sink returns every run end in the window each time, not only the unanswered ones.
2. **`runs --json` becomes one object** (D2), so that a partial list says so. Recommendation: yes, now, while `runs` is unreleased. The other way is to keep one run per line and add a last line of another kind, which every reader then has to know to skip.
3. **`runs`, `hoard` and `sink-query` never prompt for Touch ID** (D11); with an expired day key they leave the sink out and say to run `allmyram renew-day-key`. Recommendation: yes. The other way is to treat them like `status` and prompt, which would put a prompt in front of an agent's overnight `allmyram runs` and, later, behind the Mac app's back.
4. **Look-back windows** (D6): `runners` and `active` read the last 7 days, so a runner silent for longer shows "not seen in 7 days" and not a date. Recommendation: 7 days to start, and let Task 9's measurements say whether it can be the whole retention.
5. **A sink-wide cap of two queries at once** (D8), on top of the design's one per connection. Recommendation: yes; without it ten agents asking at once start ten DuckDB processes.
6. **`output` takes two offsets, one per stream** (D9), where the design says "a starting offset". Recommendation: two, because the stored offsets are per stream; with one, a page boundary cannot be resumed exactly.
7. **`allmyram sink-query`** (D12), a command the design does not list, so that `usage` and `output` are reachable from the CLI. Recommendation: add it. The other way is to leave those two queries with no laptop command until `serve`.
