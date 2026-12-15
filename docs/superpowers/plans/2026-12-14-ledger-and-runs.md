# The laptop's ledger and `allmyram runs` Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The laptop records every job it submits in weekly JSON-lines files, and `allmyram runs` lists them.

**Architecture:** A new package, `internal/ledger`, appends one JSON line per event (submit, started, ended) to a file named for the ISO week, compresses finished weeks with zstd, and folds the lines back into runs. `client.Run` and the follower write to it; a ledger failure warns once and never fails a run. `allmyram runs` reads it without touching the network.

**Tech Stack:** Go 1.27, `github.com/klauspost/compress/zstd` and `github.com/google/renameio/v2` (both already in go.mod), `internal/filelock`.

**Spec:** `docs/superpowers/specs/2026-12-14-hoard-app-design.md`, part 1 only. Parts 2 to 5 get their own plans.

## Global Constraints

- The ledger lives in `ledger/` inside the config directory (`laptopdir.Dir.File("ledger")`), mode 0700; its files are 0600.
- One file per ISO week, named `2026-W51.jsonl` (the week of the line's time in UTC). Finished weeks become `2026-W50.jsonl.zst`. The current week stays plain.
- Every line is one JSON object with `kind`, `time` and, where the writer knows it, `key` (the submit's idempotency key).
- No environment values are recorded: not the job's `Env`, not a service's.
- A ledger that cannot be written never fails or delays a run. It warns once per process on the client's warning writer.
- No retention: nothing deletes a week.
- Gavin's real host names, addresses and tailnet name never appear in tests or docs. Use `alpha`, `bravo`, `example.org`.
- Commit subjects are `subsystem: imperative summary`. Every commit ends with `Co-Authored-By: Claude Fable 5.2 <noreply@anthropic.com>`. Push `wip/hoard-app-design` to origin after each commit. Never push main.
- After each commit, read its roborev review (`roborev job wait HEAD`) and fix or answer it before the next task.
- New Go files carry the repo's license header (`just license-add`).

## Review Focus

1. **An origin URL with credentials in it** (`https://user:token@example.org/x.git`): the ledger must hold the URL without the user and password. Test in Task 4.
2. **The ledger directory cannot be written** (a file sits where `ledger/` should be, or it is read-only): the run goes ahead and exits as it would have, with exactly one warning. Test in Task 4.
3. **A torn or garbage line in a ledger file** (a crash mid-write, a hand edit): `runs` lists every other run and says on stderr how many lines it skipped. Test in Task 2 and Task 5.
4. **A very long command** (a 1 MiB `sh -c` script): the line is capped, marked truncated, still valid JSON, and the run is unaffected. Test in Task 1.
5. **A line written to a week after that week was compressed** (a process that picked its file just before the week turned): the next compression keeps both the compressed lines and the late one. Test in Task 2.

---

### Task 1: Ledger lines and appending

**Files:**
- Create: `internal/ledger/ledger.go`
- Test: `internal/ledger/ledger_test.go`

**Interfaces:**
- Consumes: `laptopdir.Dir`, `job.Limits`, `runner.RunUsage`.
- Produces:

```go
package ledger

const (
	KindSubmit  = "submit"
	KindStarted = "started"
	KindEnded   = "ended"
)

// MaxLineBytes caps one line, newline included.
const MaxLineBytes = 16 << 10

type Line struct {
	Kind   string    `json:"kind"`
	Time   time.Time `json:"time"`
	Key    string    `json:"key,omitempty"`    // the submit's idempotency key
	RunID  string    `json:"run_id,omitempty"` // started and ended
	Runner string    `json:"runner,omitempty"`
	Submit *Submit   `json:"submit,omitempty"`
	End    *End      `json:"end,omitempty"`
}

type Submit struct {
	RepoPath         string     `json:"repo_path"` // the working tree's top level
	RepoKey          string     `json:"repo_key"`  // snapshot.RepoKey
	Origin           string     `json:"origin,omitempty"`
	Branch           string     `json:"branch,omitempty"`
	Snapshot         string     `json:"snapshot"`
	Image            string     `json:"image"`
	Entrypoint       *[]string  `json:"entrypoint,omitempty"`
	Command          []string   `json:"command"`
	CommandTruncated bool       `json:"command_truncated,omitempty"`
	Services         []Service  `json:"services,omitempty"`
	Limits           job.Limits `json:"limits"`
	TimeLimitSeconds int64      `json:"time_limit_seconds,omitempty"`
	GPU              bool       `json:"gpu,omitempty"`
	ClientVersion    string     `json:"client_version"`
}

type Service struct {
	Name  string `json:"name"`
	Image string `json:"image"`
}

type End struct {
	State    string           `json:"state"`
	Reason   string           `json:"reason"`
	ExitCode int              `json:"exit_code"`
	Detail   string           `json:"detail,omitempty"`
	Usage    *runner.RunUsage `json:"usage,omitempty"`
	From     string           `json:"from"` // "client" here; "sink" comes with part 2
}

type Ledger struct{ /* dir string; now func() time.Time */ }

func Open(d laptopdir.Dir) *Ledger
func SubmitOf(j job.Job) *Submit            // the job's fields; the caller fills the repo fields
func (l *Ledger) Append(line Line) error    // sets line.Time when zero
func weekFile(t time.Time) string           // "2026-W51.jsonl"
```

- [ ] **Step 1: Write the failing tests** in `internal/ledger/ledger_test.go`. Each opens a ledger on `t.TempDir()` (chmod 0700, with a `client.json` path inside it for `laptopdir.Open`).

  - `TestWeekFile`: `2026-12-14T12:00Z` → `2026-W51.jsonl`; `2027-01-01T00:00Z` → `2026-W53.jsonl` (ISO week, not calendar year); `2026-12-13T23:30:00-08:00` → `2026-W51.jsonl` (UTC decides).
  - `TestAppendWritesOneLine`: append a submit line; the file `ledger/<week>.jsonl` has mode 0600, the directory 0700, and the file's one line unmarshals back to an equal `Line`.
  - `TestSubmitOfLeavesOutEnv`: a job with `Env{"TOKEN":"s3cret"}` and a service with its own `Env`; the marshalled submit line does not contain `s3cret` or `TOKEN`; it does contain the image, command, limits, service name and image, `time_limit_seconds` and `gpu`.
  - `TestAppendCapsALongCommand`: a command with one 1 MiB argument; the written line is at most `MaxLineBytes`, is valid JSON, has `command_truncated: true`, and its first argument is kept when it fits.
  - `TestConcurrentAppendsStayWhole`: 16 goroutines, each with its own `Open`, append 200 lines of about 12 KiB each (a long command under the cap); afterwards the file has 3,200 lines and every one unmarshals.

- [ ] **Step 2: Run them and see them fail**

  Run: `go test ./internal/ledger/`
  Expected: FAIL, the package does not build.

- [ ] **Step 3: Implement `internal/ledger/ledger.go`** to the interface above.

  - `Append` makes the directory (0700), opens the week's file with `O_WRONLY|O_APPEND|O_CREATE` (0600), and writes the line and its newline with one `Write` call.
  - Capping: if the marshalled line is over `MaxLineBytes`, drop arguments from the end of `Submit.Command` until it fits, then set `CommandTruncated`. If one argument alone is too long, cut it to fit and keep it valid UTF-8.
  - `SubmitOf` copies `Image`, `Entrypoint`, `Command`, `Limits`, `TimeLimit` (as whole seconds), `GPU`, and each service's `Name` and `Image`.

- [ ] **Step 4: Run the tests**

  Run: `go test -race ./internal/ledger/`
  Expected: PASS.

- [ ] **Step 5: Run the concurrency test on Linux too**, since the spec asks for the append limit to be confirmed on both systems.

  Run from a checkout, with HOST the Linux test host's SSH name: `just test-linux-unit HOST ./internal/ledger "-test.run TestConcurrentAppendsStayWhole -test.count 5"`
  Expected: PASS. If lines interleave on either system, stop and report: the design's no-lock append does not hold at this size.

- [ ] **Step 6: Commit**

  ```bash
  just license-add && git add internal/ledger
  git commit -m "ledger: append submit, started and ended lines to weekly files"
  ```

---

### Task 2: Reading the ledger and compressing finished weeks

**Files:**
- Create: `internal/ledger/read.go`, `internal/ledger/compress.go`
- Modify: `internal/ledger/ledger.go` (call compression from `Append`)
- Test: `internal/ledger/read_test.go`, `internal/ledger/compress_test.go`

**Interfaces:**
- Consumes: Task 1's `Ledger`, `Line`, `weekFile`.
- Produces:

```go
// Read returns the lines of every week that could hold a line at or after
// since, oldest first, from plain and compressed files. skipped counts the
// lines that were not a JSON object with a kind.
func (l *Ledger) Read(since time.Time) (lines []Line, skipped int, err error)

// CompressFinished compresses every plain file of a week before the current
// one. A missing ledger directory is not an error.
func (l *Ledger) CompressFinished() error
```

- [ ] **Step 1: Write the failing tests.** Set the ledger's clock through an unexported `now` field.

  - `TestReadMissingDirectory`: `Read` on a ledger never written returns no lines, `skipped == 0`, `err == nil`.
  - `TestReadSkipsBrokenLines`: a file with a good line, `{"kind":`, an empty line, `not json`, and a good line returns two lines and `skipped == 2` (the empty line is not counted).
  - `TestReadSinceSkipsOlderWeeks`: lines in weeks 49, 50 and 51; `Read` with `since` in week 50 returns weeks 50 and 51 only, and lines inside week 50 older than `since` are still returned (callers filter by time).
  - `TestCompressFinishedLeavesTheCurrentWeek`: with plain files for weeks 50 and 51 and the clock in week 51, after `CompressFinished` there is `2026-W50.jsonl.zst` (mode 0600), no `2026-W50.jsonl`, and `2026-W51.jsonl` is untouched. `Read` returns the same lines as before.
  - `TestCompressKeepsALateLine`: compress week 50, then write one more plain line to `2026-W50.jsonl`, then `CompressFinished` again. `Read` returns the compressed lines and the late one, and no plain week-50 file remains.
  - `TestAppendCompressesWhenAWeekBegins`: append with the clock in week 50, move the clock to week 51 and append; week 50 is now compressed.
  - `TestCompressTwiceAtOnce`: two goroutines call `CompressFinished` together; no error, one `.zst`, every line read back once.

- [ ] **Step 2: Run them and see them fail**

  Run: `go test ./internal/ledger/`
  Expected: FAIL, `Read` and `CompressFinished` undefined.

- [ ] **Step 3: Implement `read.go` and `compress.go`.**

  - `Read` lists `*.jsonl` and `*.jsonl.zst`, keeps those whose week is not before `since`'s week, and reads each line by line with a buffer of `MaxLineBytes`.
  - `CompressFinished` takes `filelock.Lock(dir/"compress.lock")`. For each finished week's plain file it writes `<week>.jsonl.zst` through `renameio`: the bytes of any existing `.zst` for that week, then the plain file as a new zstd frame. Then it removes the plain file. (DuckDB and the zstd reader both read concatenated frames.)
  - `Append` calls `CompressFinished` when it created the current week's file (open with `O_EXCL` first, fall back to a plain open). It returns the append's own error only; a compression error is returned wrapped so the caller can warn, after the line is written.

- [ ] **Step 4: Run the tests**

  Run: `go test -race ./internal/ledger/`
  Expected: PASS.

- [ ] **Step 5: Check DuckDB reads what was written.** Add `TestDuckDBReadsTheLedger`, skipped when `duckdb` is not on the PATH: write a compressed week, a week compressed twice (two frames) and a plain week, then run `duckdb -noheader -list -c "select count(*) from read_json('<dir>/*.jsonl*', format='newline_delimited')"` and compare the count.

  Run: `go test ./internal/ledger/ -run TestDuckDBReadsTheLedger -v`
  Expected: PASS, not SKIP, on the laptop.

- [ ] **Step 6: Commit**

  ```bash
  just license-add && git add internal/ledger
  git commit -m "ledger: read weeks back and compress finished ones with zstd"
  ```

---

### Task 3: Folding lines into runs

**Files:**
- Create: `internal/ledger/runs.go`
- Test: `internal/ledger/runs_test.go`

**Interfaces:**
- Consumes: `Line`, `Submit`, `End`.
- Produces:

```go
const (
	StateNoReply = "no_reply" // submitted; the runner's answer never arrived
	StateStarted = "started"  // the runner answered; this laptop saw no end
	StateEnded   = "ended"
)

type Run struct {
	Key       string     `json:"key,omitempty"`
	RunID     string     `json:"run_id,omitempty"`
	Runner    string     `json:"runner,omitempty"`
	State     string     `json:"state"`
	Submitted *time.Time `json:"submitted,omitempty"`
	Started   *time.Time `json:"started,omitempty"`
	Ended     *time.Time `json:"ended,omitempty"`
	Submit    *Submit    `json:"submit,omitempty"`
	End       *End       `json:"end,omitempty"`
}

// Runs folds lines into runs, newest first by the run's earliest time.
func Runs(lines []Line) []Run
```

- [ ] **Step 1: Write the failing tests**

  - `TestRunsJoinsTheThreeLines`: submit, started and ended lines with one key give one `Run` in `StateEnded` with all three times, the run ID, the submit and the end.
  - `TestRunsNoReply`: a submit alone gives `StateNoReply` with the key and no run ID.
  - `TestRunsStarted`: submit and started give `StateStarted`.
  - `TestRunsEndedByRunIDOnly`: an ended line that has a run ID and no key (written by `attach`) joins the run whose started line names that run ID.
  - `TestRunsEndedWithoutSubmit`: an ended line for a run ID no other line names gives a `Run` with no `Submit`, in `StateEnded`.
  - `TestRunsKeepsTheFirstEnd`: two ended lines for one run (two attaches) give one run with the earlier one's `End`.
  - `TestRunsNewestFirst`: three runs come back ordered by submit time, newest first.

- [ ] **Step 2: Run them and see them fail**

  Run: `go test ./internal/ledger/ -run TestRuns`
  Expected: FAIL, `Runs` undefined.

- [ ] **Step 3: Implement `Runs`** in `internal/ledger/runs.go`: index by key, map run ID to key from started lines, then attach ended lines by key or by run ID.

- [ ] **Step 4: Run the tests**

  Run: `go test -race ./internal/ledger/`
  Expected: PASS.

- [ ] **Step 5: Commit**

  ```bash
  just license-add && git add internal/ledger
  git commit -m "ledger: fold lines into runs"
  ```

---

### Task 4: The client writes the ledger

**Files:**
- Modify: `internal/snapshot/snapshot.go` (add `OriginURL`)
- Modify: `internal/client/client.go` (`Client` gains a ledger; `Run` and `follower.conclude` write to it)
- Modify: `docs/superpowers/specs/2026-12-14-hoard-app-design.md` (one sentence, below)
- Test: `internal/snapshot/snapshot_test.go`, `internal/client/ledger_test.go`

**Interfaces:**
- Consumes: `ledger.Open`, `ledger.SubmitOf`, `(*ledger.Ledger).Append`, `version.Version()`, `snapshot.TopLevel`, `snapshot.RepoKey`.
- Produces:

```go
// OriginURL returns remote.origin.url with any user and password removed,
// or "" when the repo has no origin.
func OriginURL(ctx context.Context, repoDir string) (string, error)   // package snapshot

func (c *Client) record(line ledger.Line)   // appends; warns once on the first failure, then stays quiet
```

- [ ] **Step 1: Write the failing snapshot tests** in `internal/snapshot/snapshot_test.go`, using the file's existing temp-repo helper:

  - `TestOriginURLStripsCredentials`: origin `https://user:t0ken@example.org/x.git` → `https://example.org/x.git`.
  - `TestOriginURLKeepsScpForm`: origin `git@example.org:team/x.git` → unchanged (the `git` user is not a secret, and this form is not a URL).
  - `TestOriginURLNoOrigin`: a repo with no remote → `""`, nil error.

- [ ] **Step 2: Run and see them fail**

  Run: `go test ./internal/snapshot/ -run TestOriginURL`
  Expected: FAIL, `OriginURL` undefined.

- [ ] **Step 3: Implement `OriginURL`.** `git config --get remote.origin.url` exits 1 with no output when unset; that is the empty answer. Parse with `net/url` only when the value contains `://`, and clear `User`.

- [ ] **Step 4: Write the failing client tests** in `internal/client/ledger_test.go`, using the package's existing in-process runner fixture (the one the `Run` tests in `client_test.go` use; read it first and reuse its helper). Each reads the ledger back with `ledger.Open(dir).Read(time.Time{})`.

  - `TestRunRecordsSubmitStartedEnded`: a run that exits 3. The ledger has three lines sharing one key: a `submit` (runner name, repo path equal to the working tree's top level, repo key, branch, snapshot, image, command, `client_version` non-empty), a `started` with the run ID, and an `ended` with `exit_code: 3`, `reason: "Error"`, `from: "client"`. `Run` returned 3.
  - `TestRunRecordsSubmitBeforeSending`: the fixture's runner blocks the submit; while it blocks, the ledger already holds the `submit` line.
  - `TestRunRecordsNoEnv`: a job with `Env{"TOKEN":"s3cret"}`; the ledger's bytes do not contain `s3cret`.
  - `TestRunRecordsOriginWithoutCredentials`: the working tree's origin is `https://user:t0ken@example.org/x.git`; the ledger's bytes do not contain `t0ken`, and the submit's `origin` is `https://example.org/x.git`.
  - `TestAttachRecordsEnded`: `Attach` to a finished run writes one `ended` line with the run ID and no key.
  - `TestUnwritableLedgerDoesNotFailARun`: a regular file named `ledger` sits in the config directory. `Run` returns the job's exit status, and the warning writer received exactly one line, which contains `ledger`.

- [ ] **Step 5: Run and see them fail**

  Run: `go test ./internal/client/ -run 'Record|UnwritableLedger'`
  Expected: FAIL: no ledger lines are written.

- [ ] **Step 6: Implement in `internal/client/client.go`.**

  - `Load` sets `c.ledger = ledger.Open(c.dir)`.
  - `record` appends and, on the first error only, prints `allmyram: warning: could not write the run ledger in <dir>: <err>; runs are not being recorded` to `c.warn`.
  - In `Run`: make the idempotency key into a variable before marshalling the request. After `sendSnapshot` succeeds and before the first `call(..., "submit", ...)`, record the `submit` line (`ledger.SubmitOf(req.Job)` plus `RepoPath` from `snapshot.TopLevel`, `RepoKey`, `Origin`, `Branch`, `Snapshot`, `ClientVersion`). A failure to find the top level or the origin leaves that field empty; it does not fail the run.
  - When the reply's run ID is read, record `started` with the key and run ID. The follower keeps the key (`follower.key`, empty for `Attach`).
  - In `follower.conclude`, first thing, record `ended` from `final` (state, reason, exit code, detail, usage) with the follower's key and run ID.

- [ ] **Step 7: Amend the spec** so it matches what the code can do. In part 1 of the spec replace the sentence "`attach` and `cancel` add an `ended` line when they see a run end and none is recorded." with:

  > `attach` adds an `ended` line when it sees a run end. `cancel` only sends the request and never sees the end, so it adds nothing. A run attached to twice gets two `ended` lines; readers keep the first.

- [ ] **Step 8: Run the tests**

  Run: `go test -race ./internal/snapshot/ ./internal/client/`
  Expected: PASS, with no new output on a passing run.

- [ ] **Step 9: Commit**

  ```bash
  git add internal/snapshot internal/client docs/superpowers/specs/2026-12-14-hoard-app-design.md
  git commit -m "client: record each submit, start and end in the ledger"
  ```

---

### Task 5: `allmyram runs`

**Files:**
- Create: `cmd/allmyram/runs.go`
- Modify: `cmd/allmyram/main.go` (the command switch near line 63, and the usage text: add `runs` after `cancel`, described as `list the runs this laptop submitted`)
- Modify: `docs/reference/cli.md` (the laptop command table, and a new `## allmyram runs` section after `## allmyram status output`)
- Modify: `CHANGELOG.md` (a new `## Unreleased` section above `## v0.1.2`, with one entry under "The client")
- Test: `cmd/allmyram/runs_test.go`

**Interfaces:**
- Consumes: `ledger.Open`, `Read`, `Runs`, `Run`, the state constants; `laptopdir.Open`; `snapshot.RepoKey`; `configFlag` from `cmd/allmyram/run.go`.
- Produces: `func runRuns(args []string, stdout, stderr io.Writer) int`

  ```
  usage: allmyram runs [--since 24h] [--repo PATH] [--runner NAME] [--state STATE] [--json]
  ```

  - `--since` takes a Go duration or a whole number of days as `7d`. Default `24h`. A run is listed when its earliest time is within it.
  - `--repo PATH` lists runs whose `repo_key` equals `snapshot.RepoKey` of PATH, so every clone and worktree of that repo matches.
  - `--state` is one of `no-reply`, `started`, `ended`.
  - `--json` prints one `ledger.Run` object per line, newest first.
  - Without `--json`, a table with the columns `WHEN  RUNNER  STATE  RUN  REPO  COMMAND`. WHEN is local time as `2006-01-02 15:04`. STATE is `no reply`, `started`, or for an ended run its reason and exit code (`Completed 0`, `Error 3`, `TimedOut`). RUN is the run ID, or `key <key>` for a run with no reply. REPO is the last element of `repo_path`. COMMAND is the command joined with spaces, cut to 40 characters with `…`.
  - Exit status 0, also when there is nothing to list (it then prints `no runs in the last 24h` to stderr). Exit 2 for a bad flag.
  - When `Read` skipped lines, it prints `allmyram runs: skipped N unreadable ledger lines` to stderr and still exits 0.

- [ ] **Step 1: Write the failing tests** in `cmd/allmyram/runs_test.go`. A helper writes ledger lines into a temp config directory with `ledger.Open(...).Append`, then calls `run([]string{"runs", "--config", path, ...}, nil, &out, &errOut)`.

  - `TestRunsTable`: three runs (ended with exit 0, ended with exit 3, no reply). The output has the header line and three rows, newest first; the rows contain `Completed 0`, `Error 3`, and `no reply` with `key `.
  - `TestRunsJSON`: `--json` output is three lines, each unmarshalling to a `ledger.Run` with the expected `state`.
  - `TestRunsFilters`: `--runner bravo` lists only bravo's run; `--state no-reply` lists only the no-reply run; `--since 1h` leaves out a run from three hours ago; `--since 2d` includes one from yesterday.
  - `TestRunsRepoMatchesAWorktree`: two temp git repos; a run recorded with the first's repo key is listed by `--repo <first>` and by `--repo <a worktree of the first>`, and not by `--repo <second>`.
  - `TestRunsEmpty`: no ledger directory: exit 0, nothing on stdout, `no runs in the last 24h` on stderr.
  - `TestRunsSkipsBrokenLines`: a ledger file with one garbage line among good ones: the good runs are listed, stderr has `skipped 1 unreadable ledger lines`, exit 0.
  - `TestRunsBadFlag`: `--state bogus` and `--since soon` each exit 2 with a message naming the flag.
  - `TestUsageListsRuns`: `run(nil, ...)` output contains `runs`.

- [ ] **Step 2: Run and see them fail**

  Run: `go test ./cmd/allmyram/ -run 'TestRuns|TestUsageListsRuns'`
  Expected: FAIL: `runs` is an unknown command.

- [ ] **Step 3: Implement `runRuns`** in `cmd/allmyram/runs.go`, and add `case "runs": return runRuns(args[1:], stdout, stderr)` and the usage line in `main.go`. It opens the config directory with `laptopdir.Open` and makes no network call. Print the table with `text/tabwriter`.

- [ ] **Step 4: Run the tests**

  Run: `go test -race ./cmd/allmyram/ -run 'TestRuns|TestUsageListsRuns'`
  Expected: PASS.

- [ ] **Step 5: Write the docs.**

  - `docs/reference/cli.md`: the usage line, each flag, the table's columns, the three states and what each means, the JSON fields of a run (from `ledger.Run`, `Submit` and `End`), where the ledger is kept, that finished weeks are zstd-compressed, that nothing prunes it, that it holds commands and repo paths but no environment values, and that it lists only what this laptop submitted.
  - `CHANGELOG.md`, under `## Unreleased` / "The client": `allmyram runs` lists the jobs this laptop submitted, from a ledger the client now keeps in its config directory.

- [ ] **Step 6: Run everything**

  Run: `just test && just vet && just license-check && just docs-build`
  Expected: all pass.

- [ ] **Step 7: Commit**

  ```bash
  just license-add && git add cmd/allmyram docs/reference/cli.md CHANGELOG.md
  git commit -m "cli: add runs, which lists the laptop's submitted jobs"
  ```

---

### Task 6: Try it against a real runner

**Files:**
- Create: `docs/acceptance/ledger-and-runs.md` (what was run and what happened; follow the shape of `docs/acceptance/client-tunnel.md`, with made-up host names in the doc)

**Interfaces:**
- Consumes: the built client from this branch. Use a scratch build (`go build -o <scratch>/allmyram ./cmd/allmyram`); do not replace `~/.local/bin/allmyram`.

- [ ] **Step 1: Run the Linux unit tests** for the new and changed packages.

  Run from a checkout, with HOST the Linux test host's SSH name: `just test-linux-unit HOST ./internal/ledger` and `just test-linux-unit HOST ./internal/client`
  Expected: PASS.

- [ ] **Step 2: Run three real jobs** from a small scratch git repo with the scratch client and the default config: one that exits 0, one that exits 3 (`sh -c 'exit 3'`), and one attached to after it ended (`allmyram attach`). Then one with `--runner` naming a runner that is not in the config, to confirm nothing is recorded for a run that never reached a submit.

- [ ] **Step 3: Check the result.**

  Run: `<scratch>/allmyram runs` and `<scratch>/allmyram runs --json`
  Expected: the three runs, newest first, with `Completed 0`, `Error 3`, the right runner and repo; the attached run has one end. `ls -l ~/.config/allmyram/ledger` shows one `.jsonl` file, mode 0600, in a 0700 directory.

- [ ] **Step 4: Check DuckDB reads the real ledger.**

  Run: `duckdb -c "select kind, count(*) from read_json('$HOME/.config/allmyram/ledger/*.jsonl*', format='newline_delimited') group by all"`
  Expected: counts of `submit`, `started` and `ended` that match the runs made.

- [ ] **Step 5: Write `docs/acceptance/ledger-and-runs.md`** with each step, its result and what was not tried (a real week rollover, which needs a week to pass; many agents writing at once on a real workload). Add it to the docs index if the build requires it.

- [ ] **Step 6: Commit**

  ```bash
  just docs-build && git add docs/acceptance && git commit -m "acceptance: record the ledger and runs trial"
  ```

---

## Not in this plan

- The sink's figures in `runs`, `allmyram hoard`, the follow stream, `serve` and the Mac app: parts 2 to 5.
- Cancelling a submit whose reply was lost (kata 7q6w). `runs` shows its key; nothing can act on it yet.
- The `using-allmyram` skill. It should mention `runs` once this merges; that edit has its own testing rule, so note it on kata 0nns and do it separately.
