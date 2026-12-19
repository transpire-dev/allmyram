---
search:
  exclude: true
---

# Go Test Suite Audit

## Summary

- **Test functions read:** 1,257 `Test*` functions across all 124 `*_test.go` files (excluding 4 `TestMain` functions).
- **Baseline checks:** `go test ./...` passes; `GOOS=linux go vet ./...`, `GOOS=linux go vet -tags=integration ./...`, `GOOS=linux go vet -tags="integration gpu" ./...`, and `go vet -tags=integration ./...` exit 0. Zero tests skipped during `go test ./...`.
- **Mutations executed:** 23 production mutations applied and restored (22 survived, 1 failed as expected and cleared `TestResumeAfterSleep`).
- **Findings:** 117 total (by primary defect kind):
  - Kind 1 (cannot fail / tautological / missing assertions / ignored errors): 43
  - Kind 2 (tests fakes, stubs, or test overrides): 2
  - Kind 3 (exercises code production never runs): 7
  - Kind 4 (duplicates or brittle implementation pins): 27
  - Kind 5 (name or comment claims more than checked): 33
  - Kind 6 (self-regenerated comparison): 3
  - Kind 7 (synthetic input shape real callers never produce): 2

### The Three Worst

1. **`internal/hostinstall/gvisor_test.go:133` — `TestUnpackGVisorRefusesEscape` (Kind 1):** All four tarball security subtests (`dotdot`, `absolute`, `symlink`, `hardlink`) omit required files (`runsc`, `containerd-shim-runsc-v1`, `gvisor-bin/`). Every subtest fails for missing required files after the top-level allowlist skips the escaping paths. Deleting both the path-escape check (`gvisor.go:100-102`) and the symlink/hardlink rejection (`gvisor.go:120-121`) leaves `TestUnpackGVisorRefusesEscape` and the entire `internal/hostinstall` package passing (mutation run).
2. **`internal/transport/tailcat_integration_test.go:80` (lines 149–155) — `TestSSHOverTailcat` (Kind 1):** The allow-list rejection check calls `DialPort` with `filepath.Join(dir, "stranger.key")` without creating that file. `loadClientKey` fails locally with `fs.ErrNotExist` before touching the network, and the test checks only `err == nil`. Deleting `AllowedClients: slices.Clone(allowed)` in `internal/transport/tailcat.go:171` leaves `TestSSHOverTailcat` passing.
3. **`internal/runner/lifecycle_test.go:1138` — `TestAttachAfterARecordFailureFollowsTheOutput` (Kind 5):** Never creates a log file or sets `LogPath` on the backend status, so `cmdAttach` never enters `if rec.LogPath != ""` and never reads or follows any output. Deleting the entire output-following block in `internal/runner/commands.go:217-244` still passes (mutation run). The missing setup also masks a production bug: `learnLogPath` (`internal/runner/lifecycle.go:969`) sets `e.logPathAsked = true` before `recordLogPath` fails on the read-only `runs/` directory and never retries once `runs/` becomes writable again.

---

## Findings

### 1. `internal/hostinstall/gvisor_test.go:133` — `TestUnpackGVisorRefusesEscape`
- **Kind:** 1 (also 5)
- **Claims:** `unpackGVisor` refuses tarballs containing `..` escapes, absolute paths, symlinks, and hardlinks.
- **Why weak:** All four security subtests (`"dotdot"`, `"absolute"`, `"symlink"`, `"hardlink"`, lines 135–138) omit required valid members (`runsc`, `containerd-shim-runsc-v1`, `gvisor-bin/`), and line 149 checks only `err == nil`. In `internal/hostinstall/gvisor.go:99-106`, `path.Clean("gvisor-bin/../../evil")` yields `"../evil"` (`top == ".."`) and `"/etc/evil"` yields `top == ""`, so the top-level allowlist skips them and all four subtests fail at lines 124–131 for missing required files.
- **Surviving mutation:** Delete both the path-escape check (`gvisor.go:100-102`) and the symlink/hardlink `default:` refusal (`gvisor.go:120-121`). **Ran mutation:** `TestUnpackGVisorRefusesEscape` and the entire `internal/hostinstall` package passed.
- **Fix:** Build all four security cases on top of a complete `goodGVisor` member list (placing the hardlink at `gvisor-bin/h`) and assert `err.Error()` contains the specific refusal reason (`"escapes"`, `"not a file or directory"`, `"has no runsc"`, `"has no gvisor-bin/"`).

### 2. `internal/transport/tailcat_integration_test.go:80` (lines 149–155) — `TestSSHOverTailcat`
- **Kind:** 1 (also 5)
- **Claims:** A client outside `Listen`'s allow list cannot connect (`// A client whose key is not allowed gets nowhere`).
- **Why weak:** Line 152 calls `DialPort(shortCtx, addr, SSHPort, filepath.Join(dir, "stranger.key"), nil)` without creating `stranger.key`. `DialPort` (`internal/transport/tailcat.go:241-244`) calls `loadClientKey` before creating a `tailcat.Client`, returning `fs.ErrNotExist` immediately. Line 152 checks only `err == nil`.
- **Surviving mutation:** Delete `AllowedClients: slices.Clone(allowed),` in `internal/transport/tailcat.go:171` so `Listen` admits every client. **Not run** (requires live DERP/tailcat integration tag).
- **Fix:** Create `stranger.key` first via `ClientPublicKey(strangerKey)` (failing on error), call `DialPort`, and assert `err != nil && !errors.Is(err, fs.ErrNotExist)`.

### 3. `internal/warden/warden_integration_linux_test.go:201` — `TestCreateUndoesOnFailure`
- **Kind:** 5 (also 1)
- **Claims:** A failed `Create` undoes resources already created (pod, cgroup, hosts file, moved workspace).
- **Why weak:** The test triggers failure with a nonexistent image (`docker.io/library/allmyram-no-such-image:0`). `s.cri.EnsureImage` (`internal/warden/server.go:483-490`) runs before `doCreate` acquires the run lock (line 492), declares `undo` (line 515), moves the workspace (line 537), writes the hosts file (line 553), creates the cgroup (line 566), or calls `RunPod` (line 573). No `undo` step is ever registered or executed; `assertRunGone` observes the untouched initial state.
- **Surviving mutation:** Delete the `undo` slice and deferred cleanup loop in `internal/warden/server.go:515-527`. **Not run** (Linux integration test).
- **Fix:** Trigger failure after workspace move, hosts write, cgroup creation, and `RunPod` succeed (for example `docker.io/library/alpine:3.20` with `Entrypoint: &[]string{"/no-such-binary"}` so `StartContainer` fails), then assert `assertRunGone(t, cfg, runID)` and that `HostsFile(cfg.WorkspaceRoot, runID)` is absent.

### 4. `internal/laptopdir/laptopdir_test.go:225` — `TestOwnerPubRejectsUnsupportedKeyType`
- **Kind:** 5 (also 1)
- **Claims:** `Dir.OwnerPub()` rejects an unsupported owner key type (such as RSA).
- **Why weak:** Lines 227–239 write an allowed Ed25519 key (`rsaLike := trusttest.Ed25519Signer(t) // ed25519 is allowed`) and assert `d.OwnerPub()` succeeds, then write `"not a key\n"` and assert failure. `"not a key\n"` fails at `ssh.ParseAuthorizedKey` (`internal/laptopdir/laptopdir.go:254`) and never reaches `trust.CheckOwnerKeyType(k)` (line 258).
- **Surviving mutation:** Delete `if err := trust.CheckOwnerKeyType(k); err != nil { ... }` in `internal/laptopdir/laptopdir.go:258-260`. **Ran mutation:** `TestOwnerPubRejectsUnsupportedKeyType` and the entire `internal/laptopdir` package passed.
- **Fix:** Generate an RSA key (`rsa.GenerateKey`), write `ssh.MarshalAuthorizedKey` to `owner.pub`, call `d.OwnerPub()`, and assert it fails with `trust.CheckOwnerKeyType`'s unsupported-key-type error.

### 5. `internal/runner/lifecycle_test.go:1138` — `TestAttachAfterARecordFailureFollowsTheOutput`
- **Kind:** 5 (also 1)
- **Claims:** After a post-`Create` record write failure, `attach` keeps reading the run's output while `Stop` fails and then warns that output may be incomplete.
- **Why weak:** The test never creates a log file and never sets `LogPath` on `s.backend.setStatus`. `rec.LogPath` stays `""`, so `cmdAttach` (`internal/runner/commands.go:217-244`) never reads or follows any output. It also skips asserting that `attach` waited for `outputWait` (300ms). This masks a real bug: `learnLogPath` (`internal/runner/lifecycle.go:969`) sets `e.logPathAsked = true` before `recordLogPath` fails on the `0555` `runs/` directory and never retries after `runs/` returns to `0755`.
- **Surviving mutation:** Delete the `if rec.LogPath != "" { ... }` output-following block in `internal/runner/commands.go:217-244`. **Ran mutation:** `TestAttachAfterARecordFailureFollowsTheOutput` passed.
- **Fix:** Write a CRI log file (appending a line while `Stop` fails), configure `StatusResponse{State: warden.StateRunning, LogPath: logPath}`, assert `attach` streams those frames and waits at least `outputWait` before emitting `"output_may_be_incomplete":true`, and fix `learnLogPath` to mark `e.logPathAsked = true` only after `recordLogPath` succeeds or confirms no log path.

### 6. `internal/vmpayload/vmpayload_test.go:221` — `TestAssembleCleansOnlyItsOwnLeftovers`
- **Kind:** 5
- **Claims:** `Assemble` cleans only `.vm-bin.tmp-*` leftovers and leaves unrelated entries untouched.
- **Why weak:** The test creates `state := filepath.Join(root, "a[b]")` and places its bystander in a different directory (`root/ab/.vm-bin.tmp-other`). Neither this test nor any other in `vmpayload_test.go` places an unrelated sibling file inside `state` (`parent`) itself, or places a real `.vm-bin.tmp-*` leftover inside `state`.
- **Surviving mutation:** Remove `if strings.HasPrefix(e.Name(), tmpPrefix)` in `internal/vmpayload/vmpayload.go:113` so `Assemble` deletes every entry in the runner's state directory. **Ran mutation:** `TestAssembleCleansOnlyItsOwnLeftovers` and the entire `internal/vmpayload` package passed.
- **Fix:** Place both an unrelated file (such as `runner.json`) and a stale `.vm-bin.tmp-stale` directory inside `state`, and assert after `Assemble` that `other` and `state/runner.json` exist while `.vm-bin.tmp-stale` is gone.

### 7. `internal/owner/manage_test.go:624` — `TestRotateRefusedApprovalChangesNothing`
- **Kind:** 5 (also 1)
- **Claims:** Refusing the owner approval signature during `RotateClientKey` leaves the laptop's files unchanged.
- **Why weak:** Line 630 locks the agent (`agent.Lock([]byte("locked"))`) while leaving `agent.RefuseAfter(0)` unused. `keyring.List()` returns empty when locked, so `trust.ConnectOwner` (`internal/owner/manage.go:261`) fails with `trust.ErrOwnerKeyMissing` before `trust.SignApproval` (line 265) is ever called (`agent.Signs() == 0`). The test also checks only `ClientKeyFile` and `ClientCertFile`, skipping `ApprovalFile` and `RevocationsFile`.
- **Surviving mutation:** Ignore the error returned by `trust.SignApproval` (`internal/owner/manage.go:265-269`). **Ran mutation:** `TestRotateRefusedApprovalChangesNothing` passed.
- **Fix:** Replace `agent.Lock` with `agent.RefuseAfter(0)` (capturing agent log), assert `wantSigns(t, agent, 1)`, and compare `ClientKeyFile`, `ClientCertFile`, `ApprovalFile`, and `RevocationsFile` before and after.

### 8. `internal/sshsrv/trust_test.go:135` — `TestExecAfterRevocationRefused`
- **Kind:** 1 (also 5)
- **Claims:** An `exec` request on a session channel opened before revocation is refused by `serveSession`.
- **Why weak:** Line 144 calls `r.srv.AddRevocations(...)`, which immediately closes the open TCP connection via `closeLocked` (`internal/sshsrv/trust.go:147`). `sess.Run` fails because the connection is closed (already covered by `TestRevocationClosesOpenConnection`), and never tests `serveSession`'s `closeReason` guard (`internal/sshsrv/server.go:362-366`, `trust.go:86-88`). Line 147 checks only `err == nil` with no stdout or handler-ran assertion.
- **Surviving mutation:** Delete `if s.revoked.Has(lc.key) { return reasonRevoked }` in `internal/sshsrv/trust.go:86-88`. **Ran mutation:** `TestExecAfterRevocationRefused` and the entire `internal/sshsrv` package passed.
- **Fix:** Merge the revocation into `r.srv.revoked` under `r.srv.mu` without closing the socket (simulating the race before `closeLocked`), assert `sess.Run` fails with an exec refusal, verify the command handler did not run, and check the log records `"refusing a command"` with `reasonRevoked`.

### 9. `internal/egress/proxy_edge_test.go:107` (line 113) — `TestRefusalsReachClientThatKeepsSending`
- **Kind:** 5 (also 4)
- **Claims:** All three refusal paths (`"malformed request"`, `"unsupported target"`, `"policy refusal"`) reach a client sending 512 KiB of body bytes.
- **Why weak:** Subtest `"malformed request"` sends `"GET / HTTP/9.9\r\n\r\n"` and checks only `resp.StatusCode == 400`. Go's `http.ReadRequest` accepts any single-digit `HTTP/X.Y`, so the request skips the `http.ReadRequest` error branch (`internal/egress/proxy.go:169-178`) and hits `target(req)` (line 182), duplicating `"unsupported target"`. No test in `internal/egress` exercises `proxy.go:175-177`.
- **Surviving mutation:** Delete `p.logDecision` and `p.refuseAndClose` at `internal/egress/proxy.go:175-176`, leaving a bare `return`. **Ran mutation:** `TestRefusalsReachClientThatKeepsSending` and the entire `internal/egress` package passed.
- **Fix:** Send a request `http.ReadRequest` rejects (such as `"NOT HTTP\r\n\r\n"` or `"GET / HTTP/99\r\n\r\n"`), and assert the response body matches each branch (`"malformed request"`, `"only CONNECT"`, `"not-global:192.168.1.5"`).

### 10. `internal/hosttrust/hosttrust_test.go:96` — `TestWriteTrustSetsGroup`
- **Kind:** 1 (also 5)
- **Claims:** `WriteTrust` sets `trust.json`'s group ownership to `gid`.
- **Why weak:** Line 102 passes `os.Getgid()`, which newly created files inherit from the process by default without calling `Chown`. (Line 149 in `TestSetTailnetPeerKeepsTrust` repeats the same `os.Getgid()` check.)
- **Surviving mutation:** Delete `if gid != -1 { if err := f.Chown(-1, gid); err != nil { return err } }` in `internal/hosttrust/hosttrust.go:226-230`. **Ran mutation:** `TestWriteTrustSetsGroup` and the entire `internal/hosttrust` package passed.
- **Fix:** Pick a supplementary group from `os.Getgroups()` differing from `os.Getgid()`, pass it to `WriteTrust`, and assert `stat.Gid == otherGID` (skipping only the group-change subtest if the test user has a single group).

### 11. `internal/skew/skew_test.go:34` — `TestParseBannerRefusesOthers`
- **Kind:** 7 (also 1)
- **Claims:** `ParseBanner` rejects non-numeric (`"allmyram-time x\n"`, line 39) and negative (`"allmyram-time -5\n"`, line 40) timestamps.
- **Why weak:** Both strings use an obsolete 1-field format and fail `len(fields) != 3` (`internal/skew/skew.go:40`) before reaching `strconv.ParseInt` or `secs < 0` (lines 43–44). No case in the table has 3 fields with `fields[1] != "offset"`.
- **Surviving mutation:** Delete `|| fields[1] != "offset"` (`skew.go:40`) and ignore `err` / delete `|| secs < 0` (`skew.go:43-44`). **Ran mutation:** `TestParseBannerRefusesOthers` and the entire `internal/skew` package passed.
- **Fix:** Update lines 39–40 to `"allmyram-time x offset unknown\n"` and `"allmyram-time -5 offset unknown\n"`, and add `"allmyram-time 1764000000 wrong unknown\n"`.

### 12. `internal/sink/runners_test.go:181` — `TestPoolSetStartsAndStops`
- **Kind:** 5
- **Claims:** A runner dropped from the list has its connection closed, and a runner whose address changed is redialed at the new address.
- **Why weak:** Call 1 sets `[alpha->a, beta->b]`. Call 2 drops `beta` (`[alpha->a]`). Call 3 re-adds `beta` at `b2`. Because Call 2 already removed `beta` from `p.running`, Call 3 tests adding an absent runner and never exercises `addr == c.address` (`internal/sink/runners.go:133`).
- **Surviving mutation:** Change `if addr, ok := want[name]; ok && addr == c.address {` to `if _, ok := want[name]; ok {` in `internal/sink/runners.go:133`. **Ran mutation:** `TestPoolSetStartsAndStops` and the entire `internal/sink` package passed.
- **Fix:** Call `pool.Set(ctx, [alpha->a, beta->b2])` while `beta` is still running at `b`, then assert `b.waitDisconnected(t)`, `b2.waitAccepted(t)`, `b2.send()` succeeds, and `h.take()` records `"beta"`.

### 13. `internal/shipper/buffer_test.go:124` — `TestRAMModeNoDisk`
- **Kind:** 1 (also 5)
- **Claims:** Staying below `RAMBytes` keeps records in RAM and writes no spill files to disk.
- **Why weak:** Every iteration calls `Add`, `Next`, and `Confirm`. The sole disk check (`dirNames(t, b.dir)`, line 137) runs after all 1,000 records have been confirmed. In spill mode, `Confirm` calls `settle()` (`internal/shipper/buffer.go:356-360`), which deletes confirmed spill files, leaving `b.dir` empty at the end.
- **Surviving mutation:** Delete the RAM guard `if b.ramBytes <= b.ramLimit && b.now().Sub(b.ram[0].added) < b.spillAfter { return }` in `internal/shipper/buffer.go:276-278` so every `Add` spills immediately. **Ran mutation:** `TestRAMModeNoDisk` passed.
- **Fix:** Assert `len(dirNames(t, b.dir)) == 0`, `b.Stats().SpillBytes == 0`, and `b.Stats().RAMBytes > 0` before calling `b.Confirm(batch)` while records are held in the buffer.

### 14. `internal/skew/ntp_test.go:107` — `TestRunnerClockDisagreedRunsInTheBackground`
- **Kind:** 5
- **Claims:** `Disagreed()` measures in the background so auth refusals do not block on NTP I/O.
- **Why weak:** Uses `&fakeNTP{fast: 7 * time.Minute}`, which returns synchronously with zero blocking. Calling `c.Disagreed()` and polling `c.Offset().Kind != Measured` cannot distinguish background execution from a synchronous call.
- **Surviving mutation:** Remove `go` in `func (c *RunnerClock) Disagreed() { c.check(true) }` (`internal/skew/ntp.go:137`). **Ran mutation:** `TestRunnerClockDisagreedRunsInTheBackground` and the entire `internal/skew` package passed.
- **Fix:** Use a `Query` function that closes an `entered` channel and blocks on a `release` channel; call `c.Disagreed()`, verify it returns before `close(release)`, wait on `<-entered`, close `release`, and wait for `Measured`.

### 15. `internal/runner/readiness_test.go:989` — `TestDueHealthcheckWinsOverAStalledSample`
- **Kind:** 1 (also 5)
- **Claims:** When a healthcheck comes due while a usage sample stalls, the healthcheck runs as soon as the sample gives up before the ready next sampling tick runs.
- **Why weak:** With `poll = 100ms`, `Interval = StartInterval = 250ms`, and `late <= 410ms` (line 1007), deleting the priority check (`internal/runner/readiness.go:202-205`) still meets the 410ms bound whenever `select` picks `wait.C` first (~300ms) or picks one extra `sampling.C` (~400ms).
- **Surviving mutation:** Delete `if !time.Now().Before(h.next) { wait.Stop(); break waiting }` in `internal/runner/readiness.go:202-205`. **Ran mutation (`go test -count=10`):** passed 10 out of 10 runs.
- **Fix:** Count `Status` calls via `g.backend.onStatus` and assert at most 2 `Status` calls occurred before the first healthcheck (initial sample at `t=0` and the `t=200ms` sample).

### 16. `internal/runner/readiness_test.go:247` (line 260, subtest `capped`) — `TestUnhealthyDetail`
- **Kind:** 5 (also 1)
- **Claims:** Keeps the start of healthcheck output and the end of the service log when both exceed `warden.MaxReportBytes`.
- **Why weak:** Line 262 sets `output, tail := strings.Repeat("o", 6000), strings.Repeat("l", 6000)`. Because every byte is identical, head and tail are indistinguishable; line 273 even asserts `rest != tail[:warden.MaxReportBytes]` (the head of `tail`) and passes. Multi-byte UTF-8 boundary cutting in `capHead` and `capTail` (`internal/runner/readiness.go:368-390`) is also untested.
- **Surviving mutation:** Replace `capTail`'s body with `return capHead(s, n)` (`internal/runner/readiness.go:381-390`). **Ran mutation:** `TestUnhealthyDetail` passed.
- **Fix:** Use distinct head/tail markers (such as `"HEAD" + strings.Repeat("o", 6000) + "TAIL"` and `"OLD" + strings.Repeat("l", 6000) + "NEW"`), assert `rest == tail[len(tail)-warden.MaxReportBytes:]`, and include a multi-byte UTF-8 rune spanning the cut boundary.

### 17. `job/compose/fields_test.go:422` (line 447, subtest `ports within a range`) — `TestPortClash`
- **Kind:** 1 (also 5)
- **Claims:** `expose: ["8000-8010"]` on service `a` clashes with `ports: ["9005:8005"]` on service `b`.
- **Why weak:** Line 449 calls `refusal(t, err)` and discards the returned `[]Problem`. `refusal` (`fields_test.go:242-249`) checks only `errors.As(err, &r)`. In `checkPorts` (`job/compose/fields.go:480-484`), a parse failure in `exposed("8000-8010")` also returns a `*RefusalError` (for service `a`, field `expose`). This subtest is the only test in the repo passing a port range to `expose`.
- **Surviving mutation:** Delete range splitting (`strings.Cut(ports, "-")`) in `exposed()` (`job/compose/fields.go:516-519`). **Ran mutation:** `TestPortClash` and the entire `job/compose` package passed.
- **Fix:** Capture `problems := refusal(t, err)` and assert `len(problems) == 1`, `problems[0].Service == "b"`, `problems[0].Field == "ports"`, and `problems[0].String()` mentions `"service a"` and `"8005/tcp"`. Add a non-clashing range subtest (`expose: ["8000-8010"]` + `ports: ["9005:8011"]`, `err == nil`).

### 18. `job/deps_test.go:11` — `TestStartable`
- **Kind:** 5
- **Claims:** Tests `Job.Startable` and `Job.InitialStarts`, including `Job.DependsOn` gating `MainContainer` (line 38).
- **Why weak:** In `"chain"`, `Job.DependsOn` contains only `{"c", ServiceStarted}`, which `allServicesStarted` (`job/deps.go:67`) already implies. The other three cases leave `Job.DependsOn` nil. `Job.DependsOn` with `ServiceHealthy` is never tested.
- **Surviving mutation:** Delete `&& allMet(j.DependsOn)` from `job/deps.go:67`. **Ran mutation:** `TestStartable` and the entire `job` package passed.
- **Fix:** Add a case (or change `"chain"` to `{"c", ServiceHealthy}`) where all services are started while `c` is unhealthy, asserting `InitialStarts()` omits `MainContainer` and `Startable` returns `nil` until `c` is healthy.

### 19. `internal/runner/runner_test.go:1350` — `TestRunIDArgumentsAreChecked`
- **Kind:** 1 (also 5)
- **Claims:** `status`, `cancel`, and `attach` validate run IDs, argument counts, and non-negative attach offsets.
- **Why weak:** Lines 1352–1356 check only `status != 1` without inspecting `stderr`, and `"attach r-0000000000000001 -1 0"` references a nonexistent run ID. Invalid IDs fall through to `Store.Get` (`checkRunID` or `fs.ErrNotExist`) and `-1` falls through to `"no run r-0000000000000001"`, all exiting 1.
- **Surviving mutation:** Delete `if !runIDPattern.MatchString(runID)` in `internal/runner/lifecycle.go:1341-1343` and delete `|| n < 0` in `internal/runner/commands.go:183`. **Ran mutation:** `TestRunIDArgumentsAreChecked` passed.
- **Fix:** Assert `stderr` contains the specific refusal text for each case (`"is not a run ID"`, `"usage:"`, `"non-negative integer"`), and test negative offsets against an existing run ID.

### 20. `cmd/allmyram/run_test.go:895` — `TestDryRun`
- **Kind:** 6
- **Claims:** `allmyram run --dry-run` prints the built `job.Job` as JSON for Compose and non-Compose invocations.
- **Why weak:** Lines 911–918 unmarshal `stdout` into `got`, regenerate `want` by calling `parseRun(t, append([]string{"--dry-run"}, tc.args...)...)` (the same `parseRunFlags` with `--dry-run`), and compare `reflect.DeepEqual(got, want)` with no independent field check.
- **Surviving mutation:** Add `if *dryRun { j.Env = nil; j.Services = nil; j.DependsOn = nil }` after `j.Validate()` in `cmd/allmyram/run.go:422`. **Ran mutation:** all three subtests of `TestDryRun` passed.
- **Fix:** Compare against `parseRun` without `--dry-run` (passing `--runner smaug`) and independently assert concrete fields on `got` (`got.Image`, `got.Env["A"] == "1"`, `serviceNames(got)`).

### 21. `cmd/allmyram/install_darwin_test.go:336` — `TestInstallRejoin`
- **Kind:** 5
- **Claims:** A rejoin sends the laptop the owner key the runner trusts, and a new owner's join replaces it.
- **Why weak:** Calls `installJoined(t, e, newHoard(t))` (discarding the first hoard) then `installJoined(t, e, h)` with a different owner and asserts only the resulting `runner.json` owner key. It never inspects what owner key or revocations the laptop received, and `join.RunLaptop` (`internal/join/laptop.go:176`) ignores `rh.owner` whenever it differs from `hello.Owner`.
- **Surviving mutation:** Pass `""` in place of `l.trust()` to `installJoin(...)` in `cmd/allmyram/install_darwin.go:454`. **Ran mutation:** `TestInstallRejoin` and all `TestInstall*` tests in `cmd/allmyram` passed.
- **Fix:** Add a same-owner rejoin step with a saved revocation in `stateDir` and assert the laptop received the runner's previous revocation (or capture the `trustFile` argument and runner hello `Owner`), alongside the new-owner replacement check.

### 22. `internal/client/trust_test.go:543` — `TestDialDefaultsToTransport`
- **Kind:** 2 (also 1, 3, 5)
- **Claims:** `Load(..., Options{})` with `Dial == nil` defaults to `transport.Dial` (tailcat).
- **Why weak:** `TestMain` (`internal/client/client_test.go:54-55`) unconditionally replaces `dialRunner = tcpDial` before tests run, so `transport.Dial` (`internal/client/client.go:76-78`) is never called. Line 553 (`g.dials.Load() != 0`) cannot fail because `Load` never receives `g.dial`.
- **Surviving mutation:** Change `var dialRunner = ...` (`internal/client/client.go:76-78`) to `var dialRunner func(context.Context, string, string, io.Writer) (net.Conn, error) = nil`. **Not run** (`TestMain` overwrites `dialRunner` before `TestDialDefaultsToTransport` executes).
- **Fix:** Delete `TestDialDefaultsToTransport`, or save `prodDialRunner := dialRunner` before `TestMain` overwrites it and assert in a dedicated test (restoring `prodDialRunner`) that `Options{Dial: nil}` calls `transport.Dial`.

### 23. `internal/client/client_test.go:1265` — `TestSendPackIgnoresGPGSignConfig`
- **Kind:** 1 (also 5)
- **Claims:** `sendSnapshot` neutralizes `[push] gpgSign = true` via `--no-signed`.
- **Why weak:** `git send-pack` ignores `push.gpgSign` today (`internal/client/client.go:916-918`), so setting `GIT_CONFIG_GLOBAL` to `push.gpgSign = true` and asserting `code == 0` never checks whether `--no-signed` is passed.
- **Surviving mutation:** Delete `"--no-signed"` from `exec.CommandContext(ctx, "git", "send-pack", "--no-signed", ...)` in `internal/client/client.go:919`. **Ran mutation:** `TestSendPackIgnoresGPGSignConfig` passed.
- **Fix:** Extract a helper building the `git send-pack` argv and assert `"--no-signed"` is present, or delete this test if that helper is unit-tested directly.

### 24. `internal/egress/policy_test.go:52` — `TestDecideRefusesZonedLinkLocal`
- **Kind:** 1 (also 4)
- **Claims:** `Decide` strips IPv6 zones properly when refusing `fe80::1%eth0`.
- **Why weak:** Line 54 discards `rule` (`ok, _ := Decide(...)`). Go's `netip.Addr.IsLinkLocalUnicast()` ignores IPv6 zones, while `netip.Prefix.Contains` returns `false` on any zoned address. Testing only `fe80::1%eth0` duplicates `"fe80::1"` in `TestDecide` and never exercises `.WithZone("")` (`internal/egress/policy.go:52`).
- **Surviving mutation:** Delete `.WithZone("")` at `internal/egress/policy.go:52` (allowing zoned addresses in `reserved` and `embedsIPv4` such as `"2001:db8::1%eth0"` and `"64:ff9b::a00:1%eth0"`). **Ran mutation:** `TestDecideRefusesZonedLinkLocal` and the entire `internal/egress` package passed.
- **Fix:** Assert `rule == "not-global:fe80::1"` and add zoned addresses checked by prefix (`"2001:db8::1%eth0"`, `"64:ff9b::a00:1%eth0"`, `"::a00:1%eth0"`).

### 25. `internal/warden/healthcheck_test.go:31` — `TestCapText`
- **Kind:** 5
- **Claims:** Comment (lines 42–43): invalid UTF-8 is replaced before the cut, so text stays within the cap once JSON carries it.
- **Why weak:** Line 51 passes a 4-byte invalid-UTF-8 input (`append([]byte("ok"), 0xff, 0xfe)`) with `limit = 4096`. Even after UTF-8 replacement, the output is 5 bytes, nowhere near 4096, and `len(bad) <= 4096` is never asserted.
- **Surviving mutation:** Move `strings.ToValidUTF8(s, "\uFFFD")` in `internal/warden/healthcheck.go:32` to the end of `capText` after slicing to `limit` (making a 4096-byte input with invalid bytes expand up to 8192 bytes). **Ran mutation:** `TestCapText` and the darwin-compiled `internal/warden` package passed.
- **Fix:** Add an input at or over `limit` with interspersed invalid bytes (such as `bytes.Repeat([]byte{'a', 0xff}, 2048)` with `limit = 4096`, for both `keepEnd = false` and `true`) and assert `len(got) <= 4096 && utf8.ValidString(got)`.

### 26. `job/job_test.go:484` — `TestServiceReadyTCPPortGone`
- **Kind:** 1 (also 4)
- **Claims:** `ReadyTCPPort` is absent from `job.Service` and ignored in JSON.
- **Why weak:** `job.Service` (`job/job.go:31-52`) has no `UnmarshalJSON`, so lines 485–491 test Go stdlib `encoding/json` ignoring unknown fields. Line 492 checks via `reflect` that a removed field name was not re-added. Zero production logic runs.
- **Surviving mutation:** Gut every method in `job/job.go` and `job/deps.go`. **Not run** (trivial by inspection).
- **Fix:** Delete `TestServiceReadyTCPPortGone`.

### 27. `internal/selfcheck/selfcheck_test.go:658` — `TestExpectedChecks`
- **Kind:** 4
- **Claims:** Verifies the list of expected egress self-check names.
- **Why weak:** Copies `.Name` from hardcoded slice `expected` (`internal/selfcheck/selfcheck.go:83-95`) and compares it to an identical hardcoded slice. Calls zero functions and ignores `c.Expected`. `TestProbeOutputParses` (`selfcheck_test.go:435`) already verifies `probe.py` against `expected` behaviorally.
- **Surviving mutation:** Flip every `c.Expected` value in `selfcheck.go:84-94` (e.g. `"blocked"` to `"connected"`) or gut `ParseReport`. **Not run** (trivial by inspection).
- **Fix:** Delete `TestExpectedChecks`.

### 28. `cmd/allmyram/owner_test.go:653` — `TestReportSinkSync`
- **Kind:** 5 (also 4)
- **Claims:** A newly joined sink failing to accept the runner list produces a warning naming `sync-sink` and `invite` still exits 0.
- **Why weak:** Calls only the 6-line printer `reportSinkSync` (`cmd/allmyram/owner.go:184-191`), passing a hand-written `errors.New(...)` string containing `"sync-sink"` and asserting `errb` equals `"allmyram invite: warning: " + err.Error() + "\n"`. Never runs `runInvite` or `laptop.SyncNewSink`.
- **Surviving mutation:** Change `cmd/allmyram/owner.go:150` to return exit 1 when `laptop.SyncNewSink` fails, or delete the `SyncNewSink` call completely. **Not run** (trivial by inspection).
- **Fix:** Delete `TestReportSinkSync` and cover the unreachable-sink-after-join path through `runInvite` (or an integration test) verifying exit 0 and the real `SyncNewSink` warning.

### 29. `cmd/allmyram/owner_test.go:669` — `TestReportRunnerSinkRecord`
- **Kind:** 5 (also 4)
- **Claims:** A newly joined runner failing to accept the sink record produces a warning and `invite` still exits 0.
- **Why weak:** Calls only the 6-line printer `reportRunnerSinkRecord` (`cmd/allmyram/owner.go:171-178`) with a hand-written error string and asserts `errb` echoes it. Never runs `runInvite` or `laptop.GiveNewRunnerSinkRecord`.
- **Surviving mutation:** Delete the `if !*sink && code == 0` block in `cmd/allmyram/owner.go:155-163` or return exit 1 on failure. **Not run** (trivial by inspection).
- **Fix:** Delete `TestReportRunnerSinkRecord` and test the path through `runInvite` when the newly joined runner does not answer.

### 30. `internal/runner/runner_test.go:1202` — `TestUntarRefusesEscapes`
- **Kind:** 3 (also 7)
- **Claims:** Snapshot extraction refuses path escapes, hardlinks, and device nodes.
- **Why weak:** Calls `untar()` (`internal/runner/workspace.go:268-290`), a test-only helper in a production file with zero production callers. Production calls `extractSnapshot` -> `extractListing` -> `extractor.add`. Two cases (`tar.TypeLink` line 1208, `tar.TypeChar` line 1209) hit `extractor.add`'s `default:` branch (`workspace.go:354-356`), which `extractListing` (`workspace.go:118-142`) can never produce. Line 1222 checks only `err == nil` and lines 1225–1226 ignore `os.ReadDir` errors.
- **Surviving mutation:** Break `extractListing`'s unsupported git-mode check (`workspace.go:140-141`) or path parsing (`workspace.go:111-120`). **Not run** (`untar` never calls `extractListing`).
- **Fix:** Remove `untar()` from `workspace.go` and the unreachable `TypeLink`/`TypeChar` cases; test `extractor.add` directly for path escapes (checking error text and `ReadDir` errors) and add a test for `extractListing` on an unsupported git mode.

### 31. `internal/runner/workspace_test.go:146` — `TestUntarNeverWritesThroughAParent`
- **Kind:** 3 (also 4)
- **Claims:** Extraction never writes through a symlink, regular file, or missing parent directory.
- **Why weak:** Calls test-only `untar()` (`workspace.go:268`), bypassing `extractListing`. Case 1 (`"relative symlink then paths beneath"`, line 158) includes `{TypeDir, "x/", ""}` right after `{TypeSymlink, "x", "../victim"}`, failing on `x.seen["x"]` (`workspace.go:326`) before ever testing `x/hooks/` or `!x.madeDirs`, duplicating `TestWorkspaceRefusesPlantedSymlinkTree` (`workspace_test.go:121`). Lines 198–203 swallow `filepath.WalkDir` callback errors.
- **Surviving mutation:** Break `extractListing`'s handling of `120000` symlinks or `040000` directories (`workspace.go:119-137`). **Not run** (`untar` bypasses `extractListing`).
- **Fix:** Delete `untar()` from `workspace.go`, call `newExtractor`/`x.add` directly, drop the redundant `"x/"` entry from case 1 (or drop case 1), and assert `WalkDir` returns nil.

### 32. `internal/cgroup/cgroup_linux_test.go:83` — `TestRemoveDeletesDirectory`
- **Kind:** 3
- **Claims:** `cgroup.Remove` removes a job cgroup directory.
- **Why weak:** Calls `allowPlainDir(t)` on `t.TempDir()`, so `onCgroupfs` is `false` inside `Remove` (`internal/cgroup/cgroup_linux.go:101-114`). Execution skips production line 111 (`if onCgroupfs { return os.Remove(path) }`) and runs only line 113 (`return os.RemoveAll(path) // test-only: reached only with AllowPlainDirForTests`). Real cgroupfs removal is already tested in `cgroup_integration_linux_test.go`.
- **Surviving mutation:** Replace `return os.Remove(path)` (`internal/cgroup/cgroup_linux.go:111`) with `return errors.New("broken")`. **Not run** (Linux-only test).
- **Fix:** Delete `TestRemoveDeletesDirectory` (keep the guard tests and `cgroup_integration_linux_test.go`).

### 33. `cmd/allmyram-warden/install_test.go:78` — `TestInstallRefusesUnknownDieAfterStep`
- **Kind:** 3
- **Claims:** `allmyram-warden install --test-die-after=everything` exits 2 and lists `"binaries, files"`.
- **Why weak:** `--test-die-after=` (`cmd/allmyram-warden/install.go:19-40`) is a hidden test-only fault-injection hook unused in production, and the test pins its step list before any production install logic executes.
- **Surviving mutation:** Any mutation to `ParseInstallFlags`, `GatherFacts`, `PlanInstall`, `ApplyRunner`, or `ApplySink`. **Not run** (Linux-only test).
- **Fix:** Delete `TestInstallRefusesUnknownDieAfterStep` (keep `TestInstallHelpListsFlags` verifying `-h` hides `die-after`).

### 34. `cmd/allmyram/run_test.go:426` — `TestVerboseFlag`
- **Kind:** 1 (also 4, 5)
- **Claims:** `--verbose` defaults to `false` and turns on for `run`, `attach`, `status`, and `cancel`.
- **Why weak:** Line 433 ignores `ok` (`opts, _, _ = parseRunFlags(...)`), so a parse failure leaves `opts.verbose == false` and passes. Lines 437–446 loop over `attach`, `status`, and `cancel` calling `runCommandFlags` with only the flagset name varying, never calling `runAttach`, `runStatus`, or `runCancel`.
- **Surviving mutation:** Hardcode `verbose = false` in `loadClient` calls inside `runAttach`, `runStatus`, and `runCancel` (`cmd/allmyram/run.go:562, 580, 598`), or return `(runOptions{}, 125, false)` from `parseRunFlags` when `--verbose` is absent. **Not run** (verified by inspection).
- **Fix:** Assert `ok` on line 433; replace the 3-way `runCommandFlags` loop with one call or test `runAttach`/`runStatus`/`runCancel` through `runCmd` / `loadClient`.

### 35. `cmd/allmyram/join_test.go:394` — `TestJoinSendsPreviousRevocations`
- **Kind:** 4 (also 5)
- **Claims:** `allmyram join` passes what the runner already trusts to the laptop, delivering the runner's revocations under the same owner.
- **Why weak:** Bypasses `joinByInvite` (`cmd/allmyram/join.go:125`) and `previousTrust` (`join.go:266`) by passing in-memory `Owner` and `Revocations` straight into `joinOver` (`join_test.go:422-425`), which forwards `p` unchanged to `join.RunRunner`. Duplicates `internal/join/runner_test.go:88` (`TestRevocationsUnioned`).
- **Surviving mutation:** Delete lines 127–129 of `cmd/allmyram/join.go` (`previousTrust` loading). **Not run** (verified by inspection).
- **Fix:** Delete as a duplicate of `TestRevocationsUnioned`, or persist `trust.json` and `revocations` on disk and exercise `previousTrust` / `joinByInvite`.

### 36. `internal/warden/server_test.go:1263` — `TestStartFailureDetail`
- **Kind:** 4 (also 5)
- **Claims:** Start failures hide containerd/runsc host paths in `Detail` while keeping the raw error for the runner's log.
- **Why weak:** `startFailure` (`internal/warden/server.go:895-897`) is a 1-line constant wrapper that never inspects `err`. Calling it directly with 3 crafted strings repeats one input class three times, while no test in `internal/warden` triggers `startFailure` through `Create` or `Start` when `RunPod` or `StartContainer` fails (`server.go:578, 587, 704`).
- **Surviving mutation:** Replace `startFailure(err)` with `refuse(err.Error(), err)` at `server.go:578, 587, 704` (leaking host paths into `Detail`). **Not run** (Linux-only test).
- **Fix:** Replace with server-level tests where `fakeCRI.RunPod` and `fakeCRI.StartContainer` fail with host-path errors and assert `Create` and `Start` sanitize `Detail` while keeping raw `Error`.

### 37. `internal/transport/tailcat_integration_test.go:261` (lines 277–297) — `TestInviteAcceptsOneConnection`
- **Kind:** 1 (also 5)
- **Claims:** `InviteListener` rejects a second connection while keeping the first connection working.
- **Why weak:** Line 280 returns early (`if err != nil { return }`) whenever `DialInvite` for `second` returns any error, skipping lines 290–297 (`// The first still works`).
- **Surviving mutation:** Close `l.srv.Close()` immediately after `l.conns <- c` in `internal/transport/invite.go:74-76` (breaking `first`). **Not run** (integration test).
- **Fix:** Replace `if err != nil { return }` with `if err == nil { ... }` (using a short timeout for the second dial) so lines 290–297 always run.

### 38. `internal/hostinstall/gvisor_test.go:163` — `TestHaveGVisorNeedsAllThree`
- **Kind:** 5
- **Claims:** `haveGVisor` requires all three components (`runsc`, `containerd-shim-runsc-v1`, `gvisor-bin/`).
- **Why weak:** Only removes `"runsc"` (line 175) and checks `haveGVisor(dir)` returns `false`; never removes `"containerd-shim-runsc-v1"` or `"gvisor-bin"`.
- **Surviving mutation:** Drop the shim and `gvisor-bin` checks from `haveGVisor` (`internal/hostinstall/gvisor.go:165-173`), checking only `runsc`. **Not run** (verified by inspection).
- **Fix:** Add subtests removing `"runsc"`, `"containerd-shim-runsc-v1"`, and `"gvisor-bin"`, plus replacing `"gvisor-bin"` with a regular file, asserting `false` for each.

### 39. `internal/join/sink_test.go:106` — `TestHelloClientNodeKeyFollowsRole`
- **Kind:** 5
- **Claims:** A sink's hello carries a client node key, a runner's carries none, and the laptop refuses either violation on the wire.
- **Why weak:** Tests both directions locally in `RunRunner` (failing before wire I/O) and tests `RunLaptop` refusing a sink hello with empty `ClientNodeKey`, omits a wire relay test sending a runner hello with a non-empty `ClientNodeKey` (`internal/join/laptop.go:331-333`).
- **Surviving mutation:** Delete `if b.ClientNodeKey != "" { return runnerHello{}, ... }` in `internal/join/laptop.go:331-333`. **Not run** (verified by inspection).
- **Fix:** Add the symmetric relay subtest injecting a non-empty `b.ClientNodeKey` into a re-signed runner hello and assert `o.laptopErr` mentions `"client node key"` with `r.noWrites()`.

### 40. `internal/laptopdir/laptopdir_test.go:477` — `TestWritesArePrivate`
- **Kind:** 5
- **Claims:** Every file `laptopdir` writes is `0600`, even when overwriting a looser mode.
- **Why weak:** Omits `SinkRecordFile` (`UpdateSinkRecord`, `internal/laptopdir/laptopdir.go:412`) completely, and never loosens or removes `client.json` (created `0600` by `newDir`) before calling `UpdateConfig`.
- **Surviving mutation:** Replace `WriteSecret` in `UpdateSinkRecord` (`laptopdir.go:412`) with `renameio.WriteFile(..., 0o600)` (preserving a looser existing file mode). **Not run** (verified by inspection).
- **Fix:** Write `SinkRecordFile`, chmod it `0644`, rewrite via `UpdateSinkRecord`, and assert mode `0600`; also chmod `client.json` `0644` (or remove it) before `UpdateConfig`.

### 41. `internal/limavm/lifecycle_test.go:203` — `TestConcurrentLifecycleCallsDoNotInterleave`
- **Kind:** 5 (also 1)
- **Claims:** Concurrent VM lifecycle calls (`Start`, `Stop`, `Rebuild`) do not interleave.
- **Why weak:** All 4 goroutines call `v.Rebuild(ctx)` only; `v.Start` and `v.Stop` (which acquire `v.mu` independently at `vm.go:278` and `vm.go:376`) are never called concurrently. The verification loop (lines 220–238) also never asserts that 4 rebuilds occurred, so an empty `calls` slice passes.
- **Surviving mutation:** Delete `v.mu.Lock(); defer v.mu.Unlock()` from `VM.Start` (`vm.go:278-279`) and `VM.Stop` (`vm.go:376-377`). **Not run** (verified by inspection).
- **Fix:** Assert 4 complete rebuild cycles were recorded, and add a concurrent mix of `Start`, `Stop`, and `Rebuild` calls.

### 42. `internal/limavm/backend_test.go:665` — `TestWardenViewOnlyCallsWarden`
- **Kind:** 1 (also 5)
- **Claims:** `WardenView` goes straight to the warden and never starts, checks, stops the VM, or counts runs for idle stop.
- **Why weak:** Builds `f := newFixture(t, Running, 10*time.Millisecond)` and then creates `NewWardenView(warden.Client{Socket: f.h.socket}, ...)` with no reference to `f.b` or `f.m`. Because `f.b` is never invoked, the 50ms sleep (line 679) and `f.m.state() != Running` check (line 682) cannot fail.
- **Surviving mutation:** Any mutation to `Backend`'s idle timer or VM lifecycle; the sleep and `f.m.state()` check cannot fail under any `WardenView` change. **Not run** (verified by struct definition).
- **Fix:** Remove the unused `10*time.Millisecond` idleStop, `time.Sleep`, and `f.m.state()` check, and rename to focus on `WardenView` forwarding `Create`/`Status`/`Stop`.

### 43. `internal/hostinstall/plan_test.go:361` — `TestEveryInstallToolHasPackages`
- **Kind:** 1 (also 5)
- **Claims:** Every command `install` asks for has Debian and Fedora packages in `toolPackages`.
- **Why weak:** Iterates a hardcoded duplicate slice of 12 tool names in the test file and ignores the production slices (`installTools` in `facts_linux.go:30`, `tools` in `plan.go:74-84`, `need` in `apply_sink_linux.go:54-57`).
- **Surviving mutation:** Add a required tool `"curl"` to `plan.go:74` without adding it to `toolPackages`. **Not run** (verified by inspection).
- **Fix:** Share the production tool lists from non-OS-tagged package variables and iterate them in the test, or run `PlanInstall` with empty `Tools` across runner/hostkey/SELinux configs and assert no empty `(Debian: ,` or `Fedora: )` appears.

### 44. `internal/hostinstall/apply_sink_linux_test.go:114` — `TestReadSinkJoinState`
- **Kind:** 5 (also 1)
- **Claims:** `readSinkJoinState` reads the sink's join state (`trust.json` and `host-cert.pub`).
- **Why weak:** Tests an empty directory and a directory containing only `trust.json`; never writes `host-cert.pub` (`hostCertName`).
- **Surviving mutation:** Delete `{hostCertName, &s.cert}` from `readSinkJoinState` (`internal/hostinstall/apply_sink_linux.go:228`). **Not run** (Linux-only test).
- **Fix:** Write `host-cert.pub` and assert `s == sinkJoinState{trust: "T", cert: "C"}`.

### 45. `internal/telemetry/records_test.go:113` — `TestHeartbeatNamesAndValues`
- **Kind:** 5
- **Claims:** Verifies the names, units, types, and values of all metrics emitted by `HeartbeatMetrics`.
- **Why weak:** `testHeartbeat()` populates `RunnerMemory: 100`, `WardenMemory: 200`, `Shipper.RAMBytes: 300`, and `Shipper.SpillBytes: 400`, and the test checks their names, units, and Gauge kind, never checking any of those four values (or `Sum.IsMonotonic` or gauge `TimeUnixNano`).
- **Surviving mutation:** Swap `h.RunnerMemory` with `h.WardenMemory` and `h.Shipper.RAMBytes` with `h.Shipper.SpillBytes` (or hardcode all four to `0`) in `internal/telemetry/records.go:122-127`. **Not run** (verified by inspection).
- **Fix:** Assert `GetAsInt()` for all four memory/shipper gauges (100, 200, 300, 400), `s.IsMonotonic` on sums, and `TimeUnixNano == uint64(h.At.UnixNano())` on gauges.

### 46. `internal/shipper/buffer_test.go:194` — `TestSpillOnAddAfterAge`
- **Kind:** 5 (also 4)
- **Claims:** `Add` spills once a record has waited the configured `SpillAfter: time.Minute`.
- **Why weak:** Jumps straight to `c.advance(time.Minute)` (larger than the 30s default) without asserting that no spill occurs before `time.Minute`, and never drains the spilled records. `TestConfirmAfterSpillRemovesSentRecords` (line 205) already covers age-triggered spilling.
- **Surviving mutation:** Ignore `o.SpillAfter` and hardcode `o.SpillAfter = 30 * time.Second` in `internal/shipper/buffer.go:134-136`. **Not run** (verified by inspection).
- **Fix:** Advance 59s, call `Add`, assert `!exists(spill.0)`, then advance 1s, call `Add`, assert `exists(spill.0)`, and drain all records.

### 47. `internal/shipper/buffer_test.go:222` — `TestSpillKeepsOrder`
- **Kind:** 5
- **Claims:** Records keep their order across RAM, spill, and drain transitions.
- **Why weak:** Sets `RAMBytes: 100` and asserts the drained output equals `want(0, 80)`, never checking that a spill file was created or `Stats().SpillBytes > 0`.
- **Surviving mutation:** Disable size-based spilling in `internal/shipper/buffer.go:258` or `276` so all records stay in RAM. **Not run** (verified by inspection).
- **Fix:** Assert `b.Stats().SpillBytes > 0` (or `exists(spill.0)`) after the fill loop at line 241 before draining.

### 48. `internal/client/client_test.go:2035` — `TestRunRefusesOverlongBranchBeforeSending`
- **Kind:** 5
- **Claims:** `Run` refuses an overlong branch name before sending the snapshot to the runner.
- **Why weak:** Checks only `code == ExitFailed`, stderr prefix, and `len(g.backend.runIDs()) == 0`, omitting the `os.Stat(g.runnerCfg.RepoDir)` not-exist check and `g.dials.Load() == 0` check used in `TestLFSPathsRefused`.
- **Surviving mutation:** Move `if err := job.ValidBranch(branch); err != nil` from `internal/client/client.go:826` to line 847 (after `c.sendSnapshot`). **Not run** (verified by inspection).
- **Fix:** Assert `os.IsNotExist` on `g.runnerCfg.RepoDir` and `g.dials.Load() == 0`.

### 49. `internal/components/components_test.go:147` — `TestIDIsStable`
- **Kind:** 6 (also 5)
- **Claims:** `ID()` is stable and equals the 12-hex-char SHA-256 prefix of `deploy.Components`.
- **Why weak:** Repeats `ID()`'s exact 2-line formula (`components.go:70-73`) over the same live `deploy.Components` bytes with no independent test vector, never calls `ID()` twice, and never tests that changing bytes changes the ID.
- **Surviving mutation:** Hardcode today's 12-hex string in `ID()`, or break `go:embed` so `deploy.Components` is empty (both sides hash `[]byte{}`). **Not run** (verified by inspection).
- **Fix:** Factor out `idOf(b []byte) string`, assert against a fixed SHA-256 vector (`idOf([]byte("abc")) == "ba7816bf8f01"`), assert distinct inputs give distinct IDs, and assert `ID() == ID()`.

### 50. `internal/components/components_test.go:40` — `TestGVisorPinMatchesExperiments`
- **Kind:** 4
- **Claims:** `deploy/components.toml` pins gVisor to `release-20261116.0` and a specific arm64 URL and sha512.
- **Why weak:** Hardcodes literal values copied verbatim from `deploy/components.toml:45-52`. Breaks on every legitimate gVisor upgrade while exercising no validation beyond `TestEmbeddedFileParses` and `TestParseAccepts`.
- **Surviving mutation:** Delete `f.validate()` (`components.go:90-92`) and `md.Undecoded()` (`components.go:83-89`). **Not run** (verified by inspection).
- **Fix:** Delete `TestGVisorPinMatchesExperiments` and assert `Version`, `Checksum`, and `URL` decoding on the synthetic fixture in `TestParseAccepts`.

### 51. `internal/components/components_test.go:59` — `TestMacImagePins`
- **Kind:** 4
- **Claims:** `deploy/components.toml` pins `mac` image to `arch = "arm64"`, `revision = 3`, `garden_linux_tag = "2150.15.0"`, `garden_linux_commit = "fb5e4ef5..."`, and 4 components.
- **Why weak:** Hardcodes literal values copied verbatim from `deploy/components.toml:56-71`. Breaks on every legitimate revision or Garden Linux bump while catching no code bugs.
- **Surviving mutation:** Delete `f.validate()` (`components.go:90-92`) and `md.Undecoded()` (`components.go:83-89`). **Not run** (verified by inspection).
- **Fix:** Delete `TestMacImagePins` and assert `Image` field decoding on the synthetic fixture in `TestParseAccepts`.

### 52. `cmd/allmyram/egresscheck_test.go:69` — `TestWatchEgressTracksEachCheck`
- **Kind:** 1
- **Claims:** Tests `watchEgress` across pass, error, fail, and pass outcomes.
- **Why weak:** Passes identical durations `every = time.Millisecond, retry = time.Millisecond` (line 100) and writes `log` into an uninspected `&bytes.Buffer{}` (line 98). Neither retry-vs-periodic interval selection (`cmd/allmyram/egresscheck.go:103-113`) nor logging `selfcheck.CouldNotRunMsg` (line 105, matched by installer verdicts) is checked.
- **Surviving mutation:** Delete `wait = retry` at `egresscheck.go:107, 111` (making a failing runner wait 6 hours) and delete `log.Error(selfcheck.CouldNotRunMsg+...)` at line 105. **Not run** (verified by inspection).
- **Fix:** Use distinct `every` and `retry` durations (e.g. `every = time.Hour`, `retry = time.Millisecond` to verify error/fail retries use `retry`, plus a short-`every` check for passing re-checks) and assert `selfcheck.CouldNotRunMsg` appears in the log buffer on error.

### 53. `cmd/allmyram-warden/install_test.go:55` — `TestBareWardenStillServes`
- **Kind:** 5
- **Claims:** Running bare `allmyram-warden` still serves.
- **Why weak:** Passes `[]string{"-config", missing}` (never testing `len(args) == 0` at `cmd/allmyram-warden/main.go:43`), and `serve(missing)` returns immediately on `os.ReadFile` (`main.go:79-83`) before reaching `warden.ParseConfig`, `cfg.Ready`, or `warden.Serve`.
- **Surviving mutation:** Add `if len(args) == 0 { return 2 }` at `main.go:43`, or delete `main.go:84-98` in `serve()`. **Not run** (Linux-only test).
- **Fix:** Rename to `TestWardenConfigFlagDispatchesToServe` and add cases calling `run(nil, ...)` and passing an invalid JSON config file so `warden.ParseConfig` runs.

### 54. `cmd/allmyram/owner_test.go:350` (lines 356–359) — `TestRemoveCommand`
- **Kind:** 1
- **Claims:** `smaug` is no longer listed by `allmyram info` after `allmyram remove smaug`.
- **Why weak:** Discards exit code and stderr (`_, out, _ = runCmd(t, "info", "--config", configPath)`) before checking `!strings.Contains(out, "runner smaug")`. If `info` exits 1 with empty stdout, the negative check passes.
- **Surviving mutation:** Make `runInfo` (`cmd/allmyram/owner.go:275-284`) return 1 with empty stdout. **Not run** (verified by inspection).
- **Fix:** Check `code == 0 && errs == ""` and assert `infoLine(t, out, "owner key:")` is present before asserting `!strings.Contains(out, "runner smaug")`.

### 55. `cmd/allmyram/owner_test.go:399` (lines 422–425) — `TestRemoveSinkCommand`
- **Kind:** 1
- **Claims:** `collector` is no longer listed by `allmyram info` after `allmyram remove collector`.
- **Why weak:** Discards exit code and stderr (`_, out, _ = runCmd(t, "info", "--config", configPath)`) before checking `!strings.Contains(out, "sink collector")`.
- **Surviving mutation:** Make `runInfo` return 1 with empty stdout or corrupt `owner.pub` during `remove`. **Not run** (verified by inspection).
- **Fix:** Check `code == 0 && errs == ""` and assert expected `info` lines are present before checking `!strings.Contains(out, "sink collector")`.

### 56. `cmd/allmyram/owner_test.go:79` — `TestOwnerCommandsUsageErrors`
- **Kind:** 1
- **Claims:** Verifies 9 owner-command usage errors (missing flags, wrong arg counts, stray args, invalid `--tailnet-peer`).
- **Why weak:** Checks only `code != 2`, ignoring `errs`. `main.go:101-103` also exits 2 for `"unknown command"`, and `flag.FlagSet` exits 2 for unknown flags.
- **Surviving mutation:** Delete `case "sync-sink":` from `cmd/allmyram/main.go:87-88` or remove `-tailnet-peer` from `runInvite` (`owner.go:84`). **Not run** (verified by inspection).
- **Fix:** Assert `errs` contains the expected flag or arg-count substring for each case and omits `"unknown command"`.

### 57. `cmd/allmyram/owner_test.go:591` (lines 630–643) — `TestInviteOutputNamesSink`
- **Kind:** 5 (also 4)
- **Claims:** Comment (lines 630–631): a failure to make the sink the runners' sink exits 1 even after `join.ErrAckLost` (which alone exits 0).
- **Why weak:** Calls `reportSinkSet` directly with a synthetic `errors.New(...)`. `reportSinkSet` (`cmd/allmyram/owner.go:196-203`) knows nothing about `ErrAckLost`; the combined exit-code decision lives in `runInvite` (`owner.go:143-145`), which this block never calls.
- **Surviving mutation:** Change `if *sink && code == 0` (`owner.go:144`) to `if *sink && err == nil` (skipping `reportSinkSet` after `ErrAckLost`). **Not run** (verified by inspection).
- **Fix:** Test the `ErrAckLost` + `SinkErr` combination through `runInvite` (or a helper covering `owner.go:143-164`).

### 58. `cmd/allmyram/owner_test.go:461` — `TestRenewCommandReportsUnreachableRunner`
- **Kind:** 5
- **Claims:** `allmyram renew smaug` reports an unreachable runner.
- **Why weak:** Checks only `code == 1` and `strings.Contains(errs, "smaug")`. `runRenew` (`cmd/allmyram/owner.go:386`) formats `"allmyram renew: %s: %v\n", name, err` for every error, even before `laptop.Renew` runs.
- **Surviving mutation:** Replace `laptop.Renew(...)` (`owner.go:383`) with `errors.New("unimplemented")`. **Not run** (verified by inspection).
- **Fix:** Assert `out == ""` and that `errs` contains the dial/address failure text alongside `"smaug"`.

### 59. `internal/owner/invite_test.go:379` — `TestJoinRenewsShortDayKeyOnlyAtTerminal`
- **Kind:** 4 (also 3)
- **Claims:** A join renews a short-lived day key only when at a terminal.
- **Why weak:** Exact duplicate of `TestWaitPassesAtTerminal` (`invite_test.go:491-513`) with identical table, setup, and assertions, while bypassing `prepareInvite`, `Inviting.Wait`, and `Inviting.join` via the test-only `runJoin` helper.
- **Surviving mutation:** Drop `atTerminal: opts.AtTerminal` in `internal/owner/invite.go:149` or hardcode `true` in `joinHooks` at `invite.go:225` (caught by `TestWaitPassesAtTerminal`, missed here). **Not run** (verified by inspection).
- **Fix:** Delete `TestJoinRenewsShortDayKeyOnlyAtTerminal` and remove the unused `notAtTerminal` field from `joinOpts`.

### 60. `internal/owner/invite_test.go:335` — `TestFinishErrorReleasesLock`
- **Kind:** 3 (also 1)
- **Claims:** A failure in `Finish` during a join releases the revocations lock.
- **Why weak:** Uses `runJoin` (`invite_test.go:120`), which calls its own `release()` at line 151, bypassing `Inviting.join`'s `defer release()` (`internal/owner/invite.go:226`). Lines 346–352 also ignore errors from `filelock.Lock` (`if err == nil { unlock() }; close(locked)`).
- **Surviving mutation:** Delete `defer release()` in `internal/owner/invite.go:226`. **Not run** (verified by inspection).
- **Fix:** Run the failing join through `startPipeInvite` + `i.Wait(ctx)` and assert `err == nil` from `filelock.Lock`.

### 61. `internal/owner/invite_test.go:574` — `TestStartInviteNeedsApprove`
- **Kind:** 1 (also 5)
- **Claims:** `StartInvite` refuses an invite when `InviteOptions.Approve` is nil.
- **Why weak:** Checks only `err == nil`. Deleting the nil-`Approve` check falls through to `transport.ListenInvite`, which still returns a non-nil error in offline environments (and leaks a live DERP listener online).
- **Surviving mutation:** Delete `if opts.Approve == nil` in `internal/owner/invite.go:109-111` (offline). **Not run** (verified by inspection).
- **Fix:** Assert `strings.Contains(err.Error(), "Approve")` and close any non-nil `*Inviting` if `StartInvite` unexpectedly succeeds.

### 62. `internal/owner/laptop_test.go:270` — `TestUnreachableAgentFailsAtOnce`
- **Kind:** 5
- **Claims:** `EnsureClientCert` fails immediately when the agent socket is unreachable.
- **Why weak:** Asserts only `err != nil`, checking neither elapsed time nor that `err` is a socket/connect error.
- **Surviving mutation:** Add a 2-second retry sleep in `Laptop.makeDayKey` (`daykey.go:72`) or return an unrelated error before dialing. **Not run** (verified by inspection).
- **Fix:** Assert the error identifies the missing socket and bound elapsed time (or use a short context deadline).

### 63. `internal/owner/laptop_test.go:171` — `TestExpiredRenewsWithoutTerminal`
- **Kind:** 4
- **Claims:** An expired day key is renewed by `EnsureClientCert(ctx, false)` without a terminal.
- **Why weak:** Duplicates `TestClientCertFollowsDayKey` (`laptop_test.go:180`, `-time.Hour`) and `TestConcurrentEnsureSignsOnce` (`laptop_test.go:141`, `-time.Hour`); `daykey.go:61` has no grace period, so `-time.Minute` hits the identical branch.
- **Surviving mutation:** Every mutation caught here already fails `TestClientCertFollowsDayKey` or `TestConcurrentEnsureSignsOnce`. **Not run** (verified by inspection).
- **Fix:** Add `wantSigns(t, agent, 1)` to `TestClientCertFollowsDayKey` and delete `TestExpiredRenewsWithoutTerminal`.

### 64. `internal/runner/store_test.go:34` — `TestStoreRoundTripAndAtomic`
- **Kind:** 5
- **Claims:** Verifies `Store.Put`/`Get`/`List` round-trip and atomic replacement.
- **Why weak:** Checks only that no `.run1.json*` temp file remains (line 72), which non-atomic in-place `os.WriteFile` satisfies automatically.
- **Surviving mutation:** Replace `renameio.WriteFile` in `internal/runner/store.go:114` with `os.WriteFile`. **Not run** (verified by inspection).
- **Fix:** Assert the file's inode (`syscall.Stat_t.Ino`) changes across the second `Put`, or rename the test to drop `AndAtomic`.

### 65. `internal/runner/pads_test.go:228` — `TestCloneTreeStopsWhenCancelled`
- **Kind:** 5
- **Claims:** Comment (line 227): cancelling a clone's context stops it part way with the context's error.
- **Why weak:** Builds a 50-file tree, then cancels `ctx` before calling `cloneTree` (lines 239–240) and asserts `copied == 0`. Never cancels mid-clone, repeating the pre-cancelled check already in `TestCloneOutRefusesACancelledContext` (line 213).
- **Surviving mutation:** Replace `Skip: func(...) (bool, error) { return false, ctx.Err() }` (`internal/runner/pads.go:180-188`) with a top-of-function `if err := ctx.Err(); err != nil { return err }` before `copy.Copy`. **Not run** (verified by inspection).
- **Fix:** Cancel `ctx` after at least one file is copied into `dst` and assert `0 < copied < total` and `errors.Is(err, context.Canceled)`.

### 66. `internal/runner/lifecycle_test.go:1535` — `TestRunEndedBeforeTheFirstPollKeepsItsLog`
- **Kind:** 4
- **Claims:** A run cancelled before the monitor's first poll keeps its log path.
- **Why weak:** Strict subset duplicate of `TestAttachShowsOutputOfARunEndedBeforeItsFirstPoll` (`lifecycle_test.go:957-980`), which repeats the identical setup (`poll = time.Hour`, `Submit`, `setStatus`, `Cancel`), asserts `rec.LogPath == logPath`, and also verifies `attach` streams `"early\n"` and `"reason":"Cancelled"`.
- **Surviving mutation:** Any mutation caught here already fails `TestAttachShowsOutputOfARunEndedBeforeItsFirstPoll`; breaking `cmdAttach` reading a cancelled run's log survives this test. **Not run** (verified by inspection).
- **Fix:** Delete `TestRunEndedBeforeTheFirstPollKeepsItsLog`.

### 67. `internal/runner/readiness_test.go:746` — `TestPadsPublishedWhenTheJobsStartReplyIsLost`
- **Kind:** 4
- **Claims:** When `Start("main")` succeeds on the warden with a lost reply until `TimeLimit`, the run records `JobStarted: true` and publishes its pads.
- **Why weak:** Duplicates `TestPadsPublishedExactlyWhenTheJobStarted/"the warden started it but its reply was lost"` (`readiness_test.go:856-858`), using the same `lostStart`, `waitingJob`, `TimeLimit = 200ms`, and assertions.
- **Surviving mutation:** Every mutation caught here already fails the table subtest at `readiness_test.go:856` and `TestRunPublishesItsPad`. **Not run** (verified by inspection).
- **Fix:** Delete `TestPadsPublishedWhenTheJobsStartReplyIsLost` (optionally move its `writeInPad("target", "f", "written")` check into the table subtest).

### 68. `internal/runner/readiness_test.go:836` (lines 850, 853, 870) — `TestPadsPublishedExactlyWhenTheJobStarted`
- **Kind:** 4
- **Claims:** Tests 8 distinct scenarios around `Start` failing or blocking when `TimeLimit` fires.
- **Why weak:** `fakeBackend.Start` (`runner_test.go:214-217`) blocks on `<-ctx.Done()` before calling `unsentStart(ctx)`, so `ctx.Err()` is non-nil when `Start` returns. `startWhenReady` (`readiness.go:167-169`) returns `interrupted()` on `err != nil && ctx.Err() != nil` without inspecting `err`. Lines 850 (`refused`) and 853 (`dialFailed`) run the exact same path as line 847 (`ctx.Err()`); line 870 (`gone` + `podGone`) runs the exact same path as line 859 (`lostStart` + `podGone`).
- **Surviving mutation:** Any mutation to `isSandboxGone(err)` or `startRefusedDetail` (`readiness.go:170-176`) is unreachable from these three subtests. **Not run** (verified by inspection).
- **Fix:** Delete the three redundant subtests at lines 850–855 and 870–873, keeping the five distinct cases.

### 69. `internal/runner/lifecycle_test.go:223` — `TestCloseDuringCreateStillStops`
- **Kind:** 4
- **Claims:** `Close` during a blocked `Create` abandons `Create`, stops the sandbox, records `Stopped/RunnerRestarted`, and fails `Submit`.
- **Why weak:** Duplicates `TestCloseWaitsForAStartInFlight` (`lifecycle_test.go:734-755`), while line 237 waits on `<-submitted` before asserting the record and events, hiding whether `Close` waited for `Submit`.
- **Surviving mutation:** Delete `r.starts.Wait()` in `Close()` (`internal/runner/lifecycle.go:210`). **Not run** (verified by inspection).
- **Fix:** Fold the `<-submitted` error check and `create-returned`/`stop` event ordering check into `TestCloseWaitsForAStartInFlight` and delete `TestCloseDuringCreateStillStops`.

### 70. `internal/warden/podspec_test.go:475` — `TestPodSpecPadMountsAreDirectlyInWorkspaceRoot`
- **Kind:** 4
- **Claims:** Pad and main mount sources live directly under `root` (`filepath.Dir(m.HostPath) == root`).
- **Why weak:** Uses the exact same inputs as `TestPodSpecMountsPads` (`podspec_test.go:407-436`), which already asserts `slices.Equal(got, want)` against the exact 4 `HostPath` values (`hosts_test.go:16` pins `HostsFile` to `filepath.Join(root, runID+".hosts")`).
- **Surviving mutation:** Every mutation caught here already fails `TestPodSpecMountsPads` or `TestHostsFile`. **Not run** (verified by inspection).
- **Fix:** Delete `TestPodSpecPadMountsAreDirectlyInWorkspaceRoot` (and assert `filepath.Join(root, testRun+".hosts")` directly in `TestPodSpecMountsPads`).

### 71. `internal/sshsrv/server_test.go:525` — `TestHostCertVerifiedByClient`
- **Kind:** 2 (also 4)
- **Claims:** The server's host certificate is verified for `runnerName` and rejected for `"runner-2"`.
- **Why weak:** `sshsrv.Server` always presents its configured host cert and never reads the client's expected hostname. `conn(runnerName)` duplicates `r.mustConnect` across 15+ tests; `conn("runner-2")` exercises only the test helper `r.hostCallback("runner-2", nil)` calling `trust.CheckHostCert` (unit-tested in `internal/trust/verify_test.go`).
- **Surviving mutation:** Present a plain host key (`cfg.AddHostKey(s.hostKey)`) in `internal/sshsrv/server.go:220`: the negative assertion `conn("runner-2")` still passes, while the positive assertion duplicates `TestClientCertAccepted`. **Not run** (verified by inspection).
- **Fix:** Delete `TestHostCertVerifiedByClient`.

### 72. `internal/skew/kernel_linux_test.go:9` — `TestKernelSyncedReads`
- **Kind:** 1 (also 5)
- **Claims:** Tests `KernelSynced()` on Linux.
- **Why weak:** Discards the `bool` result (`if _, err := KernelSynced(); err != nil`), never verifying the `TIME_ERROR` / `STA_UNSYNC` bit checks in `internal/skew/kernel_linux.go:19`.
- **Surviving mutation:** Replace `kernelSynced()` (`kernel_linux.go:13-20`) with `return false, nil` or invert line 19. **Not run** (Linux-only test).
- **Fix:** Extract `timexSynced(state int, status int32) bool` and table-test `TIME_ERROR`, `STA_UNSYNC`, and synced values alongside the unprivileged `Adjtimex` smoke test.

### 73. `job/compose/load_test.go:657` — `TestProcessComposeFileIgnoredWithEnv`
- **Kind:** 3
- **Claims:** When `Options.Env` is non-nil, process `COMPOSE_FILE` does not select Compose files.
- **Why weak:** `cmd/allmyram/run.go:379` is the sole production caller of `compose.Load` and always passes `Options.Env == nil`. This test exclusively exercises the `Options.Env != nil` path that production never executes.
- **Surviving mutation:** Pass `cli.WithOsEnv` unconditionally in `composeFiles` (`job/compose/load.go:235`) — fails this test while changing zero production behavior. **Not run** (verified by grep across all callers).
- **Fix:** Remove `Options.Env` (using `t.Setenv`/`isolateEnv` in tests) and delete `TestProcessComposeFileIgnoredWithEnv`, unless `job/compose` is explicitly maintained as a standalone external library.

### 74. `internal/hostinstall/plan_test.go:245` — `TestPlanIsDeterministic`
- **Kind:** 6 (also 1)
- **Claims:** `PlanInstall` is deterministic.
- **Why weak:** Calls `PlanInstall` twice with identical inputs (supplying `in.HostKey = key`) and asserts only `reflect.DeepEqual(a, b)` without checking any field of `a`.
- **Surviving mutation:** Replace `PlanInstall`'s body with `return Plan{}, nil`. **Not run** (trivial by inspection).
- **Fix:** Delete `TestPlanIsDeterministic`.

### 75. `cmd/allmyram/owner_test.go:29` — `TestUsageListsNewCommands`
- **Kind:** 4 (also 1)
- **Claims:** `allmyram` usage lists current commands and omits removed `ca`/`keygen`.
- **Why weak:** Discards exit code and stdout (`_, _, errs := runCmd(t)`) and regex-matches `(?m)^  <cmd> ` against the hardcoded `const usage` string (`cmd/allmyram/main.go:14-42`) without checking command dispatch in `run()`. Changing indentation breaks the test.
- **Surviving mutation:** Change `return 2` to `return 0` in `main.go:56` or delete `case "sync-sink":` from `main.go:87-88`. **Not run** (verified by inspection).
- **Fix:** Assert `code == 2 && out == ""` and verify every command listed in `usage` dispatches in `run()`, or delete the stale regex checks.

### 76. `cmd/allmyram/run_test.go:941` — `TestRunUsageDescribesCompose`
- **Kind:** 4 (also 1)
- **Claims:** `allmyram run -h` describes Compose support and its flags.
- **Why weak:** Discards exit code and stdout (`_, _, stderr := runCmd(t, "run", "-h")`). Every checked substring comes from the hardcoded prose literal in `cmd/allmyram/run.go:263-278`; the double-dash forms never even match `fs.PrintDefaults()`.
- **Surviving mutation:** Return exit code 125 on `flag.ErrHelp` (`run.go:331`) or delete `fs.PrintDefaults()` (`run.go:282`). **Not run** (verified by inspection).
- **Fix:** Delete `TestRunUsageDescribesCompose`, or check `code == 0 && out == ""` and single-dash `PrintDefaults()` flag names in `TestClientCommandUsage`.

### 77. `internal/hostinstall/uninstall_linux_test.go:36` — `TestRemoveTreeLeavesWhatASymlinkPointsTo`
- **Kind:** 1 (also 5)
- **Claims:** `removeTree` deletes a directory tree without following symlinks outside it.
- **Why weak:** Checks only `if !exists(keep)` (line 49) and never checks `!exists(dir)`. A child symlink also never exercises `removeTree`'s own `os.Lstat(path)` check (`uninstall_linux.go:340`, needed when `path` itself is a dangling symlink).
- **Surviving mutation:** Replace `removeTree` with `return nil`, or change `os.Lstat(path)` to `os.Stat(path)` at `uninstall_linux.go:340`. **Not run** (Linux-only test).
- **Fix:** Assert `!exists(dir)` after `removeTree`, and add a case passing a dangling symlink directly as `path`.

### 78. `internal/hostmetrics/read_linux_test.go:92` — `TestReadFixture`
- **Kind:** 1
- **Claims:** Accurately parses `/proc/stat` into `Sample.CPUTotal` without double-counting guest CPU time.
- **Why weak:** `read_linux.go:168-170` stops at column 8 (`steal`) to exclude `guest` and `guest_nice` (columns 9–10), while `statFixture` (line 35) sets columns 9–10 to `0 0` and line 109 sums all 10 terms.
- **Surviving mutation:** Change `var v [8]uint64` to `var v [10]uint64` in `internal/hostmetrics/read_linux.go:170`. **Not run** (Linux-only test).
- **Fix:** Set non-zero `guest` and `guest_nice` values (such as `15 5`) in `statFixture` and assert `CPUTotal` equals the sum of only the first 8 columns.

### 79. `internal/sink/store_test.go:138` — `TestJSONFollowsOTLPRules`
- **Kind:** 1
- **Claims:** Stored OTLP JSON follows OTLP rules, including omitting empty `"traceId"` and `"spanId"` fields (line 147).
- **Why weak:** Appends only `metricsBody(...)`, whose `metricspb.NumberDataPoint` (with no `Exemplars`) has no `TraceId` or `SpanId` fields. Lines 147–151 can never fail on this payload.
- **Surviving mutation:** Set `EmitUnpopulated: true` on `protojson.MarshalOptions` in `internal/sink/store.go:145`. **Not run** (verified by protobuf schema).
- **Fix:** Also append `logsBody(...)` (`logspb.LogRecord` has `TraceId` and `SpanId`) and assert `"traceId"` and `"spanId"` are absent from that line.

### 80. `internal/sink/runners_test.go:59` — `TestParseRunnersRefusals`
- **Kind:** 1
- **Claims:** `ParseRunners` error messages never leak a runner's secret address (lines 75–77).
- **Why weak:** The `"bad address"` subtest (line 62) puts `"not-an-address"` in the JSON, while line 75 checks `!strings.Contains(err.Error(), addr)` against a different string.
- **Surviving mutation:** Echo `r.Address` verbatim in `internal/sink/runners.go:56`. **Not run** (verified by inspection).
- **Fix:** Check that `err.Error()` omits the actual address string present in each subtest's JSON (including `"not-an-address"`).

### 81. `internal/owner/info_test.go:22` — `TestInfoNeverSigns`
- **Kind:** 1
- **Claims:** `Info` avoids signing when the day key is expired and reports the expired `DayKeyExpires`.
- **Why weak:** Line 31 asserts `info.DayKeyExpires.Before(now)`, which holds for the zero value `time.Time{}`.
- **Surviving mutation:** Return `time.Time{}, nil` for expired certificates in `internal/owner/info.go:166`. **Not run** (verified by inspection).
- **Fix:** Assert `info.DayKeyExpires.Equal(time.Unix(now.Add(-time.Hour).Unix(), 0))`.

### 82. `internal/owner/init_test.go:179` — `TestInitRejectsRSAOwner`
- **Kind:** 1
- **Claims:** `Init` rejects an RSA owner key before signing or creating state.
- **Why weak:** Checks only `err != nil` and `wantSigns(t, agent, 0)`, ignoring error text and filesystem side effects.
- **Surviving mutation:** Delete the early `trust.CheckOwnerKeyType(ownerPub)` guard at `internal/owner/init.go:70-72` (creating the laptop directory and `tailcat.json` before `trust.SignApproval` fails with 0 signatures). **Not run** (verified by inspection).
- **Fix:** Assert `err` names the unsupported key type and `os.Stat(filepath.Dir(opts.ConfigPath))` returns `os.IsNotExist`.

### 83. `internal/hosttrust/hosttrust_test.go:188` — `TestCheckInvite`
- **Kind:** 1
- **Claims:** `CheckInvite` parses a valid invite and rejects empty/truncated input.
- **Why weak:** Line 190 discards the returned `join.Invite` (`if _, err := CheckInvite(...)`), never verifying it matches `inv`.
- **Surviving mutation:** Return `join.Invite{}, err` from `CheckInvite` (`internal/hosttrust/hosttrust.go:53`). **Not run** (verified by inspection).
- **Fix:** Capture `got, err := CheckInvite(...)` and assert `got.String() == inv.String()`.

### 84. `internal/selfcheck/selfcheck_test.go:51` — `TestParseReport`
- **Kind:** 1
- **Claims:** `ParseReport` marks all expected checks as `"missing"` on empty output.
- **Why weak:** Lines 88–96 iterate `for _, c := range empty.Checks` without asserting `len(empty.Checks) == len(expected)`; an empty slice runs 0 iterations and passes.
- **Surviving mutation:** Return `Report{Passed: false}` early when `len(seen) == 0 && len(garbled) == 0` in `internal/selfcheck/selfcheck.go:306`. **Not run** (verified by inspection).
- **Fix:** Assert `len(empty.Checks) == len(expected)` before the loop.

### 85. `internal/runner/runner_test.go:647` — `TestIdempotencyKey`
- **Kind:** 1
- **Claims:** Keyless submits each create a new run.
- **Why weak:** Lines 679–680 discard the errors from both keyless `Submit` calls (`a, _ := g.r.Submit(...)`, `b, _ := g.r.Submit(...)`). `Submit` (`lifecycle.go:544`) returns a fresh `RunID` even when `start` fails, so two failing submits still yield distinct IDs.
- **Surviving mutation:** Fail `start()` whenever `rec.IdempotencyKey == ""` (`internal/runner/lifecycle.go:577`). **Not run** (verified by inspection).
- **Fix:** Capture and assert `err == nil` on both keyless `Submit` calls.

### 86. `internal/runner/runner_test.go:1278` — `TestSubmitAndStatusCommands`
- **Kind:** 1
- **Claims:** Verifies `submit`, `status`, `cancel`, and `attach` SSH commands end-to-end.
- **Why weak:** Lines 1308, 1327, and 1331 discard the SSH exit status (`out, _, _ = s.run(...)`), and lines 1316 and 1320 ignore errors from `json.Marshal` and `s.r.store.List()`.
- **Surviving mutation:** Return a non-nil error (exit status 1) from `cmdStatus` or `cmdAttach` after writing the JSON line. **Not run** (verified by inspection).
- **Fix:** Assert `status == 0` on lines 1308, 1327, 1331 and `err == nil` on lines 1316, 1320.

### 87. `internal/warden/server_test.go:1868` — `TestHealthcheckOutputOrder`
- **Kind:** 1
- **Claims:** A failed healthcheck's `Output` contains stdout followed by stderr.
- **Why weak:** Line 1871 ignores the error (`resp, _ := client.Healthcheck(...)`) and never checks `resp.Healthy` or `resp.Exited`.
- **Surviving mutation:** Return a non-nil error alongside `resp.Output` when `code != 0` in `doHealthcheck` (`internal/warden/server.go:786-789`). **Not run** (Linux-only test).
- **Fix:** Assert `err == nil && !resp.Healthy && !resp.Exited && resp.Output == "out\nerr\n"`.

### 88. `internal/runner/lifecycle_test.go:413` (lines 442–444) — `TestExitIsRecordedWhileTeardownFails`
- **Kind:** 1
- **Claims:** Lines 442–444 verify `logs` contains `"ended run after retrying"`.
- **Why weak:** Line 436 (`g.waitLog("ended run after retrying")`) already fails the test via `t.Fatalf` if `g.logs` never contains that substring, so lines 442–444 can never fail. (Lines 413–441 are solid.)
- **Surviving mutation:** Lines 442–444 catch nothing beyond line 436. **Not run** (tautological).
- **Fix:** Delete lines 442–444.

### 89. `cmd/allmyram/fetch_test.go:63` — `TestFetchAcceptsExactlyMaxBytes`
- **Kind:** 1 (also 5)
- **Claims:** `fetch` accepts and writes a body whose size equals `--max-bytes`.
- **Why weak:** Checks only `code == 0` (line 66) and never reads or stats `out`.
- **Surviving mutation:** Add `if n == maxBytes { return nil }` before `os.Rename(f.Name(), out)` in `cmd/allmyram/fetch.go:108` (deleting the temp file without creating `out`). **Not run** (verified by inspection).
- **Fix:** Assert `os.ReadFile(out)` equals `"12345"`.

### 90. `cmd/allmyram/fetch_test.go:104` — `TestFetchUsage`
- **Kind:** 1 (also 4)
- **Claims:** Verifies `fetch` usage errors.
- **Why weak:** Discards `stderr` (`code, _, _ := runCmd(...)`), duplicates the `*maxBytes == 0` branch across cases 2 and 3, and omits `--max-bytes -1`, missing `--out`, and stray positional args.
- **Surviving mutation:** Change `if *maxBytes <= 0` (`cmd/allmyram/fetch.go:40`) to `if *maxBytes == 0`, or delete `fmt.Fprintf(stderr, ...)` on line 41. **Not run** (verified by inspection).
- **Fix:** Test distinct invalid cases (missing `--url`, missing `--out`, `--max-bytes 0`, `--max-bytes -1`, stray arg) and assert `stderr` names the problem for each.

### 91. `cmd/allmyram/install_darwin_test.go:453` — `TestInstallStateDirLength`
- **Kind:** 1
- **Claims:** A 63-byte state directory is accepted and a 64-byte state directory is refused as too long.
- **Why weak:** Omits `--name` and checks only `(code == 1 && strings.Contains(errs, "too long")) == !ok`. For `n == 63` (`ok == true`), any exit-1 failure whose stderr omits `"too long"` passes silently.
- **Surviving mutation:** Any failure in `planInstall` or `applyInstall` when `len(l.state) == 63` whose error message omits `"too long"`. **Not run** (verified by inspection).
- **Fix:** Pass `--name mac` and assert `code == 2` (awaiting join) when `ok`, and `code == 1 && strings.Contains(errs, "too long")` when `!ok`.

### 92. `cmd/allmyram/owner_test.go:555` — `TestInfoShowsLaptopClock`
- **Kind:** 1
- **Claims:** `allmyram info` prints the cached laptop clock offset, failed check time, and `ntp_server is off`.
- **Why weak:** All three `runCmd(t, "info", "--config", configPath)` calls (lines 564, 575, 583) discard exit code and `stderr`.
- **Surviving mutation:** Return exit code 1 from `runInfo` (`cmd/allmyram/owner.go:280`) or write spurious errors to `stderr`. **Not run** (verified by inspection).
- **Fix:** Assert `code == 0 && errs == ""` on all three `info` calls.

### 93. `cmd/allmyram/runner_test.go:344` — `TestNewRunnerClock`
- **Kind:** 1 (also 4)
- **Claims:** `newRunnerClock` configures the NTP server and forwards `skew.KernelSynced`.
- **Why weak:** On non-Linux (including macOS), `skew.KernelSynced` is `nil` (`internal/skew/kernel_other.go:11`), so `(c.KernelSynced == nil) != (skew.KernelSynced == nil)` passes even if `KernelSynced` is never assigned. The 3-row `NTPServer` table also duplicates `internal/skew/explain_test.go:58`.
- **Surviving mutation:** Delete `KernelSynced: skew.KernelSynced,` at `cmd/allmyram/runner.go:215` (on non-Linux). **Not run** (verified by inspection).
- **Fix:** Temporarily override `skew.KernelSynced` to a non-nil function (restoring in `t.Cleanup`) and assert `c.KernelSynced != nil`.

### 94. `internal/transport/tailcat_integration_test.go:353` (lines 369–375) — `TestInviteDrainDeliversLastBytes`
- **Kind:** 1
- **Claims:** `InviteConn.Drain` delivers the last written bytes cleanly before `Close`.
- **Why weak:** Ignores errors returned by `c.Write(want)`, `c.Drain(drainCtx)`, and `c.Close()` in the writer goroutine.
- **Surviving mutation:** Return `errors.New("drain failed")` from `InviteConn.Drain` (`internal/transport/invite.go:158-161`) after `DrainTCP`. **Not run** (integration test).
- **Fix:** Capture and assert nil errors from `c.Write`, `c.Drain`, and `c.Close` before test exit.

### 95. `internal/limavm/vm_integration_darwin_test.go:355` — `TestOtherLimaUntouched`
- **Kind:** 1
- **Claims:** The user's other Lima homes (`~/.lima` and Rancher Desktop) were untouched by the integration tests.
- **Why weak:** Relies on alphabetical/source test ordering between `TestMain` (capturing `othersBefore`) and `TestOtherLimaUntouched`. Under `-run TestOtherLimaUntouched` or `-shuffle=on` (when scheduled early), it diffs `listOthers()` before any VM test runs.
- **Surviving mutation:** Delete `"LIMA_HOME="+v.cfg.Home` (`vm.go:222`) when run standalone or shuffled first. **Not run** (integration test).
- **Fix:** Move the `listOthers()` post-check into `TestMain` after `m.Run()` and delete `TestOtherLimaUntouched`.

### 96. `job/compose/invariants_test.go:117` — `TestLoadRefusesWhatValidateWould` (subtest `"mixed-case service with its own hostname"`)
- **Kind:** 1
- **Claims:** Mixed-case service `MyDB` declaring `hostname: mydb` produces no hostname collision problem.
- **Why weak:** Guards the assertion with `if _, err := loadCompose(...); err != nil { var re *RefusalError; if errors.As(err, &re) && ... }`. If `loadCompose` returns `nil` or any non-`*RefusalError`, the subtest passes silently.
- **Surviving mutation:** Return a non-`*RefusalError` error from `selectServices` (`job/compose/select.go:36`) on uppercase service names. **Not run** (verified by inspection).
- **Fix:** Use `problems := refusal(t, err)`, assert `{Service: "MyDB", Field: "name"}` is present, and assert no problem has `Field == "hostname"`.

### 97. `cmd/allmyram/owner_test.go:523` (lines 524, 532–544) — `TestReportInvite`
- **Kind:** 1 (also 7)
- **Claims:** `reportInvite` formats joined, `ErrAckLost`, and `ErrRefused` outcomes.
- **Why weak:** Line 532 writes `"recorded on the laptop"` and `"may not have heard back"` into a local `ackLost` error, and lines 540–544 assert `errb` contains those same two substrings (`reportInvite` prints `%v`). Line 524 also sets `smaug := join.Pending{Name: "smaug"}` with empty `Role` (a shape `join.RunLaptop` never produces).
- **Surviving mutation:** Change `internal/join`'s `ErrAckLost` wording (lines 540–544 keep passing because the wording is copied locally). **Not run** (verified by inspection).
- **Fix:** Set `Role: trust.RoleRunner`, pass `join.ErrAckLost` directly, and assert only the framing `reportInvite` itself adds.

### 98. `internal/vmpayload/vmpayload_test.go:194` — `TestWardenConfigNamesOwnContainerd`
- **Kind:** 1 (also 4)
- **Claims:** VM `WardenConfig` points at allmyram's own containerd socket.
- **Why weak:** `WardenConfig` (`vmpayload.go:73`) sets `CRISocket: hostrender.ContainerdSocket`, and line 195 compares it to the same constant `hostrender.ContainerdSocket`. `TestWardenConfigMatchesImageCheck` (lines 201–217) already checks `WardenConfig(nil)` against the literal path `"/run/allmyram/containerd/containerd.sock"` from `deploy/vmimage/check.sh`.
- **Surviving mutation:** Change `hostrender.ContainerdSocket` (`hostrender.go:26`) to a broken path; this test passes while `TestWardenConfigMatchesImageCheck` catches it. **Not run** (verified by inspection).
- **Fix:** Delete `TestWardenConfigNamesOwnContainerd`.

### 99. `internal/vmpayload/vmpayload_test.go:296` — `TestAddWardenConfig`
- **Kind:** 3 (also 4)
- **Claims:** `AddWardenConfig` writes `warden.json` and `SHA256SUMS` and fails when binaries are absent.
- **Why weak:** `AddWardenConfig`'s sole production caller is `Assemble` (`vmpayload.go:130`), which always writes both binaries first; its only external caller is `internal/limavm/vm_integration_darwin_test.go:154`. Lines 297–310 duplicate `TestAssembleWritesPayload`, and lines 312–314 test an absent-binary error branch production `Assemble` cannot reach.
- **Surviving mutation:** Any bug in `Assemble` survives; every production-reachable bug in `AddWardenConfig` already fails `TestAssembleWritesPayload` and `TestAssembleKeepsRegistries`. **Not run** (verified by inspection).
- **Fix:** Delete `TestAddWardenConfig`.

### 100. `internal/runner/pads_integration_linux_test.go:23` — `TestPadsCloneOnTheDevHost`
- **Kind:** 5
- **Claims:** Pads on the devhost are cloned (sharing blocks) and a clone through the store comes out whole.
- **Why weak:** Checks `canReflink(dir)` (`unix.IoctlFileClone`) independently of `cloneTree` (`otiai10/copy`). After `publish` + `cloneOut`, lines 64–72 verify only byte equality, never that blocks are shared.
- **Surviving mutation:** Replace `copy.Copy` in `cloneTree` (`internal/runner/pads.go:180`) with a manual `os.ReadFile`/`os.WriteFile` byte copy. **Not run** (Linux integration test).
- **Fix:** Verify shared extents (`FS_IOC_FIEMAP` or filesystem block usage) between the published version and `out/sub/big`, or narrow the comment/name to match what is verified.

### 101. `internal/warden/podspec_test.go:299` — `TestServicesBeforeMain`
- **Kind:** 5
- **Claims:** Services are ordered/started before `main`.
- **Why weak:** `PodSpec` holds `Services` and `Main` in separate struct fields (`podspec.go:38-42`), while startup ordering lives in `job.Job.InitialStarts()` and `server.go:582`. The test checks log paths and sandbox metadata, skipping `spec.Main.Metadata.Name`.
- **Surviving mutation:** Start `main` before services in `server.go:582`, or set `spec.Main.Metadata.Name = ""` in `podspec.go:171`. **Not run** (verified by inspection).
- **Fix:** Rename to `TestPodSpecMetadataAndLogPaths` and assert `spec.Main.Metadata.Name == "main"`.

### 102. `internal/owner/invite_test.go:527` — `TestWaitDefaultsTo15Minutes`
- **Kind:** 5 (also 4)
- **Claims:** `Inviting.Wait` defaults its timeout to 15 minutes.
- **Why weak:** Never calls `Wait`; calls unexported `prepareInvite` and inspects unexported field `i.wait == 15*time.Minute`.
- **Surviving mutation:** Clamp or override the timeout passed to `context.WithTimeout` in `Inviting.Wait` (`internal/owner/invite.go:177`). **Not run** (verified by inspection).
- **Fix:** Rename to `TestPrepareInviteDefaultWait`.

### 103. `internal/owner/invite_test.go:560` — `TestStartInviteDetectsTailnetIP`
- **Kind:** 5
- **Claims:** `StartInvite` detects the tailnet IP and errors pointing to `--tailnet-peer` when absent.
- **Why weak:** Calls unexported `prepareInvite` twice and never calls `StartInvite`.
- **Surviving mutation:** Overwrite or clear `i.TailnetPeer` in `StartInvite` (`internal/owner/invite.go:93-104`) after `prepareInvite` returns. **Not run** (verified by inspection).
- **Fix:** Rename to `TestPrepareInviteDetectsTailnetIP` (or inject `transport.ListenInvite` so `StartInvite` itself runs in tests).

### 104. `internal/hostinstall/plan_test.go:75` (lines 127–133) — `TestPlanRefusals`
- **Kind:** 7 (also 4)
- **Claims:** Tests distinct refusal cases of `PlanInstall`.
- **Why weak:** `"sink under another name"` (line 128) starts from `runnerInputs()` (`GPU: "auto"`) and sets `in.Role = RoleSink` without clearing `GPU`, creating a struct shape `ParseInstallFlags` (`inputs.go:103-110`) refuses. Lines 131–133 repeat `f.LegacyHelper = true` three times to pin three substrings inside one static error string (`plan.go:96-102`).
- **Surviving mutation:** Rewording the manual-steps text in `plan.go:96-102` breaks three subtests with no bug; `"sink under another name"` never tests `PlanInstall` on a valid sink `Inputs`. **Not run** (verified by inspection).
- **Fix:** Construct `"sink under another name"` from `Inputs{Role: RoleSink, Name: "other"}` and merge lines 131–133 into one `"legacy helper"` subtest.

### 105. `internal/telemetry/records_test.go:375` — `TestConcatenatedRecordsParseAsOne`
- **Kind:** 4 (also 1)
- **Claims:** Concatenating two marshalled `RunEndLog` slices parses as one `LogsData` holding both.
- **Why weak:** `records.go` contains no batching code; protobuf repeated-field concatenation is guaranteed once `len(ResourceLogs) == 1` (already checked by single-record tests). Line 377 also sets `e2.RunID = "r-fedcba9876543210"` and never asserts either record's `RunID`.
- **Surviving mutation:** Hardcode `e.RunID` in `RunEndLog`. **Not run** (verified by inspection).
- **Fix:** Delete (batch concatenation belongs in `internal/shipper` tests), or assert both distinct `RunID` values round-trip.

### 106. `internal/telemetry/records_test.go:385` — `TestConcatenatedMetricsParseAsOne`
- **Kind:** 4
- **Claims:** Concatenating two marshalled `HeartbeatMetrics` slices parses as one `MetricsData` holding both.
- **Why weak:** Same protobuf repeated-field consequence; `metricsByName` (`records_test.go:72`, called by 5 other tests) already checks `len(ResourceMetrics) == 1`.
- **Surviving mutation:** No mutation in `records.go` fails this test without already failing `TestHeartbeatNamesAndValues`. **Not run** (verified by inspection).
- **Fix:** Delete `TestConcatenatedMetricsParseAsOne`.

### 107. `internal/limavm/backend_test.go:590` — `TestStopWhenVMRunning`
- **Kind:** 4
- **Claims:** `Backend.Stop` forwards to `warden.Stop` when the VM is running.
- **Why weak:** Pure duplicate of `TestStopPassesTheWardensAnswer` (`backend_test.go:504`, which also checks the returned `StopResponse`) and `TestCreateDuringIdleStop` / `TestFailedIdleStopRetries` (which assert `"warden.Stop "+run1+" (VM running)"`). Discards `StopResponse`.
- **Surviving mutation:** Return `warden.StopResponse{}, nil` from `Backend.Stop` (`backend.go:194`) — passes here, caught by `TestStopPassesTheWardensAnswer`. **Not run** (verified by inspection).
- **Fix:** Delete `TestStopWhenVMRunning` and add the `assertEvents` check to `TestStopPassesTheWardensAnswer`.

### 108. `internal/otlplink/link_test.go:169` — `TestSendLogs`
- **Kind:** 4
- **Claims:** `Exporter.Send` delivers a `"logs"` batch to `Collector.Handle`.
- **Why weak:** Duplicates `TestSendConfirmed`, `TestCollectorHandler` (which verifies `/v1/logs` -> `"logs"`), and `TestReconnectAfterBreak` (which verifies `"logs"` body delivery over h2c), while omitting the `runner` assertion.
- **Surviving mutation:** Every mutation caught here already fails `TestSendConfirmed`, `TestCollectorHandler`, or `TestReconnectAfterBreak`. **Not run** (verified by inspection).
- **Fix:** Delete `TestSendLogs` (or check both `"metrics"` and `"logs"` in `TestSendConfirmed`).

### 109. `internal/client/client_test.go:1537` (line 1546, subtest `"pull failure"`) — `TestStartFailureReasonReachesTheClient`
- **Kind:** 4
- **Claims:** Both `"registry refusal"` and `"pull failure"` propagate warden `Detail` to the client.
- **Why weak:** Both subtests inject an arbitrary `createErr` + `createDetail` into `fakeBackend`. Both `runner` (`lifecycle.go:653`) and `client` (`client.go:1319`) forward `resp.Detail` verbatim without inspecting its text, so `"pull failure"` exercises the exact same code path as `"registry refusal"`.
- **Surviving mutation:** Every mutation in `runner` or `client` that fails `"pull failure"` also fails `"registry refusal"`. **Not run** (verified by inspection).
- **Fix:** Collapse `"registry refusal"` and `"pull failure"` into a single `"warden detail"` subtest.

### 110. `internal/selfcheck/selfcheck_test.go:540` (line 548, subtest `"probe died after a partial log"`) — `TestRunErrors`
- **Kind:** 4
- **Claims:** `run()` returns an error, fails `Passed`, stops, and untracks when the probe dies after partial output.
- **Why weak:** Uses the exact same setup as `TestRunKeepsAPartialReportWhenTheProbeDies` (`selfcheck_test.go:579`) while ignoring `rep.Checks`, and hits the identical `st.ExitCode != 0` branch as `"probe crashed"` (line 547).
- **Surviving mutation:** Return `Report{}, fmt.Errorf(...)` at `selfcheck.go:242` (dropping partial checks) — passes this subtest. **Not run** (verified by inspection).
- **Fix:** Delete the `"probe died after a partial log"` subtest from `TestRunErrors`.

### 111. `internal/runner/runner_test.go:1454` — `TestAttachToRunThatNeverStarted`
- **Kind:** 4 (also 1)
- **Claims:** `attach` on a run that never started prints the final `StartFailed` line and exits 0.
- **Why weak:** Line 1463 compares `strings.TrimSpace(out)` against an exact raw JSON string containing the verbatim fallback error sentence (`lifecycle.go:655`), breaking on any copy edit or JSON field addition/reordering. Line 1458 also ignores `err` from `Submit`.
- **Surviving mutation:** Fragility pin: rewording the fallback detail breaks the test with no bug. **Not run** (verified by inspection).
- **Fix:** Assert `err != nil` on `Submit`, unmarshal the single stdout line into `finalLine`, and assert `State`, `ExitCode`, `Reason`, `!OutputTruncated`, and `Detail != ""`.

### 112. `cmd/allmyram/run_test.go:449` — `TestPrintNotices`
- **Kind:** 4
- **Claims:** `printNotices` prints the GPU beta warning for GPU jobs and nothing for non-GPU jobs.
- **Why weak:** Copies the entire 185-character prose sentence verbatim from `cmd/allmyram/run.go:520` and checks exact equality, while never verifying `runRun` calls `printNotices`.
- **Surviving mutation:** Delete `printNotices(opts.job, stderr)` at `cmd/allmyram/run.go:498`. **Not run** (verified by inspection).
- **Fix:** Delete `TestPrintNotices`, or test through `runCmd(t, "run", ...)` with `--gpu` asserting a short substring like `"GPU support is beta"`.

### 113. `job/compose/load_test.go:677` — `TestServiceWithoutImage`
- **Kind:** 4
- **Claims:** `Load` rewrites `compose-go`'s missing-image error to name the service and explain `--image`.
- **Why weak:** Asserts exact string equality (`err.Error() != want`) against a 192-character prose sentence (`job/compose/load.go:313`) across all 3 cases, breaking on any copy edit.
- **Surviving mutation:** Fragility pin: editing a single word in `load.go:313` fails all 3 subtests with no functional defect. **Not run** (verified by inspection).
- **Fix:** Assert `err != nil` and check key substrings (`service "` + `tc.service` + `" has no image` and `--image`).

### 114. `internal/shipper/shipper_test.go:637` — `TestJobOutputUnreadableLogDropsPosition`
- **Kind:** 4
- **Claims:** Malformed or unterminated CRI log lines ship prior lines, drop the position, and log at ERROR or WARN.
- **Why weak:** Pins exact verbatim `msg="..."` prose strings (lines 641–642, 670), unlike sibling tests in the same file that check log level and structured fields.
- **Surviving mutation:** Fragility pin: rewording the log message breaks the test with no bug. **Not run** (verified by inspection).
- **Fix:** Assert `level=ERROR` vs `level=WARN`, `run_id=run-1`, `err=`, and shipped line count.

### 115. `cmd/allmyram/join_integration_test.go:75` (lines 96–98) — `TestInviteAndJoinOverTailcat`
- **Kind:** 4
- **Claims:** End-to-end `invite` and `join` over tailcat creates `tailcat-key.json`.
- **Why weak:** Asserts `strings.Contains(logged.String(), "chosen for the new address")`, pinning exact `log.Printf` prose from `internal/transport/tailcat.go:294` even though lines 112–114 already assert `tailcat-key.json` exists on disk.
- **Surviving mutation:** Fragility pin: rewording the internal log line or migrating to `slog` breaks the integration test while `tailcat-key.json` creation still works. **Not run** (integration test).
- **Fix:** Remove the `"chosen for the new address"` assertion and rely on the `tailcat-key.json` disk check.

### 116. `cmd/allmyram/join_integration_test.go:143` (lines 157–159) — `TestInviteRefusedOverTailcat`
- **Kind:** 4
- **Claims:** Refused join over tailcat still leaves the runner's `tailcat-key.json` created.
- **Why weak:** Same internal log pin (`"chosen for the new address"`) despite line 173 already checking `tailcat-key.json` on disk.
- **Surviving mutation:** Fragility pin: rewording `internal/transport/tailcat.go:294` breaks the test with no bug. **Not run** (integration test).
- **Fix:** Remove the `"chosen for the new address"` assertion and keep the `tailcat-key.json` disk check.

### 117. `internal/skew/explain_test.go:58` (lines 68–70) — `TestNTPServerSetting`
- **Kind:** 4
- **Claims:** `NTPServer` resolves `""`, `"off"`, and custom servers, and `DefaultNTPServer == "pool.ntp.org"`.
- **Why weak:** Lines 68–70 pin `DefaultNTPServer` to a literal explicitly documented in `internal/skew/ntp.go:22-27` as a temporary placeholder to be replaced before release.
- **Surviving mutation:** Fragility pin: updating `DefaultNTPServer` to the release vendor zone breaks the test with no bug. **Not run** (verified by inspection).
- **Fix:** Delete lines 68–70 (or assert `DefaultNTPServer != ""`).

---

## Suspected and Cleared

- `internal/client/client_test.go:866 TestResumeAfterSleep` — suspected of finishing from `bufio` before keepalive fired; cleared experimentally by replacing `Client.keepalive` with a no-op, which caused the test to hang on the frozen connection.
- `cmd/allmyram-warden/install_test.go:19 TestInstallRefusesWithoutRoot` — skips only when `os.Geteuid() == 0` and exercises real `run` -> `install` -> `GatherFacts` -> `PlanInstall` refusal.
- `cmd/allmyram-warden/install_test.go:36 TestInstallHelpListsFlags` — runs `run(["install", "-h"])` end-to-end and verifies `--test-die-after=` stays hidden from help.
- `cmd/allmyram/egresscheck_test.go:41 TestRunnerRefusesSubmitUntilPassed` — `noBackend{}` is an unused dependency of `runner.New`, while the test exercises real `applyEgressReport`, `logEgressReport`, and `runner.Runner.Submit` gating.
- `cmd/allmyram/egresscheck_test.go:131 TestRetryWhileWardenDownWaitsForTheWarden` — produces a real OS dial error via `warden.Client.Status` against an absent socket, exercising real `warden.Unreachable` retry logic.
- `cmd/allmyram/egresscheck_test.go:203 TestVMEgressChecker` — `gateFunc` verifies `vmEgressChecker` opens the gate on pass and leaves it closed on fail/error, along with failure formatting.
- `cmd/allmyram/install_darwin_test.go:348 TestInstallJoinFailures` — stubs only the tailcat boundary to test real `wasJoined` recovery in `runInstall` and `join.VerifyBundle` rejection.
- `cmd/allmyram/install_darwin_test.go:493 TestPlistRendersValid` — skips only if `plutil` is absent (always present on macOS) and validates XML escaping and every plist key via `plutil -lint` and `plutil -extract`.
- `cmd/allmyram/join_test.go:509 TestRejoinAfterFailedJoinUnderNewOwner` — uniquely verifies `previousTrust`'s set-aside return values satisfy `join.RunRunner` preconditions and overwrite a prior owner's revocations file.
- `cmd/allmyram/owner_test.go:43 TestRemovedCommandsFail` — sole test covering `main.go:101-103` unknown-command exit 2 dispatch.
- `cmd/allmyram/owner_test.go:52 TestOwnerCommandsHelp` — verifies all 9 owner commands are wired in `run()`, exit 0 with empty stdout on `-h`, and register expected flags.
- `cmd/allmyram/owner_test.go:171 TestInfoOutput` — exercises real `owner.Info` + `printInfo` formatting, sorting, and agent states with positive `infoLine` assertions.
- `cmd/allmyram/owner_test.go:318 TestRotateClientKeyCommand` — captures expected `trusttest` agent refusal log to keep output clean and verifies `info` output positively.
- `cmd/allmyram/owner_test.go:683 TestPushReportWarnsOfSinkRecordFailures` — sole test exercising the `rep.SinkRecordFailed` loop in `printReached` (`owner.go:463-465`).
- `cmd/allmyram/run_test.go:540 TestParseRunFlagsPadErrorsUseRunPrefix` — verifies custom error-capture logic in `padValue` (`run.go:304-317`) suppressing `flag`'s `"invalid value"` wrapper.
- `cmd/allmyram/run_test.go:770 TestRunNoImage` — tests real refusal when `--image` attempts to fill a Compose service missing `image:`.
- `cmd/allmyram/run_test.go:929 TestEntrypointKeptWithoutCompose` — verifies both `--no-compose` leaving `Entrypoint == nil` and `--image` keeping Compose's `entrypoint`.
- `cmd/allmyram/runner_test.go:104 TestServeLimaRunnerRefusesALongStateDir` — exercises real `limavm.New` path-length refusal and error wrapping before `stateDir` creation.
- `cmd/allmyram/runner_test.go:122 TestServeLimaRunnerStopsTheOldVMBeforeTheImage` — fake `limactl` script verifies real ordering (`StopIfRunning` before `vmimage.Ensure` and `vmpayload.Assemble`).
- `cmd/allmyram/runner_test.go:228 TestWarmInBackground` — tests async execution, `wait()`, and `selfcheck.StartupCheckFailedMsg` logging contract parsed by macOS install.
- `cmd/allmyram/sink_test.go:201 TestRunnerListApplied` — `dialRecorder` stubs only tailcat dialing while exercising real `sshsrv`, `sinkCommands`, `sink.SaveRunners`, `sink.Pool.Set`, and log redaction.
- `cmd/allmyram/telemetry_test.go:360 TestRunEndReachesSink` — runs real `buffer -> shipper -> exporter -> otlplink.Collector -> sink.Store` pipeline end-to-end.
- `cmd/allmyram/telemetry_test.go:532 TestRunnerLoggerKeepsJournalFormat` — checks `teeHandler` against `slog.Default()`, installer verdict regex, and sink delivery.
- `cmd/allmyram/telemetry_test.go:566 TestJobOutputNotFollowedWithoutSink` — `shipper.FollowRun` writes `positions.json` synchronously (`joboutput.go:115`), so removing `if !t.sink.IsZero()` genuinely fails this test.
- `cmd/allmyram/telemetry_test.go:651 TestSinkKeyAllowedOnListener` — exercises production `setListener` (called by `SetListener` at `telemetry.go:164`) and real `Apply` state transitions.
- `cmd/allmyram/telemetry_test.go:671 TestTelemetryOffWhenBufferCannotOpen` — guards all `t.off` nil-dereference checks across `start`, `setListener`, `Apply`, `Handler`, `Accept`, and `Wait`.
- `deploy/tools/components/main_test.go:27 TestGetForBuildScript` — verifies CLI two-pass flag parsing (`--arch` after positional args) and dispatch across all 8 image fields and 3 component fields.
- `deploy/tools/components/main_test.go:80 TestRenderMacImage` — verifies `runRender` materializes every file with expected paths, bytes, modes, and digest lines.
- `deploy/tools/components/payload_test.go:71 TestVerifyChecksum` — tests valid sha256/sha512, mismatch, and unsupported algorithm (`md5`) directly against `verifyChecksum`.
- `internal/cgroup/cgroup_linux_test.go:33 TestCreateWritesLimits` — verifies all 5 control file names and CFS quota formatting (real cgroupfs opening is covered by `TestCreateOnCgroupfs`).
- `internal/cgroup/cgroup_linux_test.go:57 TestCreateRejectsEscapingRunID` — sets `allowPlainDir` so `runIDPattern` is the guard exercised before `requireCgroup2`.
- `internal/cgroup/cgroup_linux_test.go:71 TestCreateFailsWhenCgroupExists` — exercises the real `os.Mkdir` `EEXIST` path.
- `internal/cgroup/cgroup_linux_test.go:180 TestRemoveRefusesPathThatIsNotARunID` — sets `allowPlainDir` specifically to isolate `runIDPattern` validation.
- `internal/cgroup/cgroup_integration_linux_test.go:35 TestCreateOnCgroupfs` — `requireDelegatedRoot` calls `t.Fatalf` (never silently skips) and exercises real cgroupfs `Create`, `ReadUsage`, and `os.Remove`.
- `internal/client/client_test.go:1086 TestTailcatLogIsQuietUnlessAsked` — discards expected `"no run"` error from `Status` while `lastLog() == &log` proves `Status` reached `g.dial`.
- `internal/client/client_test.go:1588 TestMissingTailcatKeyHintQuotesTheConfig` — verifies `missingTailcatKey` wires `shellWord` into the command hint, distinct from `TestShellWord`.
- `internal/client/client_test.go:1831 TestInterruptWhileFollowingSaysNothingOfTheSubmit` — uniquely catches removing `stopNotice()` at `client.go:886`.
- `internal/client/client_test.go:2055 TestPadWarnings` — `SoftMaxBytes: 0` is a valid wire value (`pads.go:87`), and assertions check CLI formatting and `Copied`-warning deduplication.
- `internal/client/sink_test.go:120 TestClientLoadRefusesNameInBothKinds` — mutating `c.Sinks` models a hand-edited `client.json`, which `Load` (`client.go:187`) explicitly rejects.
- `internal/client/sink_test.go:136 TestSendRunnerListRefusals` — checks role guard, `maxRunnerList` limit, and `g.dials == 0`.
- `internal/client/skew_test.go:146 TestSmallClockSkewWarningNamesTheCulprit` — warning text (`"this laptop's clock is 2m30s slow"`) independently proves `LaptopOffset` was called and used.
- `internal/client/skew_test.go:164 TestLaptopOffsetAskedOnlyOnDisagreement` — catches calling `c.laptopOffset()` eagerly before checking `skew.Beyond`.
- `internal/client/skew_test.go:179 TestRefusalForAnotherReasonIsNotBlamedOnTheClock` — +7m30s skew keeps the 24h client cert valid at runner time, genuinely testing `outsideValidityAt`.
- `internal/client/trust_test.go:294 TestSyncTrustOnConnect` — intentionally ignores expected `"no run"` error from `Status` to verify the revocation sync side effect (`r3` saved on runner).
- `internal/client/trust_test.go:532 TestRenewHostCertWithTimeLeft` — uniquely exercises `forceRenew = true` when >10 days remain on the host cert.
- `internal/components/components_test.go:16 TestEmbeddedFileParses` — verifies the 4 required component names and `"mac"` image exist in `deploy/components.toml` (not enforced by `validate()`).
- `internal/components/components_test.go:85 TestParseAccepts` — `Parse` enforces `md.Undecoded()` and `validate()`, catching TOML struct-tag typos across all 8 `Image` fields.
- `internal/cri/client_test.go:64 TestExecError` — covers `codes.Unavailable`, non-gRPC errors, cancelled-while-failing, and error text preservation, distinct from `TestExecSync`.
- `internal/crilog/crilog_test.go:188 TestFramesCancelled` — verifies pre-cancelled context returns `context.Canceled`.
- `internal/crilog/crilog_test.go:277 TestFramesLineLimit` — ignored `f.WriteString` errors would still fail at line 326 (`ErrTruncatedFinalLine`).
- `internal/crilog/crilog_test.go:337 TestFramesFlushAtEnd` — verifies `ReadFramesFlushing`'s documented flush-before-poll and final-flush contract.
- `internal/egress/proxy_test.go:351 TestOriginFormRequestRefused` — tests clean origin-form 400 refusal without the 512 KiB junk payload / 200ms sleep.
- `internal/egress/proxy_test.go:442 TestIdleTimeout` — asserts `io.EOF` within 1s under 200ms `IdleTimeout`, failing with `os.ErrDeadlineExceeded` if idle closing breaks.
- `internal/egress/proxy_test.go:591 TestServeStopsWithStalledForwardInFlight` — fails if `context.AfterFunc` closing client conn (`proxy.go:149`) is removed.
- `internal/egress/proxy_test.go:645 TestDefaultMaxConnsPerClient` — uniquely exercises `MaxConnsPerClient == 0` -> `defaultMaxConns` (64).
- `internal/hostinstall/apply_sink_linux_test.go:94 TestJoinFailureOutcome` — fails if either `.trust` or `.cert` comparison is dropped or inverted.
- `internal/hostinstall/bin_test.go:15 TestBinDirNamedForComponents` — fails if `binRoot` or `components.ID()` changes in `BinDir()`.
- `internal/hostinstall/dirs_linux_test.go:34 TestRunnerDirsModes` — guards security-sensitive directory modes (`0o770|os.ModeSetgid`, `0o711`, `0o700`) against loosening.
- `internal/hostinstall/dirs_test.go:38 TestRegroupDirsOnlyMatchingDirectories` — verifies dir vs file vs symlink vs non-matching GID filtering via `g+s`.
- `internal/hostinstall/migrate_test.go:24 TestLegacyConfigUnchanged` — `998` vs `997`, edited, and `nil` cases fail if `ReplaceAll` or the predicate breaks.
- `internal/hostinstall/plan_test.go:191 TestPlanSELinuxToolsPresent` — catches `PlanInstall` unconditionally refusing SELinux hosts or requiring an unprovided tool.
- `internal/hostinstall/selinux_test.go:34 TestLabelRulesGiveEveryBinDirItsOwnRule` — verifies `binDir` substitution in `/usr/bin` equivalence and rule count.
- `internal/hostpayload/hostpayload_test.go:161 TestUnpackRefusesPathEscape` — starts each case from `goodMembers()`, so removing `fs.ValidPath` causes `Unpack` to succeed and write outside `dir`.
- `internal/hostrender/hostrender_test.go:139 TestRunnerMatchesGolden`, `169 TestSinkMatchesGolden`, `180 TestMacImageMatchesGolden` — compare against committed `testdata/` files (updated only on `-update`) and pair with independent semantic tests (`TestWardenJSONParses`, `TestNoHostPathInRendered`, `TestUnitsNameOwnContainerd`).
- `internal/hostrender/hostrender_test.go:335 TestWardenJSONRegistries` — parses rendered `warden.json` through `warden.ParseConfig` across nil, empty, and two registries.
- `internal/hosttrust/hosttrust_test.go:129 TestSetTailnetPeerKeepsTrust` — verifies peer update, preservation of `OwnerPublicKey` and `Allowed`, and `0o640` mode (its `os.Getgid()` GID check shares the defect noted in finding 10).
- `internal/join/bundle_test.go:54 TestBundleTamper` — each negative case mutates one dimension of a valid signed bundle checked in `TestBundleRoundTrip`.
- `internal/join/runner_test.go:143 TestReplacementShown` — asserts `r.approved[0].Replacement` and all arguments passed to `IsReplacement`.
- `internal/join/wire_test.go:47 TestFingerprintFormat` — verifies base32 format, determinism, direction asymmetry, and invite sensitivity.
- `internal/laptopdir/laptopdir_test.go:174 TestUpdateRevocationsSerialized` — exercises `UpdateRevocations` end-to-end alongside deterministic lock exclusion in `TestLockRevocationsHoldsTheLock`.
- `internal/laptopdir/laptopdir_test.go:440 TestResetRevocationsWithoutOwner` — verifies `LockRevocationsForReset` succeeds without `owner.pub`.
- `internal/limavm/backend_test.go:372 TestCreateStartsBrokenOrAbsentVM` — catches changing `ready()`'s `state == Running && b.checked` to `state != Stopped`.
- `internal/limavm/backend_test.go:382 TestCreateChecksRunningVMItHasNotChecked` — catches omitting `&& b.checked` in `ready()`.
- `internal/limavm/backend_test.go:526 TestStopOfUncountedRunArmsNoIdleStop` — removing `if counted` (`backend.go:191`) fails both `assertEvents` and `assertLogs`.
- `internal/limavm/backend_test.go:609 TestLogPathTranslated` — uniquely verifies `Backend.Status` wires log-path translation and preserves `ExitCode`/`Reason`.
- `internal/limavm/lifecycle_test.go:303 TestStartReusesExistingDataDisk` — tests `Absent` + pre-existing data disk directly without `recreate`.
- `internal/limavm/lifecycle_test.go:567 TestFailedStopLeavesNoCleanStopMarker` — catches ignoring `limactl stop` errors or writing the clean-stop marker unconditionally.
- `internal/limavm/vm_test.go:175 TestNewRefusesSharedHomes` — mutates one field per subtest from a verified-valid `testConfig`.
- `internal/limavm/vm_test.go:210 TestNewRefusesLongHome` — uniquely verifies `New` invokes `CheckHome`.
- `internal/limavm/vm_test.go:232 TestLimactlEnv` — pre-seeds `LIMA_HOME`, `LIMA_INSTANCE`, and `ALLMYRAM_TEST_MARKER` so stripping/setting/inheriting env is genuinely checked.
- `internal/limavm/vm_test.go:258 TestWardenSocket` — uniquely asserts exact equality on exported `WardenSocket()`.
- `internal/otlplink/link_test.go:155 TestSendConfirmed` — verifies end-to-end h2c `"metrics"` delivery of `runner`/`kind`/`body`.
- `internal/otlplink/link_test.go:304 TestStreamResetKeepsConnection` — exercises real `cc.Err() == nil` stream-reset recovery in `Exporter.Send` (`exporter.go:196-200`).
- `internal/otlplink/link_test.go:540 TestRetryAfter`, `584 TestRetryStatuses` — exercise real OTLP/HTTP `Retry-After` parsing and `{429, 502, 503, 504}` retry logic in `Exporter.Send`.
- `internal/otlplink/link_test.go:605 TestCollectorBacksOffFromConnectionsClosedAtOnce` — uses `pause` hook only to skip 180s waits while running real `Collector.Run` over TCP loopback.
- `internal/owner/init_test.go:319 TestInitTakesTheRevocationsLockFirst` — fails if `Init` acquires `DayKeyLock` before `LockRevocationsForReset` (`init.go:80-89`).
- `internal/owner/invite_test.go:299 TestRevocationLockHeldUntilCommit` — requires `runJoin` to observe `RevocationsLock` still held between `Commit` and `release()`.
- `internal/owner/invite_test.go:491 TestWaitPassesAtTerminal` — tests exported `InviteOptions.AtTerminal` forwarding through `prepareInvite` -> `Wait` -> `join` -> `joinHooks`.
- `internal/owner/manage_test.go:488 TestRevokeAgainDoesNotPrompt` — accurately scoped; catches removing `revs.Has(key)` short-circuit (`manage.go:75`).
- `internal/owner/sink_test.go:294 TestSyncSinkFailureWarns`, `578 TestGiveNewRunnerSinkRecordGivesUp`, `651 TestRevokeWarnsOfUnreachableSink` — guard against `client`/`owner` wrappers leaking secret tailcat addresses into errors or warnings.
- `internal/owner/tailnet_test.go:66 TestDetectTailscale0` — uniquely exercises `case name == "tailscale0"` in `tailnet.go:126`.
- `internal/owner/tailnet_test.go:107 TestDetectFallsBackFromUnusableCLI` — verifies empty output, multi-token output, and `quad100` fallback in `parseCLIAddr`.
- `internal/owner/tailnet_test.go:118 TestDetectInterfaceError` — verifies error wrapping and `--tailnet-peer` guidance in `DetectTailnetIP`.
- `internal/runner/lifecycle_test.go:623 TestProbeTracking` — tests `TrackProbe` run-ID validation and `UntrackProbe` marker removal for `Reconcile`.
- `internal/runner/lifecycle_test.go:674 TestExitIsRecordedBeforeTheStop` — uses `hangStop` + 3s `stopTimeout` vs 2s `waitFor` to catch moving `recordEnd` after `stopSandbox`.
- `internal/runner/lifecycle_test.go:712 TestShutdownMakesOneStopAttempt`, `1177 TestShutdownMakesNoAttemptAfterOneInFlight` — cover distinct shutdown stop-retry invariants.
- `internal/runner/lifecycle_test.go:1445 TestEndingAnEndedRunReportsNothing` — verifies `applyEnd` idempotency and `!ended` guard in `recordFinalEnd`.
- `internal/runner/lifecycle_test.go:1467 TestActive`, `1485 TestSetLog` — both production methods are called in `cmd/allmyram/telemetry.go:246` and `cmd/allmyram/runner.go:90,421`.
- `internal/runner/lifecycle_test.go:1683 TestRunPublishesItsPad`, `1832 TestReadOnlyPadIsNotPublished`, `2062 TestNewOpensPads`, `2156 TestAttachCarriesPadResults` — using `!canReflink(root)` adapts to the host FS while catching omitted `Copied: r.padsCopied` or swapped `openPads` log branches.
- `internal/runner/lifecycle_test.go:1893 TestCancelDuringPadClone` — verifies `stagePads` propagates `ctl.createCtx` and `start` records `Cancelled` (with `StartFailed` excluded).
- `internal/runner/lifecycle_test.go:2097 TestOpenPadsChecksPublishRename` — fails with `ENOENT` if `checkRenameFrom` is skipped and fails if `.pads-rename-check` leaks.
- `internal/runner/lifecycle_test.go:2223 TestFinalWriteThatOnlyAddsPadsDoesNotReportTheEndAgain` — verifies `recordFinalEnd`'s `wrote && !ended` contract when `PadResults` updates post-teardown.
- `internal/runner/lifecycle_test.go:2395 TestAttachDoesNotWaitForTheStopOfACancelledRun` — fails on 3s `stopDelay` > 2s timeout if `publishesPads` returns `true` for `Cancelled`.
- `internal/runner/pads_test.go:689 TestCanReflinkLeavesNothing` — exercises real temp-file cleanup in `pads_linux.go:17-37` on Linux.
- `internal/runner/readiness_test.go:509 TestAttachWhileWaiting` — catches excluding `WaitingForServices` from `active()` and premature `LogPath` recording in `sampleUsage`.
- `internal/runner/readiness_test.go:612 TestPadsNotPublishedWhenTheJobNeverStarted` — covers `TimedOut` before `Start("main")` and `SandboxGoneDetail` during healthchecks.
- `internal/runner/readiness_test.go:799 TestSandboxGoneWhileSamplingUsage` — catches calling `r.usage.polled` with zeroed `StateUnknown` usage (`usage.go:57`).
- `internal/runner/workspace_test.go:226 TestPushOverSizeLimit` — removing `receive.maxInputSize` (`commands.go:370`) causes the push to succeed and fails the test.
- `internal/shipper/buffer_test.go:118 TestKindPath` — directly tests exported `Kind.Path()` switch arms.
- `internal/shipper/buffer_test.go:657 TestNextFromSpillAllocatesPerBatch` — guards compiler optimization preventing per-record allocations in `nextFromFile`.
- `internal/shipper/shipper_test.go:619 TestFollowRunTwiceSendsOnce` — removing `s.following[runID]` deduplication causes duplicate offset-0 streams to fail the test.
- `internal/shipper/shipper_test.go:1019 TestNotConnectedWaitsForSink` — wraps a real `*otlplink.Exporter` only to count sends and verify `Shipper.wait` wakes on `Attached()`.
- `internal/shipper/shipper_test.go:1047 TestRejectedBatchesLoggedOnceUntilSuccess`, `1076 TestJobOutputRejectionsLoggedOncePerRun` — test warning suppression and reset-on-success state machines.
- `internal/sink/store_test.go:294 TestLogBytesBodyIsBase64` — verifies OTLP JSON base64 encoding for non-UTF-8 binary log bodies.
- `internal/skew/explain_test.go:11 TestExplain` — all 10 table cases hit distinct branches or `verdict` arms.
- `internal/skew/ntp_integration_test.go:16 TestQueryNTPRealServer` — `integration`-tagged UDP query against `pool.ntp.org` with `resp.Validate()`.
- `internal/skew/ntp_test.go:96 TestRunnerClockDisagreementMeasures` — tests overwriting `OSSynced` with `Measured` and verifies exact `Fast` duration.
- `internal/skew/ntp_test.go:184 TestRunnerClockSchedule` — verifies `nextCheck()` jitter bounds and `RunnerClock.Run` initial check and cancel exit.
- `internal/skew/ntp_test.go:263 TestRunnerClockLogsStateChanges` — tests state-transition deduplication across all 4 states using loose keyword checks.
- `internal/snapshot/snapshot_test.go:337 TestLFSPathsInBareRepository` — exercises `LFSPaths`'s `bare == "true"` branch called by `internal/runner/lifecycle.go:556`.
- `internal/snapshot/snapshot_test.go:393 TestTakeIgnoresAmbientIndexFile` — uniquely catches stripping `GIT_INDEX_FILE` before `rev-parse --git-path index`.
- `internal/sshsrv/skew_test.go:66 TestBannerStatesTheRunnersOffset` — exercises `Config.ClockOffset` wired into `BannerCallback` and fails if omitted.
- `internal/sshsrv/trust_test.go:276 TestRenewHostCert` — `"expired day key"` passes `CheckHostCert` and `ValidBefore` comparison, failing specifically on `trust.CheckDayCert`.
- `internal/telemetry/heartbeat_test.go:93 TestFirstHeartbeatHasNoMinutes` — removing `!h.prevAt.IsZero()` yields non-zero `IdleCoreMinutes` and fails the test.
- `internal/telemetry/heartbeat_test.go:142 TestHeartbeatUsesMonotonicElapsed` — tests exact monotonic integration (`== 5`), distinct from `TestHeartbeatDefaultClock`.
- `internal/transport/invite_test.go:14 TestNodeAddr` — offline unit coverage of `NodeAddr`'s prefix/slice derivation complementing `TestInviteRemoteAddrIsNodeAddr`.
- `internal/transport/logfilter_test.go:119 TestClientLogf` — `"quiet when no writer"` panics if `if w == nil` is removed from `clientLogf`.
- `internal/transport/tailcat_test.go:29 TestPeerIs` — exercises real `netip.ParseAddrPort` parsing and key comparison for matching and non-matching keys.
- `internal/trust/daykey_test.go:136 TestSinkCertNotARunner` — tests `DayKey.SignHost` -> `CheckHostCert` end-to-end.
- `internal/trust/owner_internal_test.go:11 TestOwnerRejectsBadAgentSignature` — `newOwner` is called by production `ConnectOwner`, and removing `v.o.Pub.Verify` fails this test.
- `internal/trust/owner_test.go:14 TestOwnerSignerVerifies` — verifies real unix-socket `ConnectOwner` signs a day cert in exactly 1 agent sign call.
- `internal/trust/verify_test.go:54 TestDayCertRules` — `ssh.CertChecker` runs before `checkTimes` and rejects `ValidAfter >= ValidBefore`.
- `internal/trust/verify_test.go:406 TestSkewTolerated` — uses hardcoded `-4m` against production `Skew`, catching shrinking `Skew` or breaking `ValidAfter <= now`.
- `internal/vmimage/vmimage_test.go:279 TestPinIsConsistent`, `330 TestImageBuiltFromCurrentInputs`, `411 TestStagedSourcesArePinned` — build-provenance drift guards preventing repo inputs from silently diverging from the pinned external VM release image.
- `internal/warden/healthcheck_test.go:62 TestLogTail` — verifies 64 KiB tail seeking, partial-line joining, unfinished-line dropping, and 4096-byte capping.
- `internal/warden/hosts_test.go:16 TestHostsFile` — sole cross-platform test pinning the literal `".hosts"` suffix.
- `internal/warden/hosts_test.go:56 TestWriteHostsFile` — verifies `0o077` umask bypass via `Chmod` and `O_EXCL` refusal.
- `internal/warden/hosts_test.go:109 TestWriteHostsFileFailureLeavesNothing` — exercises production `writeHostsFileVia` cleanup on write/chmod/close errors.
- `internal/warden/podspec_test.go:78 TestPodSpecIsConfined` — security regression guard against setting `Unconfined` on seccomp/AppArmor profiles.
- `internal/warden/podspec_test.go:178 TestPodSpecEnv` — uniquely checks main job env pass-through (`FOO=bar`), main `WorkingDir`, and main `Image`.
- `internal/warden/protocol_test.go:99 TestClientStartAndHealthcheckRefusals` — exercises real `Client.Start`/`Client.Healthcheck` wire encoding and `*Error` decoding cross-platform.
- `internal/warden/server_test.go:268 TestRegistryAllowlist` — catches broken `Index.Docker.IO` normalization and `checkRegistry` enforcement through `Create`.
- `internal/warden/server_test.go:319 TestEnterLeafCgroup` — verifies directory creation, `cgroup.procs` pid write, and `+cpu +memory +pids` controller writes.
- `internal/warden/server_test.go:971 TestAcceptRetriesWithBackoff` — verifies transient-`EMFILE` retry count and doubling backoff timing.
- `internal/warden/server_test.go:997 TestStatusWithoutUsageFiles` — paired with `TestStatusWithUnreadableUsage`, plus state/exit/usage checks.
- `internal/warden/server_test.go:1195 TestStopWithoutCgroup` — uniquely verifies zero `Usage` and nil error when `InRunnerVM` is false and no cgroup exists.
- `internal/warden/server_test.go:1360 TestRuntimeFor` — covers both GPU and non-GPU runtime selection branches on a GPU runner.
- `internal/warden/server_test.go:1397 TestCreateMovesPadsAndUndoes` — verifies real `pads.in` move and `pads.out` undo on `Create` failure.
- `internal/warden/server_test.go:1757 TestStartBuildsFromJob` — verifies `doStart` passes matching `cgroupParent`, paths, and uid/gid into `podSpec`.
- `internal/warden/server_test.go:1832 TestHealthcheckShell` — catches `server.go:784` bypassing `healthcheckArgv` and passing `check.Test[1:]` directly.
- `internal/warden/server_test.go:1917 TestHealthcheckTimedOut`, `1926 TestHealthcheckExecError`, `1947 TestHealthcheckExitedDuringCheck` — exercise real error-classification and container-exit re-check branches in `server.go:790-805`.
- `internal/warden/warden_gpu_integration_linux_test.go:118 TestGPUJobRunsCUDASample`, `142 TestGPUJobRefusedOnDriverMismatch` — call `s.create`/`s.status`/`s.stop` directly only to bypass `sudo` `checkPeer` while running real `validateConfig`, `cri.New`, and gVisor GPU execution.
- `internal/warden/warden_integration_linux_test.go:433 TestStopReportsWhetherTheJobStartedInGVisor` — validly verifies `JobStarted == false` while `main` waits on a service in gVisor.
- `internal/warden/workspace_vm_test.go:96 TestCopyInWorkspace` — verifies modes, setgid stripping, file contents, symlink non-following, and staging removal.
- `job/compose/fields_test.go:116 TestWarnedFields` — `tmpfs` `/tmp` warning substrings distinguish the three semantic outcomes of `tmpfsReason`.
- `job/compose/fields_test.go:360 TestRefusedFields` (`"a refusal still returns the warnings"`) — verifies `res.Warnings` and `res.Files` survive `*RefusalError`.
- `job/compose/invariants_test.go:107 TestLoadRefusesWhatValidateWould` (`"absent optional healthy dependency"`) — guards `checkJob`'s reliance on `compose-go` rejecting undefined optional dependencies under `WithProfiles("*")`.
- `job/compose/invariants_test.go:152 TestLoadLeavesFlagFieldsToValidate` — directly tests the `if svc.Name == jobName { continue }` bypass in `checkJob`.
- `job/compose/load_test.go:236 TestMissingService` — asserts `ServiceNotFoundError` struct fields (`Service`, `Files`) read by `cmd/allmyram/run.go:448-458`.
- `job/compose/load_test.go:346 TestRefusalErrorListsEveryProblem` — `cmd/allmyram/run.go:383,460` splits `RefusalError.Error()` on `\n`, making multi-line formatting a real contract.
- `job/compose/load_test.go:449 TestComposeFileEnv` (`"COMPOSE_FILE set but empty"`) — guards `checkReferences`'s `files[0]` assumption against `compose-go` upgrades.
- `job/compose/load_test.go:471 TestComposeGoWarnings` — exercises real global logrus `captureLogs`/`warningHook` behavior.
- `job/compose/load_test.go:536 TestMissingOptionalEnvFileInSymlinkedCheckout` — catches removing the `fs.ErrNotExist` skip in `checkEnvFiles` (`load.go:333-335`).
- `job/compose/load_test.go:644 TestComposeFileInDotEnvIgnored` — fails if `cli.WithDotEnv` is accidentally added to `composeFiles`.
- `job/compose/load_test.go:753 TestLabelFileNotRead` — catches removing `cli.WithoutLabelsResolution` (`load.go:305`).
- `job/compose/pads_test.go:178 TestPads` (`"transpire"`) — uniquely verifies `res.Job.Pads` and `res.Warnings` on `testdata/transpire`.
- `job/job_test.go:15 TestValidateRejects` — mutates one field per case on a pre-validated `Job` across fields not covered elsewhere.
- `job/job_test.go:69 TestContentHashStableAndSensitive` — verifies determinism and catches omitting `snapshotSHA`, `Command`, or `Limits.MemoryBytes`.
- `job/job_test.go:102 TestJSONRoundTripWithDurationString` — uniquely tests `TimeLimit` encoding, decoding, and invalid-duration error handling.
- `job/job_test.go:125 TestGPURoundTrip`, `141 TestNoGPUOmittedFromWireAndHash` — uniquely test `GPU: true` unmarshaling, `omitempty`, and `ContentHash` sensitivity.
- `job/job_test.go:238 TestPadsSurviveJSON` — uniquely tests `Pads` JSON round-trip, `omitempty`, and `ContentHash` sensitivity.
- `job/job_test.go:439 TestValidHostname` — covers syntax edge cases (`-a`, `a..b`, 64-byte label, 254-byte name, `é`, `1.2.3.4`) called directly by `job/compose`.
- `job/job_test.go:544 TestJSONRoundTripNilSlicePointer` — catches deleting `explicitArgv` (`job.go:485`), protecting exported Go API callers from `null`-vs-`[]` wire corruption.
