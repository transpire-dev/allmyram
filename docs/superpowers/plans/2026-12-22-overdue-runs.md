# Say when a run is far past its usual time: implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A running run that has lasted far longer than the same command usually takes is marked in `allmyram runs`, `allmyram hoard` and Hoard, and Hoard notifies once.

**Architecture:** `internal/hoard` works out each run's usual time and the moment it becomes overdue from the laptop's ledger, and gives both with the run. The CLI and Hoard compare the clock with that moment; neither repeats the rule.

**Tech Stack:** Go (`internal/hoard`, `cmd/allmyram`, `internal/serve`), Swift (HoardKit, HoardUI), Swift Testing.

**Spec:** `docs/superpowers/specs/2026-12-22-overdue-runs-design.md`

## Global Constraints

- History for a run: earlier runs in the ledger with the same `RepoKey`, the same `Command` (every argument equal; neither run's command truncated or removed) and the same `Target`, that completed successfully (a normal completion with exit code 0 and a usable duration: a refused submit, whose ending has a zero exit code and never ran, is not one), submitted before this run and within the 30 days before it. Filter first, then take the newest 10.
- Fewer than 5 such runs: no usual time; the run is never marked.
- Usual time: the median of their durations.
- Fence: Q3 + 1.5 × (Q3 − Q1), quartiles by linear interpolation between the sorted durations (position `p × (n − 1)`, zero-based).
- Overdue threshold: `max(fence, median + 5 minutes)`. `overdue_at` = the run's start + threshold.
- JSON: `usual_seconds` (number) and `overdue_at` (the API's time form) on a run; both absent when there is no usual time. `overdue_at` is absent on an ended run; `usual_seconds` stays.
- A run is overdue only when the sink says it is running (state `running`), now is after `overdue_at`, and it has not ended. Never for `started` (the ledger's own word, before the sink is heard: a detached run can have finished with only its submit and start in the ledger, and "has run 36m" would be untrue), `unknown`, `no_reply`, or a run from elsewhere. `usual_seconds` and `overdue_at` are still given for a `started` run, so the mark appears as soon as the sink confirms it.
- The numbers 10, 5, 30 days, 1.5 and 5 minutes are named constants in one file.
- History also matches on the run's `Runner`: only earlier runs on the same runner count.
- Advisory only: no verdict level, no exit status, no warning colour or word ("overdue" is the code's name for it; the words shown are "has run 36m; it usually takes 2m" and "36m (usually 2m)").
- Nothing a runner or the sink sends or stores changes. allmyram never stops a run for being overdue.
- A run's history is found without the sink, so the ledger-alone list (`sink=0`, `--no-sink`) carries the fields too.
- Runs given on the event stream (`internal/hoard/picture.go`, `/v1/events`) carry the fields as the list's do, by the same lookup: Hoard replaces a row with an event's run, so an event without them would erase them, and a run submitted after Hoard's first list would never get them.
- Reading history must not change what the list says of itself: a week needed only for history that cannot be read is not reported in `RunList.Ledger.UnreadFiles`, `SkippedLines` or `Error` (Hoard treats a list with unread files as partial and stops pruning). Such a run simply has less history.
- Timestamps at full precision, UTC. No sleeping tests. Test output pristine.
- Commit subjects `subsystem: imperative summary`; the repo's `commit-messages` and `writing-docs` skills.

## Review Focus

- A history holding one freak long success (nine at 2m, one at 50m): threshold stays near 7m.
- All durations equal: fence equals the median; the 5-minute floor decides.
- Exactly 4 and exactly 5 history runs: none, then some.
- A run whose own command was truncated in the ledger, or history runs whose commands were: no match, no usual time.
- A list window of 24h whose history lies in earlier weeks: history is still found, and the ledger is read once for the whole list, not once per run.
- Five matching successes followed by six newer matching refusals: the usual time is still found.
- A detached run that finished, with only submit and start in the ledger, read with `--no-sink` after its `overdue_at`: not marked.
- A week file needed only for history is unreadable: the list's `unread_files` stays empty.
- A run arriving on the event stream after the first list, and a later event for a run the list enriched: both carry the fields; an ending drops `overdue_at`.

---

### Task 1: The usual time and the overdue moment (Go)

**Files:**
- Create: `internal/hoard/usual.go`, `internal/hoard/usual_test.go`
- Modify: `internal/hoard/runs.go` (fill the fields), `internal/hoard/apijson.go` if the run's JSON is built there
- Test: `internal/hoard/usual_test.go`, `internal/hoard/runs_test.go`

**Interfaces:**
- Produces: `Run.UsualSeconds *float64` (`json:"usual_seconds,omitempty"`), `Run.OverdueAt` (the package's API time type, omitted when zero; `json:"overdue_at"`), `func (r Run) Overdue(now time.Time) bool`, and `func usualOf(durations []time.Duration) (median, threshold time.Duration, ok bool)`.

- [ ] **Step 1:** Tests for `usualOf`: the Review Focus cases with exact expected values (nine × 2m + one × 50m; all equal; 4 vs 5 samples; a spread 1m..10m), and quartile interpolation on a hand-computed set.
- [ ] **Step 2:** Run them; they fail (undefined).
- [ ] **Step 3:** Implement `usualOf` and the constants.
- [ ] **Step 4:** Tests in `runs_test.go` for the fields on a listed run: matching history across week files outside the list's window; non-matching repo, command, target, exit code; truncated commands; an ended run keeps `usual_seconds` and has no `overdue_at`; `--no-sink` carries them; `Overdue(now)` by state.
- [ ] **Step 5:** Fill the fields in the runs query. Read the history weeks once per list (extend the existing read back 30 days for history only; the listed runs stay those of the window). A duration for a history run is the one `DurationSeconds` would give it.
- [ ] **Step 6:** `go vet ./...`, `go test ./internal/hoard ./internal/serve ./cmd/allmyram`. Commit.

### Task 2: `allmyram runs` and `allmyram hoard`

**Files:**
- Modify: `cmd/allmyram/runs.go`, `internal/hoard/verdict.go` (and where health gathers running runs), `docs/reference/cli.md`, `docs/reference/hoard-json.md`
- Test: `cmd/allmyram/runs_test.go`, `internal/hoard/verdict_test.go`

**Interfaces:**
- Consumes: `Run.UsualSeconds`, `Run.OverdueAt`, `Run.Overdue(now)`.

- [ ] **Step 1:** Tests: the TIME column of an overdue run reads `36m (usually 2m)`; a running run not yet overdue and an ended run are unchanged; `--json` has both fields. `allmyram hoard` prints an advisory line `RUN on RUNNER has run 36m; it usually takes 2m` for each overdue run, apart from the problems: the verdict and the exit status are what they would be without it (`hoard: ok` when nothing else is wrong), and `--json` carries the lines in a field of their own (not in `problems`).
- [ ] **Step 2:** Implement. If health has no access to the ledger's runs today, say what it costs to give it and keep it to one read.
- [ ] **Step 3:** Docs: the column, the fields, the verdict line, and the rule in plain words (usual time, the fence, the floor, five runs).
- [ ] **Step 4:** `go test`, `just docs-build`. Commit.

### Task 3: Hoard shows it

**Files:**
- Modify: HoardKit's run model (decode `usual_seconds`, `overdue_at`), `app/macos/Sources/HoardUI/RunsModel.swift` and the run details model (wording), the Runs row and details views, fixtures, previews, `app/macos/fakeserve` scenario
- Test: HoardKit decode tests, `RunsTests.swift`, the details model's tests

**Interfaces:**
- Consumes: the two JSON fields.
- Produces: on the app's run type, `func isOverdue(at: Date) -> Bool`; in the model, the duration text `36m (usually 2m)` and the details line.

- [ ] **Step 1:** Tests: decode with and without the fields; `isOverdue` by state and time; the row text before and after `overdue_at` with an injected now; the details line; an ended run shows its usual time in details only.
- [ ] **Step 2:** Implement. The row turns over by itself as the clock passes `overdue_at`, the way running durations already tick; no re-read.
- [ ] **Step 3:** Previews: an overdue row (light and dark), its details. The narrowest-pane fit test covers the longer duration text.
- [ ] **Step 4:** `just app-test`, `just app-previews` and look at them. Commit.

### Task 4: Hoard notifies once, and the guide

**Files:**
- Modify: `app/macos/Sources/HoardKit/Notifier.swift` and its state, the store or session where run notices are raised, `docs/how-to/install-hoard.md` (or the Hoard guide that lists its notifications), `CHANGELOG.md`
- Test: the notifier's tests

- [ ] **Step 1:** Tests (no view mounted): one notice when a held run passes `overdue_at`; none again for the same run; none for a run already overdue when first seen in a session; none after it ends; the notice names the command, the runner and both figures.
- [ ] **Step 1a:** Test: the stream drops before a held run's `overdue_at` and the clock passes it: no notice while disconnected (the held `running` row may be stale: the run can have ended during the outage), for both ways Hoard loses the stream: the app's WebSocket closing (`serveLost`) and an in-band `disconnected` event on an open one (`sinkLost`); after reconnect, a notice only if the reconciled run is still `running` and past `overdue_at`.
- [ ] **Step 2:** Implement in the session (HoardKit), with an injectable clock: the session keeps the pending `overdue_at` of the runs it holds and checks them itself, so a notice is sent with no window or menu open. The row's `TimelineView` only draws.
- [ ] **Step 3:** Guide and CHANGELOG (Unreleased). UI test only if the fast UI-test setup can stage an overdue run cheaply from fakeserve; else say why not.
- [ ] **Step 4:** `just app-test`, `just docs-build`, the UI tests by the current recipe if touched (bounded; cancel and report past 5 minutes). Commit.
