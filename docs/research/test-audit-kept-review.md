---
search:
  exclude: true
---

# Review of the 46 Tests Kept as "Audit Wrong"

Source: [test-audit-deletions-record.md](test-audit-deletions-record.md) (section "Kept unchanged: audit wrong") against [test-suite-audit.md](test-suite-audit.md).

## Breakdown

Out of the 46 kept tests:
- **audit wrong:** 4 (`#69`, `#97`, `#104`, `#108`) — the original audit misread the test or misclassified a unique check as a duplicate.
- **gap:** 32 — the audit's mutation passes while the other agent's real bug mutation fails; each test has value and a real blind spot left open.
- **weak:** 8 (`#15`, `#43`, `#51`, `#61`, `#76`, `#95`, `#111`, `#113`) — flaky, environment-dependent, order-dependent, or value/prose-pinning catches (4 recommend delete/replace, 4 recommend keep with tighter or looser assertions).
- **useless after all:** 2 (`#26`, `#27`) — the other agent's mutation is an artificial or behavior-neutral edit; both recommend delete.

Every non-Linux test except `#95` (Lima VM integration) was executed locally against both mutations, restoring each file and verifying an empty `git diff` after every run. Four Linux-only tests (`#72`, `#77`, `#78`, `#87`) and `#95` were judged by reading.

## Summary Table

| # | Test | Our mutation | Their mutation | Class | Recommendation |
|---|---|---|---|---|---|
| 15 | `TestDueHealthcheckWinsOverAStalledSample` (`internal/runner`) | PASSES 15/20, FAILS 5/20 | FAILS 5/20 (same mutation; 4/20 on their run) | weak | keep; assert `Status` call count <= 2 via `onStatus` |
| 16 | `TestUnhealthyDetail/capped` (`internal/runner`) | PASSES | FAILS | gap | keep; use distinct head/tail markers and UTF-8 cut |
| 18 | `TestStartable` (`job`) | PASSES | FAILS | gap | keep; add `Job.DependsOn` with `ServiceHealthy` |
| 20 | `TestDryRun` (`cmd/allmyram`) | PASSES | FAILS | gap | keep; compare with non-dry-run `parseRun` and concrete fields |
| 26 | `TestServiceReadyTCPPortGone` (`job`) | PASSES | FAILS (artificial) | useless after all | delete |
| 27 | `TestExpectedChecks` (`internal/selfcheck`) | PASSES | FAILS (non-bug) | useless after all | delete |
| 28 | `TestReportSinkSync` (`cmd/allmyram`) | PASSES | FAILS | gap | keep; add `runInvite` coverage of `SyncNewSink` wiring |
| 29 | `TestReportRunnerSinkRecord` (`cmd/allmyram`) | PASSES | FAILS | gap | keep; add `runInvite` coverage of `GiveNewRunnerSinkRecord` wiring |
| 34 | `TestVerboseFlag` (`cmd/allmyram`) | PASSES | FAILS | gap | keep; assert `ok`, drop duplicate loops, test `loadClient` wiring |
| 37 | `TestInviteAcceptsOneConnection` (`internal/transport`, integration) | PASSES | FAILS | gap | keep; remove early `return` so first-conn check always runs |
| 43 | `TestEveryInstallToolHasPackages` (`internal/hostinstall`) | PASSES | FAILS | weak | delete, or iterate production tool slices / `PlanInstall` output |
| 45 | `TestHeartbeatNamesAndValues` (`internal/telemetry`) | PASSES | FAILS | gap | keep; assert the 4 memory/shipper gauge values, `IsMonotonic`, timestamps |
| 47 | `TestSpillKeepsOrder` (`internal/shipper`) | PASSES | FAILS | gap | keep; assert `SpillBytes > 0` before draining |
| 51 | `TestMacImagePins` (`internal/components`) | PASSES | FAILS | weak | delete after asserting `Image` fields in `TestParseAccepts` |
| 52 | `TestWatchEgressTracksEachCheck` (`cmd/allmyram`) | PASSES | FAILS | gap | keep; separate `every`/`retry` durations and assert `CouldNotRunMsg` log |
| 54 | `TestRemoveCommand` (`cmd/allmyram`) | PASSES | FAILS | gap | keep; assert `info` exits 0 with empty stderr and positive line |
| 55 | `TestRemoveSinkCommand` (`cmd/allmyram`) | PASSES | FAILS | gap | keep; assert `info` exits 0 with empty stderr and positive line |
| 56 | `TestOwnerCommandsUsageErrors` (`cmd/allmyram`) | PASSES | FAILS | gap | keep; assert expected stderr substring per case |
| 60 | `TestFinishErrorReleasesLock` (`internal/owner`) | PASSES | FAILS | gap | keep; run via `startPipeInvite` + `Wait` and check `filelock.Lock` error |
| 61 | `TestStartInviteNeedsApprove` (`internal/owner`) | FAILS (online) / PASSES (offline) | FAILS (online, same mutation) | weak | keep; assert `err` names `Approve` or test `prepareInvite` directly |
| 69 | `TestCloseDuringCreateStillStops` (`internal/runner`) | PASSES | FAILS | audit wrong | keep |
| 72 | `TestKernelSyncedReads` (`internal/skew`, Linux-only) | PASSES (read) | FAILS (read / smaug) | gap | keep; extract and table-test `TIME_ERROR`/`STA_UNSYNC` bit check |
| 76 | `TestRunUsageDescribesCompose` (`cmd/allmyram`) | PASSES | FAILS | weak | delete |
| 77 | `TestRemoveTreeLeavesWhatASymlinkPointsTo` (`internal/hostinstall`, Linux-only) | PASSES (read) | FAILS (read / smaug) | gap | keep; assert `!exists(dir)` and test a dangling symlink as `path` |
| 78 | `TestReadFixture` (`internal/hostmetrics`, Linux-only) | PASSES (read) | FAILS (read / smaug) | gap | keep; use non-zero `guest`/`guest_nice` columns in `statFixture` |
| 80 | `TestParseRunnersRefusals` (`internal/sink`) | PASSES | FAILS | gap | keep; check each case against its own JSON address string |
| 81 | `TestInfoNeverSigns` (`internal/owner`) | PASSES | FAILS | gap | keep; assert `DayKeyExpires.Equal` to the expired timestamp |
| 82 | `TestInitRejectsRSAOwner` (`internal/owner`) | PASSES | FAILS | gap | keep; assert key-type error text and `os.IsNotExist` on config dir |
| 83 | `TestCheckInvite` (`internal/hosttrust`) | PASSES | FAILS | gap | keep; assert returned `got.String() == inv.String()` |
| 84 | `TestParseReport` (`internal/selfcheck`) | PASSES | FAILS | gap | keep; assert `len(empty.Checks) == len(expected)` before the loop |
| 85 | `TestIdempotencyKey` (`internal/runner`) | PASSES | FAILS | gap | keep; assert `err == nil` on both keyless `Submit` calls |
| 86 | `TestSubmitAndStatusCommands` (`internal/runner`) | PASSES | FAILS | gap | keep; assert `status == 0` on the three unchecked `s.run` calls |
| 87 | `TestHealthcheckOutputOrder` (`internal/warden`, Linux-only) | PASSES (read) | FAILS (read / smaug) | gap | keep; assert `err == nil && !resp.Healthy && !resp.Exited` |
| 89 | `TestFetchAcceptsExactlyMaxBytes` (`cmd/allmyram`) | PASSES | FAILS | gap | keep; assert `os.ReadFile(out)` equals `"12345"` |
| 91 | `TestInstallStateDirLength` (`cmd/allmyram`) | PASSES | FAILS | gap | keep; pass `--name mac` and assert `code == 2` for 63 bytes |
| 92 | `TestInfoShowsLaptopClock` (`cmd/allmyram`) | PASSES | FAILS | gap | keep; assert `code == 0 && errs == ""` on all three `info` calls |
| 93 | `TestNewRunnerClock` (`cmd/allmyram`) | PASSES on macOS (FAILS on Linux, read) | FAILS | gap | keep; temporarily set non-nil `skew.KernelSynced` on non-Linux |
| 94 | `TestInviteDrainDeliversLastBytes` (`internal/transport`, integration) | PASSES | FAILS | gap | keep; capture and assert nil errors from `Write`, `Drain`, `Close` |
| 95 | `TestOtherLimaUntouched` (`internal/limavm`, integration) | PASSES under `-run`/`-shuffle` (read) | FAILS in default order (read) | weak | delete `Test*`; move `listOthers()` post-check into `TestMain` |
| 96 | `TestLoadRefusesWhatValidateWould/"mixed-case service with its own hostname"` (`job/compose`) | PASSES | FAILS | gap | keep; call `refusal(t, err)` and assert `Field == "name"` with no `hostname` problem |
| 97 | `TestReportInvite` (`cmd/allmyram`) | PASSES | FAILS | audit wrong | keep (optionally set `Role: trust.RoleRunner`) |
| 104 | `TestPlanRefusals` (`internal/hostinstall`) | FAILS (prose reorder) | FAILS | audit wrong | keep (optionally clear `in.GPU = ""` in `"sink under another name"`) |
| 108 | `TestSendLogs` (`internal/otlplink`) | FAILS | FAILS | audit wrong | keep |
| 111 | `TestAttachToRunThatNeverStarted` (`internal/runner`) | FAILS (prose edit) | FAILS | weak | keep; unmarshal `finalLine` and check `Submit` error |
| 112 | `TestPrintNotices` (`cmd/allmyram`) | PASSES | FAILS | gap | keep; cover `runRun` calling `printNotices` and assert a short substring |
| 113 | `TestServiceWithoutImage` (`job/compose`) | FAILS (prose edit) | FAILS | weak | keep; assert semantic substrings on the rewritten error |

---

## Per-Test Evidence

### #15 `TestDueHealthcheckWinsOverAStalledSample` (`internal/runner/readiness_test.go`) — **weak**
Deleting the priority guard `if !time.Now().Before(h.next)` (`internal/runner/readiness.go:202-205`) is both our mutation and theirs. Running `go test -count=20` with the guard deleted passed 15 of 20 runs and failed 5 of 20 (matching their 4 of 20). A single `go test ./...` misses complete removal of the guard 75% of the time because `late <= 410ms` tolerates one extra 100ms stalled sample. Keep the test and make it deterministic by counting `Status` calls via `g.backend.onStatus` and asserting at most 2 before the first healthcheck.

### #16 `TestUnhealthyDetail/capped` (`internal/runner/readiness_test.go`) — **gap**
Replacing `capTail`'s body with `capHead(s, n)` (`internal/runner/readiness.go:381-390`) PASSED `TestUnhealthyDetail/capped` because both inputs are uniform strings (`"o"*6000` and `"l"*6000`) and line 273 even slices `tail[:warden.MaxReportBytes]`. Making `capTail` return `s` uncut FAILED (`detail is 10172 bytes, want at most 9 KiB`), proving the test guards length capping. Keep and add distinct head/tail markers, fix the slice to `tail[len(tail)-warden.MaxReportBytes:]`, and cover multi-byte UTF-8 rune boundaries.

### #18 `TestStartable` (`job/deps_test.go`) — **gap**
Deleting `&& allMet(j.DependsOn)` (`job/deps.go:67`) PASSED `TestStartable` because the only non-empty `Job.DependsOn` entry (`{"c", ServiceStarted}`) is already implied by `allServicesStarted`. Deleting `&& allServicesStarted` at `job/deps.go:67` FAILED on 4 assertions across `"main waits for every service"` and `"independent services in order"`. Keep and add a case with `Job.DependsOn: []Dependency{{"c", ServiceHealthy}}` where all services are started while `c` is unhealthy.

### #20 `TestDryRun` (`cmd/allmyram/run_test.go`) — **gap**
Adding `if *dryRun { j.Env = nil; j.Services = nil; j.DependsOn = nil }` after `j.Validate()` (`cmd/allmyram/run.go:422`) PASSED all three subtests because `want` is regenerated through `parseRun(t, "--dry-run", ...)`. Marshaling `job.Job{Image: opts.job.Image}` in `runRun` (`run.go:490`) FAILED both `"no Compose"` and `"Compose"`, proving the test guards JSON serialization and configless execution. Keep, generate `want` via `parseRun` with `--runner smaug` and without `--dry-run`, and assert concrete fields directly.

### #26 `TestServiceReadyTCPPortGone` (`job/job_test.go`) — **useless after all**
Gutting `Service.MarshalJSON` (`job/job.go:475`) to return an error PASSED `TestServiceReadyTCPPortGone`; the test invokes zero production functions and exercises Go stdlib `encoding/json` ignoring an unknown key plus a `reflect` field lookup. Their mutation FAILED only by re-adding a dead `ReadyTCPPort int` field tagged `ready_tcp_port` to `job.Service`, which is an artificial regression nobody writes by accident. Delete.

### #27 `TestExpectedChecks` (`internal/selfcheck/selfcheck_test.go`) — **useless after all**
Flipping every `Expected` value in `expected` (`internal/selfcheck/selfcheck.go:84-94`) PASSED `TestExpectedChecks`, which calls zero functions. Swapping the first two `"blocked"` entries in `expected` FAILED only `TestExpectedChecks`, and changes zero runtime behavior because `ParseReport` matches checks by `want.Name` via a map and `probe.py` runs checks in its own order. `TestProbeOutputParses` already catches real mismatches between `probe.py` and `expected`. Delete.

### #28 `TestReportSinkSync` (`cmd/allmyram/owner_test.go`) — **gap**
Changing `runInvite` (`cmd/allmyram/owner.go:148-151`) to return exit 1 when `laptop.SyncNewSink` fails PASSED `TestReportSinkSync`. Changing `reportSinkSync` (`owner.go:187`) to return 1 on error FAILED (`code=1, want 0`), which catches accidentally making `reportSinkSync` match `reportSinkSet`'s exit-1 behavior. Keep, and add `runInvite` coverage so `SyncNewSink` wiring and its real `"sync-sink"` error text are exercised directly.

### #29 `TestReportRunnerSinkRecord` (`cmd/allmyram/owner_test.go`) — **gap**
Deleting the `if !*sink && code == 0` block in `runInvite` (`cmd/allmyram/owner.go:155-163`) PASSED `TestReportRunnerSinkRecord`. Changing `reportRunnerSinkRecord` (`owner.go:174`) to return 1 on error FAILED (`code=1, want 0`), catching an exit-code bug in that formatter. Keep, and add `runInvite` coverage verifying `GiveNewRunnerSinkRecord` wiring when a sink record is held.

### #34 `TestVerboseFlag` (`cmd/allmyram/run_test.go`) — **gap**
Hardcoding `verbose = false` in the `loadClient` calls inside `runAttach`, `runStatus`, and `runCancel` (`cmd/allmyram/run.go:562,580,598`) PASSED `TestVerboseFlag`. Returning `false` from `runCommandFlags` (`run.go:552`) FAILED all three sub-checks (`attach`, `status`, `cancel`), proving `--verbose` flag parsing works. Keep, assert `ok` on line 433, collapse the redundant 3-way `runCommandFlags` loop, and verify `verbose` reaches `loadClient`.

### #37 `TestInviteAcceptsOneConnection` (`internal/transport/tailcat_integration_test.go`) — **gap**
Adding `go l.srv.Close()` right after `l.conns <- c` (`internal/transport/invite.go:75`) PASSED in 11.59s because `DialInvite` for `second` failed and line 271 (`if err != nil { return }`) skipped verifying `first` still worked. Omitting `c.Close()` on subsequent connections (`invite.go:78`) FAILED (`second connection stayed open`, 21.68s), proving rejection of a second connection is tested. Keep and change `if err != nil { return }` to `if err == nil { ... }` so the `first` write/read check always executes.

### #43 `TestEveryInstallToolHasPackages` (`internal/hostinstall/plan_test.go`) — **weak**
Adding `"curl"` to `tools` in `PlanInstall` (`internal/hostinstall/plan.go:74`) without adding `"curl"` to `toolPackages` PASSED `TestEveryInstallToolHasPackages`. Deleting `"useradd"` from `toolPackages` (`plan.go:280`) FAILED (`useradd: packages {debian: fedora:}`). Because the test loops over a hardcoded duplicate slice of 12 names, it only pins existing map entries and misses the primary drift bug (requiring a new command without packages). Delete, or replace with a test iterating shared production tool slices or checking `PlanInstall` output when `Tools` is empty.

### #45 `TestHeartbeatNamesAndValues` (`internal/telemetry/records_test.go`) — **gap**
Swapping `h.RunnerMemory` with `h.WardenMemory` and `h.Shipper.RAMBytes` with `h.Shipper.SpillBytes` (`internal/telemetry/records.go:122-127`) PASSED `TestHeartbeatNamesAndValues`. Zeroing `h.Hoardable` (`records.go:118`) FAILED (`hoardable = 0`), proving metric names, units, kinds, and several values are genuinely checked. Keep and assert `GetAsInt()` for all four memory/shipper gauges, `Sum.IsMonotonic`, and gauge timestamps.

### #47 `TestSpillKeepsOrder` (`internal/shipper/buffer_test.go`) — **gap**
Returning immediately from `spillIfBehind()` (`internal/shipper/buffer.go:272`) PASSED `TestSpillKeepsOrder` because the test runs purely in RAM without noticing no spill occurred. Reversing the `ram` slice loop inside `spillIfBehind()` (`buffer.go:282`) FAILED (`records out of order`), proving ordering across spill files is genuinely tested when spilling runs. Keep and assert `b.Stats().SpillBytes > 0` before draining.

### #51 `TestMacImagePins` (`internal/components/components_test.go`) — **weak**
Deleting `md.Undecoded()` and `f.validate()` (`internal/components/components.go:83-92`) PASSED `TestMacImagePins`. Swapping the `garden_linux_tag` and `garden_linux_commit` struct tags (`components.go:45-46`) FAILED only `TestMacImagePins` across the entire package because `TestParseAccepts` checks zero `Image` fields. The test pins live `deploy/components.toml` version literals (`Revision: 3`, `GardenLinuxTag: "2150.15.0"`, `GardenLinuxCommit: "fb5e4ef..."`) that break on every routine bump. Move `Image` field-decoding assertions onto the synthetic fixture in `TestParseAccepts` and delete `TestMacImagePins`.

### #52 `TestWatchEgressTracksEachCheck` (`cmd/allmyram/egresscheck_test.go`) — **gap**
Deleting `wait = retry` (`cmd/allmyram/egresscheck.go:107,111`) and `log.Error(selfcheck.CouldNotRunMsg+...)` (`egresscheck.go:105`) PASSED `TestWatchEgressTracksEachCheck`. Deleting `gate.SetEgressReady(false)` on check error (`egresscheck.go:106`) FAILED (`gate sequence [true false true true], want [true false false true]`), proving gate state tracking is tested. Keep, use distinct `every` and `retry` intervals, and inspect the log buffer for `selfcheck.CouldNotRunMsg`.

### #54 `TestRemoveCommand` (`cmd/allmyram/owner_test.go`) — **gap**
Making `runInfo` (`cmd/allmyram/owner.go:269`) return exit 1 with empty stdout PASSED `TestRemoveCommand` because line 351 discards `code` and `stderr` before checking `!strings.Contains(out, "runner smaug")`. Deleting `delete(cfg.Runners, name)` in `owner.Remove` (`internal/owner/manage.go:385`) FAILED both the `info` check and the follow-up `remove` check. Keep and assert `code == 0 && errs == ""` and an expected `info` line before the negative substring check.

### #55 `TestRemoveSinkCommand` (`cmd/allmyram/owner_test.go`) — **gap**
Making `runInfo` (`cmd/allmyram/owner.go:269`) return exit 1 with empty stdout PASSED `TestRemoveSinkCommand` because line 417 discards `code` and `stderr` before `!strings.Contains(out, "sink collector")`. Deleting `delete(cfg.Sinks, name)` in `owner.removeSink` (`internal/owner/manage.go:419`) FAILED solely at the `info` assertion (`collector is still listed after remove`). Keep and assert `code == 0 && errs == ""` and an expected `info` line before the negative substring check.

### #56 `TestOwnerCommandsUsageErrors` (`cmd/allmyram/owner_test.go`) — **gap**
Deleting `case "sync-sink":` from `cmd/allmyram/main.go:87-88` PASSED `TestOwnerCommandsUsageErrors` because `"unknown command"` also returns exit 2 and `errs` is unchecked. Changing `parseFlagsWithArgs` (`main.go:139`) to exit 1 on wrong operand counts FAILED on 4 cases (`revoke`, `revoke a b`, `renew`, `remove`). Keep and pair each row with an expected stderr substring while asserting `!strings.Contains(errs, "unknown command")`.

### #60 `TestFinishErrorReleasesLock` (`internal/owner/invite_test.go`) — **gap**
Deleting `defer release()` in `Inviting.join` (`internal/owner/invite.go:226`) PASSED `TestFinishErrorReleasesLock` because `runJoin` calls its own `release()`. Making `release` inside `joinHooks` (`invite.go:279-282`) skip `unlock()` FAILED after 5s (`the revocation lock is still held after a failed join`). Keep, drive the join through `startPipeInvite` + `i.Wait(ctx)` so `Inviting.join`'s `defer release()` is covered, and assert `err == nil` from `filelock.Lock`.

### #61 `TestStartInviteNeedsApprove` (`internal/owner/invite_test.go`) — **weak**
Deleting `if opts.Approve == nil` (`internal/owner/invite.go:109-111`) is both our mutation and theirs. Here, with DERP reachable, it FAILED in 0.62s (`StartInvite without Approve succeeded`, leaking an unclosed live DERP listener); in any offline or firewall-blocked environment, `transport.ListenInvite` returns a network error and `err == nil` PASSES. Because the catch depends on external network reachability, keep and assert `strings.Contains(err.Error(), "Approve")` (or test `prepareInvite` directly and close any non-nil `*Inviting`).

### #69 `TestCloseDuringCreateStillStops` (`internal/runner/lifecycle_test.go`) — **audit wrong**
Deleting `r.starts.Wait()` in `Close()` (`internal/runner/lifecycle.go:210`) PASSED `TestCloseDuringCreateStillStops`, while returning `nil` on an abandoned `Create` (`lifecycle.go:649`) FAILED `TestCloseDuringCreateStillStops` and PASSED `TestCloseWaitsForAStartInFlight`. Calling this test a Kind 4 duplicate of `TestCloseWaitsForAStartInFlight` was mistaken: it uniquely verifies that `Submit` returns an error when `Close` abandons `Create` and that `Stop` runs after `Create` returns, while `r.starts.Wait()` belongs to `TestCloseWaitsForAStartInFlight`. Keep.

### #72 `TestKernelSyncedReads` (`internal/skew/kernel_linux_test.go`, Linux-only) — **gap**
Judged by reading: returning `false, nil` or inverting line 19 in `internal/skew/kernel_linux.go` PASSES because line 10 discards the `bool` result (`if _, err := KernelSynced(); err != nil`). Setting a non-zero `tx.Modes` in `unix.Adjtimex` returns `EPERM` when unprivileged and FAILS (confirmed on `smaug`), which matches the test's comment (`The read changes nothing and needs no privilege`). Keep and extract a pure helper (`timexSynced(state int, status int32) bool`) to unit-test `TIME_ERROR` and `STA_UNSYNC`.

### #76 `TestRunUsageDescribesCompose` (`cmd/allmyram/run_test.go`) — **weak**
Returning exit 125 on `flag.ErrHelp` (`cmd/allmyram/run.go:331`) and deleting `fs.PrintDefaults()` (`run.go:282`) PASSED `TestRunUsageDescribesCompose`. Deleting the Compose prose paragraph (`run.go:263-278`) FAILED. The test ignores exit code, stdout, and flag definitions, and only asserts 6 substrings inside a static string literal. Delete.

### #77 `TestRemoveTreeLeavesWhatASymlinkPointsTo` (`internal/hostinstall/uninstall_linux_test.go`, Linux-only) — **gap**
Judged by reading: replacing `removeTree` (`internal/hostinstall/uninstall_linux.go:339-358`) with `return nil` or changing `os.Lstat(path)` to `os.Stat(path)` at line 340 PASSES because lines 46–51 check only `err == nil` and `exists(keep)`. A `removeTree` that follows symlinks and deletes targets outside `dir` FAILS at line 49 (confirmed on `smaug`), guarding a real security invariant against future refactors. Keep, assert `!exists(dir)`, and add a case passing a dangling symlink directly as `path`.

### #78 `TestReadFixture` (`internal/hostmetrics/read_linux_test.go`, Linux-only) — **gap**
Judged by reading: changing `var v [8]uint64` to `var v [10]uint64` (`internal/hostmetrics/read_linux.go:170`) PASSES because `statFixture` (line 35) sets `guest` and `guest_nice` to `0 0`. Dropping `softirq` (column 7, value `60`) from `CPUTotal` FAILS the exact `got != want` struct comparison (confirmed on `smaug`), proving `/proc` and cgroup parsing across all 13 `Sample` fields is tested. Keep and set non-zero `guest`/`guest_nice` values in `statFixture`.

### #80 `TestParseRunnersRefusals` (`internal/sink/runners_test.go`) — **gap**
Echoing `r.Address` in the bad-address error (`internal/sink/runners.go:56`) PASSED `TestParseRunnersRefusals` because `"bad address"` puts `"not-an-address"` in its JSON while line 75 checks `!strings.Contains(err.Error(), addr)`. Echoing `r.Address` in the duplicate-address error (`runners.go:59`) FAILED `"duplicate address"` (`holds a runner's address`). Keep and check each subtest against the address string actually present in its JSON.

### #81 `TestInfoNeverSigns` (`internal/owner/info_test.go`) — **gap**
Returning `time.Time{}, nil` from `certExpiry` for expired certs (`internal/owner/info.go:166`) PASSED `TestInfoNeverSigns` because `time.Time{}.Before(now)` is true. Calling `l.EnsureClientCert(ctx, false)` inside `Info` (`info.go:72`) FAILED (`Info asked for 1 signatures, want 0` and `DayKeyExpires` in the future). Keep and assert `info.DayKeyExpires.Equal(time.Unix(now.Add(-time.Hour).Unix(), 0))`.

### #82 `TestInitRejectsRSAOwner` (`internal/owner/init_test.go`) — **gap**
Deleting `trust.CheckOwnerKeyType(ownerPub)` at `internal/owner/init.go:70-72` PASSED `TestInitRejectsRSAOwner` (creating the directory and `tailcat.json` before `SignApproval` fails with 0 signatures). Allowing `ssh.KeyAlgoRSA` in `trust.CheckOwnerKeyType` (`internal/trust/signed.go:42`) FAILED (`RSA owner key accepted`), proving end-to-end RSA refusal. Keep and assert `err` names the unsupported key type and `os.Stat(filepath.Dir(opts.ConfigPath))` returns `os.IsNotExist`.

### #83 `TestCheckInvite` (`internal/hosttrust/hosttrust_test.go`) — **gap**
Returning `join.Invite{}, err` from `CheckInvite` (`internal/hosttrust/hosttrust.go:53`) PASSED `TestCheckInvite` because line 190 discards the returned `join.Invite`. Changing `join.MaxMessage` to `64` (`hosttrust.go:46`) FAILED (`the invite is damaged`), proving `CheckInvite` reads and validates full invites. Keep and assert `got.String() == inv.String()`.

### #84 `TestParseReport` (`internal/selfcheck/selfcheck_test.go`) — **gap**
Returning `Report{Passed: false}` with empty `Checks` when `len(seen) == 0 && len(garbled) == 0` (`internal/selfcheck/selfcheck.go:306`) PASSED `TestParseReport` because the loop at line 92 runs 0 iterations. Deleting `c.Outcome = "missing"` (`selfcheck.go:312`) FAILED on all 11 checks on empty input. Keep and assert `len(empty.Checks) == len(expected)` before the loop.

### #85 `TestIdempotencyKey` (`internal/runner/runner_test.go`) — **gap**
Making `start()` return an error when `rec.IdempotencyKey == ""` (`internal/runner/lifecycle.go:578`) PASSED `TestIdempotencyKey` because lines 677–678 discard `err` from both keyless `Submit` calls. Deleting `if key == ""` in `FindByIdempotencyKey` (`internal/runner/store.go:188-190`) FAILED (`keyless submits share a run id`). Keep and assert `err == nil` on both keyless `Submit` calls.

### #86 `TestSubmitAndStatusCommands` (`internal/runner/runner_test.go`) — **gap**
Returning `errors.New("boom")` after encoding `finalLine` in `cmdAttach` (`internal/runner/commands.go:255`) PASSED `TestSubmitAndStatusCommands` because lines 1275, 1294, and 1298 discard the SSH exit status. Deleting `if !r.egressReady.Load()` in `Submit` (`internal/runner/lifecycle.go:469-471`) FAILED (`submit with egress closed: 0 ""`), proving the test covers end-to-end SSH commands and egress gating. Keep and assert `status == 0` on lines 1275, 1294, and 1298 plus `err == nil` on lines 1283 and 1287.

### #87 `TestHealthcheckOutputOrder` (`internal/warden/server_test.go`, Linux-only) — **gap**
Judged by reading: returning a non-nil `err` alongside `resp.Output` when `code != 0` in `doHealthcheck` (`internal/warden/server.go:786-789`) still delivers `resp.Output == "out\nerr\n"` through `Client.Healthcheck` (`internal/warden/protocol.go:240-242`) and PASSES because line 1869 discards `err`. Swapping `stdout` and `stderr` in `append` (`server.go:788`) FAILS at line 1870 (confirmed on `smaug`), directly testing the function's stated contract. Keep and assert `err == nil && !resp.Healthy && !resp.Exited`.

### #89 `TestFetchAcceptsExactlyMaxBytes` (`cmd/allmyram/fetch_test.go`) — **gap**
Adding `if n == maxBytes { return nil }` before `os.Rename(f.Name(), out)` (`cmd/allmyram/fetch.go:108`) PASSED `TestFetchAcceptsExactlyMaxBytes` because `out` is never read or stated. Changing `if n > maxBytes` to `if n >= maxBytes` (`fetch.go:97`) FAILED (`code=1`, `"over --max-bytes (5)"`), proving the off-by-one boundary check works. Keep and assert `os.ReadFile(out)` equals `"12345"`.

### #91 `TestInstallStateDirLength` (`cmd/allmyram/install_darwin_test.go`) — **gap**
Returning `errors.New("broken")` in `planInstall` when `len(l.state) == 63` (`cmd/allmyram/install_darwin.go:283`) PASSED `TestInstallStateDirLength` because line 470 treats any exit-1 error omitting `"too long"` as accepted. Changing `n >= maxUnixPath` to `n >= maxUnixPath-1` in `limavm.CheckHome` (`internal/limavm/vm.go:181`) FAILED on the 63-byte case (`want refused false`), proving the exact 63/64-byte boundary is enforced. Keep, pass `--name mac`, and assert `code == 2` for 63 bytes.

### #92 `TestInfoShowsLaptopClock` (`cmd/allmyram/owner_test.go`) — **gap**
Returning exit 1 after `printInfo` in `runInfo` (`cmd/allmyram/owner.go:280`) PASSED `TestInfoShowsLaptopClock` because all three `runCmd` calls discard `code` and `stderr`. Deleting the `!info.LaptopClockFailedAt.IsZero()` case (`owner.go:325-326`) FAILED (`laptop clock: not measured (no disagreement seen)`), proving all three clock-display branches are checked. Keep and assert `code == 0 && errs == ""` on all three `info` calls.

### #93 `TestNewRunnerClock` (`cmd/allmyram/runner_test.go`) — **gap**
Deleting `KernelSynced: skew.KernelSynced` (`cmd/allmyram/runner.go:215`) PASSED on macOS (and FAILS on Linux by reading `internal/skew/kernel_linux.go`, where `skew.KernelSynced != nil`). Assigning `Server: cfg.NTPServer` directly without calling `skew.NTPServer` (`runner.go:213`) FAILED on macOS (`ntp_server "": Server = "", want "pool.ntp.org"`), showing the audit overstated duplication with `internal/skew/explain_test.go` because this test verifies `newRunnerClock` wires `skew.NTPServer`. Keep and temporarily stub `skew.KernelSynced` to a non-nil func on non-Linux so forwarding is checked on every OS.

### #94 `TestInviteDrainDeliversLastBytes` (`internal/transport/tailcat_integration_test.go`) — **gap**
Returning `errors.New("drain failed")` after `c.client.DrainTCP(ctx)` (`internal/transport/invite.go:160`) PASSED in 1.63s because the writer goroutine ignores errors from `Write`, `Drain`, and `Close`. Omitting `c.client.DrainTCP(ctx)` (`invite.go:160`) hung `io.ReadAll(sc)` until the 15s test timeout (FAILS), proving `Drain` genuinely flushes TCP segments before shutdown. Keep and propagate/assert nil errors from `c.Write`, `c.Drain`, and `c.Close`.

### #95 `TestOtherLimaUntouched` (`internal/limavm/vm_integration_darwin_test.go`, integration) — **weak**
Judged by reading (requires Lima integration suite): deleting `"LIMA_HOME="+v.cfg.Home` (`internal/limavm/vm.go:222`) PASSES under `-run TestOtherLimaUntouched` or `-shuffle=on` (whenever scheduled before the VM tests), and FAILS only when run last in the default source order after the VM tests execute. Because its catch depends entirely on test order, delete `TestOtherLimaUntouched` as a standalone `Test*` and move the `listOthers()` post-check into `TestMain` immediately after `m.Run()`.

### #96 `TestLoadRefusesWhatValidateWould/"mixed-case service with its own hostname"` (`job/compose/invariants_test.go`) — **gap**
Returning a non-`*RefusalError` from `selectServices` (`job/compose/select.go:39`) on uppercase service names PASSED this subtest because lines 118–124 ignore `nil` and non-`*RefusalError` errors. Changing `case taken && other != svc.Name:` to `case taken:` in `checkHostnames` (`job/compose/invariants.go:97`) FAILED (`hostname: "mydb" already names service MyDB`), proving self-collision exemption is checked. Keep, call `refusal(t, err)`, assert `{Service: "MyDB", Field: "name"}` is present, and assert no `Field == "hostname"` problem exists.

### #97 `TestReportInvite` (`cmd/allmyram/owner_test.go`) — **audit wrong**
Changing `join.ErrAckLost` wording in `internal/join/wire.go:71` PASSED `TestReportInvite`, while dropping `%v`/error from `reportInvite`'s lost-ack format (`cmd/allmyram/owner.go:221`) FAILED on both `"recorded on the laptop"` and `"may not have heard back"`. My Kind 1 reading ("cannot fail") was mistaken: `reportInvite` is responsible for printing the `err` passed to it, and those assertions genuinely catch omitting `err` from stderr. Keep (optionally set `Role: trust.RoleRunner` on `smaug` so `Pending` matches what `RunLaptop` produces).

### #104 `TestPlanRefusals` (`internal/hostinstall/plan_test.go`) — **audit wrong**
Reordering the `rm -f` arguments in step 5 (`internal/hostinstall/plan.go:101`) FAILED legacy-helper row 3 (minor prose brittleness), and disabling the sink-rename refusal (`plan.go:137-139`) FAILED `"sink under another name"`. My Kind 4 reading that the three legacy-helper rows duplicated each other was mistaken: each row checks a distinct command in the 5-step manual migration sequence. Keep (optionally clear `in.GPU = ""` in `"sink under another name"` so its `Inputs` matches `ParseInstallFlags`).

### #108 `TestSendLogs` (`internal/otlplink/link_test.go`) — **audit wrong**
Routing `"logs"` to `"/v1/metrics"` in `Exporter.Send` (`internal/otlplink/exporter.go:182`: `if kind == "logs" { kind = "metrics" }`) FAILED solely `TestSendLogs` across the entire `internal/otlplink` package. My Kind 4 duplicate claim was mistaken: `TestSendConfirmed` sends only `"metrics"`, `TestCollectorHandler` bypasses `Exporter.Send`, and `TestReconnectAfterBreak` never asserts `kind == "logs"` on the collector. Keep.

### #111 `TestAttachToRunThatNeverStarted` (`internal/runner/runner_test.go`) — **weak**
Changing `"the warden"` to `"warden"` in the fallback detail (`internal/runner/lifecycle.go:655`) FAILED `TestAttachToRunThatNeverStarted`, confirming the audit's Kind 4 prose-pinning finding. Clamping `ExitCode` to `max(0, rec.ExitCode)` (`internal/runner/commands.go:252`) also FAILED (and uniquely fails this test), proving the underlying `attach` check is real. Keep, unmarshal stdout into `finalLine` to assert `State`, `ExitCode`, `Reason`, `!OutputTruncated`, and `Detail != ""` without verbatim prose matching, and assert `err != nil` on `Submit`.

### #112 `TestPrintNotices` (`cmd/allmyram/run_test.go`) — **gap**
Deleting `printNotices(opts.job, stderr)` at `cmd/allmyram/run.go:498` PASSED `TestPrintNotices`. Inverting `if j.GPU` to `if !j.GPU` (`run.go:519`) FAILED on both GPU and non-GPU cases, proving the helper's branch condition is checked. Keep (or move to `runCmd`), verify `runRun` actually calls `printNotices`, and assert a short substring such as `"GPU support is beta"` in place of the 185-character verbatim sentence.

### #113 `TestServiceWithoutImage` (`job/compose/load_test.go`) — **weak**
Changing `"every service needs"` to `"each service needs"` in `job/compose/load.go:313` FAILED all three subtests, confirming the audit's Kind 4 prose-pinning finding. Removing the `noImage` rewrite (`load.go:312-314`) also FAILED all three subtests, proving the rewrite itself is tested. Keep and replace exact 192-character string equality with semantic substring assertions (`service "` + `tc.service` + `" has no image` and `--image`).
