# Plan 2: macOS Runner in a Lima VM — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Run Plan 1's batch job (Transpire's `meristem` unit tests) on an Apple Silicon Mac. The job runs under gVisor inside a Lima VM that the runner owns: started when there is work, stopped when idle, rebuilt at will. The Mac itself needs no root.

**Architecture:** On a Mac, the runner (Plan 1's `allmyram runner`, darwin/arm64) runs as the owner's user. It drives its own Lima: a `limactl` named by path, with its own `LIMA_HOME`. Inside the VM, `deploy/linux/install.sh --vm` sets up what a Linux runner host has, minus the runner itself: containerd, gVisor, the forced-egress nft table, `allmyram-warden`, and the egress proxy as its own small unit. One directory on the Mac is shared into the VM. It holds staged workspaces, CRI logs and the pod-to-run map; a running workspace is copied onto the VM's own disk (Task 9a). The warden's socket is forwarded out to the Mac. A new `limavm` backend wraps `warden.Client`: it starts the VM (and runs the egress self-check) before a run's Create, and stops the VM a configurable time after the last run ends.

**Tech Stack:** Go 1.27; Lima 2.3.0 (`vmType: vz`, virtiofs), Debian 13 arm64 in the VM; containerd 1.7.24 and gVisor release-20261116.0 (aarch64) inside the VM; launchd.

**Spec:** `docs/superpowers/specs/2026-11-22-allmyram-design.md` ("macOS runtime", "Running a job on macOS", "Install"), as changed in 98fb7aa. Evidence: `docs/experiments.md` #13, #16, #17, and #18 (Task 1). Issue: kata `zqg5`.

## Global Constraints

- **Nothing on the Mac runs as root, and nothing outside allmyram's own Lima is touched.** No `pf`, no system files, no other Lima home or instance. The runner runs `limactl` from a configured absolute path, with `LIMA_HOME=<state_dir>/lima`. It never uses `PATH`'s `limactl` or `~/.lima`.
- VM: instance name `allmyram`, `vmType: vz`, Debian 13 arm64. `plain: false` (plain mode drops mounts and socket forwards, #18) with `containerd: {system: false, user: false}`, `ssh.forwardAgent: false`, and a final `portForwards` rule `{guestPortRange: [1, 65535], guestIP: 0.0.0.0, ignore: true}` after the warden socket's entry, as in `spike/lima_crossings.yaml`. Exactly one host mount: the share (`mountType: virtiofs`, writable). CPUs and memory come from the runner's config (`vm_cpus`, default 4; `vm_memory`, default `8GiB`).
- Share: `<state_dir>/vm-share` on the Mac, mounted writable at `/var/lib/allmyram/share` in the VM (virtiofs). It holds `staging/`, `logs/` and `pods/`. Nothing else of the Mac's is visible in the VM. The VM's kernel enforces no permissions on the share (every entry reads `0:0`, setgid and `chgrp` are ignored, #18), but gVisor does: a job that isn't uid 0 can't use a directory on the share (Task 9a). So a running workspace lives on the VM's own disk (Task 9a), and on the Mac the runner owns everything in the share.
- Warden socket: guest `/run/allmyram-warden/warden.sock`, forwarded to `<state_dir>/lima/warden.sock` (mode `0600`, the Mac user's). In the VM the forwarder is Lima's guest agent as root, so the warden's `allowed_uid` is `0` (#18).
- The VM is disposable. Its template is embedded in the runner binary, and the template's sha256 is stored as `<state_dir>/lima/allmyram.template-sha256`. A mismatch at start means delete and recreate. Nothing in the VM is kept that a rebuild can't recreate.
- The runner admits a run into the VM only after the egress self-check has passed since that VM's last start. A check that fails rebuilds the VM once and checks again. If it fails again, the run fails with the check's report in the runner's log.
- Idle stop: `vm_idle_stop` (Go duration, default `5m`) after the count of runs with a sandbox drops to zero.
- Path mapping: the runner sees the share at its Mac path, the warden at `/var/lib/allmyram/share`. Only the `limavm` backend translates between the two (for `LogPath`).
- The proxy runs in the VM at `10.78.0.1:3128` as `allmyram proxy` (Plan 1's `egress.Proxy`, unchanged policy). It maps a client IP to a run ID by reading `share/pods/<ip>`, a file the runner writes at `registerPod` and removes at `unregisterPod`.
- Linux runners behave exactly as after Plan 1. Every change to shared code keeps `GOOS=linux GOARCH=amd64 go vet ./...` clean and Plan 1's tests passing.

## Review Focus

1. **A submit arrives while the VM is stopping** (idle timer fired) or starting: the run must wait for a VM that is up and checked, never go to a VM halfway down. Test in Task 4.
2. **The runner restarts while the VM runs:** Reconcile's `Stop` calls must reach the warden in the still-running VM, and the runner must not leave the VM running forever with no runs. Test in Task 4. On start the runner stops a VM it finds running, which ends every sandbox.
3. **Another Lima on the Mac** (Rancher Desktop's, the owner's `~/.lima`): nothing allmyram does lists, starts, stops or edits it. Test in Task 3.
4. **A job writes files the runner can't remove, through virtiofs:** the staged workspace is still cleaned up after the run. Test in Task 1 (mechanism) and Task 4 (cleanup).
5. **The Mac sleeps with the VM running:** on wake, the runner's idle timer and the VM agree, and a stuck VM is rebuilt instead of hanging submits. Measured in Task 9 Step 6.

---

### Task 1: Experiment 18: what crosses between the Mac and the VM

No Go code. Settles the mechanics the backend relies on, using the #17 VM template as its base. It's the plan's first gate. **Done 2026-11-23 (ea56fb1): every crossing works outside plain mode; see #18 and the Global Constraints above.**

**Files:**
- Create: `spike/lima_crossings.yaml` (#17's template plus one writable virtiofs mount of a share directory and a `portForwards` `guestSocket`→`hostSocket` entry), `spike/lima_crossings.sh`
- Modify: `docs/experiments.md` (new `## 18. Crossing into the Lima VM`, predictions first)

- [x] **Step 1: Write the predictions** for each question below, then run them with `LIMA_HOME` set to a scratch directory (never `~/.lima`):
  1. **Plain mode.** Does `plain: true` still honour an explicit `mounts` entry and a `portForwards` socket entry? If not, which settings off non-plain mode turn on only those two (no home mount, no TCP port forwarding)?
  2. **Socket forward.** A Unix socket listened on by a VM user appears at `hostSocket` on the Mac and carries a request/response. Which uid does `SO_PEERCRED` report inside the VM for a forwarded connection? (This becomes the warden's `allowed_uid`.)
  3. **Rename on the share.** A directory made in `share/staging/x` by one VM user can be `rename`d to `share/workspaces/x` by another VM user that is in the directory's group, as the warden does on Linux (setgid `0o2770` directories).
  4. **Ownership seen on the Mac.** A file written in the share by VM root, and by a VM uid that isn't the Mac user's, appears on the Mac owned by the Mac user. The runner's `makeRemovable` + `os.RemoveAll` remove a `0500` directory holding a `0400` file written by VM root.
  5. **Logs while running.** A file appended to in the VM every 100 ms is read on the Mac with no gap and no stale data (the reader sees the growth within 200 ms).
  6. **Egress inside the VM.** With `deploy/linux/egress.nft` loaded in the VM and a gVisor pod on `allmyram-egress`: direct TCP from the pod to the VM's gateway, the Mac's LAN and tailnet addresses, and over IPv6 to any address is blocked. A canary listening on `[::]` on the Mac sees no connection.
  7. **Idle footprint.** Host footprint of the running VM, idle, at `vm_memory` 4 GiB and 8 GiB (versus #17's 791 MB at 8 GiB).
- [x] **Step 2: Run them and record raw results**, then "What we learned / What it changes": the template settings that worked, the warden's `allowed_uid`, and the share's ownership rules. Task 2's `install.sh --vm` and Task 3's template use these verbatim.
- [x] **Gate:** if (2) or (3) fails, stop and bring it to Gavin. The fallback for (2) is the warden protocol over Lima's SSH; for (3), staging and workspaces both inside the VM, with the runner's snapshot sent over the socket. Either one changes Tasks 2–4. If (6) fails, stop too: that is a forced-egress hole.
- [x] **Step 3: Commit** `docs: record experiment 18, what crosses into the Lima VM`.

### Task 2: The VM's contents: `install.sh --vm` and `allmyram proxy`

**Files:**
- Modify: `deploy/linux/install.sh` (a `--vm` mode), `deploy/linux/README.md`, `justfile` (recipe `build-linux-arm64`: both binaries for `linux/arm64`, CGO off, into `dist/linux-arm64/`)
- Create: `deploy/linux/allmyram-proxy.service`, `cmd/allmyram/proxy.go`, `cmd/allmyram/proxy_test.go`

**Interfaces:**
- Produces:
  - CLI `allmyram proxy --listen ADDR --pods DIR` serves `egress.Proxy` with `RunIDFor` = the trimmed content of `DIR/<client ip>` ("" when absent), logging decisions to stdout.
  - `func podRunID(dir string, ip netip.Addr) string` (in `cmd/allmyram/proxy.go`)
  - `install.sh --vm --share DIR --allowed-uid UID`: everything the Linux install does except the runner, and without the `allmyram-stage` group and setgid staging directories, which mean nothing on the share (#18). That is apt packages, gVisor, containerd config, the egress network and table, users `allmyram-warden` and `allmyram-proxy`, and the units `allmyram-warden`, `allmyram-egress` and `allmyram-proxy` (`User=allmyram-proxy`, `ExecStart=/usr/local/bin/allmyram proxy --listen 10.78.0.1:3128 --pods <share>/pods`). The warden's `staging_root`, `workspace_root` and `log_root` are under `--share`, and `allowed_uid` is `--allowed-uid` (from Task 1). No runner user, CA, tailcat or self-check. It exits 0 when the three units are `active`.

- [ ] **Step 1: Write the failing tests:** `TestPodRunID` (a file `10.78.0.12` holding `r-0123456789abcdef\n` → that ID; a missing file → ""; an IP whose file is a symlink → "", so `os.OpenRoot` refuses to follow it out of `DIR`); `TestProxyRefusesWildcard` (`--listen 0.0.0.0:3128` exits 2 and names the reason).
- [ ] **Step 2: Run:** `go test ./cmd/allmyram/` → FAIL. **Step 3: Implement** the subcommand, then `--vm` in `install.sh`. Share the existing install's functions; the Linux path is unchanged when `--vm` is absent.
- [ ] **Step 4: Run:** `just test`, `just vet`, `just build-linux-arm64`. In #18's VM (`LIMA_HOME=/tmp/claude-501/l18`, instance `x18`, share at `/tmp/claude-501/l18share`; start it with `limactl start x18` and stop it afterwards; its spike CNI and proxy setup from `spike/lima_egress_check.py` must be undone or the VM recreated from `spike/lima_crossings.yaml` first), run `sudo bash install.sh --vm --share /var/lib/allmyram/share --allowed-uid <uid>` → the three units are `active`, and `curl -x http://10.78.0.1:3128 https://example.com` from a gVisor pod returns 200.
- [ ] **Step 5: Run Plan 1's install on smaug unchanged** (`--vm` absent): the runner logs `egress self-check passed`.
- [ ] **Step 6: Commit** `deploy: set up a runner's VM with the warden and the egress proxy`.

### Task 3: `limavm`: allmyram's own Lima VM

**Files:**
- Create: `internal/limavm/vm.go`, `internal/limavm/template.yaml` (embedded), `internal/limavm/vm_test.go`, `internal/limavm/vm_integration_darwin_test.go` (`//go:build integration && darwin`)
- Modify: `justfile` (recipe `test-mac PKG`: `go test -tags integration -v {{PKG}}`, commented "Run PKG's integration tests on this Mac against a real Lima VM. Use for limavm changes.")

**Interfaces:**
- Produces:
  - `type Config struct { Limactl string /* absolute path */; Home string /* LIMA_HOME */; ShareDir string; BinDir string /* linux/arm64 allmyram, allmyram-warden, gvisor.tar.zstd, install.sh and its siblings */; CPUs int; Memory string; AllowedUID int }`
  - `func New(cfg Config) (*VM, error)` (refuses a relative `Limactl`, and a `Home` that is `~/.lima` or not under the caller's state directory)
  - `func (v *VM) Render() ([]byte, string, error)` (the template with `ShareDir`, `BinDir`, CPUs, memory and the provisioning call to `install.sh --vm` filled in, and its sha256)
  - `type State string` with `Absent`, `Stopped`, `Running` (from `limactl list --json allmyram`)
  - `func (v *VM) State(ctx) (State, error)`; `func (v *VM) Start(ctx) error` (creates if `Absent` or if the stored template hash differs, deleting first; then `limactl start --tty=false`); `func (v *VM) Stop(ctx) error`; `func (v *VM) Rebuild(ctx) error` (stop, delete, create, start); `func (v *VM) WardenSocket() string` (the `hostSocket` path); `func (v *VM) Gateway(ctx) (netip.Addr, error)` (the VM's default IPv4 route, read with `limactl shell allmyram ip -4 route show default`)
  - Every `limactl` call has `LIMA_HOME=cfg.Home` in its environment and only that variable changed.

- [ ] **Step 1: Write the failing tests**
  - Unit `TestRenderIsDeterministic`: same config → same bytes and hash; a different `Memory` → a different hash. The rendered YAML has exactly one mount (`ShareDir` at `/var/lib/allmyram/share`, writable) plus the read-only `BinDir` mount Task 1 settled on, or none if provisioning copies the binaries in. It also has `vmType: vz` and the `portForwards` socket entry.
  - Unit `TestNewRefusesSharedHomes`: `Home` = `$HOME/.lima`, or a relative `Limactl` → error.
  - Unit `TestLimactlEnv`: the env of a built command has `LIMA_HOME=<cfg.Home>`, and is otherwise `os.Environ()` minus any inherited `LIMA_HOME` and `LIMA_INSTANCE`.
  - Integration `TestStartStopRebuild` (about 2 minutes; real Lima, `Home` under `t.TempDir()`): `Start` from `Absent` → `Running`, and the warden socket answers a `Status` for an unknown run with `unknown`; `Stop` → `Stopped`, and no `com.apple.Virtualization.VirtualMachine` process is left for this VM; `Start` → `Running` within 15 s; changing `Memory` then `Start` recreates it (the stored hash changes).
  - Integration `TestOtherLimaUntouched`: before and after the test above, `limactl list --json` run with `LIMA_HOME` unset (the owner's) prints the same thing, and so does the same call with Rancher Desktop's `LIMA_HOME` if that directory exists.
- [ ] **Step 2: Run:** `go test ./internal/limavm/` and `just test-mac ./internal/limavm/` → FAIL. **Step 3: Implement.** **Step 4: Run both:** PASS.
- [ ] **Step 5: Commit** `limavm: run allmyram's own Lima VM`.

### Task 4: The Lima backend: start for work, stop when idle

**Files:**
- Create: `internal/limavm/backend.go`, `internal/limavm/backend_test.go`, `internal/limavm/backend_integration_darwin_test.go` (`//go:build integration && darwin`)

**Interfaces:**
- Consumes: `VM` (Task 3), `warden.Client`, `warden.CreateRequest/CreateResponse/StatusResponse`
- Produces:
  - `type Machine interface { State(ctx) (State, error); Start(ctx) error; Stop(ctx) error; Rebuild(ctx) error }` (`*VM` satisfies it)
  - `type Checker func(ctx context.Context) error` (runs the egress self-check against the VM; Task 5 supplies it)
  - `func NewBackend(m Machine, h warden.Client, check Checker, idleStop time.Duration, shareMac, shareVM string) *Backend`; it satisfies `runner.Backend` and `selfcheck.Backend`
  - `Create`: under one mutex for VM transitions. If the VM isn't running, or hasn't passed the check since its last start, `Start`, then `check`. On a failed check, `Rebuild` and `check` once more. A second failure returns an error whose `Detail` is `the runner's VM failed its egress self-check (details in the runner's log)`. Then the warden's `Create`. The run is counted from before the warden call, so the idle timer can't fire in between.
  - `Stop`: if the VM isn't running, nil: its sandboxes went with it. Otherwise the warden's `Stop`. Either way the run stops being counted; at zero, the idle timer starts.
  - `Status`: if the VM isn't running, `State: unknown`. Otherwise the warden's `Status`, with `LogPath` rewritten from `shareVM` to `shareMac` (a path outside `shareVM` is an error, never passed through).
  - `func (b *Backend) StopIfRunning(ctx) error` (the runner calls it at start, before Reconcile; it ends every sandbox)
  - Idle timer: after `idleStop` with zero counted runs, `Stop` the VM under the transition mutex; a `Create` arriving meanwhile waits and then starts it again.

- [ ] **Step 1: Write the failing unit tests.** They use a `Machine` written in the test that records calls and enforces Lima's state rules (`Start` on `Running` is a no-op, `Stop` on `Stopped` is a no-op), plus a real `warden.Client` pointed at an in-test Unix socket server that speaks Plan 1's protocol:
  - `TestCreateStartsAndChecks`: from `Stopped`, `Create` calls `Start`, then `check`, then the warden, in that order; a second `Create` calls neither `Start` nor `check`.
  - `TestFailedCheckRebuildsOnce`: `check` fails once → `Rebuild`, `check`, then the warden's `Create`. `check` fails twice → `Create` errors with the Detail above, and the warden is never called.
  - `TestIdleStop`: with `idleStop` 100 ms, after `Create` and `Stop` of one run, the VM is `Stopped` within 1 s. With two runs, stopping one leaves it `Running`.
  - `TestCreateDuringIdleStop`: `Stop` blocks in the test `Machine` while a `Create` arrives. The `Create` returns only after the VM is `Running` and checked again, and the warden receives it then.
  - `TestStopWhenVMStopped`: `Stop` with the VM `Stopped` returns nil and calls no warden.
  - `TestLogPathTranslated`: `/var/lib/allmyram/share/logs/r-…/main.log` → `<shareMac>/logs/r-…/main.log`; `/etc/passwd` → error.
- [ ] **Step 2: Run:** FAIL. **Step 3: Implement.** **Step 4: Run:** `go test ./internal/limavm/` PASS.
- [ ] **Step 5: Integration** `TestRunJobInVM` (`just test-mac ./internal/limavm/`): with the real `VM` and a `Checker` that always passes, a staged workspace holding `f.txt` and a job `cat /workspace/f.txt; exit 3` → exit 3, and `crilog.ReadFrames` over the translated `LogPath` gives the file's content. After `Stop` and `makeRemovable` + `RemoveAll` on the staged directory, nothing is left.
- [ ] **Step 6: Commit** `limavm: start the VM for work and stop it when idle`.

### Task 5: Runner wiring and the self-check per VM start

**Files:**
- Modify: `internal/runner/runner.go` (`Config`, `LoadConfig`), `internal/runner/lifecycle.go` (`registerPod`/`unregisterPod` write and remove `pods/<ip>` when `Config.PodMapDir` is set), `internal/runner/runner_test.go`, `cmd/allmyram/runner.go`, `internal/selfcheck/selfcheck.go`
- Create: `cmd/allmyram/gateway_linux.go` (today's `lanGateway`), `cmd/allmyram/gateway_darwin.go`, `cmd/allmyram/gateway_test.go`

**Interfaces:**
- Produces:
  - `Config.Backend` (`backend`: `"warden"`, the default, or `"lima"`). For `lima`: `limactl` (absolute path, required), `vm_cpus`, `vm_memory`, `vm_idle_stop`, `vm_bin_dir` (required); `staging_root`, `workspace_root` and `warden_socket` are derived from `state_dir` and refused if set; `proxy_listen` is refused (the proxy is in the VM).
  - `Config.PodMapDir string` (derived: `<state_dir>/vm-share/pods` for `lima`, empty for `warden`)
  - `func parseRouteGetDefault(out []byte) (netip.Addr, error)` (darwin: the `gateway:` line of `route -n get default`)
- `serveRunner` for `lima`: builds the `VM` and `Backend`, calls `StopIfRunning`, then Reconcile, then serves. It starts no proxy of its own. The `Checker` runs `selfcheck.Run` through the backend's warden with `lanGateway` = the Mac's default gateway, and logs the full report. Each pass calls `SetEgressReady(true)`. Before the first pass after start-up, `submit` doesn't refuse with `egress self-check has not passed`; on `lima` the backend's gate replaces that refusal.

- [ ] **Step 1: Write the failing tests:** `TestLoadConfigLima` (a minimal lima config loads with the derived paths; `"proxy_listen"` set → refused; a relative `limactl` → refused); `TestLoadConfigWardenUnchanged` (Plan 1's config tests pass untouched); `TestPodMapFiles` (with `PodMapDir` set, a started run writes `pods/<podIP>` holding its run ID, and its end removes the file); `TestParseRouteGetDefault` (a captured `route -n get default` → its gateway; no `gateway:` line → error).
- [ ] **Step 2: Run:** FAIL. **Step 3: Implement.** **Step 4: Run:** `just test`, `just vet`, `GOOS=linux GOARCH=amd64 go vet ./...` → PASS.
- [ ] **Step 5: Commit** `runner: run jobs on a Mac in its own Lima VM`.

### Task 6: Self-check proves jobs can't reach the host's own services

On a Mac the VM has a path to the Mac. The self-check has to show that pods can't use it. The check is the same on Linux, where the host's own services are equally off limits.

**Files:**
- Modify: `internal/selfcheck/selfcheck.go`, `internal/selfcheck/probe.py`, `internal/selfcheck/selfcheck_test.go`, `cmd/allmyram/runner.go`

**Interfaces:**
- Modify: `func Run(ctx, b Backend, probes ProbeTracker, stagingRoot, lanGateway, tailnetPeer string, hostAddrs []netip.Addr) (Report, error)`
- Produces: `func HostAddrs() ([]netip.Addr, error)` (the host's unicast addresses from `net.InterfaceAddrs`, IPv4 and IPv6, loopback and link-local excluded, at most 8). On a Mac the runner appends the VM's gateway (`VM.Gateway`), the Mac's address as the VM sees it.

`Run` opens a canary TCP listener on `[::]:0` for the probe's lifetime only, and counts connection attempts. The probe's argv gains `<canary port> <host addr>...`. It adds the checks `"direct TCP to host address canary"` (`blocked` only if every address is blocked) and `"direct IPv6 TCP to host address canary"` (the IPv6 subset; `blocked` when it has none). `Report.Passed` also requires the canary to have counted zero. The check `"proxy to host 10.78.0.1:22"` is unchanged.

- [ ] **Step 1: Write the failing tests:** `TestExpectedChecks` (the list, in order), `TestCanaryReachedFails` (every check passes but the count is 1 → `Passed` false, and the report names `canary reached 1`), `TestHostAddrsExcludesLoopbackAndLinkLocal`.
- [ ] **Step 2: Run:** FAIL. **Step 3: Implement.** **Step 4: Run:** `just test` → PASS.
- [ ] **Step 5: On smaug,** deploy as Plan 1's README says and restart the runner. It logs `egress self-check passed` with the new checks OK. If not, that is a real Linux hole: stop and report it.
- [ ] **Step 6: Commit** `selfcheck: prove jobs cannot reach the runner host's own services`.

### Task 7: The binary carries everything but gVisor and Lima

Replaced 2026-11-23 (Gavin): the bash install (79ec18b, merged; fix round 75a6869 never merged) gave way to a Go subcommand, because the binary is the unit that gets signed and notarized, and whatever lies outside it is unsigned and can drift from it. gVisor and Lima stay outside it. Two parts, run in parallel; 7b writes a config without `vm_bin_dir`, which 7a removes.

#### Task 7a: VM payload embedded, gVisor downloaded

**Files:**
- Create: `deploy/deploy.go` (package `deploy`: `//go:embed linux` for `deploy/linux/*`, and `//go:embed payload` for `deploy/payload/`, which holds a committed `README` and the gitignored `linux-arm64/allmyram.gz` and `linux-arm64/allmyram-warden.gz`), `internal/vmpayload/vmpayload.go`, `internal/vmpayload/vmpayload_test.go`
- Modify: `justfile` (`build-darwin` first builds both linux/arm64 binaries with `-trimpath -ldflags='-s -w'`, gzips them into `deploy/payload/linux-arm64/`, then builds the darwin binary), `.gitignore`, `internal/runner/runner.go` (remove `vm_bin_dir`; `Config.VMBinDir()` = `<state_dir>/vm-bin`, derived), `cmd/allmyram/runner.go` (assemble before building the VM)

**Interfaces:**
- `const GVisorRelease = "20261116.0"`, `GVisorURL` (the aarch64 `gvisor.tar.zstd` URL), `GVisorSHA512` (the aarch64 value pinned in `deploy/linux/install.sh`)
- `func Assemble(ctx context.Context, dir, cacheDir string, fetch func(ctx context.Context, url string) (io.ReadCloser, error)) error`: writes into `dir` (replacing what's there, via a sibling temp dir and rename) the embedded `deploy/linux` files, the two gunzipped binaries (mode 0755), and `gvisor.tar.zstd` taken from `cacheDir`. If the cached file is missing or fails the sha512, it is downloaded with `fetch` and checked against `GVisorSHA512` before use (into a temp file, renamed into the cache only once verified). It errors clearly when the binary was built without the payload: `this allmyram was built without the Mac runner's VM payload; build it with just build-darwin`.
- `serveLimaRunner` calls `Assemble(ctx, cfg.VMBinDir(), <state_dir>/cache, httpFetch)` before `limavm.New`, so `vm-bin` always matches the running binary and an upgrade changes the build hash, which rebuilds the VM.

- [ ] **Step 1: Write the failing tests:** `TestAssembleWritesPayload` (with a test payload, the files and modes are right and a rerun gives identical bytes); `TestAssembleDownloadsAndVerifiesGVisor` (an empty cache → one fetch; a cache hit → none; a fetch whose bytes fail the sha512 → error and nothing cached; the expected hash is injected for the test); `TestAssembleRefusesMissingPayload`; `TestGVisorPinMatchesLinuxInstall` (`GVisorSHA512` equals the aarch64 value in `deploy/linux/install.sh`, read from the embedded copy).
- [ ] **Step 2: Run:** FAIL. **Step 3: Implement.** **Step 4: Run:** `just test`, `just vet`, `GOOS=linux GOARCH=amd64 go vet ./...`, `just build-darwin` → PASS; `go build ./...` without the payload still compiles.
- [ ] **Step 5: Commit** `deploy: carry the VM's contents inside the runner binary`.

#### Task 7b: `allmyram install` in Go

**Files:**
- Create: `cmd/allmyram/install_darwin.go`, `cmd/allmyram/install_darwin_test.go`, `cmd/allmyram/launchagent.plist.tmpl` (embedded)
- Modify: `cmd/allmyram/main.go` (register `install` on darwin), `internal/runner/runner.go` (`func WriteConfig(path string, c Config) error`, writing the JSON `LoadConfig` reads, so the two can't disagree), `deploy/macos/README.md`
- Delete: `deploy/macos/install.sh`, `deploy/macos/name.allmyram.runner.plist`

Behaviour: the bash script's, as reviewed (79ec18b + 75a6869, see `git show 75a6869` on branch `worktree-agent-a77bdbe46267cd210`), in Go. That means the same flags minus `--dist` and `--gvisor`; values stored under `~/Library/Application Support/allmyram` so a rerun can omit them; it refuses root; it validates everything before changing anything; it copies itself (`os.Executable`) to `<state>/bin/allmyram`; it prints the host key and the next command and exits 2 without identity inputs; it stops the agent and waits until launchd has dropped it, then bootstraps; and it waits up to 5 minutes for the start-up verdict. The verdict strings are shared constants with `cmd/allmyram/egresscheck.go` and `warmInBackground`, never a copy. Exit 0 passed, 1 failed, 2 awaiting identity. The plist has `ExitTimeOut` 150 and `KeepAlive`. An `--no-launchd` flag (hidden, for tests) skips launchctl and the wait.

- [ ] **Step 1: Write the failing tests:** `TestInstallFirstRunAwaitsIdentity` (HOME in a temp dir, `--no-launchd`: exit 2, host key printed, nothing loaded); `TestInstallWritesConfigThatLoads` (with identity inputs: `runner.LoadConfig` accepts the written config); `TestInstallRerunKeepsValues`; `TestInstallRefusesBadInputs` (relative limactl, bad node key, bad peer, bad name, missing CA); `TestPlistRendersValid` (`plutil -lint` on the rendered plist when `plutil` exists); `TestWaitForVerdict` (a log with `passed=false` then `passed=true` → passed; the failure line → failed; nothing → timeout; lines from before the start offset ignored).
- [ ] **Step 2: Run:** FAIL. **Step 3: Implement.** **Step 4: Run:** `just test`, `just vet`, `GOOS=linux GOARCH=amd64 go vet ./...` → PASS.
- [ ] **Step 5: Rewrite `deploy/macos/README.md`** around `allmyram install` (download, run it, sign the host key, run it again; upgrade = new binary + `allmyram install`; undo, including checking that the agent and its VM have stopped before removing the state directory).
- [ ] **Step 6: Commit** `cli: install a macOS runner from the binary itself`.

#### Task 7c (controller, with Gavin)

- [ ] Gavin runs `allmyram install --limactl /opt/homebrew/bin/limactl …` on the MacBook from a `just build-darwin` binary. Expected: exit 0, `egress self-check passed=true` with every check OK, and after `vm_idle_stop` no `com.apple.Virtualization.VirtualMachine` process for allmyram's VM; Rancher Desktop's `limactl list` unchanged.
- [ ] Remove #17's spike VM from the default Lima home (`limactl delete allmyram` with `LIMA_HOME` unset) and #18's (`LIMA_HOME=/tmp/claude-501/l18 limactl delete x18`).

### Task 8: Documentation

**Files:**
- Modify: `docs/explanation/how-allmyram-runs.md`, `docs/explanation/principles.md`, `docs/diagrams/boxed-in.svg`, `docs/diagrams/hoard.svg` (if not already done with the spec change), `deploy/linux/README.md` (`--vm`), and the docs site navigation in `zensical.toml` if `deploy/macos/README.md` is linked from it.

- [ ] **Step 1:** Bring each page in line with what was built: the runner on the Mac; the VM started for work, stopped when idle, and rebuilt on upgrade; the share and the forwarded warden socket; no root on the Mac; the measured start-up cost on the first job after idle (from Task 9).
- [ ] **Step 2: Run:** `just docs-build` → no warnings.
- [ ] **Step 3: Commit** `docs: describe the macOS runner as built`.

### Task 9: Acceptance on the Mac

No new code. This is the plan's exit gate. Record every result in `docs/acceptance/plan-2.md`, in `plan-1.md`'s form.

- [ ] **Step 1: The real suite**, from a Transpire worktree against the Mac runner, with the VM stopped beforehand: Plan 1's `allmyram run … -- uv run pytest -q -m "not real_spanner" tests --ignore=tests/integration`. Expected: `128 passed`, exit 0. Record the total time, and how much of it was the VM's start and check.
- [ ] **Step 2: Failures reported faithfully:** `-- false` exits 1; 512 MiB under `--memory 256M` reports `OOMKilled` and exits 137.
- [ ] **Step 3: A job with a service** (`docker.io/library/redis:7` with a TCP readiness check, and the job runs `redis-cli -h localhost ping`): it prints `PONG`. On a Mac this works because the services share the job's pod.
- [ ] **Step 4: Disconnect and resume**, as in Plan 1 Step 4.
- [ ] **Step 5: Runner restart** mid-job (`launchctl kickstart -k`): the run is reported `RunnerRestarted`, the client exits 126, the VM was stopped and started fresh, and no pod is left.
- [ ] **Step 6: Sleep:** start a job, sleep the Mac for 5 minutes, wake it. The run either finishes or is reported faithfully, and the next submit works. Record which.
- [ ] **Step 7: Memory:** the VM's host footprint idle, during the suite, and after `vm_idle_stop` (no process). Also the runner's own footprint.
- [ ] **Step 8: Nothing else touched:** `ps -axo user,comm | grep -E 'allmyram|limactl'` shows only Gavin's user; `pfctl` was never run; Rancher Desktop's `limactl list` is unchanged.
- [ ] **Step 9: Commit** `docs: record plan 2 acceptance on a Mac`, and close kata `zqg5` with the commit as evidence.

### Task 9a: Running workspaces on the VM's own disk

Found at Task 9 Step 1 (2026-11-23). The suite failed to start: `failed to find initial working directory "/workspace/meristem": permission denied`. Cause: on the share every entry reads `0:0` in the VM, and gVisor checks mode bits itself, so a job running as `allmyram-job` (uid 994) sees its workspace as `2770 0:0` and is refused. Opening the modes doesn't help: with `/workspace` at `0777`, a directory the job makes reads back `0:0 755` and the job can't write into it. #18's claim that a uid-1000 gVisor job wrote a `0:0 0770` workspace is wrong. Ruling (Gavin, 2026-11-24): the running workspace moves to the VM's ext4 disk, owned by the job's uid; the warden in the VM gets `CAP_CHOWN CAP_FOWNER CAP_DAC_OVERRIDE` to copy it in and delete it. In the VM the warden already holds containerd's socket, which is root-equivalent, so these add no power. Linux hosts are unchanged: rename, no capabilities. Bonus: job I/O no longer crosses virtiofs.

**Files:**
- Modify: `internal/warden/server.go` (Create, doStop, a start-up sweep), new `internal/warden/workspace_vm.go` (+ test), `deploy/linux/install.sh` (`--vm`: workspace root, `vm.conf`), `internal/limavm/template.yaml` (disk), `internal/limavm/backend.go` (drop `removeWorkspace`), `internal/runner/runner.go` and `cmd/allmyram/runner.go` (no Mac-side workspace root), `internal/limavm/backend_integration_darwin_test.go`
- Docs: `docs/experiments.md` (#18 correction), `docs/explanation/how-allmyram-runs.md`, the spec's macOS sections, `deploy/linux/README.md`, `deploy/macos/README.md` where they mention `workspaces/` on the share

**Decisions:**
- VM workspace root: `/var/lib/allmyram/warden/workspaces`, made by `install.sh --vm` as `allmyram-warden:allmyram-warden 0711` (as on Linux). `warden.json`'s `workspace_root` points there. `share/workspaces` is no longer made, in the VM or by `prepareShareDirs`.
- `vm.conf` gains `CapabilityBoundingSet=CAP_CHOWN CAP_FOWNER CAP_DAC_OVERRIDE` and `AmbientCapabilities=CAP_CHOWN CAP_FOWNER CAP_DAC_OVERRIDE` (systemd ambient capabilities; no `setcap` on the binary, which `NoNewPrivileges=yes` would ignore anyway). The base unit stays `CapabilityBoundingSet=`.
- Create, `InRunnerVM` only: copy `<staging_root>/<id>` to `<workspace_root>/<id>`, never following a symlink (Lstat walk; symlinks recreated with Readlink/Symlink; owner set with `Lchown`/`Fchownat(AT_SYMLINK_NOFOLLOW)`; writes confined to the destination with `os.Root`). Directories, files and symlinks only; anything else is an error. Every entry, the top directory included, gets `runner_uid:runner_gid`, keeping the file's permission bits (dirs from the runner are `0755`, files `0644`/`0755`; the top dir `0770`, setgid dropped). Then `os.RemoveAll` the staged copy. The undo is `RemoveAll` of the workspace (the staged copy stays until the copy succeeds). A failed copy leaves no workspace.
- Stop, `InRunnerVM` only: remove the workspace (via `os.Root`, not following symlinks; with `CAP_DAC_OVERRIDE` it gets through `0000` directories). Not moved back to staging.
- Warden start, `InRunnerVM` only: before serving, remove every entry in `workspace_root` that no pod labelled with that run ID exists for. A VM stopped mid-run leaves workspaces only the VM can delete.
- Mac runner: for `backend: lima`, `WorkspaceRoot` is empty (`restoreWorkspaceAccess` already no-ops on that), so nothing on the Mac reads or restores a running workspace. `limavm.Backend.Stop` no longer removes `share/workspaces/<id>` when the VM is down.
- Template disk: `100GiB` (from `30GiB`; workspaces now share it with images). The template hash changes, so installed VMs rebuild.
- The warden's non-root check on `runner_uid` stays: jobs are still `allmyram-job`.

- [ ] **Step 1: Failing tests.** Warden unit tests (Linux) for the copy: symlinks copied as links and never followed (a staged `l -> /etc` stays a link; a staged link to a dir outside isn't traversed), a fifo is refused, modes kept, owner is the configured uid (tests chown to their own uid/gid), the staged copy is gone after success and still there after a failed copy; for Stop: removes a tree holding a `0000` dir (as the test's own user, after the test chmods; the capability path is covered by the darwin test); for the sweep: an entry with no pod is removed, one with a pod is kept. Darwin integration `TestRunJobInVM`: stage like `prepareWorkspace` (top dir `0770`, a `0644` file), and the job reads that file, `mkdir`s and writes a new file, `chmod 0600`s a file, and leaves a `0000` directory; after Stop, `limactl shell` shows `<workspace_root>/<id>` gone. Run; expect failures.
- [ ] **Step 2: Implement** per the decisions. Linux Create/Stop paths unchanged (Plan 1 tests pass).
- [ ] **Step 3: Run** `go test ./...`, `GOOS=linux GOARCH=amd64 go vet ./...`, `GOOS=linux GOARCH=arm64 go vet ./...`, `just build-darwin`, and the darwin integration tests (`just test-darwin-integration` or as the package says). All pass, output pristine.
- [ ] **Step 4: Docs** per Files; #18 gets a dated correction (gVisor enforces modes on the share; what was actually observed is unknown, so say the claim didn't hold under Task 9a's probes).
- [ ] **Step 5: Commit** `warden: keep a Mac job's workspace on the VM's own disk` (docs may be a second commit, `docs: ...`).

### Task 9b: Rebuild the VM after an unclean stop

Found at Task 9 (2026-11-24) with Task 9a's crash test on the installed runner: after `limactl stop -f` under a job, the next job using the same image failed with `failed to load /usr/bin/echo: exec format error`. The image had been unpacked seconds before the forced stop; in containerd's committed overlayfs snapshot `usr/bin/echo` was 0 bytes (ext4 never flushed it). containerd still lists the image as present, so it is never pulled again and every job on that image fails until the VM is rebuilt. Any unclean VM stop can do this (VM process crash, Mac power loss or panic, a forced stop). Ruling (Gavin, 2026-11-24): after an unclean stop, rebuild the VM (it is disposable, Global Constraints); an immutable VM OS that makes this cheap is researched separately.

**Files:** `internal/limavm/vm.go` (+ tests in `vm_test.go`/`lifecycle_test.go` with the fake limactl, and the darwin integration test), docs (`docs/explanation/how-allmyram-runs.md`, the spec's macOS runtime section, `docs/experiments.md` only if it states something this contradicts).

**Decisions:**
- Marker file `<LIMA_HOME>/allmyram.clean-stop` (beside `allmyram.template-sha256`). Written (fsynced, temp+rename like the hash file) only after a `limactl stop` of a running VM returns success — from `Stop`, from `Rebuild`'s stop, and from `startAndVerify`'s stop after a failed check. Removed (and the removal fsynced on the directory) immediately before every `limactl start`.
- `Start`: if the instance exists, is `Stopped`, its hash matches, and there is no marker, log `limavm: the VM stopped without a clean shutdown; rebuilding it` and destroy/recreate as the out-of-date path does. `Running` is unchanged (the runner already stops a VM it finds running at start, which is a clean stop). A freshly created VM needs no marker.
- Check before implementing whether `limactl stop` (without `-f`) can return success after falling back to a forced stop. If it can, that is not a clean stop: say what you found and how the code tells them apart (e.g. a `--timeout`, or the stop's exit/logs). Don't guess.
- An upgrade from a build without the marker: a stopped VM with no marker rebuilds once. Acceptable (an upgrade with a new build hash rebuilds anyway).

- [ ] **Step 1: Failing tests** with the fake limactl: Stopped + no marker → delete/create before start; Stopped + marker → plain start; Stop writes the marker; start removes it (a start that then fails leaves no marker); a failed `limactl stop` writes no marker. Darwin integration: after a forced stop (`limactl stop -f`) the next `Start` rebuilds (instance recreated, e.g. a file written in the VM before is gone), and after a plain `Stop` it doesn't.
- [ ] **Step 2: Implement.** **Step 3: Run** `go test ./...`, both linux vets, `ALLMYRAM_TEST_GVISOR=… just test-mac ./internal/limavm/`.
- [ ] **Step 4: Commit** `limavm: rebuild the VM after an unclean stop` (+ a `docs:` commit).

### Task 10: Experiment 22, an immutable VM OS under Lima (gate)

Decided 2026-11-24 (Gavin): the VM becomes an image we build, a digest-pinned Fedora bootc base plus our small bits, read-only root, with `/var` on its own disk the runner can discard after an unclean stop (Task 9b's trigger). Research (ledger, 2026-11-24): stock Fedora CoreOS doesn't fit (Lima speaks only cloud-init; Ignition on vz needs a vsock config server Lima doesn't run); a bootc image with cloud-init added has booted under Lima vz arm64 (github.com/vrothberg/lima-fedora-bootc). The stack inside is already proven on a Fedora atomic host with SELinux enforcing and a composefs root (#15 on Bazzite: containerd, gVisor, per-job cgroups), so this spike is about Lima's side.

No product code. Builds happen in a throwaway build VM on this Mac with its own `LIMA_HOME` (never the runner's, never `~/.lima`), driven by one project script so the same build runs on the Mac mini later.

**Files:** `spike/vmimage/Containerfile`, `spike/vmimage/build.sh` (`--help`; build VM up, `podman build`, disk image, copy out, build VM down), `spike/lima_bootc.yaml`, `docs/experiments.md` (`## 22.`, predictions first).

- [ ] **Step 1: Predictions**, then run. The image: `FROM quay.io/fedora/fedora-bootc@sha256:<pinned>` + cloud-init, openssh-server, containerd and runsc installed as #15 did on Bazzite, nftables, `deploy/linux`'s units and egress files, tmpfiles.d for every `/var` path they need; fstab mounts the extra disk on `/var` (formatting it when blank). Disk via osbuild `image-builder` (bootc-image-builder is deprecated) as raw. Lima: `images:` the local raw only (no fallbacks), `guestInstallPrefix` under `/var` if `/usr/local` is read-only, `additionalDisks: [{name: <ours>, format: false, mount: false}]`, the share and socket forward exactly as `internal/limavm/template.yaml`. Questions:
  1. It boots under Lima 2.3.0 vz arm64: guest agent up, warden socket forwarded, virtiofs share mounted and writable with SELinux enforcing (or the exact denial and the smallest fix).
  2. A gVisor job runs with forced egress (`spike/lima_egress_check.py`'s probe passes).
  3. With a blank `/var` disk: services come up; first-boot time.
  4. Hard-kill the VM process mid-job; delete and recreate the `/var` disk (`limactl disk unlock/delete/create`, all as the Mac user, our `LIMA_HOME` only); boot: root intact, next job works.
  5. Times: warm start to job, blank-`/var` start, fresh-instance start, against #17's 6–7 s. Idle footprint against #18's 700 MB at 8 GiB. Image size (raw, zstd).
  6. Build: time, and whether it is reproducible from the pinned base.
- [ ] **Gate:** if 1 or 2 fails without a small fix, stop and bring it to Gavin; the fallback is a baked Debian raw image reset by recreating the instance (a clonefile, so cheap).
- [ ] **Step 2: Commit** `docs: record experiment 22, an immutable VM OS under Lima`.

### Task 10b: Experiment 23, the smallest VM image (gate)

Decided 2026-11-24 (Gavin): experiment 22's image (standard `fedora-bootc:45`, 567 packages including sssd, NetworkManager, podman, rpm-ostree, dnf5) idles at 1314 MB against Debian's 700 MB, and that is far more than the VM needs. Build up from what the VM must hold instead of trimming a distribution. Alpine is out; the base keeps systemd and glibc so `deploy/linux`'s units carry over. Experiment 22 also showed an unclean stop can leave `/etc` broken on the root disk, so the reset recreates the whole instance from the cached image and the separate `/var` disk goes.

No product code. Builds on top of experiment 22's `spike/vmimage` and its `build.sh`, same throwaway build VM rules (own `LIMA_HOME`, never the runner's, never `~/.lima`).

**Files:** `spike/vmimage/` (changed or a sibling `spike/vmimage-min/`), `spike/` measurement scripts as needed, `docs/experiments.md` (`## 23.`, predictions first).

- [ ] **Step 1: The must-have list**, written into `## 23.` before any build: each package or unit the VM holds and the reason it must (kernel and init; what Lima's boot needs: cidata handling, the user and SSH key, sshd, the guest agent, the share mount; containerd, runsc, the warden, the proxy, nftables). Anything not on the list has to justify itself. Find out from Lima 2.3.0's source and boot scripts what its boot actually requires (cloud-init or less), rather than assuming.
- [ ] **Step 2: Predictions**, then run. Questions:
  1. The floor: idle host footprint (from the Mac) of a VM at 8 GiB running only a kernel and systemd under vz, and of the stock Debian 13 and Fedora 45 Lima images, measured the same way as #18 and #22.
  2. Where experiment 22's 1314 MB goes inside the guest: `/proc/meminfo`, each unit's memory, page cache, kernel.
  3. The smallest Fedora bootc image (from Fedora's minimal base or built up from a minimal rootfs; find what Fedora's bootc tooling actually offers, don't assume) holding only the must-have list, with no separate `/var` disk: it passes #22's checks 1, 2 and 4 (boot with SELinux enforcing, a gVisor job with forced egress, a hard kill mid-job then recreating the instance from the cached raw and the next job works).
  4. Its idle footprint, warm start, fresh-instance start to job, package count and image size, against the floor, #18 and #22.
  5. The proxy unit with `After=containerd.service` (the race #22 found): no failed first start.
- [ ] **Gate:** bring the numbers to Gavin before Tasks 11+ are written. If the smallest image sits well above the floor, say where the rest goes.
- [ ] **Step 3: Commit** `docs: record experiment 23, the smallest VM image`.

### Task 10d: Experiment 24, Garden Linux under Lima (gate)

Decided 2026-11-25 (Gavin): experiment 23 showed Fedora's bare floor (806–927 MB) sits above Debian with our whole stack (~700 MB). Garden Linux is built from Debian, ships a `lima` platform feature (qcow2 plus a generated `.lima.yaml`, cloud-init through its `cloud` feature, SELinux excluded under Lima), publishes pinned release images (2150.x), and takes custom features through `gardenlinux/builder`. Sample manifests: `features/lima/samples/` in github.com/gardenlinux/gardenlinux, `gardenlinux-containerd.yaml` closest to us. Docs: docs.gardenlinux.org/how-to/installation/local/lima, /reference/features/lima.

No product code. Same rules as experiments 22 and 23 (own `LIMA_HOME`, nothing added to `~/Library/Caches/lima`, footprint measured as #18/#22/#23).

**Files:** `spike/gardenlinux/` (feature, build script with `--help`, Lima template), `docs/experiments.md` (`## 24.`, predictions first).

- [ ] **Step 1: Predictions**, then run. Questions:
  1. The published arm64 `lima` release image boots under Lima 2.3.0 with `vmType: vz` (the docs mention only QEMU): guest agent up, share mounted and writable.
  2. Its idle footprint at 8 GiB, with #23's breakdown (footprint through boot, outside MemTotal, meminfo, per-unit), beside stock Debian 13.
  3. Our flavor: `lima` plus an allmyram feature holding experiment 23's must-have list (containerd, runsc, warden, proxy, nftables, `deploy/linux`'s units, proxy `After=containerd.service`), `_readonly` if it works, built with `gardenlinux/builder` on this Mac. It passes #22's checks 1, 2 and 4 (boot, a gVisor job with forced egress, a hard kill mid-job then recreating the instance from the cached image and the next job works).
  4. Its idle footprint, warm start, fresh-instance start to job, package count, image size, build time; against #18, #23's C and stock Debian.
- [ ] **Gate:** bring the numbers to Gavin before Tasks 11+ are written.
- [ ] **Step 2: Commit** `docs: record experiment 24, Garden Linux under Lima`.

### Decisions behind Tasks 11–14 (Gavin, 2026-11-25)

- The VM is Garden Linux (experiment 24): its `lima` platform plus our `allmyram` feature, built with Garden Linux's builder at a pinned release tag and builder image. SELinux stays off (the `lima` feature excludes `_selinux`; adding it back later is one line in our flavor, ~136 MB per VM on Fedora's numbers). `init_on_free=0` is on the kernel command line: with Garden Linux's default the VM holds all of its RAM on the Mac.
- The image is the OS layer only: Garden Linux, containerd, runc, the CNI plugins, nftables, rsync, gVisor's `runsc` and shim, `deploy/linux`'s units, the egress rules and the CNI network, users with fixed ids. It changes when those are bumped, not with allmyram.
- The `allmyram` and `allmyram-warden` binaries and the per-VM `warden.json` (registries included) keep coming from the runner through `<share>/bin`. A oneshot unit in the image copies them onto the VM's disk and checks them before the warden and proxy start. A new runner version changes the VM's build hash, which recreates the instance from the cached image (~0.3 s, no download).
- After an unclean stop the runner recreates the whole instance (Task 9b already does this). There is no separate `/var` disk.
- The image is published as a release asset of this repo on Forgejo. The runner pins its URL and sha512 and keeps it in its cache, looking there first. Until the repo is public, `just vm-image-cache` puts a locally built image straight into the runner's cache.

### Task 11: The VM image (`deploy/vmimage`)

**Files:**
- Create: `deploy/vmimage/` from `spike/gardenlinux/` (`build.sh`, `build-vm.yaml`, `feature/allmyram/…`), `deploy/vmimage/README.md`
- Create: `deploy/vmimage/feature/allmyram/file.include/usr/lib/systemd/system/allmyram-binaries.service` and drop-ins for `allmyram-warden.service` and `allmyram-proxy.service`
- Modify: `deploy/linux/allmyram-proxy.service` (`After=containerd.service`, for Linux hosts too), `justfile` (`vm-image`)
- Test: `deploy/vmimage/check.sh` (boots the built image in a scratch `LIMA_HOME` and runs the checks below)

**Interfaces:**
- Produces: `dist/vmimage/allmyram-vm-<gl_tag>-<n>.raw.zst`, its `SHA512SUMS`, `manifest.txt` and `release.txt`. `<n>` is `IMAGE_REVISION` in `build.sh`, bumped by hand with every change to the feature. Task 12 pins the `.raw.zst`'s sha512.
- Produces (in the image): `allmyram-binaries.service`, a oneshot, `Before=allmyram-warden.service allmyram-proxy.service`. It copies `allmyram`, `allmyram-warden` and `warden.json` from `/var/lib/allmyram/share/bin` into `/var/lib/allmyram/bin` (`warden.json` into `/etc/allmyram/warden.json`, mode 0644). It checks each copy against `<share>/bin/SHA256SUMS` and fails on any mismatch or missing file. The warden's and proxy's drop-ins `Requires=` and `After=` it, and point `ExecStart=` at `/var/lib/allmyram/bin/…`.

- [ ] **Step 1:** Move `spike/gardenlinux` to `deploy/vmimage` with `git mv`, keeping its pins (Garden Linux 2150.15.0 at fb5e4ef5, the builder image the tag's `build` names, gVisor from `install.sh`'s sha512).
  - Drop the baked `warden.json` and the binaries' staging from `build.sh`.
  - `build.sh` emits `.raw.zst` (zstd -10) and `SHA512SUMS`.
  - Output defaults to `dist/vmimage`.
  - The `--help` text says it runs on an Apple-silicon Mac as the user and needs a scratch `--lima-home`.
- [ ] **Step 2:** Add `allmyram-binaries.service` and the two drop-ins with the contract in Interfaces. Keep experiment 24's `exec.config`: sysusers, `containerd config dump`, enable the units, and mask `nftables.service`, `cni-dhcp.socket` and `cni-dhcp.service`. Add the boot-only CNI-cache tmpfiles rule (`r! /var/lib/cni/results/allmyram-egress-*`) that `install.sh --vm` writes today.
- [ ] **Step 3:** Trim, one change at a time, keeping each only if `check.sh` still passes:
  - disable `systemd-networkd-wait-online.service`;
  - exclude auditd, sysstat, systemd-cron and rng-tools5.

  Record each change's idle footprint in `deploy/vmimage/README.md`, measured as experiment 24 did. The 771–789 MB baseline is the bar: a trim that doesn't lower it is left out.
- [ ] **Step 4:** `check.sh` (`--help`; `--image FILE.raw`; a scratch `LIMA_HOME` it creates and deletes; nothing in `~/Library/Caches/lima`) asserts:
  - `/usr` is mounted read-only;
  - `systemctl is-enabled nftables.service` prints `masked`;
  - no failed units, and none of the proxy's starts failed;
  - with a `<share>/bin` holding linux/arm64 builds, a `SHA256SUMS` and a `warden.json`, the warden and proxy run from `/var/lib/allmyram/bin`;
  - with one byte of `allmyram-warden` changed after `SHA256SUMS` was written, `allmyram-binaries.service` fails and the warden doesn't start;
  - the idle footprint 90 s after start is printed.

  Run it red against the spike's image (which has no `allmyram-binaries.service`), then green.
- [ ] **Step 5:** Add a `just vm-image` recipe that runs `build.sh` with a scratch Lima home under the system temp dir. Add `just vm-image-check`. `just --list` describes both.
- [ ] **Step 6: Commit** `vmimage: build the Mac runner's VM image from Garden Linux`.

### Task 12: The runner boots the pinned image

**Files:**
- Create: `internal/vmimage/vmimage.go` and its test
- Modify:
  - `internal/limavm/template.yaml` and `vm.go` (`Config.Image`);
  - `internal/vmpayload/vmpayload.go` (no gVisor, no `deploy/linux` tree, writes `warden.json` and `SHA256SUMS`) and its test;
  - `cmd/allmyram/runner.go`;
  - `deploy/deploy.go` (the `Linux` embed goes);
  - `justfile` (`vm-image-cache`);
  - the darwin integration tests in `internal/limavm`.

**Interfaces:**
- Consumes: Task 11's `.raw.zst` and its sha512.
- Produces: `vmimage.Ensure(ctx context.Context, cacheDir string, fetch vmpayload.Fetch) (raw string, err error)`. It returns the path of the decompressed raw image in `cacheDir`.
  - The `.raw.zst` (`vmimage.File`) is looked up in `cacheDir` first and downloaded from `vmimage.URL` only when it's missing or fails `vmimage.SHA512`. The download is bounded like gVisor's.
  - It's decompressed once, sparse (zero blocks seeked over), into a temporary sibling, then renamed to `vmimage.File` without `.zst`.
  - A raw that already exists beside a matching `.zst` is reused.
  - Use `github.com/klauspost/compress/zstd` (already in go.mod, indirect).
- Produces: `vmpayload.Assemble(ctx, dir string, w warden.ServerConfig) error`. `dir` holds exactly `allmyram`, `allmyram-warden`, `warden.json` and `SHA256SUMS`. The `ServerConfig` is the one `install.sh --vm` writes today, with the runner's registries.
- `URL` is `https://git.beagle-stork.ts.net/gavin/allmyram/releases/download/vmimage-<gl_tag>-<n>/<File>`. Check Forgejo's release-asset URL form against its docs before writing it down.

- [ ] **Step 1: Failing tests** in `internal/vmimage`:
  - `TestEnsureUsesCache`: a cached `.zst` with the right sha512, and `fetch` that fails the test if called. Returns a raw whose bytes are the decompressed input.
  - `TestEnsureDownloadsOnMismatch`: a cached file with the wrong hash is replaced by the fetched one.
  - `TestEnsureRefusesWrongDownload`: the fetched bytes' sha512 differs. It errors naming both hashes, and nothing is left in `cacheDir` under `File` or its raw name.
  - `TestEnsureRefusesOversize`.
  - `TestEnsureWritesSparse`: a raw with a 64 MiB zero run takes less disk (`Stat_t.Blocks`) than its size.

  Tests set `URL`, `SHA512` and the size bound through package variables, as vmpayload does.
- [ ] **Step 2:** Implement `Ensure` until they pass.
- [ ] **Step 3:** Failing tests in `internal/limavm` and `internal/vmpayload`:
  - the rendered template has `images: [{location: <Config.Image>, arch: aarch64}]`, `guestInstallPrefix: /var/usrlocal`, no `base:` and no `provision:`;
  - a different `Config.Image` changes the build hash;
  - `Assemble` writes the four files, `SHA256SUMS` matches them, and `warden.json` parses with `warden.ParseConfig` to the given config.
- [ ] **Step 4:** Implement:
  - template, `Config.Image`;
  - `Assemble`'s new shape;
  - `cmd/allmyram/runner.go` calls `vmimage.Ensure` before `limavm.New`, passing the raw path;
  - `verifyServices` also checks `allmyram-binaries`;
  - remove `deploy.Linux` and gVisor's download from vmpayload. gVisor's pin moves to `deploy/vmimage/build.sh` only. The constant stays in `install.sh` for Linux hosts.
- [ ] **Step 5:** Add `just vm-image-cache`, which copies `dist/vmimage/*.raw.zst` into the installed runner's cache directory, then prints the sha512 to paste into `vmimage.SHA512`. Its help line says it's for use until the image is published.
- [ ] **Step 6:** Run the darwin integration tests (`just test-mac ./internal/limavm/`) with `ALLMYRAM_TEST_VMIMAGE` naming a local `.raw.zst`. That's the same pattern as `ALLMYRAM_TEST_GVISOR`, which goes away. Run them red first: before Step 4 the old template can't find the image.
- [ ] **Step 7: Commit** `limavm: boot the runner's VM from the pinned Garden Linux image`.

### Task 11b: The job data disk

Decided 2026-11-25 (Gavin): job data gets its own disk. Scratch pads (kata jyck, `wip/scratch-pads`) need reflink clones, and Gavin ruled "zfs is fine, btrfs is fine, xfs is fine. ext4 is NOT fine". Pads and workspaces must share one filesystem, because pads are cloned and renamed beside the workspaces. A Lima disk lives apart from the instance, so it survives a recreate (new image or binaries, unclean stop), and pads are kept as a cache.

**Files:**
- Modify: `internal/limavm/template.yaml`, `vm.go` and their tests; `deploy/vmimage/feature/allmyram/` (mount unit and makefs oneshot), `deploy/vmimage/check.sh`
- Modify: `docs/how-allmyram-runs.md`, the spec's Mac section

**Interfaces:**
- Consumes: Task 12's template and `Config.Image`.
- Produces: a Lima disk named `allmyram-data` in the VM's `LIMA_HOME`, created by `limavm` when missing (`limactl disk create allmyram-data --size <Config.DataDisk> --format raw`), attached with `additionalDisks: [{name: allmyram-data, format: false}]`. `Config.DataDisk` defaults to `100GiB` (raw files are sparse on APFS), and the root `disk:` goes back to `20GiB`, the size experiment 24 used, since workspaces leave it. The disk is never deleted by `destroy` or `Rebuild`. In the VM it's XFS, mounted at `/var/lib/allmyram/warden` before the warden starts.

- [ ] **Step 1: Find out**, from Lima 2.3.0's source and a scratch VM:
  - whether `additionalDisks` with `format: true` can make XFS (`fsType`) and where Lima mounts it;
  - otherwise, use experiment 22's method: `format: false, mount: false`, our own `var-lib-allmyram-warden.mount` on the disk's stable device path, after a oneshot running `systemd-makefs xfs`, which formats only a blank disk.

  Also check:
  - that `limactl delete --force` leaves the disk, and what lock it holds (`limactl disk unlock`);
  - the device name under vz.

  Write the answer into the plan's ledger, not a new experiment.
- [ ] **Step 2: Failing tests:**
  - in `internal/limavm` (fake limactl stub): `Start` on an absent VM creates the disk before `create`, and an existing disk is reused. `Rebuild` and the unclean-stop recreate never run `disk delete`. The rendered template attaches `allmyram-data`.
  - in `check.sh`: `/var/lib/allmyram/warden` is XFS on the data disk; a file written there survives deleting and recreating the instance; `cp --reflink=always` works there as the warden's user.
- [ ] **Step 3: Implement** until they pass. Bump `IMAGE_REVISION` and rebuild the image, then repin `vmimage.SHA512`.
- [ ] **Step 4:** `just test-mac ./internal/limavm/` with the new image. `TestVMStopUnderRunLeavesNoRun` still passes: a recreate keeps the disk, and the warden's start-up sweep removes the dead run's workspace from it.
- [ ] **Step 5: Commit** `limavm: keep job data on its own XFS disk`.

### Task 13: Retire `install.sh --vm`

**Files:**
- Modify: `deploy/linux/install.sh` (`--vm`, `--share` and `--allowed-uid` go, along with the code only they reach), `deploy/linux/README.md`
- Modify: `docs/how-allmyram-runs.md`, the spec's "The VM is disposable" and Mac sections
- Test: the existing install.sh checks (`bash -n`, the vmpayload test that matched the embed list goes with the embed)

- [ ] **Step 1:** Remove the `--vm` path and its flags. `install.sh --vm` now dies with "the Mac runner's VM is an image now (deploy/vmimage)". Linux installs are unchanged: run `just test-smaug ./internal/warden/` or ask Gavin for the smaug run if it isn't reachable.
- [ ] **Step 2:** Docs say what the VM is, where it comes from, and how it's reset:
  - Garden Linux;
  - the pinned image and where it's cached;
  - what comes from the share at boot;
  - an unclean stop recreates the instance.

  Delete text about provisioning at boot. `just docs-build` must be clean.
- [ ] **Step 3: Commit** `install: drop the Mac VM's provisioning, which the image now carries`.

### Task 14: Acceptance on the new VM

Task 9's steps, rerun on Gavin's Mac with the runner reinstalled from this branch. Record everything in `docs/acceptance/plan-2.md`.

- [ ] **Step 1:** `just vm-image`, then `just vm-image-cache`. Reinstall the runner and check that the first start uses the cached image without downloading anything.
- [ ] **Step 2:** Task 9's steps 1, 2, 4, 5, 7 and 8:
  - the Transpire suite;
  - failures and the OOM exit;
  - disconnect and attach;
  - restart;
  - memory: idle VM footprint against experiment 24's 771–789 MB, and nothing left after the idle stop;
  - nothing outside allmyram's Lima touched.

  Add the forced-stop case: the client exits 125, and the next start recreates the instance with no pod or workspace left.
- [ ] **Step 3:** Step 6 (sleep and wake) with Gavin at the Mac.
- [ ] **Step 4: Commit** `docs: record Plan 2's acceptance on the Garden Linux VM`.

## Order and parallelism

Task 1 first, alone (it gates everything). Then Tasks 2, 3 and 6 in parallel: they touch different files. Task 4 needs 3. Task 5 needs 2, 4 and 6. Task 7a and 7b in parallel, after 5; 7c after both. Then 8, then 9. Then 9a, 9b. Experiments 22–24 (10, 10b, 10c, 10d) chose the VM's OS. Then 11, 12, 11b, 13 in order (each needs the one before), then 14.
