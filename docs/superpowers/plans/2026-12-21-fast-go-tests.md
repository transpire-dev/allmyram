# Fast Go unit test suite Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Cut full `go test -count=1 ./...` wall time from ~2m 41s down to ~15–20s or less using pure Go 1.27 stdlib (`testing/synctest`, `t.Parallel()`, and fast test timeout/poll overrides) with zero new `go.mod` dependencies, zero lost test coverage, and clean `-race` passes.

**Architecture:** Fix each package's actual timing bottleneck in place rather than skipping tests. Expose `SetPollInterval` and `SetLogger` on `*runner.Runner` so `internal/client` tests run at `20ms` poll with per-rig log isolation; make `fakeBackend.Stop` context-aware and apply `testing/synctest` to pure in-process timer tests in `internal/runner`; run `probe.py`'s direct TCP checks concurrently in `ThreadPoolExecutor` with optional test timeout env vars; convert hardcoded `5s` test-blocking constants (`linkCLITimeout`, `guestWaitDelay`, plus `stopJobScript`'s optional `$3` wait count) into overridable defaults; narrow `logMu` in `job/compose/load.go` around `compose-go` only; add an unexported `Watcher.settle` override in `internal/ledger` while keeping `/dev/fd` checks sequential; move `localEndDrain`/`writeStall` onto `holder` in `internal/tunnel`; and add `t.Parallel()` across isolated tests in all 9 slow packages.

**Tech Stack:** Go 1.27 stdlib (`testing`, `testing/synctest`, `slog`, `sync`), Python 3 stdlib (`concurrent.futures` in `internal/selfcheck/probe.py`), Bash (`internal/tartvm/guest_darwin.go`).

**Spec:** `docs/superpowers/specs/2026-12-21-fast-go-tests-design.md`

## Global Constraints

- **Zero new `go.mod` dependencies:** Use Go 1.27 stdlib only (`testing/synctest`, `t.Parallel()`, `testing.Short()` only if needed in Task 7). Do not edit `go.mod` or `go.sum`.
- **Production defaults unchanged:** Keep default `r.poll` (`1s`), `linkCLITimeout` (`5s`), `guestWaitDelay` (`5s`), `stopJobScript` wait count (`50`), `ledger.Settle` (`100ms`), `tunnel` `localEndDrain` (`5s`) and `writeStall` (`60s`), and `probe.py` timeouts (`3s` direct / `15s` proxy) identical in production.
- **No `runner.Config` JSON schema changes:** Use methods on `*runner.Runner` (`SetPollInterval`, `SetLogger`), never new `runner.Config` JSON fields.
- **Strict `t.Parallel()` discipline:** Never call `t.Parallel()` in any test that calls `t.Setenv`, `t.Chdir`, mutates package-level vars (`linkCLITimeout`, `guestWaitDelay`, `dialRunner`, etc.), or scans process-wide `/dev/fd` (`openFDs`).
- **Strict `testing/synctest` discipline:** Use `synctest.Test` only for pure in-process goroutine/timer tests (never where goroutines spawn subprocesses or block on OS sockets/`fsnotify`).
- **Race detector and cross-OS parity:** Every task verifies with `go test -race -count=1 <pkg>` and cross-OS `go vet` (`GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go vet ./...` + host `go vet ./...`), plus `just fmt-check` and `just license-check`.
- **No reduced coverage or fake mocks:** Preserve all existing assertions and real subprocess/git/proxy/socket coverage.

## Review Focus

- **`SetPollInterval` / `SetLogger` called with zero/negative/nil values or after `New`:** `SetPollInterval(d)` with `d <= 0` and `SetLogger(nil)` must be safe no-ops keeping the defaults so production callers cannot trigger `time.NewTicker(0)` panics or nil logger panics. (Pinned in Task 1.)
- **Parallel tests vs `t.Setenv` / `os.Getenv` in `TestMain`:** When moving `GIT_CONFIG_GLOBAL=/dev/null` and `GIT_CONFIG_SYSTEM=/dev/null` to `TestMain`, tests that deliberately override `GIT_CONFIG_*` via `t.Setenv` must remain sequential (no `t.Parallel()`) so Go's race detector and test runner never panic or leak env across sibling tests. (Pinned in Tasks 1, 2, 5, 6.)
- **`probe.py` invalid/unset timeout env vars and deterministic output order:** Unset or empty `ALLMYRAM_PROBE_DIRECT_TIMEOUT` / `ALLMYRAM_PROBE_PROXY_TIMEOUT` must fall back cleanly to `3.0` and `15.0`, and concurrent direct checks must still print the exact same check names/structure expected by `ParseReport`. (Pinned in Task 3.)
- **`job/compose` `captureLogs` narrowed `logMu`:** Narrowing `logMu` to wrap only `compose-go` calls must still capture every `compose-go` `logrus` warning/error into `res.Warnings` with zero data races under `go test -race -count=3 ./job/compose`. (Pinned in Task 5.)
- **`internal/tartvm` `stopJobScript` backward compatibility with 2 args:** Calling `stopJobScript` with only 2 positional args (`dest` and grace ticks, as production `backend_darwin.go` does) must default `${3:-50}` cleanly under `bash -eu` without an unbound-variable error. (Pinned in Task 5.)

---

## File Structure

- Modify `internal/runner/lifecycle.go` — add `SetPollInterval(d time.Duration)` and `SetLogger(l *slog.Logger)`.
- Modify `internal/runner/runner_test.go`, `internal/runner/lifecycle_test.go`, `internal/runner/readiness_test.go`, and other `internal/runner/*_test.go` — move `GIT_CONFIG_*` into `TestMain`, make `fakeBackend.Stop` delay context-aware, shorten oversized 3s fake delays, apply `testing/synctest` to pure in-process timer tests, add `t.Parallel()` to isolated tests.
- Modify `internal/client/client_test.go` and other `internal/client/*_test.go` — call `r.SetPollInterval(20 * time.Millisecond)` and per-rig `r.SetLogger(...)` in `newRig`, set `GIT_CONFIG_*` in `TestMain`, add `t.Parallel()` to isolated tests.
- Modify `internal/selfcheck/probe.py` and `internal/selfcheck/selfcheck_test.go` — run direct TCP checks concurrently in `ThreadPoolExecutor`, read optional timeout env overrides (default `3.0` / `15.0`), parallelize `TestProbe*`, add timeout-default and fast-probe tests.
- Modify `cmd/allmyram/linkcli.go`, `cmd/allmyram/linkcli_test.go`, `cmd/allmyram/preflight_test.go`, and other `cmd/allmyram/*_test.go` — change `linkCLITimeout` to `var`, change `/bin/sleep 5` to `exec /bin/sleep 5`, add `t.Parallel()` to isolated tests.
- Modify `internal/tartvm/guest_darwin.go` and `internal/tartvm/*_test.go` — change `guestWaitDelay` to `var`, add `${3:-50}` to `stopJobScript`, speed up `TestGuestStopJobWithNoGroup` and `TestGuestArchiveFails`, add `t.Parallel()` to isolated tests.
- Modify `job/compose/load.go` and `job/compose/*_test.go` — narrow `captureLogs` (`logMu`) to `compose-go` calls only, add `TestMain` for constant git/env isolation, add `t.Parallel()` to isolated tests and subtests.
- Modify `internal/ledger/watch.go` and `internal/ledger/watch_test.go` — add unexported `settle time.Duration` field on `Watcher` (defaulting to `Settle`), tighten `TestWatchAddsOneWatchAndLeaksNothing`'s settle duration while keeping `/dev/fd` tests sequential.
- Modify `internal/tunnel/holder.go`, `internal/tunnel/relay_test.go`, `internal/tunnel/dial_test.go` — move `localEndDrain` and `writeStall` onto `holder` so `relay_test.go` runs in parallel, shorten `TestWedgedHolderFailsTheStarterNamingPidAndLog` deadline to `400ms`.
- Modify `internal/snapshot/*_test.go` — isolate default git config cleanly and add `t.Parallel()` to non-`t.Setenv` tests.

---

### Task 1: `internal/runner` hooks, context-aware `stopDelay`, `synctest`, and parallelism

**Files:**
- Modify: `internal/runner/lifecycle.go`
- Modify: `internal/runner/runner_test.go`
- Modify: `internal/runner/lifecycle_test.go`
- Modify: `internal/runner/readiness_test.go`
- Modify: other `internal/runner/*_test.go` (pure/isolated tests eligible for `t.Parallel()`)

**Interfaces:**
- Consumes: none.
- Produces:
  - `func (r *Runner) SetPollInterval(d time.Duration)` in `internal/runner/lifecycle.go` (ignores `d <= 0`).
  - `func (r *Runner) SetLogger(l *slog.Logger)` in `internal/runner/lifecycle.go` (ignores `l == nil`; updates `r.log`, `r.localLog`, `r.store.Log`).

- [ ] **Step 1: Write failing tests for `SetPollInterval` and `SetLogger` edge cases**

In `internal/runner/runner_test.go`, add `TestSetPollIntervalAndLoggerEdgeCases` verifying:
- `SetPollInterval(0)` and `SetPollInterval(-time.Second)` leave `r.poll == time.Second` (never zero).
- `SetPollInterval(20 * time.Millisecond)` updates `r.poll`.
- `SetLogger(nil)` leaves `r.log`, `r.localLog`, and `r.store.Log` non-nil; passing a custom `*slog.Logger` updates all three.

- [ ] **Step 2: Run test to verify it fails**

Run: `go test -run TestSetPollIntervalAndLoggerEdgeCases ./internal/runner`
Expected: FAIL (`r.SetPollInterval undefined`).

- [ ] **Step 3: Implement `SetPollInterval` and `SetLogger` in `internal/runner/lifecycle.go`**

Add both methods on `*Runner` right after `New`. Verify `TestSetPollIntervalAndLoggerEdgeCases` passes.

- [ ] **Step 4: Optimize `internal/runner` tests (`TestMain`, context-aware `stopDelay`, `synctest`, `t.Parallel()`)**

1. In `internal/runner/runner_test.go`:
   - In `TestMain`, set `GIT_CONFIG_GLOBAL=/dev/null` and `GIT_CONFIG_SYSTEM=/dev/null` (before `m.Run()`) and remove the two per-test `t.Setenv` calls from `newTestRig`. Keep any test that overrides git config with its own `t.Setenv` sequential.
   - In `fakeBackend.Stop`, replace `time.Sleep(f.stopDelay)` with a `select` on `time.After(f.stopDelay)` and `ctx.Done()` (plus optional `stopRelease chan struct{}` if cleaner for deterministic release after assertions).
2. In `internal/runner/lifecycle_test.go`:
   - Replace the `s.backend.stopDelay = 3 * time.Second` delays in the 5 pad/attach tests (`TestAttachSaysPadsPending`, `TestAttachDoesNotWaitForTheStopOfACancelledRun`, `TestAttachDoesNotWaitWithoutWritablePads`, `TestPadsPublishedExactlyWhenTheJobStarted`, `TestExitIsRecordedBeforeTheStop`) with `300 * time.Millisecond` (or a release channel closed once the assertion finishes) while preserving the exact `padResultWait` (`100ms`) ordering semantics.
3. In `internal/runner/readiness_test.go`:
   - Inspect `TestStalledUsageSampleDoesNotDelayTheStart` (5.35s) and any other pure-`fakeBackend` multi-second timer tests: wrap eligible pure in-process tests in `synctest.Test(t, func(t *testing.T) { ... })` (verifying no subprocesses or real network sockets are used inside the bubble) or make `hangStatus` unblock cleanly on test cleanup.
4. Add `t.Parallel()` to isolated tests across `internal/runner/*_test.go` that do not call `t.Setenv`, `t.Chdir`, or mutate package globals.

- [ ] **Step 5: Verify speed, race-freedom, and cross-OS vet, then commit**

Run:
- `go test -race -count=1 ./internal/runner`
- `go test -count=3 ./internal/runner`
- `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go vet ./internal/runner`
Expected: PASS cleanly with zero data races, pristine output, and single-pass time well under ~10s (down from 90.7s).

```bash
git add internal/runner/
git commit -m "runner: expose poll/logger setters and speed up unit tests"
```

---

### Task 2: `internal/client` fast poll, per-rig log buffer, `TestMain` git env, and parallelism

**Files:**
- Modify: `internal/client/client_test.go`
- Modify: other `internal/client/*_test.go`

**Interfaces:**
- Consumes: `(*runner.Runner).SetPollInterval(d time.Duration)` and `(*runner.Runner).SetLogger(l *slog.Logger)` from Task 1.
- Produces: fast, parallelized `internal/client` test suite (<10s vs 148.8s).

- [ ] **Step 1: Update `internal/client/client_test.go` harness for fast poll and parallel safety**

1. In `TestMain`, set `GIT_CONFIG_GLOBAL=/dev/null` and `GIT_CONFIG_SYSTEM=/dev/null` once before `m.Run()` (leaving `git-ssh` child invocation untouched) and remove the two per-test `t.Setenv` calls from `newRig`.
2. Give each `rig` its own `logs *lockedBuffer` and pass `slog.New(slog.NewTextHandler(g.logs, nil))` via `r.SetLogger(...)` (replacing `runnerLogs` byte-offset slicing inside `newRig`), so parallel tests never interleave or race on runner logs.
3. Call `r.SetPollInterval(20 * time.Millisecond)` inside `newRig` right after `runner.New(g.runnerCfg, g.backend)` (and anywhere else a test constructs a `runner.New` in `internal/client`).
4. Audit every test in `internal/client/*_test.go` for `t.Setenv`, `t.Chdir`, or mutations of package globals (`dialRunner`, `os.Stdin`, etc.); add `t.Parallel()` to every isolated test and table subtest.

- [ ] **Step 2: Verify speed and race-freedom, then commit**

Run:
- `go test -race -count=1 ./internal/client`
- `go test -count=2 ./internal/client`
Expected: PASS cleanly with zero data races and single-pass time well under ~10s (down from 148.8s).

```bash
git add internal/client/
git commit -m "client: use 20ms runner poll, per-rig logs, and parallel unit tests"
```

---

### Task 3: `internal/selfcheck` concurrent `probe.py` direct checks and parallel `TestProbe*`

**Files:**
- Modify: `internal/selfcheck/probe.py`
- Modify: `internal/selfcheck/selfcheck_test.go`

**Interfaces:**
- Consumes: none.
- Produces: concurrent direct checks in `probe.py` (with optional `ALLMYRAM_PROBE_DIRECT_TIMEOUT` / `ALLMYRAM_PROBE_PROXY_TIMEOUT` defaulting to `3.0` / `15.0`) and parallelized `TestProbe*` suite (<3s vs 67.5s).

- [ ] **Step 1: Write failing test for `probe.py` timeout defaults and unset/empty fallback**

In `internal/selfcheck/selfcheck_test.go`, add `TestProbeTimeoutDefaults` verifying that `probe.py` defaults to `3` seconds for direct checks and `15` seconds for proxy answers when the env vars are unset or empty (and that `probe.py` reports all expected check names in deterministic order when run with short test timeouts).

- [ ] **Step 2: Run test to verify it fails**

Run: `go test -run TestProbeTimeoutDefaults ./internal/selfcheck`
Expected: FAIL (env override / new helper behavior not present yet).

- [ ] **Step 3: Update `internal/selfcheck/probe.py` and `internal/selfcheck/selfcheck_test.go`**

1. In `internal/selfcheck/probe.py`:
   - Parse optional positive float env vars `ALLMYRAM_PROBE_DIRECT_TIMEOUT` (default `3.0`) and `ALLMYRAM_PROBE_PROXY_TIMEOUT` (default `15.0`), falling back cleanly to defaults when unset or empty.
   - Run the direct TCP checks concurrently using `ThreadPoolExecutor` (including `direct_all` hosts), then call `report(...)` in the exact same deterministic order as before.
2. In `internal/selfcheck/selfcheck_test.go`:
   - Pass `ALLMYRAM_PROBE_DIRECT_TIMEOUT=0.2` (and `ALLMYRAM_PROBE_PROXY_TIMEOUT=2.0` where appropriate) in `runProbe` unless the test overrides them.
   - Add `t.Parallel()` to all 5 `TestProbe*` tests (and other isolated tests in `selfcheck_test.go`).
   - In `TestProbeReadsTheProxysWholeAnswer`, keep the chunked-write test (`HTTP/1.1 ` + pause + `403 Forbidden\r\n\r\n`) and slow-answer check using e.g. `200ms` and `500ms` pauses with `ALLMYRAM_PROBE_PROXY_TIMEOUT=2.0` so it proves `probe.py` reads across chunked slow writes without burning 6s wall time.

- [ ] **Step 4: Verify speed, race-freedom, and commit**

Run:
- `go test -race -count=1 ./internal/selfcheck`
- `go test -count=3 ./internal/selfcheck`
Expected: PASS cleanly under ~2–3s (down from 67.5s).

```bash
git add internal/selfcheck/probe.py internal/selfcheck/selfcheck_test.go
git commit -m "selfcheck: run probe direct checks concurrently and parallelize probe tests"
```

---

### Task 4: `cmd/allmyram` `exec sleep` fix, overridable `linkCLITimeout`, and parallelism

**Files:**
- Modify: `cmd/allmyram/linkcli.go`
- Modify: `cmd/allmyram/linkcli_test.go`
- Modify: `cmd/allmyram/preflight_test.go`
- Modify: other `cmd/allmyram/*_test.go` (isolated tests eligible for `t.Parallel()`)

**Interfaces:**
- Consumes: none.
- Produces: overridable `var linkCLITimeout = 5 * time.Second` (production value unchanged), fast `TestRunnerStartStoppedMidCheckIsNoRefusal`, and parallelized isolated tests in `cmd/allmyram` (<6s vs 43.8s).

- [ ] **Step 1: Update `linkcli.go`, `linkcli_test.go`, and `preflight_test.go`**

1. In `cmd/allmyram/linkcli.go`, change `const linkCLITimeout = 5 * time.Second` to `var linkCLITimeout = 5 * time.Second`.
2. In `cmd/allmyram/linkcli_test.go`, add a small helper `setLinkCLITimeout(t, 150*time.Millisecond)` (restoring via `t.Cleanup`) and use it in `TestLoginPATHNoisyAndSlowShell`, `TestCommandVersionHangs`, and `TestShadowThatHangsOrBabblesIsUnknown` (adjusting the upper-bound duration assertion in `TestLoginPATHNoisyAndSlowShell` proportionally, e.g., `< 2*time.Second`, and keeping these tests sequential since they mutate a package var and `t.Setenv`). Keep one assertion verifying default `linkCLITimeout == 5 * time.Second`.
3. In `cmd/allmyram/preflight_test.go:116`, change `#!/bin/sh\n/bin/sleep 5\n...` to `#!/bin/sh\nexec /bin/sleep 5\n...` so canceling `ctx` terminates the child immediately.
4. Audit `cmd/allmyram/*_test.go` and add `t.Parallel()` to isolated tests (strictly skipping any test calling `t.Setenv`, `t.Chdir`, or mutating package globals).

- [ ] **Step 2: Verify speed, race-freedom, and cross-OS vet, then commit**

Run:
- `go test -race -count=1 ./cmd/allmyram`
- `go test -count=2 ./cmd/allmyram`
- `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go vet ./cmd/allmyram`
Expected: PASS cleanly under ~6s (down from 43.8s).

```bash
git add cmd/allmyram/
git commit -m "cmd/allmyram: speed up link-cli and preflight timeout tests and parallelize isolated tests"
```

---

### Task 5: `internal/tartvm` and `job/compose` speedups

**Files:**
- Modify: `internal/tartvm/guest_darwin.go`
- Modify: `internal/tartvm/guest_darwin_test.go` (and other `internal/tartvm/*_test.go`)
- Modify: `job/compose/load.go`
- Modify: `job/compose/*_test.go`

**Interfaces:**
- Consumes: none.
- Produces: fast `internal/tartvm` (<2s vs 13.3s) and fast `job/compose` (<4s vs 14.7s) with narrowed `logMu`.

- [ ] **Step 1: Speed up `internal/tartvm`**

1. In `internal/tartvm/guest_darwin.go`:
   - Change `const guestWaitDelay = 5 * time.Second` to `var guestWaitDelay = 5 * time.Second`.
   - In `stopJobScript`, change `for ((i = 0; i < 50; i++)); do` (the `job.pgid` wait loop) to `for ((i = 0; i < ${3:-50}; i++)); do` so 2-arg production calls default cleanly to `50` under `bash -eu`.
2. In `internal/tartvm/guest_darwin_test.go`:
   - Add a test verifying 2-arg invocation of `stopJobScript` still works cleanly under `bash -eu` without unbound-variable errors (Review Focus).
   - Override `guestWaitDelay` to `200 * time.Millisecond` (with `t.Cleanup` restore) in `TestGuestArchiveFails` (keeping it sequential).
   - Pass `"3"` as `$3` in `stopGuestJob` for `TestGuestStopJobWithNoGroup` (keeping production default `50` unchanged).
   - Add `t.Parallel()` to isolated tests in `internal/tartvm/*_test.go` that do not mutate `guestWaitDelay` or call `t.Setenv`.

- [ ] **Step 2: Verify `internal/tartvm` passes fast and race-free**

Run: `go test -race -count=1 ./internal/tartvm && go test -count=3 ./internal/tartvm`
Expected: PASS cleanly under ~2s (down from 13.3s).

- [ ] **Step 3: Narrow `logMu` in `job/compose/load.go` and parallelize `job/compose` tests**

1. Inspect `job/compose/load.go` and move `captureLogs(&res.Warnings)` so `logMu` wraps only the `compose-go` loading/parsing calls that log through `logrus` (not `snapshot.Ignored` / `git check-ignore` calls). Ensure warnings from `compose-go` are still captured into `res.Warnings` identically.
2. In `job/compose/*_test.go`, add `TestMain` setting `GIT_CONFIG_GLOBAL=/dev/null` and `GIT_CONFIG_SYSTEM=/dev/null` (moving shared git-config isolation out of `initGitRepo`/`isolateEnv` where safe, keeping explicit `t.Setenv` tests sequential), and add `t.Parallel()` to isolated tests and table-driven subtests (`TestRefusedFields`, `TestWarnedFields`, `TestLoadRefusesWhatValidateWould`, `TestPads`, etc.).

- [ ] **Step 4: Verify `job/compose` passes fast and race-free, then commit both**

Run:
- `go test -race -count=3 ./job/compose`
- `go test -race -count=1 ./internal/tartvm`
Expected: PASS cleanly with zero data races (`job/compose` under ~4s, `internal/tartvm` under ~2s).

```bash
git add internal/tartvm/ job/compose/
git commit -m "tartvm, compose: shorten guest wait overrides, narrow logMu, and parallelize tests"
```

---

### Task 6: `internal/ledger`, `internal/tunnel`, and `internal/snapshot` speedups

**Files:**
- Modify: `internal/ledger/watch.go`
- Modify: `internal/ledger/watch_test.go`
- Modify: `internal/tunnel/holder.go`
- Modify: `internal/tunnel/relay_test.go`
- Modify: `internal/tunnel/dial_test.go`
- Modify: `internal/snapshot/*_test.go`

**Interfaces:**
- Consumes: none.
- Produces: fast `internal/ledger` (~5.5–6s vs 12.6s), `internal/tunnel` (~5–7s vs 14.5s), and `internal/snapshot` (<3s vs 11.0s).

- [ ] **Step 1: Speed up `internal/ledger` while keeping `openFDs` tests sequential**

1. In `internal/ledger/watch.go`, add an unexported `settle time.Duration` field on `Watcher` (initialized to `Settle` in `NewWatcher`, falling back to `Settle` if `<= 0`) and use it in `arm()`. Keep exported `const Settle = 100 * time.Millisecond` unchanged.
2. In `internal/ledger/watch_test.go`, set a tighter `w.settle` (e.g., `15 * time.Millisecond`) in `TestWatchAddsOneWatchAndLeaksNothing` so the 50-read FD-leak loop finishes in ~1s instead of 5.2s while still exercising all 50 reads and checking `openFDs(t)`. Keep all 7 `openFDs(t)` tests sequential and all non-FD watch tests parallel.

- [ ] **Step 2: Move `localEndDrain` / `writeStall` onto `holder` in `internal/tunnel` and parallelize `relay_test.go`**

1. In `internal/tunnel/holder.go`, add `localEndDrain` and `writeStall` fields on `holder` (defaulting to package `localEndDrain` / `writeStall` when zero) and read them inside `relay` / `carry`.
2. In `internal/tunnel/relay_test.go`, set those fields on the per-test `holder` instead of mutating package globals, and add `t.Parallel()` to all isolated relay tests.
3. In `internal/tunnel/dial_test.go`, shorten `TestWedgedHolderFailsTheStarterNamingPidAndLog`'s `TUNNEL_TEST_START_DEADLINE` from `"2s"` to `"400ms"` (keeping `dial_test.go`'s `t.Setenv` tests sequential).

- [ ] **Step 3: Parallelize isolated tests in `internal/snapshot`**

In `internal/snapshot/*_test.go`, move shared `GIT_CONFIG_GLOBAL=/dev/null` and `GIT_CONFIG_SYSTEM=/dev/null` isolation into `TestMain` (removing redundant per-test `t.Setenv` from `initRepo`/helpers while keeping every test that deliberately sets custom `GIT_CONFIG_*`, `GIT_DIR`, `TMPDIR`, or `PATH` via `t.Setenv` sequential) and add `t.Parallel()` to all isolated tests.

- [ ] **Step 4: Verify all three packages pass fast and race-free, then commit**

Run:
- `go test -race -count=1 ./internal/ledger ./internal/tunnel ./internal/snapshot`
- `go test -count=2 ./internal/ledger ./internal/tunnel ./internal/snapshot`
Expected: PASS cleanly with zero data races (`ledger` ~5–6s, `tunnel` ~5–7s, `snapshot` <3s).

```bash
git add internal/ledger/ internal/tunnel/ internal/snapshot/
git commit -m "ledger, tunnel, snapshot: isolate test timings and parallelize unit tests"
```

---

### Task 7: Full-suite measurement, `-race` verification, and conditional `-short` decision

**Files:**
- Modify (only if needed): any remaining >5s test + `justfile` (`test-fast`)

**Interfaces:**
- Consumes: all optimizations from Tasks 1–6.
- Produces: verified full-suite timings (`go test -count=1 ./...`, `go test -race -count=1 ./...`, `just check`) and decision on whether any `-short` split is warranted.

- [ ] **Step 1: Measure full `go test -count=1 -json ./...` and inspect slowest tests**

Run: `go test -count=1 -json ./...` saving to the plan workspace, print wall-clock total, per-package durations, and top 20 slowest individual tests.
Expected: Total wall-clock time drops from ~2m 41s to ~15–20s (or faster).

- [ ] **Step 2: Evaluate conditional `-short` split**

- If no single test remains >5s (and full `go test -count=1 ./...` is under ~15–20s), keep a single `just test` with zero skipped tests (record the decision in the ledger).
- If any test still genuinely burns >5s of real wall clock after Tasks 1–6, gate only those specific tests with `if testing.Short()` and add `just test-fast` (`go test -short ./...`), keeping `just test`, `just check`, and CI running everything.

- [ ] **Step 3: Run full `go test -race -count=1 ./...` and `just check`**

Run:
- `go test -race -count=1 ./...`
- `just check`
Expected: both exit 0 with zero races, zero warnings, and clean output.
