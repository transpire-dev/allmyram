---
search:
  exclude: true
---

# Preview Forward Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A detached job that serves can be opened in a laptop browser through `allmyram forward`, and stops when nothing has used a forward for its idle length.

**Architecture:** `run --serve PORT` records the ports and idle length with the run. `allmyram forward` listens on laptop loopback and opens one runner session per connection (`forward RUN PORT`), whose bytes the runner relays to the warden's new `Dial` operation, which connects to the run's pod. The runner's watch loop ends a serving run with reason `Idle` when its last-used time is older than the idle length.

**Tech Stack:** Go (stdlib `net`, `golang.org/x/crypto/ssh` as already used), systemd unit settings, the repo's `just` recipes. No new dependency.

**Spec:** `docs/superpowers/specs/2026-12-29-preview-forward-design.md`. Kata issue 74yb.

## Global Constraints

- A run without `--serve` behaves exactly as before: no idle clock, no forward.
- `--serve PORT`: repeatable, TCP, 1 to 65535, at most 8, no duplicates. `--idle DURATION`: default `30m`, minimum `1m`, only with `--serve`.
- `--serve` with `--target macos` is refused.
- Forward is allowed only when the session's client key owns the run (`ownsRun`, `internal/runner/commands.go`), the port was declared, and the run has not ended.
- The warden dials only the pod address it reads from CRI for the named run. It never takes an address from the runner.
- The warden's unit may connect only to pod addresses `10.78.0.10` to `10.78.0.255`, never to `10.78.0.1` (the bridge and the proxy) or anywhere else. A host that cannot enforce that serves no previews and says so.
- `forward` listens on `127.0.0.1` only.
- New run reason `Idle`; detail `nothing used a forward for <idle>`; client exit code `122`. An `Idle` run does not publish pads.
- Logs carry run ID, port and client key ID, never a tailcat address.
- Timestamps are recorded at full precision in UTC.
- Commit subjects are `subsystem: imperative summary`; end each with `Assisted-by: claude-code`. Push `wip/preview-forward` after each commit. Check `roborev job list --open` after each commit and answer findings.
- Linux-only packages (`internal/warden`) are tested with `just test-linux-unit HOST PKG` (see `just --list` for the exact recipe name) and integration tests with `just test-linux HOST PKG USER`.

## Review Focus

1. A server that listens on `127.0.0.1` only: `forward` must say so and keep waiting, never hang silently (Task 7).
2. A browser's burst of parallel connections while the run is still setting up: each must fail fast and count as use, without piling up warden connections (Task 4).
3. The laptop sleeps with a forward attached: the forward reconnects when it wakes, or exits saying the run ended `Idle`; it never serves a dead port silently (Task 7).
4. A client retries a `--serve` submit with the same idempotency key but different ports: it must not silently get the old run's ports (Task 3).
5. A runner upgraded while its warden unit is still the old one (no `AF_INET`): a `--serve` submit is refused with a reason naming the runner, and batch jobs still run (Tasks 1 and 3).

---

### Task 1: Prove the warden's address allow-list on each kind of host

This gates Task 2's unit change. It needs root on the hosts; ask Gavin to run the sudo steps if the session cannot.

**Files:**
- Create: `spike/41-warden-address-allow/run.sh`
- Create: `docs/experiments/41-warden-address-allow.md`
- Modify: `docs/experiments/index.md`, `zensical.toml` (nav entry after experiment 40)

- [ ] **Step 1: Read `man systemd.resource-control` on smaug and on onyx** for `IPAddressAllow=` and `IPAddressDeny=`: confirm which wins when both match, and what the unit needs (cgroup v2, BPF). Record the systemd version of each host and of the Mac VM image.

- [ ] **Step 2: Write `spike/41-warden-address-allow/run.sh`.** It takes no arguments, must run as root, and runs three probes in a transient unit made by `systemd-run --wait --pipe` with `RestrictAddressFamilies=AF_UNIX AF_NETLINK AF_INET`, `IPAddressDeny=any` and `IPAddressAllow=` set to the pod CIDRs (`10.78.0.10/31 10.78.0.12/30 10.78.0.16/28 10.78.0.32/27 10.78.0.64/26 10.78.0.128/25`):
  - connect to `10.78.0.1:3128` (the proxy): expected to fail;
  - connect to the host's default gateway on port 53 or 80: expected to fail;
  - connect to a pod: start one with `allmyram run --runner NAME --detach --image python:3.13-slim -- python3 -m http.server 8000 --bind 0.0.0.0` (NAME being the runner on the host or VM under test; run it from a Git checkout on a named branch, and add `--no-compose` so the checkout's Compose files are ignored) from another shell, pass its address as `POD_IP`: expected to succeed.
  Each denied target is first shown reachable from an unrestricted shell on the same host (for the gateway, pick a port that answers there; if none does, use the host's own LAN address and a listener the script starts). A denied probe passes only if it fails with a denial (`EPERM` or `EACCES`); a refusal or a timeout is `INCONCLUSIVE`, not a pass. It prints one line per probe (`ok`, `WRONG` or `INCONCLUSIVE`, with the errno) and exits 1 unless all are `ok`. `--help` says when to use it.

- [ ] **Step 3: Run it on onyx (Bazzite), on smaug, and inside the Mac runner's VM.** smaug's login shell is fish: send the script as a file, not as inline bash.

- [ ] **Step 4: Write `docs/experiments/41-warden-address-allow.md`** in the form of experiment 40: result first, set-up, raw results per host, what it changes. Record the exact errno each host gives for a denied connect: Task 2's confinement check accepts only those. If any host fails or is inconclusive, stop and bring the result to Gavin before Task 2.

- [ ] **Step 5: `just docs-build`, commit** (`docs: record experiment 41, the warden's address allow-list`).

---

### Task 2: The warden's `Dial`

**Files:**
- Modify: `internal/warden/protocol.go`, `internal/warden/server.go`
- Create: `internal/warden/dial.go`, `internal/warden/dial_test.go`
- Modify: `internal/warden/warden_integration_linux_test.go`
- Modify: `deploy/linux/allmyram-warden.service`, then regenerate `internal/hostrender/testdata/` and the VM image pin (`internal/vmimage`; follow `docs/development/how-to/build-the-mac-vm-image.md` for the rebuild)

**Interfaces:**
- Produces:
  - `type DialRequest struct { RunID string; Port int }`; `type DialResponse struct { Error string; Detail string }`
  - `type DialCheckRequest struct{}`; `type DialCheckResponse struct { Error string; Detail string }`
  - `request.Dial *DialRequest`, `request.DialCheck *DialCheckRequest` (and both counted in `count()`)
  - `func (c Client) Dial(ctx context.Context, runID string, port int) (net.Conn, error)`: on success the returned connection is the stream to the pod; a refusal is a `*warden.Error` with `Detail`.
  - `func (c Client) DialCheck(ctx context.Context) error`
  - Details, exact text: `NothingListeningDetail = "nothing is listening on port %d; a server must listen on 0.0.0.0, not 127.0.0.1"` (for connection refused), `SandboxGoneDetail` (existing) when the run has no pod, `DialUnconfinedDetail = "this runner cannot confine the warden's connections, so it serves no previews"`.

- [ ] **Step 1: Write failing unit tests in `dial_test.go`** against a fake `criAPI` and a real TCP listener on loopback (inject the dial function and the confinement probe into `server`):
  - `TestDialRelaysBothWays`: bytes written by the client arrive at the listener and back; closing either side closes the other.
  - `TestDialRefusesBadRunID`, `TestDialRefusesPortOutOfRange` (0 and 65536).
  - `TestDialRunWithoutPod`: `*Error` with `Detail == SandboxGoneDetail`.
  - `TestDialNothingListening`: `Detail` is `NothingListeningDetail` with the port.
  - `TestDialUsesCRIAddressOnly`: the dialled address is `net.JoinHostPort(<fake PodIP>, port)`.
  - `TestDialPayloadExact`: the pod receives exactly the client's bytes, with no leading newline, both when the request line and the payload arrive in one write and when they arrive separately.
  - `TestDialDrainBound`: the client closes; the pod side stays open and silent; the handler returns within the (test-shortened) drain time. `TestDialDrainKeepsSlowResponse`: the client half-closes; the pod then sends bytes at intervals shorter than the drain time for longer than the drain time in total; the client receives all of them.
  - `TestDialEndsAtShutdown`: with an idle stream open in both directions, cancelling the server's context closes both connections and the handler returns.
  - `TestDialCheck`: table over the injected probe's result. Connect succeeded: `DialUnconfinedDetail`. `EPERM` or `EACCES`: confined, nil. `EAFNOSUPPORT`: detail `this runner's warden cannot open connections; upgrade the runner's install`. Anything else (refused, timed out): detail `this runner could not show that the warden's connections are confined, so it serves no previews`. Every `Dial` runs the same check first and fails the same way.
  - `TestOtherOperationsStillDecode`: `Status` and `Create` requests still work through the new line reader, including a request of `maxRequestBytes`.

- [ ] **Step 2: Run them; expect compile failures.**

- [ ] **Step 3: Implement.** `handle` reads one request line, bounded by `maxRequestBytes`, from a `bufio.Reader` and decodes that line; a `Dial` then relays from the same reader, so nothing before or after the delimiter is lost or added. Branch to `s.dial` before the hang-up reader goroutine starts, since that goroutine would eat the stream. `dial` validates, runs the confinement check, finds the pod with `s.runPod` and `s.cri.PodIP`, connects with a 5 s timeout, writes one `DialResponse` line, then copies both ways with half-close; once either direction has ended, the other goes on for as long as bytes keep moving and is closed after 10 s without any (`dialDrain`, an inactivity bound, not a total), so a slow response is not cut short and a pod that keeps its side open in silence cannot hold the warden's handler after the client has gone. It also closes both when the server's context is cancelled. The line bound counts the request and not its newline, so a request of exactly `maxRequestBytes` is still accepted. The confinement check runs on every `DialCheck` and `Dial`, not at warden start (the proxy it probes starts after the warden): connect to `10.78.0.1:3128` with a 1 s timeout and judge the result as `TestDialCheck` lists. Only a denial is evidence of confinement; an inconclusive result means no previews, and batch jobs are unaffected. The check is a field of `server` that tests replace; `ServerConfig` gets no switch for it. `Client.Dial` sends the request, reads the response line byte by byte up to the newline (no buffered reader, so no stream bytes are swallowed) and returns the connection.

- [ ] **Step 4: Run the unit tests on a Linux host; expect PASS.**

- [ ] **Step 5: Change `deploy/linux/allmyram-warden.service`:** `RestrictAddressFamilies=AF_UNIX AF_NETLINK AF_INET`, `IPAddressDeny=any`, and `IPAddressAllow=` with the CIDRs Task 1 proved, with a comment saying why and naming experiment 41. Regenerate the hostrender test data and the VM image pin, and rebuild the VM image as its reference page describes.

- [ ] **Step 6: Add `TestIntegrationDial` to `warden_integration_linux_test.go`:** create a run whose job is `python3 -m http.server 8000 --bind 0.0.0.0`, `Dial` it, send `GET / HTTP/1.0`, expect a `200`; `Dial` port 8001 and expect `NothingListeningDetail`. The integration helper starts its own warden in the test process, outside the service's address filter, so this test replaces the confinement check and covers the protocol only; the installed unit's filter is checked in Task 9. Run with `just test-linux onyx ./internal/warden allmyram-warden` after installing the branch build there (`~/allmyram-install` on smaug is shared with other sessions: say in the kata issue before reinstalling).

- [ ] **Step 7: Commit** (`warden: dial a run's pod for the runner`), and a second commit for the unit and image (`install: let the warden connect to pod addresses only`).

---

### Task 3: Serving runs in the runner's submit and record

**Files:**
- Modify: `internal/runner/runner.go` (`SubmitRequest`, `Backend`), `internal/runner/store.go` (`Record`), `internal/runner/lifecycle.go` (Submit), `internal/runner/commands.go` (`statusLine`), `internal/runner/native.go`, `internal/limavm/backend.go`
- Test: `internal/runner/runner_test.go`, `internal/runner/lifecycle_test.go`

**Interfaces:**
- Consumes: `warden.Client.Dial`, `warden.Client.DialCheck` (Task 2).
- Produces:
  - `type Serve struct { Ports []int; Idle time.Duration }` in `internal/runner`, with JSON names `ports` and `idle` (the idle length encoded as the job's `time_limit` is, a Go duration string, by its own `MarshalJSON`/`UnmarshalJSON`), and `func (s Serve) Validate() error`.
  - `SubmitRequest.Serve *Serve `json:"serve,omitempty"``; `Record.Serve *Serve`.
  - `Backend.Dial(ctx context.Context, runID string, port int) (net.Conn, error)` and `Backend.DialCheck(ctx context.Context) error`, implemented by the warden client, by `limavm.Backend` (through its warden client, admitting as its other calls do) and refused by the native macOS backend.
  - `statusLine.Serve *Serve `json:"serve,omitempty"`` and `statusLine.IdleStopAt *time.Time `json:"idle_stop_at,omitempty"`` (Task 5 fills the second).

- [ ] **Step 1: Failing tests:**
  - `TestServeValidate`: table of `[]`, `[0]`, `[65536]`, `[80,80]`, nine ports, idle `59s` (all refused) and `[8000]` with `30m` (accepted).
  - `TestSubmitServeRecorded`: the record and `status` carry the ports and idle.
  - `TestSubmitServeRefusedForNativeTarget`: error text `--serve is for Linux container jobs, not --target macos`.
  - `TestSubmitServeRefusedWhenBackendCannotDial`: a fake backend whose `DialCheck` fails with a `*warden.Error` makes Submit fail with its `Detail`, and no record is left running.
  - `TestSubmitSameKeyDifferentServe`: a second submit with the same idempotency key and other ports is refused as a changed submit, the way a changed job is today (read how `ContentHash` is compared and follow it).
  - `TestSubmitOldFieldRefused` already holds by `DisallowUnknownFields`; add a test that a submit JSON with `"serve"` decodes, so the wire name is pinned.

- [ ] **Step 2: Run; expect FAIL.**

- [ ] **Step 3: Implement.** The content hash of a serving run is the hash of the job hash and the `Serve` value together; a run without `Serve` keeps today's hash unchanged.

- [ ] **Step 4: Run `go test ./internal/runner/ ./internal/limavm/`; expect PASS.**

- [ ] **Step 5: Commit** (`runner: record the ports a run serves`).

---

### Task 4: The runner's `forward` command

**Files:**
- Create: `internal/runner/forward.go`, `internal/runner/forward_test.go`
- Modify: `internal/runner/commands.go` (register `"forward"`, extend the command list comment)
- Modify: `internal/sshsrv/server.go`, `internal/sshsrv/server_test.go` (a handler may choose its exit status)

**Interfaces:**
- Consumes: `Backend.Dial`, `Record.Serve`, `ownsRun`.
- Produces:
  - `type StatusError struct { Status uint32; Msg string }` in `internal/sshsrv`, implementing `error`. `runCommand` sends its `Status` when a handler's error is one (by `errors.As`), and 1 for any other error as today.
  - SSH command `forward RUN PORT`: stdin and stdout are the stream. Once the pod has accepted the connection the runner writes the line `ok\n` to stdout, and everything after that line is the pod's bytes. Nothing is written to stdout before a refusal or a not-ready answer.
  - Exit statuses of the command: `0` the stream ended; `75` not ready yet (stderr one line: `waiting for services` or the warden's `NothingListeningDetail`); `1` refused or failed, reason on stderr. Refusal texts, exact: `run RUN is not yours`, `run RUN does not serve port PORT`, `run RUN has ended`, `too many forwards to run RUN`.
  - `const maxForwardsPerRun = 64`.
  - `func (r *Runner) used(runID string, at time.Time)` and `func (r *Runner) lastUsed(runID string) time.Time` (zero when never), kept in memory beside `runCtl`; Task 5 reads them.

- [ ] **Step 1: Failing tests** with a fake backend whose `Dial` returns one end of a `net.Pipe`:
  - In `internal/sshsrv`: `TestHandlerStatusError` (a real SSH session gets exit status 75 and the message on stderr) and `TestHandlerPlainErrorStillOne`.
  - `TestForwardRelays`: the client reads `ok\n` first, then bytes both ways; exit 0 when the pod side closes.
  - `TestForwardPassesHalfClose`: the client closes its write side; a pod side that waits for EOF before replying then sees EOF, and the client receives the whole reply. (The session's stdin ending must become a write-side close on the warden connection, not the end of the stream.)
  - `TestForwardReadyBeforeAnyPodByte`: with a pod side that accepts and then waits for the client to speak, the client still gets `ok\n`.
  - `TestForwardRefusesOtherClient`, `TestForwardRefusesUndeclaredPort`, `TestForwardRefusesEndedRun`, `TestForwardRefusesRunWithoutOwner`: exit 1 with the exact text, and `Dial` was not called. `TestForwardRefusalOrder`: on an ended run, another client gets `is not yours` and the owner asking for an undeclared port gets `does not serve port`, never `has ended`.
  - `TestForwardNotReady`: a run in `WaitingForServices` exits 75 without calling `Dial`; a `Dial` refused with `NothingListeningDetail` exits 75 with that text.
  - `TestForwardCountsAsUse`: an owner's request stamps `lastUsed` even when it exits 75; bytes moving stamp it again later (fake clock); a refused request from another client does not.
  - `TestForwardBound`: the 65th concurrent forward exits 1 with `too many forwards`.
  - `TestForwardEndsWhenRunEnds`: a relayed stream closes when the run's `ctl.done` closes.
  - `TestForwardLogsNoAddress`: log lines hold run ID, port and key ID and nothing matching a tailcat address.

- [ ] **Step 2: Run; expect FAIL.**

- [ ] **Step 3: Implement.** Stamp `used` at most once a second per stream while bytes move, not per write.

- [ ] **Step 4: Run; expect PASS. Run `go test -race ./internal/runner/ -run Forward`.**

- [ ] **Step 5: Commit** (`runner: forward a client's stream to a port a run serves`).

---

### Task 5: The idle clock

**Files:**
- Modify: `internal/runner/lifecycle.go` (`monitor`, `awaitServices`, `watch`, outcomes), `internal/runner/commands.go` (status)
- Test: `internal/runner/lifecycle_test.go`

**Interfaces:**
- Consumes: `lastUsed`, `Record.Serve`.
- Produces: `outcomeIdle = outcome{state: Stopped, reason: "Idle", exitCode: -1}`, recorded with `Record.FailureDetail` set to `nothing used a forward for <idle>` (the idle length printed as given, e.g. `30m`); `statusLine.IdleStopAt`.

- [ ] **Step 1: Failing tests** (the tests' fake clock and short poll, as the time-limit tests use):
  - `TestIdleStopsServingRun`: idle `2m`, no use: the run ends `Idle` with the detail, two minutes after Submit answered.
  - `TestIdleClockStartsAtSubmit`: a run still `WaitingForServices` past its idle length ends `Idle`.
  - `TestIdleClockNotRunningDuringCreate`: a backend whose `Create` takes longer than the idle length: the run starts, and ends `Idle` one idle length after Submit answered.
  - `TestUseDefersIdle`: `used` at 90 s moves the stop to 3m30s.
  - `TestBatchRunHasNoIdleClock`: a run without `Serve` outlives any idle length.
  - `TestTimeLimitStillCeiling`: idle `1h`, time limit `5m`, constant use: ends `TimedOut`.
  - `TestIdleDoesNotPublishPads`: `publishes(Stopped, "Idle", true) == false`.
  - `TestStatusShowsIdleStop`: `idle_stop_at` is last use (or the submit time) plus idle, in UTC, and absent for a batch run and for an ended run.

- [ ] **Step 2: Run; expect FAIL.**

- [ ] **Step 3: Implement.** The idle clock starts where the time limit does: when Submit answers (`monitor`), which is the first moment the client holds a run ID and can forward. Workspace preparation and the sandbox's creation come before that answer and are not on the clock. In the `select` loops that already handle the deadline the idle stop is one more case: a timer re-armed from `lastUsed` when it fires early. Like the time limit, it cannot fire while a `Status` call to the backend is stalled; that is how `watch` works today and is recorded as its own kata issue, not changed here.

- [ ] **Step 4: Run `go test ./internal/runner/`; expect PASS.**

- [ ] **Step 5: Commit** (`runner: stop a serving run nothing has used`).

---

### Task 6: `run --serve` and exit 122 in the client

**Files:**
- Modify: `cmd/allmyram/run.go` (flags, help text, exit-code help), `internal/client/client.go` (`RunRequest`, submit, `ExitIdle`, the follower's final-reason switch), `internal/ledger` (the submit line), `cmd/allmyram/runs.go` and `internal/hoard` wherever a run's reason is turned into words
- Test: `cmd/allmyram/run_test.go`, `internal/client/client_test.go`

**Interfaces:**
- Consumes: `runner.Serve`, `SubmitRequest.Serve`.
- Produces: `RunRequest.Serve *runner.Serve`; `const ExitIdle = 122`; stderr line `allmyram: run RUN was stopped because nothing used a forward for 30m`; ledger submit field `serve` (ports and idle). `allmyram status` still prints the runner's one JSON object and nothing else; the new fields are in it.

- [ ] **Step 1: Failing tests:**
  - flag parsing: `--serve 8000 --serve 9000`, `--idle 10m`; `--idle` without `--serve` is a usage error; `--serve` with `--target macos`, `--serve abc`, nine ports are usage errors, each naming the flag.
  - `--dry-run --serve 8000` prints the job and the serve block.
  - a follower whose final line has reason `Idle` returns 122 and prints the stderr line.
  - a refused submit carrying an old runner's unknown-field error prints `runner "NAME" is too old to serve previews; upgrade it` (find the exact text an old runner returns for an unknown field by running a submit with one against the current code, and match on that).

- [ ] **Step 2: Run; expect FAIL. Step 3: Implement. Step 4: `go test ./cmd/allmyram/ ./internal/client/ ./internal/ledger/ ./internal/hoard/`; expect PASS.**

- [ ] **Step 5: Commit** (`client: declare the ports a run serves`).

---

### Task 7: `allmyram forward`

**Files:**
- Create: `cmd/allmyram/forward.go`, `cmd/allmyram/forward_test.go`, `internal/client/forward.go`, `internal/client/forward_test.go`
- Modify: `cmd/allmyram/main.go` (register the command and its help)

**Interfaces:**
- Consumes: the runner's `forward RUN PORT` command and its exit statuses (Task 4); `Client.connect`; `Client.Status`.
- Produces: `func (c *Client) Forward(ctx context.Context, runID string, port, localPort int, stdout, stderr io.Writer) int`. CLI: `allmyram forward [--config PATH] --runner NAME [--local PORT] RUN PORT`.

Behaviour the tests pin:

- Listens on `127.0.0.1:<local>`; `--local 0` or absent picks a free port; a taken `--local` port is exit 1 naming it.
- Holds one SSH connection to the runner and opens one session per accepted connection; when the connection is lost it reconnects with the client's existing retry rules, and connections accepted meanwhile wait up to 10 s, then close.
- Before printing, probes with a forward of its own every 2 s until one answers `ok\n`, then closes the probe. While waiting it prints the runner's reason on stderr when the reason changes, prefixed `allmyram forward: `. Each probe is a use, which keeps the run alive through set-up.
- Prints `http://localhost:PORT` alone on stdout, once.
- A session that ends 75 after the URL was printed just closes that local connection.
- A status-1 answer before the URL: if the runner's text is `run RUN has ended`, ask `status`, report how it ended and exit with its code, as below. Any other text is a refusal (not the owner, port not declared): print it and exit 1. The runner checks ownership, then the port, then whether the run has ended, so a refusal is never reported as the job's exit code.
- Once the URL is printed (and not before: until then the first probe's answer decides, as above), every 5 s and whenever a session fails, asks `status`; when the run has ended, prints how (`allmyram forward: run RUN ended: Idle (nothing used a forward for 30m)`), closes the listener and exits with the code `attach` would give (122, 124, 130, the job's own, and so on).
- Ctrl-C or SIGTERM: closes the listener and exits 0 without cancelling the run.

- [ ] **Step 1: Failing tests** in `internal/client/forward_test.go`, against the in-process runner the client tests already use, with a fake backend that serves a fixed HTTP response: `TestForwardFetchesPage`, `TestForwardWaitsForPort` (backend refuses with not-ready three times, then accepts; stderr shows the reason once; URL printed after), `TestForwardRefusedPort` (exit 1), `TestForwardRefusalBeforePolling` (an undeclared port on an ended run, with the first probe's answer held past a poll tick: no status poll has started, stdout is empty, the refusal is printed, exit 1), `TestForwardPassesHalfClose` (a local client half-closes; a backend that waits for EOF before replying; the client gets the whole reply), `TestForwardToRunAlreadyEndedIdle` (the run ended before the first probe: exit 122 and the line, no URL), `TestForwardExitsWhenRunEndsIdle` (exit 122 and the line), `TestForwardReadyWithSilentServer` (a server that accepts and waits for the client to speak: the URL is still printed), `TestForwardLocalPortTaken`, `TestForwardInterruptLeavesRun`, `TestForwardReconnects` (drop the SSH connection; the next local connection still gets the page), `TestForwardLoopbackOnly` (the listener's address is `127.0.0.1`).

- [ ] **Step 2: Run; expect FAIL. Step 3: Implement. Step 4: `go test -race ./internal/client/ -run Forward` and `go test ./cmd/allmyram/`; expect PASS.**

- [ ] **Step 5: Commit** (`client: add forward, a laptop port to a serving run`).

---

### Task 8: Living docs and the skill

Invoke the `writing-docs` skill first.

**Files:**
- Modify: `docs/reference/cli.md` (`--serve`, `--idle`, the `forward` command, exit code 122, the `status` fields, `Idle` in the ledger's reasons), `docs/reference/compose.md` (the `ports` row: still ignored; see `--serve`), `docs/reference/linux-runner.md` and `docs/reference/mac-runner.md` (the warden's unit may connect to pod addresses only; the confinement check), `docs/how-to/run-a-job.md` (a section "Show a web app running on a runner"), `docs/explanation/how-allmyram-runs.md` (how a forward reaches a pod, and the diagram if one shows the warden's operations), `docs/explanation/principles.md` (the "services have a lease" line: a serving run has an idle clock), `skills/using-allmyram/` (when to use a preview, that the server must listen on `0.0.0.0`, that a preview starts from pads a batch job published, and to cancel it when done)

- [ ] **Step 1: Write the changes. Step 2: `just docs-build` and `just test-scripts` (if the skill is checked there); expect clean.**
- [ ] **Step 3: Commit** (`docs: describe previews and forward`).

---

### Task 9: Acceptance on real runners

**Files:**
- Create: `docs/acceptance/preview-forward.md` (with the archive front matter), list it in `docs/superpowers/index.md`

- [ ] **Step 1:** `just check` locally; fix anything it finds.
- [ ] **Step 2:** Install the branch build on onyx and on the Mac runner (Ansible playbooks under `development-ansible/`; no hand-run ssh plumbing). Confirm the warden's unit on each has the new settings (`systemctl show allmyram-warden -p IPAddressAllow -p IPAddressDeny -p RestrictAddressFamilies`), and with the unit's settings temporarily removed in a drop-in on onyx, that a `--serve` submit is refused with the unconfined detail while a batch job still runs; then restore the unit.
- [ ] **Step 3:** Run the spec's acceptance list on each and record commands and output: a detached `--serve 8000` run serving a page; `forward` prints a URL; `curl` gets the page; a second client key is refused; an undeclared port is refused; `--idle 2m` with no traffic ends `Idle` and `forward` exits 122 saying so; a batch job left alone longer is untouched; a server bound to `127.0.0.1` gets the "nothing is listening" line.
- [ ] **Step 4:** Measure, three times, the time from submit to a served page for the Frappe Books bench on warm pads (needs a serve script in `transpire-dev/frappe-books`; that is a change in that repo, to agree with Gavin first). Record it in the acceptance page and as a comment on kata issue axxm.
- [ ] **Step 5:** `just docs-build`, commit (`docs: record the preview forward acceptance run`), push, update kata 74yb, and run `just drop-merged-plans` only after the branch merges.
