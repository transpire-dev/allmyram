# Fast Go unit test suite

Status: design, 2026-12-21. Not built.

## Why

Running `just test` (`go test ./...`) on a clean checkout takes **2m 41s**
(161 seconds), turning every routine Go edit and `just check` into a
multi-minute wait. Profiling `go test -count=1 -json` across the slowest
packages showed that almost none of that time is genuinely slow work:

- **`internal/client` (148.8s):** `newRig` calls `runner.New` from outside
  `internal/runner`, so unexported `r.poll` stays at its `1s` production
  default instead of the `20ms` `internal/runner`'s own `newTestRig` uses.
  Roughly 60 client tests sit idle for ~2.45s each waiting on poll ticks,
  running serially (`0` `t.Parallel()` across 159 tests).
- **`internal/runner` (90.7s):** `0` `t.Parallel()` across 307 tests, 5
  pad/attach tests hardcode `stopDelay = 3s` (with `fakeBackend.Stop` sleeping
  without selecting on `ctx.Done()`, blocking `t.Cleanup(r.Close)` for 3s
  each against a `100ms` wait), and `TestStalledUsageSampleDoesNotDelayTheStart`
  blocks 5.35s in cleanup.
- **`internal/selfcheck` (67.5s):** 66.6s is 5 sequential `TestProbe*` tests,
  each running `probe.py`, which performs 4–5 sequential `3s` TCP dial
  timeouts to unreachable TEST-NET IPs (`12s` each, plus a `6s` proxy sleep in
  `TestProbeReadsTheProxysWholeAnswer`).
- **`cmd/allmyram` (43.8s):** 20.3s is 4 tests hitting hardcoded `5s`
  timeouts (`const linkCLITimeout = 5 * time.Second` in `linkcli.go` and a
  non-`exec` `/bin/sleep 5` child in `preflight_test.go`), plus `0`
  `t.Parallel()` across 296 tests.
- **11–15s ceiling packages:** `job/compose` (14.7s, `0` parallel),
  `internal/tunnel` (14.5s, `0` parallel), `internal/tartvm` (13.3s, two
  hardcoded `5s` constants `jobStopGrace` and `guestWaitDelay`),
  `internal/ledger` (12.6s, four serial watch-sleep tests), and
  `internal/snapshot` (11.0s, `0` parallel).

This is **Project 2** of the three-part simplification sequence (following
Project 1's agent guidelines and repo automation; Project 3 is Hoard UI tests
and screenshots).

## Goals

- Cut full `go test -count=1 ./...` wall time from **~2m 41s** down to
  **~15–20s or less** on a developer Mac with zero reduction in test coverage.
- Keep `go.mod` completely free of external test frameworks — use Go 1.27's
  built-in `testing/synctest`, `t.Parallel()`, and clean test timeout/poll
  overrides.
- Keep all production defaults (`poll`, `linkCLITimeout`, `jobStopGrace`,
  `guestWaitDelay`, `probe.py` timeouts) identical in production builds.
- Pass `go test -race -count=1 ./...` cleanly (and `just check` green) with
  pristine test output and zero introduced flakes.
- After optimizing, evaluate whether any tests genuinely still must sleep for
  multi-second real wall time; split out only those (if any) via
  `testing.Short()`.

## Non-goals

- Adding third-party test frameworks (`testify`, `gotestsum`, `clockwork`,
  etc.) to `go.mod`.
- Changing integration-tagged tests (`//go:build integration`) or Linux-only
  containerd/gVisor tests run via `just test-linux`.
- Speeding up Hoard Swift/XCUITest or `just app-e2e` / `just app-screenshots`
  (that is Project 3).
- Weakening any assertion or replacing real subprocess/network/git behavior
  with mocks in end-to-end tests.

## Anti-goals

- Dropping or skipping tests just to make the timer look smaller.
- Introducing shared-state data races or flaky timing assumptions when adding
  `t.Parallel()`.
- Changing production timeouts, poll intervals, or `runner.Config` JSON
  schemas just for tests.

## Constraints

- **Go 1.27 stdlib only:** `testing/synctest` is GA in Go 1.27 (no
  `GOEXPERIMENT` flag). Respect `testing/synctest`'s documented boundary: use
  it only for pure in-process goroutine/timer tests (never where goroutines
  block on external subprocesses like `git`/`python3`/shells or external OS
  I/O like `fsnotify` or loopback TCP sockets).
- **`t.Parallel()` rules:** Go panics if `t.Parallel()` is called in a test
  that uses `t.Setenv` or `t.Chdir`, or if a parallel test mutates a
  package-level variable. Tests that mutate env vars, cwd, or package globals
  must either isolate that state (e.g., per-rig structs or `TestMain` for
  constant git config isolation) or stay sequential.
- **No `runner.Config` JSON wire changes:** Any poll-interval hook exposed
  for `internal/client` tests must not add new JSON config keys that runners
  accept or reject.
- **Race detector & cross-OS parity:** `go test -race -count=1 ./...` and
  `just check` (including cross-OS `go vet` for `linux/amd64` and
  `darwin/arm64`) must pass cleanly.

## Approaches

Three approaches were weighed:

1. **Fix real bottlenecks + `testing/synctest` + `t.Parallel()` across all 9
   slow packages (chosen):** Fix the `1s` poll in `internal/client`, oversized
   fake sleeps and `synctest`-eligible timer tests in `internal/runner`,
   concurrent direct checks + test timeout override in `internal/selfcheck`,
   hardcoded `5s` constants in `cmd/allmyram` and `internal/tartvm`, and add
   `t.Parallel()` across isolated tests in all 9 slow packages. Measure
   afterward and split out via `testing.Short()` only if anything genuinely
   still has to stay slow. Trade-off: touches test harnesses across ~9
   packages and requires thorough `-race` verification, in exchange for a ~10x
   speedup of the full suite with zero lost coverage.
2. **Fix only the top 4 packages (`client`, `runner`, `selfcheck`,
   `cmd/allmyram`):** Smaller diff, cuts wall time to ~15–20s (capped by
   `job/compose` at 14.7s), leaving easy 5s timeouts and serial suites in the
   next tier untouched.
3. **Skip slow tests behind `testing.Short()` (`just test` passes `-short`):**
   Minimal code change, but hides ~60+ `client` tests locally or leaves the
   full suite at 2m 41s.

Gavin chose **Approach 1** using Go 1.27 stdlib (`testing/synctest` +
`t.Parallel()`, no external test frameworks), deferring any `-short` split
until we measure what remains after fixing the real bottlenecks.

## Design

### 1. `internal/client` (148.8s → target <10s)

- **Fast runner poll in tests:** Add a small method on `*runner.Runner`,
  `SetPollInterval(d time.Duration)` (ignoring `d <= 0`, leaving `runner.Config`
  unchanged), and call `r.SetPollInterval(20 * time.Millisecond)` inside
  `internal/client`'s `newRig(t)` (matching `internal/runner`'s `newTestRig`).
  *Our call:* use a method on `*runner.Runner` rather than a `runner.Config`
  field so `runner.json` parsing/strict-field behavior stays untouched.
- **Per-rig log buffer:** Replace `internal/client`'s shared package-global
  `runnerLogs` slicing (`logStart := len(runnerLogs.String())`) with a
  per-rig `logBuffer` passed to `r.SetLogger(...)` (or keep `runnerLogs` only
  for tests without a rig, if any), matching `internal/runner`'s `newTestRig`,
  so parallel client tests never interleave or race on runner logs.
- **Shared git-config isolation in `TestMain`:** Set `GIT_CONFIG_GLOBAL=/dev/null`
  and `GIT_CONFIG_SYSTEM=/dev/null` once in `internal/client`'s existing
  `TestMain` instead of calling `t.Setenv` in `newRig(t)`, so tests using
  `newRig` can call `t.Parallel()`. Keep explicit `t.Setenv` / `t.Chdir` tests
  sequential.
- **Parallelize isolated tests:** Add `t.Parallel()` to isolated tests and
  subtests in `internal/client` that do not call `t.Setenv`, `t.Chdir`, or
  mutate package globals (`dialRunner`, `os.Stdin`/`os.Stdout`, etc.).

### 2. `internal/runner` (90.7s → target <10s)

- **Shared git-config isolation in `TestMain`:** Move `newTestRig`'s
  `GIT_CONFIG_GLOBAL=/dev/null` and `GIT_CONFIG_SYSTEM=/dev/null` into
  `internal/runner`'s existing `TestMain` (keeping any test that overrides git
  config with its own `t.Setenv` sequential).
- **Context-aware `fakeBackend.Stop` delay:** Change `fakeBackend.Stop`'s
  `time.Sleep(f.stopDelay)` to wait on `select { case <-time.After(f.stopDelay): case <-ctx.Done(): }`, and size `stopDelay` in the 5 pad/attach tests
  proportionally to `padResultWait` (e.g., `300ms` or a release channel closed
  after the assertion instead of `3s` against a `100ms` wait) so `t.Cleanup`
  never blocks for 3 seconds.
- **`testing/synctest` where it fits cleanly:** Apply `synctest.Test` to pure
  in-process `runner` tests that exercise multi-second waits/timers purely via
  `fakeBackend` (no real TCP/SSH/git subprocesses) — starting with
  `TestStalledUsageSampleDoesNotDelayTheStart` (5.35s) and any other
  multi-second pure-`fakeBackend` readiness/lifecycle/usage tests. For tests
  that spawn `git` or loopback SSH (`newSSHRig`), do not force `synctest` —
  use fast test intervals + `t.Parallel()`.
- **Parallelize isolated tests:** Add `t.Parallel()` to isolated tests in
  `internal/runner` (skipping tests that use `t.Setenv` or mutate package
  globals).

### 3. `internal/selfcheck` (67.5s → target <3s)

- **Concurrent direct TCP checks in `probe.py`:** Run the direct TCP checks
  (`direct` / `direct_all`) concurrently using `probe.py`'s existing
  `ThreadPoolExecutor`, reporting their JSON lines in the exact same
  deterministic order. This preserves `ParseReport` behavior and speeds up
  real runner startup self-check by ~9–12s as well.
- **Test-only timeout overrides in `probe.py`:** Read optional
  `ALLMYRAM_PROBE_DIRECT_TIMEOUT` (default `3.0`) and
  `ALLMYRAM_PROBE_PROXY_TIMEOUT` (default `15.0`) in `probe.py` (ignoring
  unset/empty values). `probe.py` runs only in the runner's own self-check
  container with warden-controlled environment, never with user job env.
- **Fast parallel `TestProbe*` tests:** Pass short timeouts (e.g., `0.2s`
  direct timeout) from `runProbe` in `selfcheck_test.go`, add `t.Parallel()`
  to all 5 `TestProbe*` tests, and scale `TestProbeReadsTheProxysWholeAnswer`'s
  proxy chunk pause so it still proves `probe.py` waits past a single read
  chunk / multi-second pause without sleeping 6s (e.g., `150ms` + `300ms` with
  a `2s` proxy timeout, or keep the 6s pause only if needed — *our call:* test
  that `probe.py` reads across chunked slow writes using two `150ms` pauses
  and a `2s` proxy timeout, while keeping one explicit test verifying
  `PROXY_ANSWER_TIMEOUT` default is `15` seconds).

### 4. `cmd/allmyram` (43.8s → target <6s)

- **Fix child-process leak in `preflight_test.go`:** Change
  `#!/bin/sh\n/bin/sleep 5\n...` to `#!/bin/sh\nexec /bin/sleep 5\n...` in
  `TestRunnerStartStoppedMidCheckIsNoRefusal` so canceling the context kills
  the `sleep` process immediately instead of waiting 5 seconds for stdout/stderr
  EOF.
- **Overridable `linkCLITimeout`:** Change `const linkCLITimeout = 5 * time.Second`
  in `cmd/allmyram/linkcli.go` to `var linkCLITimeout = 5 * time.Second`
  (production value unchanged). In the 3 hanging-command tests in
  `cmd/allmyram/linkcli_test.go`, override `linkCLITimeout` to `150 * time.Millisecond`
  with `t.Cleanup` restore (keeping those tests sequential since they mutate a
  package var) and verify the timeout still triggers cleanly.
- **Parallelize isolated tests:** Add `t.Parallel()` to isolated tests in
  `cmd/allmyram` that do not use `t.Setenv`, `t.Chdir`, or swap package-level
  vars.

### 5. 11–15s ceiling packages

- **`internal/tartvm` (13.3s → target <2s):** Change `const jobStopGrace = 5 * time.Second`
  and `const guestWaitDelay = 5 * time.Second` in `guest_darwin.go` to `var`s
  (production defaults unchanged). Override to `200 * time.Millisecond` (with
  `t.Cleanup` restore) in `TestGuestStopJobWithNoGroup` and
  `TestGuestArchiveFails`, and add `t.Parallel()` to isolated tests that don't
  mutate those vars or `t.Setenv`.
- **`job/compose` (14.7s → target <3s):** Add `t.Parallel()` to top-level
  tests and table-driven subtests (`TestRefusedFields`, `TestWarnedFields`,
  `TestLoadRefusesWhatValidateWould`, `TestPads`, etc.) that do not call
  `t.Setenv`.
- **`internal/ledger` (12.6s → target <4s):** Add `t.Parallel()` to the watch
  tests (zero `t.Setenv` / `Chdir` in this package) and check whether
  `TestWatchAddsOneWatchAndLeaksNothing`'s 50-iteration settle wait can use a
  tighter test `Settle` duration while preserving the 50-read FD-leak check.
- **`internal/tunnel` (14.5s → target <5s):** Check `relay_test.go` for
  `testing/synctest` + `net.Pipe()` applicability on pure relay-stall/timeout
  tests (where real sockets aren't required to test kernel TCP buffers), and
  add `t.Parallel()` to non-`t.Setenv` tests in `internal/tunnel`.
- **`internal/snapshot` (11.0s → target <3s):** Keep tests that set custom
  `GIT_CONFIG_*` via `t.Setenv` sequential and add `t.Parallel()` to isolated
  snapshot/workspace tests (using `TestMain` or `cmd.Env` where default git
  config isolation is shared).

### 6. Measure and decide on any `-short` split

- Re-run `go test -count=1 -json ./...` and `go test -race -count=1 ./...`
  after completing sections 1–5.
- Record the before/after timings in the final report.
- Only if any individual test still genuinely requires >5s of real wall time
  after optimization, gate those specific tests behind `if testing.Short()`
  and add a `just test-fast` recipe (`go test -short ./...`), keeping
  `just test`, `just check`, and CI running the full suite.

## What's left to the builder

- Auditing each test in the 9 packages for hidden shared state before adding
  `t.Parallel()` (and proving race-freedom with `go test -race -count=1 ./...`
  and multi-pass `-count=3` on modified packages).
- Deciding which exact `internal/runner` and `internal/tunnel` tests are clean
  `testing/synctest` candidates vs fast-timeout + `t.Parallel()` candidates
  (never forcing `synctest` onto tests that use real OS sockets or subprocesses).
- Measuring final timings and deciding whether any >5s test remains to warrant
  `testing.Short()` + `just test-fast`.
