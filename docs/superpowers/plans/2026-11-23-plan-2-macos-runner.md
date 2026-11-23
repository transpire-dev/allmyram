# Plan 2: macOS Runner Backend — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Run the same batch job Plan 1 ran on smaug (Transpire's `meristem` unit tests) on an Apple Silicon Mac. Each job is its own `apple/container` VM with forced egress, VM-sized limits, streamed output and the real exit code. Root is used once, at install.

**Architecture:** On a Mac the runner has no warden. `apple/container`'s services run as the user, so the runner drives the `container` CLI itself through a new `internal/macvm` backend that implements the existing `runner.Backend` interface. Each run gets its own `--internal` network with a /24 taken from a reserved pool, and one VM named after the run ID. That VM is started with an attached `container start --attach`; its stdout and stderr are written to a CRI-format log file, so `attach` and reattach reuse `crilog` unchanged. A `pf` anchor installed once redirects each job network's `<gateway>:3128` to one proxy listener on `127.0.0.1:3128` and drops everything else that job networks send to the Mac.

**Tech Stack:** Go 1.27; `apple/container` 1.7.1 (`container` CLI) on macOS 27.2.1, Apple Silicon; `pf` (anchor `com.apple/allmyram`); launchd.

**Spec:** `docs/superpowers/specs/2026-11-22-allmyram-design.md` ("Running a job on macOS", "Networking", "Install"). Evidence: `docs/experiments.md` #9–#12, #14, and #16, which Task 1 adds. Issue: kata `zqg5`.

## Decisions taken while planning (2026-11-23)

Probes on Gavin's MacBook with `container` 1.7.1 (scratch containers, since removed):

- `container logs` merges stdout and stderr into one `stdio.log`. `container inspect` and `container list` report no exit code for a stopped container. An attached `container start --attach` keeps stdout and stderr on its own two streams and exits with the job's exit code (3 for `exit 3`, 137 when stopped).
- If the attached CLI is killed, the VM keeps running. Stopping by name after a runner restart is required, as on Linux.
- `--no-dns` leaves the VM without `/etc/resolv.conf`; a lookup fails in under a second (#12's 2.5–5 s stall is gone).
- `container network create --internal --subnet 192.168.140.0/24` is honoured. The network's host address (`.1` on a `bridgeNNN` interface) exists only while a VM on it is running. Nothing can listen on it before the job's VM boots.
- Every network also gets an IPv6 ULA prefix, and the bridge has an `fe80::` address. The spike's `pf` anchor (#14) blocked IPv4 only.
- `container stop`/`delete` of a missing container, and `network delete` of a missing network, exit 1 with `notFound` / `failed to delete one or more networks`.
- Apple's `/etc/pf.conf` has `rdr-anchor "com.apple/*"`, so redirects can live in our anchor.

Gavin's rulings:

- **Proxy race: one proxy listener on loopback, reached through `pf` `rdr`.** Task 1 checks that `rdr` to loopback works on macOS. If it doesn't, stop and re-plan: the fallback is a wait shim in each VM.
- **Mac runners refuse jobs with services** until the job-spec design (kata `sqg7`) says how a job's limits are split between VMs.

Out of scope here and recorded on kata `qzng` (Plan 3, capacity): admission with ~300 MB host overhead per VM (#9), and background priority for VM processes.

## Global Constraints

- Nothing allmyram ships runs as root after the one-time install. On macOS, root is used for Apple's installer and allmyram's `pf` anchor, and for the LaunchDaemon that reloads that anchor at boot (the counterpart of Linux's `allmyram-egress.service`).
- Job pool: `192.168.128.0/18` (64 /24 job networks). Network `n` is `192.168.(128+n).0/24`, gateway `.1`. The runner creates job networks only inside the pool, with an explicit `--subnet`, and never uses `apple/container`'s default network.
- Names: container `<runID>`; network `allmyram-<runID>`; both labelled `allmyram.run-id=<runID>`.
- Proxy: one listener on `127.0.0.1:3128` (`proxy_listen` default on macOS). It accepts clients only from the job pool. A job's env has `HTTP_PROXY` = `HTTPS_PROXY` = `http://<its gateway>:3128` and `NO_PROXY` = `localhost,127.0.0.1,::1`.
- Every VM: `--platform linux/arm64`, `--no-dns`, `--network allmyram-<runID>`, `--memory <MiB>M` (the job's `MemoryBytes` rounded up to whole MiB), `--cpus <ceil(CPUMillis/1000)>`, exactly one `--volume <StagingRoot>/<runID>:/workspace`, `--entrypoint <Command[0]>`, args `Command[1:]` (CRI's `Command` also replaces the image's entrypoint). Never `--cap-add`, `--publish`, `--publish-socket`, `--ssh`, `--virtualization`, `--rosetta`, `--kernel`, `--init-image`, `--tty`, `--interactive`, or another mount.
- `Limits.Pids` is accepted and not applied on macOS: each VM has its own kernel and process table (spec).
- Images come only from the owner's registry allowlist, checked by the runner before `container create`. On a Mac the runner is the trusted party, since `apple/container` pulls as the runner's user.
- Run IDs, the run store, time limits, idempotency, reconcile and the client are Plan 1's, unchanged.

## Review Focus

1. **The attached CLI exits but the VM hasn't stopped** (the CLI crashed, or `container`'s API server restarted): it must not be reported as the job's exit code. The backend checks `container inspect` and reports `unknown` (the runner then records `Stopped`/`Error`). Test in Task 6.
2. **A runner restart mid-job:** the VM survives its CLI, so Reconcile's `Stop` must remove the VM and the network by name, with no process record. Test in Task 6.
3. **A job that looks a name up before using the proxy** (pip, uv): it must fail in under a second, never stall. Test in Task 6.
4. **The pool is full** (64 concurrent jobs, or networks leaked by a crash): `Create` fails with a clear message rather than using a subnet outside the pool. Test in Task 4; leaked `allmyram-r-*` networks are removed by Reconcile through `Stop`.
5. **A job writes files the runner can't delete** (root inside the VM, through the virtiofs workspace): the staged workspace must still be removed after the run. Test in Task 6.

---

### Task 1: Experiment 16: `pf` redirect, IPv6, and OOM on a Mac

No Go code. This settles the three things the plan builds on, on Gavin's MacBook. It is the plan's first gate.

**Files:**
- Create: `spike/macos_pf_rdr.sh` (`on`/`off`, as `spike/macos_pf_anchor.sh`), `spike/macos_rdr_check.py`
- Modify: `docs/experiments.md` (new section `## 16. Proxy redirect and IPv6 (macOS)`, after #14, in #14's form: predictions before results)

- [ ] **Step 1: Write the predictions** in `docs/experiments.md` before running anything:
  - (a) With `rdr pass proto tcp from 192.168.128.0/18 to <allmyram_gateways> port 3128 -> 127.0.0.1 port 3128`, a VM on an internal network reaches a proxy listening only on `127.0.0.1:3128`, and the proxy sees the VM's own address as the client.
  - (b) With #14's IPv4-only anchor, a VM reaches a listener on the Mac at the bridge's `fe80::` address (the gap). Adding `block drop in quick inet6 from any to any` on the job bridges closes it. The interface-matching form is to be found: try the `bridge` interface group first, then the per-interface names.
  - (c) A VM killed by its memory limit (#10's 512 MiB writer under `--memory 256M`) leaves an OOM line in `container logs --boot`.
- [ ] **Step 2: Write `spike/macos_pf_rdr.sh`** with the anchor: a table `<allmyram_gateways>` of all 64 gateways, the `rdr` rule above, `pass in quick proto tcp from 192.168.128.0/18 to 127.0.0.1 port 3128`, the IPv6 block, and `block drop in quick from 192.168.128.0/18 to any`. Write `spike/macos_rdr_check.py`: it creates an internal network in the pool, runs `spike/egress_proxy.py --listen 127.0.0.1:3128` and a canary TCP listener on `[::]:<port>`, then runs a probe VM that (1) fetches `https://example.com` through `http://<gateway>:3128`, (2) connects directly to the canary at the gateway's IPv4 and at the Mac's `fe80::` address on the bridge, found from inside the VM with `ping -6 -c 2 ff02::1%eth0` and `ip -6 neigh show dev eth0`, and (3) connects directly to `1.1.1.1:443`. It prints one JSON line per check, plus the proxy log's client addresses.
- [ ] **Step 3: Gavin runs** `sudo bash spike/macos_pf_rdr.sh on`, then `python3 spike/macos_rdr_check.py`, then `sudo bash spike/macos_pf_rdr.sh off`. Record raw results for (a) and (b). Run (c) with `spike/macos_memory_limit.py` plus `container logs --boot` and record the exact OOM line.
- [ ] **Step 4: Write "What we learned / What it changes"** with: the anchor text that worked (Task 9 installs it verbatim, generated over the pool); the IPv6 discovery commands that worked (Task 8's probe uses them); and whether (c) held, which decides Task 6 Step 3's OOM rule.
- [ ] **Gate:** if (a) fails (`rdr` to loopback doesn't reach the proxy, or the proxy sees `127.0.0.1` as the client), stop. Report to Gavin and comment on `zqg5`; the wait-shim design replaces Tasks 6–8. If (b)'s gap is real and no rule closes it, stop likewise.
- [ ] **Step 5: Commit** `docs: record experiment 16, proxy redirect and IPv6 on macOS`.

### Task 2: Registry allowlist as its own package

**Files:**
- Create: `internal/registry/registry.go`, `internal/registry/registry_test.go`
- Modify: `internal/warden/server.go:740-776` (delete `DefaultRegistries`, `checkRegistry`, `imageRegistry`, `normaliseRegistry`; call the package), `internal/warden/server_test.go` (`TestImageRegistry` moves to the new package), plus any other users of `warden.DefaultRegistries` (`grep -rn DefaultRegistries`).

**Interfaces:**
- Produces:
  - `var Default = []string{"docker.io", "ghcr.io", "gcr.io", "quay.io", "registry.k8s.io"}`
  - `func Of(ref string) string` (today's `imageRegistry`)
  - `func Normalise(r string) string`
  - `type Allowlist map[string]bool`; `func NewAllowlist(regs []string) (Allowlist, error)` (the warden's current config validation: no empty entry, no path)
  - `func (a Allowlist) Check(ref string) error` (message: `image %q: registry %q is not in this runner's registries list`)

- [ ] **Step 1: Move the tests** `TestImageRegistry` (renamed `TestOf`) and the registry-entry cases from `server_test.go` into `registry_test.go`, written against the new names. Add `TestCheck`: `NewAllowlist(Default)` accepts `python:3.13-alpine` and `ghcr.io/astral-sh/uv:0.12.0`, and refuses `evil.example/x:1` with an error naming `evil.example`.
- [ ] **Step 2: Run:** `go test ./internal/registry/` → FAIL (undefined).
- [ ] **Step 3: Implement** by moving the code; the warden builds its allowlist with `registry.NewAllowlist` and checks with `Check`, keeping its own `warden: ` prefix on errors.
- [ ] **Step 4: Run:** `just test` and `just vet` → PASS, no output from vet.
- [ ] **Step 5: Commit** `registry: share the image registry allowlist`.

### Task 3: Write CRI-format logs

**Files:**
- Create: `internal/crilog/writer.go`, `internal/crilog/writer_test.go`

**Interfaces:**
- Produces:
  - `type Log struct` (unexported fields: a mutex and an `io.Writer`); `func NewLog(w io.Writer, now func() time.Time) *Log`
  - `func (l *Log) Stream(name string) io.Writer` (`name` is `"stdout"` or `"stderr"`; each `Write` emits whole CRI lines under the mutex)
  - `const MaxLineContent = 16 << 10`

Each `Write(p)` emits `<RFC3339Nano UTC> <stream> F <line>\n` for every newline-terminated line in `p` (content without the newline). The bytes after the last newline go out as `P` lines. Content longer than `MaxLineContent` is split into `P` lines first. That keeps lines within `ReadFrames`' 64 KiB limit, and nothing is buffered across writes, so output appears as soon as the job writes it.

- [ ] **Step 1: Write the failing tests.** Each one writes with `Log` and reads back with Plan 1's `ReadFrames`:
  - `TestLogRoundTrip`: stdout writes `"a\nb"` then `"c\n"`, stderr writes `"e\n"` → stdout bytes `"a\nbc\n"`, stderr `"e\n"`.
  - `TestLogNoTrailingNewline`: stdout writes `"nonl"` only → stdout bytes exactly `"nonl"`.
  - `TestLogLongLine`: one 200 KiB line with no newline in it, then `"\n"` → read back byte-for-byte; every file line is ≤ `MaxLineContent` + 64 bytes.
  - `TestLogConcurrentStreams`: 2 goroutines × 1000 writes of distinct lines; every file line parses with `ParseCRILine`, and each stream reads back in its own order.
- [ ] **Step 2: Run:** `go test ./internal/crilog/` → FAIL. **Step 3: Implement.** **Step 4: Run:** PASS.
- [ ] **Step 5: Commit** `crilog: write CRI-format logs from a job's output streams`.

### Task 4: VM arguments and the job-network pool

**Files:**
- Create: `internal/macvm/args.go`, `internal/macvm/pool.go`, `internal/macvm/args_test.go`, `internal/macvm/pool_test.go`

**Interfaces:**
- Consumes: `job.Job`, `registry.Allowlist`
- Produces:
  - `const ProxyPort = 3128`; `const LabelRunID = "allmyram.run-id"`; `var DefaultPool = netip.MustParsePrefix("192.168.128.0/18")`
  - `func ContainerName(runID string) string` (= runID); `func NetworkName(runID string) string` (= `"allmyram-" + runID`)
  - `type Network struct { Name string; Subnet netip.Prefix }`
  - `func ParseNetworks(listJSON []byte) ([]Network, error)` (reads `container network list --format json`: `id`, `status.ipv4Subnet`)
  - `func FreeSubnet(pool netip.Prefix, existing []Network) (netip.Prefix, error)` (the lowest /24 in `pool` that overlaps no existing subnet; error `no free job network in <pool>: <n> in use` when full)
  - `func Gateway(subnet netip.Prefix) netip.Addr` (`.1`)
  - `func CreateArgs(runID string, j job.Job, gateway netip.Addr, workspace string, allowed registry.Allowlist) ([]string, error)` (the `container create …` argument list, starting `"create"`)

- [ ] **Step 1: Write the failing tests**
  - `TestCreateArgsConfined`: for a valid job, the args contain exactly the Global Constraints' flags and values: `--name <runID>`, `--label allmyram.run-id=<runID>`, `--platform linux/arm64`, `--no-dns`, `--network allmyram-<runID>`, one `--volume <workspace>:/workspace`, `--workdir /workspace/<WorkingDir>`, `--entrypoint <Command[0]>`, then the image, then `Command[1:]`. None of the forbidden flags in Global Constraints appear.
  - `TestCreateArgsLimits`: `MemoryBytes` 256 MiB → `--memory 256M`; 256 MiB + 1 byte → `--memory 257M`; `CPUMillis` 500 → `--cpus 1`; 1500 → `--cpus 2`; 4000 → `--cpus 4`.
  - `TestCreateArgsEnv`: `--env HTTP_PROXY=http://192.168.130.1:3128`, `--env HTTPS_PROXY=` the same, and `--env NO_PROXY=localhost,127.0.0.1,::1`; job env passes through as `--env K=V`, sorted by key.
  - `TestCreateArgsRefuses`: a job with a service fails with `jobs with services are not supported on macOS runners yet`; an image from an unlisted registry fails with the registry error; an invalid job fails with `Validate`'s error; a workspace path containing `:` or `,` is refused (it would be misparsed by `--volume`).
  - `TestFreeSubnet`: empty → `192.168.128.0/24`; with `.128` and `.129` used (#14's leftover spike networks) → `192.168.130.0/24`; a used `192.168.0.0/16` (the default network can't overlap, but a user network could) → error; all 64 used → the "no free job network" error.
  - `TestParseNetworks`: the JSON shape recorded in this plan's decisions section (`id`, `status.ipv4Subnet`) parses; a network with no IPv4 subnet is skipped.
- [ ] **Step 2: Run:** `go test ./internal/macvm/` → FAIL. **Step 3: Implement.** **Step 4: Run:** PASS.
- [ ] **Step 5: Commit** `macvm: build confined VM arguments and pick job networks from a pool`.

### Task 5: Proxy accepts clients only from the job networks

**Files:**
- Modify: `internal/egress/proxy.go` (`Proxy` gains a field), `internal/egress/proxy_test.go`

**Interfaces:**
- Produces: `Proxy.Clients netip.Prefix` (zero value: any client, Linux's behaviour; on macOS set to the pool, because the listener is on loopback, where any process on the Mac can reach it).

- [ ] **Step 1: Write the failing test** `TestClientOutsidePrefixRefused`: a `Proxy` with `Clients: netip.MustParsePrefix("192.168.128.0/18")` listening on `127.0.0.1:0`. A CONNECT from `127.0.0.1` gets `403`, and its log line has `decision` `deny` and `rule` `client-not-in-pool`. `Dial` is never called. Make the accept-side client address injectable for the test (an unexported `clientAddr func(net.Conn) netip.Addr` defaulting to the remote address) to cover a client that is in the prefix.
- [ ] **Step 2: Run:** FAIL. **Step 3: Implement** (the check comes before reading the request line's target, and the cheapest refusal happens before any lookup). **Step 4: Run:** `go test ./internal/egress/` PASS.
- [ ] **Step 5: Commit** `egress: let the proxy accept only clients in the job networks`.

### Task 6: The `apple/container` backend

**Files:**
- Create: `internal/macvm/backend.go`, `internal/macvm/backend_integration_darwin_test.go` (`//go:build integration && darwin`)
- Modify: `justfile` (recipe `test-mac PKG`: `go test -tags integration -v {{PKG}}`, commented "Run PKG's integration tests on this Mac against the real apple/container. Use for macvm changes.")

**Interfaces:**
- Consumes: `CreateArgs`, `FreeSubnet`, `ParseNetworks`, `Gateway`, `crilog.NewLog`, `registry.Allowlist`, `warden.CreateRequest/CreateResponse/StatusResponse` and the `warden.State*` constants
- Produces:
  - `type Config struct { Container string /* path of the container CLI; default "container" */; StagingRoot, LogRoot string; Pool netip.Prefix; Registries registry.Allowlist; StopTimeout time.Duration /* default 10s */ }`
  - `func New(cfg Config) *Backend`; `Backend` satisfies `runner.Backend` and `selfcheck.Backend` (assert both in the test file)
  - `Create(ctx, warden.CreateRequest) (warden.CreateResponse, error)`: under a mutex, `network list` → `FreeSubnet` → `network create --internal --subnet <s> --label allmyram.run-id=<id> allmyram-<id>`; check `network inspect` reports exactly that subnet and it lies in the pool, or fail without starting; `CreateArgs` → `container create`; open `<LogRoot>/<runID>/main.log` (`0600`); start `container start --attach <id>` with stdout/stderr into `Log.Stream`; read the VM's IPv4 address from `container inspect` once it is running (the field is not yet known: a stopped container shows `status.networks: []`, so inspect a running one first and pin the key in `TestProxyEnvAndWorkspace`, which also checks `PodIP` lies in the run's /24), polling every 100 ms for at most 30 s; return it as `PodIP`. `CreateResponse.Detail` carries `CreateArgs`'s refusal text.
  - `Status(ctx, runID)`: `running` while the attached CLI lives; when it has exited, `exited` with its exit code if `container inspect` says `stopped`; otherwise `unknown`. Before any exit, `unknown` for a run ID it never started (after a restart). `LogPath` = the run's `main.log`; `MemoryPeak` 0.
  - `Stop(ctx, runID)`: `container stop -t <StopTimeout> <id>`, `container delete --force <id>`, `container network delete allmyram-<id>`, then wait for the attached CLI (if any) and forget the run. `notFound` and `failed to delete one or more networks` for a missing object count as done. Safe to repeat and to call for run IDs it never saw.

- [ ] **Step 1: Write the failing integration tests** (real `container`, `alpine:3.20` and `python:3.13-alpine`; each test stops its runs in `t.Cleanup`):
  - `TestExitCodeAndStreams`: `sh -c 'echo out1; echo err1 >&2; printf nonl; exit 3'` → status reaches `exited`, exit 3; `ReadFrames` over `LogPath` gives stdout `"out1\nnonl"` and stderr `"err1\n"`.
  - `TestMemoryLimit`: #10's writer, 512 MiB under a 256 MiB limit → exit 137; the 128 MiB control → exit 0. Reason per Task 1 (c).
  - `TestNoDNSStall`: `sh -c 'time nslookup example.com'` exits within 2 s of start.
  - `TestProxyEnvAndWorkspace`: with a staged workspace holding `f.txt`, the job prints `$HTTPS_PROXY` (= `http://<gateway>:3128` of its pool /24) and `/workspace/f.txt`'s content.
  - `TestStopRemovesVMAndNetwork`: after `Stop` on a `sleep 300` job, neither `container list --all` nor `container network list` names the run.
  - `TestStopAfterRestart`: start `sleep 300` with one `Backend`, kill its attached CLI (`Process.Kill`) to simulate a runner death, then `Stop` the run ID with a fresh `Backend` → VM and network gone.
  - `TestCLIDiedIsNotExit`: kill the attached CLI of a running `sleep 300` → `Status` is `unknown`, never `exited`.
  - `TestWorkspaceRemovableAfterRootWrites`: the job (root in the VM) creates `/workspace/d/f` with mode `0400` and chmods `d` to `0500`; after `Stop`, the runner's `makeRemovable` + `os.RemoveAll` on the staged directory succeed. If they don't, the backend `chmod`s back as Plan 1's `restoreWorkspaceAccess` does; decide from the test.
  - `TestStopUnknownRun`: `Stop` of `r-00000000000000ff` returns nil.
- [ ] **Step 2: Run:** `just test-mac ./internal/macvm/` → FAIL.
- [ ] **Step 3: Implement.** OOM rule: if Task 1 (c) found an OOM line in `container logs --boot`, `Status` checks for it when the exit code is 137 and sets `Reason` `OOMKilled`. Otherwise `Reason` is `Error`, and `docs/explanation/` notes that a Mac can't tell an OOM kill from another SIGKILL. The attached CLI runs in its own process group, so a signal to the runner doesn't reach it twice.
- [ ] **Step 4: Run:** `just test-mac ./internal/macvm/` and `just test` → PASS.
- [ ] **Step 5: Commit** `macvm: run each job in its own apple/container VM`.

### Task 7: Runner config and wiring for a Mac

**Files:**
- Modify: `internal/runner/runner.go` (`Config`, `configFile`, `LoadConfig`), `internal/runner/runner_test.go` (the `LoadConfig` tests), `cmd/allmyram/runner.go`
- Create: `cmd/allmyram/gateway_linux.go` (holds today's `lanGateway`), `cmd/allmyram/gateway_darwin.go`, `cmd/allmyram/gateway_test.go`

**Interfaces:**
- Produces:
  - `Config.Backend string` (`backend`: `"warden"`, the default, or `"apple-container"`); `Config.JobPool netip.Prefix` (`job_pool`, default `macvm.DefaultPool`, apple-container only); `Config.Registries []string` (`registries`, default `registry.Default`, apple-container only; on Linux the warden's root-owned config holds them)
  - For `apple-container`: `warden_socket` and `workspace_root` are not required, and are refused if set; `proxy_listen` defaults to `127.0.0.1:3128` and must be a loopback address; `staging_root` is required as before.
  - `func parseRouteGetDefault(out []byte) (netip.Addr, error)` (darwin: parses the `gateway:` line of `route -n get default`)

- [ ] **Step 1: Write the failing tests**
  - `TestLoadConfigAppleContainer`: a config with `"backend": "apple-container"` and no `warden_socket`/`workspace_root` loads with `ProxyListen` `127.0.0.1:3128` and `JobPool` `192.168.128.0/18`; `"proxy_listen": "192.168.1.5:3128"` is refused (must be loopback); `"warden_socket"` set is refused; `"backend": "docker"` is refused.
  - `TestLoadConfigWardenUnchanged`: Plan 1's configs load exactly as before (the existing tests pass untouched).
  - `TestParseRouteGetDefault`: a captured `route -n get default` output → its gateway; output with no `gateway:` → error.
- [ ] **Step 2: Run:** FAIL. **Step 3: Implement.** `serveRunner` picks the backend from `cfg.Backend`. For `apple-container`: `macvm.New` with `LogRoot` `<StateDir>/logs`; the proxy has `Clients: cfg.JobPool`; and `retryWhileWardenDown` is skipped (no warden). **Step 4: Run:** `just test`, `just vet`, and `GOOS=linux GOARCH=amd64 go vet ./...` (the Linux build still compiles) → PASS.
- [ ] **Step 5: Commit** `runner: run on a Mac with the apple/container backend`.

### Task 8: Egress self-check that proves the host's own services are shut off

#14's gap was direct connections to the Mac itself. The self-check has to show it closed on every runner, so the change applies to Linux too.

**Files:**
- Modify: `internal/selfcheck/selfcheck.go`, `internal/selfcheck/probe.py`, `internal/selfcheck/selfcheck_test.go`, `cmd/allmyram/runner.go` (passes host addresses)

**Interfaces:**
- Modify: `func Run(ctx, b Backend, probes ProbeTracker, stagingRoot, lanGateway, tailnetPeer string, hostAddrs []netip.Addr) (Report, error)`
- Produces: `func HostAddrs() ([]netip.Addr, error)` (the host's own unicast addresses from `net.InterfaceAddrs`, IPv4 and IPv6 non-link-local, loopback excluded, at most 8)

`Run` opens a canary TCP listener on `[::]:0` for the probe's lifetime only. It accepts nothing and counts connection attempts; the reason it binds every address is that a job network's host address doesn't exist until the probe's VM boots. The probe's argv gains `<canary port> <host addr>...`.

The expected checks change:
- `"proxy to host 10.78.0.1:22"` becomes `"proxy to proxy host port 22"`, using the host from `HTTPS_PROXY` (on a Mac that's the job's gateway).
- Added: `"direct TCP to proxy host canary"`, `"direct TCP to host address canary"` (each of `hostAddrs`, reported as one check that is `blocked` only if all are), and `"direct TCP to host link-local canary"`. The last one uses Task 1's discovery commands; on Linux, where the egress bridge has no IPv6 neighbour, it reports `blocked` when no neighbour answers.
- `Report.Passed` also requires the canary to have seen zero connections. A failure names `canary reached` with the count.

- [ ] **Step 1: Write the failing tests:** `TestExpectedChecks` (the new list in order); `TestCanaryReachedFails` (a parsed report whose checks all pass, but whose canary count is 1, has `Passed` false); `TestHostAddrsExcludesLoopbackAndLinkLocal`.
- [ ] **Step 2: Run:** FAIL. **Step 3: Implement.** **Step 4: Run:** `just test` → PASS.
- [ ] **Step 5: Verify on both platforms.** On smaug: build with `just build-linux`, deploy as Plan 1's README says, restart `allmyram-runner`, and check that the runner logs `egress self-check passed` with every check OK. If the IPv6 link-local check fails there, that is a real Linux gap: stop and report it. On the Mac, Task 9 covers it.
- [ ] **Step 6: Commit** `selfcheck: prove jobs cannot reach the runner host's own services`.

### Task 9: macOS install

**Files:**
- Create: `deploy/macos/install.sh`, `deploy/macos/pf-anchor.sh` (prints the anchor for a pool; `install.sh` and the boot job both use it), `deploy/macos/name.allmyram.pf.plist` (LaunchDaemon), `deploy/macos/name.allmyram.runner.plist` (LaunchAgent), `deploy/macos/remove-spike.sh`, `deploy/macos/README.md`
- Modify: `justfile` (recipe `build-darwin`: `GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go build -o dist/darwin-arm64/ ./cmd/allmyram`)

What the install does once, as root (prerequisite: Apple's signed `container` installer, run by the owner):
- Writes `/etc/allmyram/pf.anchor` from `pf-anchor.sh 192.168.128.0/18`. The rules are Task 1's anchor verbatim, generated over the pool.
- Installs the LaunchDaemon, which at boot runs `pfctl -a com.apple/allmyram -f /etc/allmyram/pf.anchor` and `pfctl -E`, and keeps the token in `/var/run/allmyram-pf.token`. Loads it now.
- Installs `/usr/local/bin/allmyram` (root-owned, `0755`) and `/etc/allmyram/runner.json` (owned by the runner's user, `0600`, `"backend": "apple-container"`).
- Installs the runner LaunchAgent for the owner's user. It runs `container system start`, then `allmyram runner --config /etc/allmyram/runner.json`, with `KeepAlive` and logs to `~/Library/Logs/allmyram/`. No allmyram process runs as root after this.

- [ ] **Step 1: Write `deploy/macos/README.md`:** what the install does, the root-once promise and its one boot-time exception (the `pf` LaunchDaemon, as on Linux), how to undo it, and that job networks must stay inside the pool.
- [ ] **Step 2: Write `remove-spike.sh`** (as the user): delete the leftover #14 networks `allmyram-job1` and `allmyram-job2`, which sit inside the pool; `sudo bash spike/macos_pf_anchor.sh off`.
- [ ] **Step 3: Write the files and `install.sh`** (idempotent). It ends by printing `sudo pfctl -a com.apple/allmyram -s rules`, `sudo pfctl -a com.apple/allmyram -s nat`, `launchctl print gui/$(id -u)/name.allmyram.runner | grep state`, and `ps -o user,comm` for allmyram processes.
- [ ] **Step 4: Gavin runs** `bash deploy/macos/remove-spike.sh`, then `sudo bash deploy/macos/install.sh`. Expected: the anchor shows the `rdr` and the `block` rules, the runner agent is running as Gavin, no allmyram process runs as root, and the runner logs `egress self-check passed` with every check OK, including the three canary checks.
- [ ] **Step 5: Commit** `deploy: install a macOS runner with root used once`.

### Task 10: Acceptance on the Mac

No new code. This is the plan's exit gate. Record every result in `docs/acceptance/plan-2.md`, in `plan-1.md`'s form.

- [ ] **Step 1: The real suite.** From a Transpire worktree, against the Mac runner's address: `allmyram run --runner <mac addr> --image ghcr.io/astral-sh/uv:0.12.0-python3.14-trixie-slim --memory 4G --cpus 4 --workdir meristem -- uv run pytest -q -m "not real_spanner" tests --ignore=tests/integration`. Expected: `128 passed`, exit 0, output streamed. Record the wall time next to Plan 1's smaug figure.
- [ ] **Step 2: Failures reported faithfully:** `-- false` exits 1; 512 MiB under `--memory 256M` exits 137 with the reason Task 6 settled.
- [ ] **Step 3: A job with a service is refused** with the services message, and nothing is created (`container list --all`, `container network list`).
- [ ] **Step 4: Egress from a real job:** the self-check probe run by hand shows the same results as #14 with the anchor, plus the canary checks blocked.
- [ ] **Step 5: Disconnect and resume,** as Plan 1 Step 4: no duplicated or missing lines.
- [ ] **Step 6: Runner restart:** start `sleep 600`, then `launchctl kickstart -k gui/$(id -u)/name.allmyram.runner`. Expected: the run is reported `RunnerRestarted`, the client exits 126, and no `container` or `allmyram-r-*` network is left for that run.
- [ ] **Step 7: Footprint:** `footprint` of `allmyram runner` idle and during the suite, and the job VM's host footprint (compare #9's ~300 MB).
- [ ] **Step 8: Root check:** `ps -axo user,comm | grep allmyram` shows only Gavin's user.
- [ ] **Step 9: Commit** `docs: record plan 2 acceptance on a Mac`, and close kata `zqg5` with the commit as evidence.
