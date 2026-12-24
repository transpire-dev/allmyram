# A memory peak for a native macOS run: implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A native macOS run reports the peak memory of the processes that began after its job did, and a run with no measurement shows `-`.

**Architecture:** The runner already polls `backend.Status` every second and feeds `warden.Usage` to its usage book, which keeps the peak, used GiB-minutes and live gauges. `tartvm.Backend.Status` answers with no usage today. It will make one call into the guest per poll and answer with real figures. No sampler runs in the guest.

**Tech Stack:** Go, bash and `ps`/`awk` inside the macOS guest, the existing fake-`tart` test harness in `internal/tartvm/*_test.go`.

**Spec:** `docs/superpowers/specs/2026-12-24-mac-run-memory-peak-design.md`

## Global Constraints

- The figure is the summed resident memory, in bytes, of every guest process whose ID is not in `$dir/before.pids`, leaving out the processes of the measuring call itself.
- Nothing is left running in the guest, and the run script gains no background process.
- A guest call that fails or outlasts its context is a missing sample: `Status` answers with the last figures and returns no error because of it. The figure never fails or delays a run's end.
- `b.mu` is not held across a call into the guest.
- CPU stays unreported for a native run (`CPUUsec` 0).
- macOS build stays `CGO_ENABLED=0`; no new dependencies.
- Never edit dated files under `docs/superpowers/specs/` or `docs/acceptance/`.
- Commit subjects are `subsystem: imperative summary`, never Conventional Commits. Stage by path. Never skip hooks. Push the branch to `origin` and `github` after each commit.
- Never boot a VM and never run XCUITests on the developer's laptop.

## Review Focus

- A job that deletes or rewrites `before.pids`: the measuring call must not fail the poll; no list means figures stay as they were.
- A guest call that hangs: `Status` must return when its context ends, with the last figures.
- `Status` racing `Stop` (run with `-race`): a sample that returns after the run was stopped or replaced must not be written to another run.
- A job that ends between polls: the final status and `Stop` still carry the largest sum seen, and a run with none shows `-`, not `0 B`.
- The measuring call's own `bash`, `ps` and `awk` are new processes: they must not be counted.

---

### Task 1: Answer the status poll from the guest

**Files:**
- Modify: `internal/tartvm/guest_darwin.go` (`runScript`, new `memoryScript`, new `guestMemory`)
- Modify: `internal/tartvm/backend_darwin.go` (`run`, `Status`, `Stop`)
- Test: `internal/tartvm/guest_darwin_test.go`, `internal/tartvm/backend_darwin_test.go`

**Interfaces:**
- Produces: `Backend.Status` returns `warden.StatusResponse` whose embedded `warden.Usage` has `MemoryCurrent` (latest sum) and `MemoryPeak` (largest sum so far) for a native run whose job has started; the finished status and `Backend.Stop`'s `warden.StopResponse.Usage.MemoryPeak` carry the same peak.

- [ ] **Step 1: Write failing tests for the guest scripts**, in the style of the existing script tests in `guest_darwin_test.go` (they run the scripts with local bash):
  - `TestGuestListsProcessesBeforeTheJob`: after `runScript` runs a job, `$dir/before.pids` exists, holds the test's own process ID, and does not hold the job's process ID (have the job write `$$` to a file).
  - `TestGuestMemoryCountsOnlyNewProcesses`: with a `before.pids` that lists every current process, start a child that holds a known amount of resident memory, run `memoryScript`; the sum is at least that child's `ps` resident size and less than the sum over all processes. With the child's ID added to the list, the sum drops by about the child's size.
  - `TestGuestMemoryLeavesOutItself`: with a `before.pids` listing every current process and nothing new started, the sum is 0.
  - `TestGuestMemoryWithoutTheList`: with no `before.pids`, the script exits 0 and prints nothing.
- [ ] **Step 2: Run them and see them fail** (`go test ./internal/tartvm/ -run 'TestGuestListsProcesses|TestGuestMemory'`).
- [ ] **Step 3: Implement.** `runScript` writes `ps -A -o pid=` to `$dir/before.pids` after it claims `started` and before it starts the job. `memoryScript` takes `$1` = the run's guest directory and prints one decimal number of bytes, or nothing when there is no list. `func (b *Backend) guestMemory(ctx context.Context, vm, dir string) (bytes int64, ok bool)` runs it with `tart exec` and parses the answer; any error, empty output or unparsable output gives `ok == false`.
- [ ] **Step 4: Run them and see them pass.**
- [ ] **Step 5: Write failing tests for the backend**, using the fake `tart` the existing backend/guest tests use:
  - `TestStatusReportsGuestMemory`: for a current run in `StateRunning`, `Status` returns the measured sum as `MemoryCurrent` and `MemoryPeak`.
  - `TestStatusKeepsThePeak`: sums 300, then 100 → second `Status` has `MemoryCurrent` 100 and `MemoryPeak` 300.
  - `TestStatusKeepsFiguresWhenTheGuestCallFails`: a failing call after a good one returns the earlier figures and a nil error; a call that blocks returns when the context ends.
  - `TestFinishedStatusAndStopCarryThePeak`: after the job finishes, `Status` returns the final state with `MemoryPeak` set; `Stop` returns the same `MemoryPeak`.
  - `TestStatusSampleDoesNotLandOnAnotherRun`: a sample taken for run A that returns after A is no longer current changes nothing.
- [ ] **Step 6: Run them and see them fail.**
- [ ] **Step 7: Implement.** `run` gains `memory` and `peak int64`, guarded by `b.mu`. `Status` uses its context: under the lock it finds the run; if the job is in flight and running it releases the lock, calls `guestMemory`, retakes the lock, checks the run is still current, and records the sample. The finished branch returns `r.final` with `MemoryPeak` set from `r.peak`. `Stop` sets `resp.MemoryPeak` from the run before it clears it.
- [ ] **Step 8: Run `go test -race ./internal/tartvm/ ./internal/runner/`, `go vet ./...` and `GOOS=linux go vet ./...`; all pass.**
- [ ] **Step 9: Commit** as `tartvm: report a native macOS job's memory to the runner's status poll`.

### Task 2: Show no figure where none was measured, and document the figure

**Files:**
- Modify: `internal/hoard/runs.go` (`fillFigures`, the comment on `Run.PeakMemoryBytes`)
- Test: `internal/hoard/runs_test.go` (or the file that tests `fillFigures` today), `cmd/allmyram` runs table test
- Modify: `docs/reference/mac-runner.md`, `docs/reference/cli.md`, `docs/reference/sink-queries.md`, `docs/reference/hoard-json.md` if it describes `peak_memory_bytes`, `skills/using-allmyram/SKILL.md` if it describes MEMORY, `CHANGELOG.md` under `## Unreleased`

**Interfaces:**
- Consumes: Task 1's figures arrive in `end.usage.memory_peak_bytes` through the runner's existing usage book; no new field.

- [ ] **Step 1: Write failing tests.** An ended run whose `End.Usage.MemoryPeakBytes` is 0 has `PeakMemoryBytes == nil`; one with 1 has it set. `allmyram runs` prints `-` in MEMORY for the first.
- [ ] **Step 2: Run them and see them fail.**
- [ ] **Step 3: Implement** in `fillFigures`: set `PeakMemoryBytes` only when the peak is above 0. Check where else a 0 peak is shown as a figure (`allmyram status`, the run's end line printed by `run`, Hoard's run window through the serve API) and apply the same rule where the code formats a peak; report each place you checked.
- [ ] **Step 4: Run the tests and see them pass**; run `just app-test` if any Swift changed.
- [ ] **Step 5: Docs.** Read `.agents/skills/writing-docs/SKILL.md` first. Say, where each document describes a run's MEMORY or peak: for a native macOS run it is the largest sum, over the runner's one-second polls, of the resident memory of processes that began after the job did, macOS itself left out; a spike between polls can be missed, shared pages count once per process, a system service that starts during the run is counted, and a job shorter than a poll shows no figure. Replace today's sentences that say a native macOS run reports no memory use: it now reports memory and used GiB-minutes, and still no CPU. Add the changelog entry.
- [ ] **Step 6: Run `just docs-build`, `go test -count=1 ./internal/... ./cmd/... ./skills/...`, `just test-scripts`; all pass.**
- [ ] **Step 7: Commit** code as `hoard: show no memory figure for a run that measured none` and docs as `docs: describe a native macOS run's memory figure`.
