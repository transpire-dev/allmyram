# Jobs from Compose Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `allmyram run -- CMD` in a repo with Compose files runs CMD in the repo's job service, with the services it depends on beside it, started in order and waited on until healthy.

**Architecture:** The client loads Compose with compose-go (package `job/compose`) and submits an ordinary `job.Job`. The warden's Create starts the pod and every container reachable without waiting on health; two new narrow warden operations run one service's healthcheck and start one container. The runner is the waiter: it answers the submit once the pod exists, holds the run in a new `WaitingForServices` state, and starts the rest as checks pass.

**Tech Stack:** Go 1.27.1, `github.com/compose-spec/compose-go/v2` v2.17.0, CRI (`k8s.io/cri-api` v0.37.2), containerd, gVisor (runsc).

**Spec:** `docs/superpowers/specs/2026-11-30-compose-jobs-design.md`

## Global Constraints

- No cgo. `CGO_ENABLED=0` builds must keep working (`just build-linux`, `just build-darwin`).
- compose-go is `github.com/compose-spec/compose-go/v2` at exactly v2.17.0, the version nerdctl uses.
- Where Compose implementations differ, match nerdctl compose; the only deliberate differences are the ones the spec's 'The reference: nerdctl compose' section lists.
- The runner and warden never parse Compose; they see only `job.Job`.
- The warden stays small: it gains exactly two operations (Start, Healthcheck) and the hosts file. All timing, retries and state live in the runner.
- Warnings use nerdctl's shape: `Ignoring: service NAME: FIELD: reason`.
- Healthcheck output and log tails are capped at 4096 bytes each.
- Commit subjects are `subsystem: imperative summary`; every commit ends with the `Co-Authored-By` line; push `wip/compose-jobs` after each commit.
- `go vet ./...` and `go test ./...` pass on the Mac at every commit; Linux integration tests run with `just test-smaug PKG`.

## Review Focus

- A runner restart while a run is `WaitingForServices`: after restart the run is stopped and recorded `RunnerRestarted`, never left active (Task 7).
- Ctrl-C or `allmyram cancel` while a slow healthcheck is in flight: the run ends `Cancelled` within one poll, not after the check's timeout (Task 7).
- A healthcheck that never returns: the warden's ExecSync honours the check's timeout and reports a failed check (Task 6).
- A job service with no `image:`: refused before upload, naming the service, as nerdctl does (Task 10).
- A noisy failing service: the StartFailed detail stays under 9 KiB however much the check and the service print (Tasks 6 and 7).

---

### Task 1: Experiments 27-29: hosts file, exec healthchecks, two services in one pod

These gate Tasks 5-7. If any result contradicts the spec, stop and bring the result to Gavin before going on (spec, 'Experiments first').

**Files:**
- Create: `spike/compose_pod/main.go` (a throwaway CRI probe, `//go:build ignore`)
- Create: `docs/experiments/27-hosts-file-under-runsc.md`, `docs/experiments/28-exec-healthcheck-under-runsc.md`, `docs/experiments/29-postgres-and-emulator-in-one-pod.md`
- Modify: `docs/experiments/index.md`

- [ ] **Step 1: Write the probe.** Using `internal/cri`'s client against the host's containerd socket with handler `runsc`, it creates a pod and two containers whose `ContainerConfig.Mounts` include a file mounted read-only at `/etc/hosts` holding `127.0.0.1 localhost svc-a svc-b`. It runs `getent hosts svc-b` in a glibc image (`docker.io/library/debian:trixie-slim`) and a musl image (`docker.io/library/alpine:3.22`) through `ExecSync`, and an `ExecSync` of `sleep 30` with a 2 s timeout.
- [ ] **Step 2: Run it on smaug** (`ssh smaug`, binary from `GOOS=linux go build`) **and in the Mac runner's VM** (`limactl shell`). Record: does the mount replace containerd's own `/etc/hosts`; do both images resolve; does the 2 s timeout return an error after about 2 s.
- [ ] **Step 3: Pod with `postgres:18` and `gcr.io/cloud-spanner-emulator/emulator:1.5.56` as services**, plus a `postgres:18` main container running `pg_isready -h postgres` in a loop with the hosts file. Record: both start under runsc with their images' own users; `pg_isready` via ExecSync in the postgres container exits 0 once ready; the main container reaches `postgres` by name.
- [ ] **Step 4: Write experiments 27, 28 and 29** in the house format (question, method, results with dates, what it changes), add them to `docs/experiments/index.md`, run `just docs-build`, expect "No issues found".
- [ ] **Step 5: Commit** `experiments: hosts file, exec healthchecks and two services under runsc`, push.

### Task 2: Experiment 30 and file-backed root overlays

Gates Tasks 5-7 too.

**Files:**
- Create: `docs/experiments/30-file-backed-overlay.md`
- Modify: `docs/experiments/index.md`
- Modify (per the result): `deploy/linux/containerd-cri-1.7.toml`, `deploy/vmimage/feature/allmyram/file.include/etc/containerd/config.toml`, a new runsc config file beside each, and `deploy/linux/install.sh` to install it

- [ ] **Step 1: Find the medium in use today.** On smaug and in the Mac VM, start a runsc pod through the runner's containerd, write 2 GiB with `dd` inside it, and record the job cgroup's `memory.current` before and after and any new file under the container's rootfs directory.
- [ ] **Step 2: Configure file-backed overlays** through runsc's `--overlay2` setting passed by containerd's runsc runtime options (shim `ConfigPath` to a runsc TOML). The value (`root:self` or `root:dir=PATH`) is what this step finds works. Repeat Step 1's measurement: memory must stay flat within 64 MiB and the file must grow.
- [ ] **Step 3: Check teardown.** After the pod is removed, nothing is left under the run's directories, and the warden (unprivileged on Linux) never has to delete files a container wrote as uid 999.
- [ ] **Step 4: Look for a per-container size cap** in runsc's flags for the overlay file. Record what exists; if none, write that the bound is the free-space floor (kata xtb5).
- [ ] **Step 5: Write experiment 30**, index it, `just docs-build`, apply the configuration to the deploy files, and reinstall on smaug (`deploy/linux/install.sh`) to confirm `just test-smaug ./internal/warden` still passes.
- [ ] **Step 6: Commit** `deploy: keep containers' root overlays in files on disk`, push.

### Task 3: Move `internal/job` to `job`

Mechanical, so later tasks build on the public path. No behaviour change.

**Files:**
- Move: `internal/job/*` → `job/*`
- Modify: every importer of `"allmyram/internal/job"` (28 files)

- [ ] **Step 1: `git mv internal/job job`** and rewrite imports to `"allmyram/job"` (`gofmt -w`).
- [ ] **Step 2: Add a package doc comment** saying `job` is the public description of a job and its JSON form is the wire form.
- [ ] **Step 3: Run** `go vet ./... && go test ./...`. Expected: PASS, same counts as before.
- [ ] **Step 4: Commit** `job: move the job package out of internal`, push.

### Task 4: The job type learns Compose's shape

**Files:**
- Modify: `job/job.go`
- Create: `job/deps.go` (dependency graph, `Startable`, `InitialStarts`)
- Create: `job/bytes.go` (`ParseBytes`, moved from `cmd/allmyram/run.go` `parseMemory`)
- Test: `job/job_test.go`, `job/deps_test.go`, `job/bytes_test.go`
- Modify: `cmd/allmyram/run.go` (use `job.ParseBytes`)

**Interfaces:**
- Produces:
  ```go
  const MainContainer = "main"
  type Condition string
  const (ServiceStarted Condition = "service_started"; ServiceHealthy Condition = "service_healthy")
  type Dependency struct { Service string `json:"service"`; Condition Condition `json:"condition"` }
  type Healthcheck struct {
      Test          []string      // ["CMD", argv...] or ["CMD-SHELL", script]
      Interval, Timeout, StartPeriod, StartInterval time.Duration // JSON: Go duration strings, like time_limit
      Retries       int
  }
  // Service gains: Entrypoint, Command *[]string (nil = keep the image's); WorkingDir string;
  //   Healthcheck *Healthcheck; DependsOn []Dependency; Aliases []string. ReadyTCPPort is removed.
  // Job gains: Entrypoint *[]string; DependsOn []Dependency; Aliases []string. Job.Command stays []string, required.
  func (j Job) Startable(started, healthy map[string]bool) []string // not yet started, deps met; services in order, then MainContainer.
                                                                   // MainContainer also needs every service started (services always start first).
  func (j Job) InitialStarts() []string                            // closure of Startable with healthy empty, in start order
  func ParseBytes(s string) (int64, error)
  func ValidHostname(name string) bool                             // RFC 1123: labels of [A-Za-z0-9-], dot-separated, ≤ 253 bytes
  ```

- [ ] **Step 1: Write failing tests.**
  - `TestValidateDependsOn`: unknown name → error containing `depends on unknown service "nope"`; a cycle a→b→a → error containing `dependency cycle`; `ServiceHealthy` on a service with `Healthcheck == nil` → error containing `has no healthcheck`; a service depending on `main` → unknown-service error.
  - `TestValidateHealthcheck`: `Test` must be `["CMD", x, ...]` or `["CMD-SHELL", s]`; `Interval`, `Timeout`, `StartInterval` > 0; `Retries` ≥ 1; `StartPeriod` ≥ 0.
  - `TestValidateNames`: aliases failing `ValidHostname` (`"a b"`, `"x\n1.2.3.4 evil"`, `"a,b"`, `"a#b"`) are refused; an alias equal to another container's name or alias, or `localhost`, is refused.
  - `TestValidateEntrypoint`: `Entrypoint: &[]string{}` with an empty `Command` is refused; on a service, `&[]string{}` with `Command == nil` is refused; `(*Entrypoint)[0] == ""` is refused; a service `WorkingDir` that is relative or unclean is refused.
  - `TestServiceReadyTCPPortGone`: JSON with `ready_tcp_port` decodes without the field existing (unknown fields stay ignored, as today for `Service`).
  - `TestJSONRoundTrip`: a job using every new field survives Marshal/Unmarshal, with `nil` and `&[]string{}` entrypoints still distinct and durations as strings (`"30s"`).
  - `TestStartable` (table): `a` no deps, `b` depends `a` started, `c` depends `b` healthy, main depends `c` started → `InitialStarts() == ["a","b"]`; `Startable({a,b}, {b})` → `["c"]`; `Startable({a,b,c}, {b})` → `["main"]`. Second case: main has no deps, `b` depends on `a` healthy → `InitialStarts() == ["a"]` (main waits for `b` to start); `Startable({a}, {a})` → `["b"]`, then `Startable({a,b}, {a})` → `["main"]`.
  - `TestParseBytes`: `"4G"` → 4<<30, `"512m"` → 512<<20, `"0"` and `"x"` error (cases moved from `cmd/allmyram`'s `parseMemory` tests).
- [ ] **Step 2: Run** `go test ./job/` — expect FAIL (undefined names).
- [ ] **Step 3: Implement** the fields and functions above; delete the `ReadyTCPPort` refusal; `ValidHostname` also used for alias checks. `parseMemory` callers in `cmd/allmyram` switch to `job.ParseBytes`.
- [ ] **Step 4: Run** `go test ./... && go vet ./...` — expect PASS (warden and runner compile: `Service.Command` is now `*[]string`; fix call sites only, no behaviour change yet).
- [ ] **Step 5: Commit** `job: describe dependencies, healthchecks, entrypoints and aliases`, push.

### Task 5: Pod spec: entrypoints, proxy settings everywhere, the hosts file

Needs Task 1's results.

**Files:**
- Modify: `internal/warden/podspec.go`
- Create: `internal/warden/hosts.go`
- Test: `internal/warden/podspec_test.go`, `internal/warden/hosts_test.go`

**Interfaces:**
- Consumes: Task 4's `Service`/`Job` fields.
- Produces:
  ```go
  // HostsFile is the per-run hosts file's name in the workspace root: <runID>.hosts.
  func HostsFile(workspaceRoot, runID string) string
  func hostsContent(runID string, j job.Job) []byte
  // BuildPodSpec keeps its signature; it now also requires HostsFile(workspaceRoot, runID) to be a regular file.
  ```

- [ ] **Step 1: Write failing tests.**
  - `TestCommandMapping` (table over main and a service), CRI `Command` / `Args`:
    | Entrypoint | Command | CRI Command | CRI Args |
    |---|---|---|---|
    | nil | `[x y]` | nil | `[x y]` |
    | nil | nil (service) | nil | nil |
    | `[e]` | `[x]` | `[e]` | `[x]` |
    | `[e]` | nil (service) | `[e]` | nil |
    | `[]` | `[x y]` | `[x y]` | nil |
  - `TestProxyEnvOnEveryContainer`: every service and main get `HTTP_PROXY`/`HTTPS_PROXY` = `ProxyURL` and `NO_PROXY` = `localhost,127.0.0.1,::1,<runID>,<service names>,<all aliases>` in that order.
  - `TestHostsContent`: two lines, `127.0.0.1` and `::1`, each followed by `localhost <runID> <service names in order> <aliases>`; trailing newline.
  - `TestHostsMount`: every container has a read-only mount of `HostsFile(root, runID)` at `/etc/hosts`; `BuildPodSpec` fails if that path is a symlink or missing.
  - `TestServiceWorkingDir`: a service's `WorkingDir` reaches its `ContainerConfig.WorkingDir`.
- [ ] **Step 2: Run** `go test ./internal/warden/ -run 'TestCommandMapping|TestProxyEnv|TestHosts|TestServiceWorkingDir'` — expect FAIL.
- [ ] **Step 3: Implement.** `doCreate` writes the hosts file (mode 0644) after the workspace move and adds its removal to `undo`; Stop removes it with the workspace, and the VM's `sweepWorkspaces` already removes stray non-run-ID entries.
- [ ] **Step 4: Run** `go test ./internal/warden/` then `just test-smaug ./internal/warden` — expect PASS, and the existing integration test's job still runs.
- [ ] **Step 5: Commit** `warden: give every container the proxy settings and the pod's hosts file`, push.

### Task 6: Warden: Create stops at health; Start and Healthcheck

**Files:**
- Modify: `internal/warden/protocol.go`, `internal/warden/server.go`, `internal/cri/client.go`
- Test: `internal/warden/server_test.go`, `internal/warden/protocol_test.go`, `internal/warden/warden_integration_linux_test.go`

**Interfaces:**
- Consumes: `job.Job.InitialStarts`, `job.MainContainer`, `Service.Healthcheck`.
- Produces:
  ```go
  type StartRequest struct { RunID string; Job job.Job; Container string } // a service name or job.MainContainer
  type StartResponse struct { Error string; Detail string `json:",omitempty"` }
  type HealthcheckRequest struct { RunID string; Job job.Job; Service string }
  type HealthcheckResponse struct {
      Healthy bool
      Exited  bool   // the service's container is not running
      Output  string // the check's stdout then stderr, ≤ 4096 bytes
      LogTail string // when !Healthy: the end of the service's CRI log, message text only, ≤ 4096 bytes
      Error   string
      Detail  string `json:",omitempty"`
  }
  func (c Client) Start(ctx context.Context, r StartRequest) error
  func (c Client) Healthcheck(ctx context.Context, r HealthcheckRequest) (HealthcheckResponse, error)
  // criAPI and internal/cri gain:
  ExecSync(ctx context.Context, containerID string, cmd []string, timeout time.Duration) (exitCode int32, stdout, stderr []byte, err error)
  ```
  The `request` envelope gains `Start` and `Healthcheck`; `handle` accepts exactly one of the five.

- [ ] **Step 1: Write failing tests** (fake `criAPI`, as the existing server tests do).
  - `TestCreateStartsOnlyInitial`: a job whose main depends on `db` healthy → Create starts the pod and `db` only; images for every container (main included) are still pulled and registry-checked in Create.
  - `TestStartBuildsFromJob`: Start for `main` rebuilds the spec with `BuildPodSpec` and starts only `main` in the run's existing pod; Start for a name not in the job is refused; Start for a run with no pod is refused with detail `the run's sandbox is gone`.
  - `TestHealthcheckCMD`: `Test ["CMD","pg_isready","-U","t"]` → ExecSync cmd `[pg_isready -U t]`, timeout = `Timeout`; exit 0 → `Healthy`.
  - `TestHealthcheckShell`: `["CMD-SHELL","curl -f x"]` → `[/bin/sh -c curl -f x]`.
  - `TestHealthcheckFailOutputCapped`: exit 1 with 10 KiB of output → `!Healthy`, `len(Output) <= 4096`, `LogTail` set and ≤ 4096.
  - `TestHealthcheckExited`: container state not RUNNING → `Exited`, no ExecSync.
  - `TestHealthcheckExecError`: ExecSync returns an error (missing binary) → `Error` set, `Detail == "service \"db\"'s healthcheck could not run in its image"`, no runsc text in `Detail`.
  - `TestHealthcheckOnlyDeclared`: a Service with `Healthcheck == nil` → refused; the warden never runs a command the job didn't declare for that service.
- [ ] **Step 2: Run** `go test ./internal/warden/` — expect FAIL.
- [ ] **Step 3: Implement.** Factor the spec-building part of `doCreate` (cgroup parent, CDI device, `BuildPodSpec`) into a helper Start reuses; find the pod with `PodsLabelled({LabelRunID: id})` and the container with `ContainerStatus(podID, name)`. Start and Healthcheck take the run's lock like Stop and Status.
- [ ] **Step 4: Integration test** `TestComposeServicesIntegration` in `warden_integration_linux_test.go`: Create a job with service `db` (`postgres:18`, `POSTGRES_PASSWORD=t`, healthcheck `["CMD","pg_isready","-U","postgres"]`, interval 1s) and main (`postgres:18`, command `psql -h db -U postgres -c "select 1"`, env `PGPASSWORD=t`, depends `db` healthy); poll Healthcheck until Healthy; Start main; Status reaches Exited with code 0; a `sleep 60` check with a 2 s timeout returns `!Healthy` within 5 s. Run `just test-smaug ./internal/warden` — expect PASS.
- [ ] **Step 5: Commit** `warden: start containers and run healthchecks one at a time`, push.

### Task 7: Runner: answer at the pod, then wait for services

**Files:**
- Modify: `internal/runner/runner.go` (Backend), `internal/runner/store.go`, `internal/runner/lifecycle.go`, `internal/runner/commands.go`, `internal/limavm/backend.go`, `cmd/allmyram/run.go` (status help text)
- Create: `internal/runner/readiness.go`
- Test: `internal/runner/readiness_test.go`, `internal/runner/lifecycle_test.go`, `internal/runner/runner_test.go`, `internal/limavm/backend_test.go`

**Interfaces:**
- Consumes: Task 6's `StartRequest`, `HealthcheckRequest`, `HealthcheckResponse`; `job.Job.Startable`, `InitialStarts`.
- Produces:
  ```go
  // Backend gains:
  Start(ctx context.Context, r warden.StartRequest) error
  Healthcheck(ctx context.Context, r warden.HealthcheckRequest) (warden.HealthcheckResponse, error)
  const WaitingForServices State = "WaitingForServices" // active() includes it
  // Record gains: WaitingFor []string — services whose health a not-yet-started container waits on
  // statusLine gains: WaitingFor []string `json:"waiting_for,omitempty"`
  func (r *Runner) awaitServices(ctl *runCtl, rec Record, deadline <-chan time.Time) *outcome // nil once main has started
  // watch's signature becomes watch(ctl *runCtl, runID string, deadline <-chan time.Time) *outcome;
  // monitor creates the one time-limit timer and passes it to both.
  ```
  `limavm.Backend` and `limavm.WardenView` forward both calls like Stop and Status (the VM must be up; a missing VM is the same error Status gives).

- [ ] **Step 1: Write failing tests** (the fake backend in `runner_test.go` gains scripted Start/Healthcheck).
  - `TestSubmitAnswersBeforeHealthy`: a job whose main waits on `db` healthy → Submit returns the run ID while the fake's Healthcheck is still returning `!Healthy`; status shows `WaitingForServices` and `waiting_for: ["db"]`.
  - `TestWaitThenRun`: Healthcheck turns healthy on the 3rd call → Start(`main`) is called once, state becomes `Running`, `waiting_for` cleared, then the run ends normally.
  - `TestHealthRules` (table, fake clock or short durations): failures during `StartPeriod` don't count and checks run every `StartInterval`; after it, `Retries` consecutive failures at `Interval` → StartFailed; one success makes the service healthy for good (no more checks).
  - `TestServiceExitedWhileWaiting`: `Exited` → StartFailed with detail `service "db" exited before it was healthy` followed by `\n--- end of its log ---\n` and the tail.
  - `TestUnhealthyDetail`: detail is `service "db" did not become healthy after 3 checks: <output>` + the same log-tail suffix; total ≤ 9 KiB.
  - `TestServiceToServiceHealth`: `b` depends on `a` healthy, main on `b` started → `a` checked, then Start(`b`), then Start(`main`), in that order.
  - `TestCancelWhileWaiting`: Cancel during a Healthcheck call that blocks until its context ends → run `Cancelled` within one poll; the blocked call's context is cancelled.
  - `TestTimeLimitCoversWaiting`: limit shorter than the wait → `TimedOut`; with a Healthcheck call that blocks until its context ends, the run is `TimedOut` within one poll of the limit, and the blocked call's context was cancelled.
  - `TestReconcileWaiting`: a record left in `WaitingForServices` at start → stopped and recorded `RunnerRestarted`.
  - `TestAttachWhileWaiting`: attach to a waiting run blocks without error and streams once main starts.
  - `TestNoServicesUnchanged`: a job without services goes Starting → Running exactly as before (no Start or Healthcheck calls).
  - `TestLimaForwardsStartAndHealthcheck` in `internal/limavm`.
- [ ] **Step 2: Run** `go test ./internal/runner/ ./internal/limavm/` — expect FAIL.
- [ ] **Step 3: Implement.** In `start`, after Create: if `InitialStarts()` contains `MainContainer`, record `Running` as today; otherwise record `WaitingForServices` with `WaitingFor` set and launch the monitor. In `monitor`, create the deadline timer, call `awaitServices` when the record is waiting, then `watch`. `awaitServices` makes every backend call under a context that ends on Cancel, runner shutdown or the deadline, so none of them can hold the run past its limit.
- [ ] **Step 4: Run** `go test ./... && go vet ./...` — expect PASS.
- [ ] **Step 5: Commit** `runner: answer a submit at the pod and wait for services' health`, push.

### Task 8: `job/compose`: find, load and select

**Files:**
- Create: `job/compose/load.go`, `job/compose/select.go`
- Create: `job/compose/testdata/` (one directory per case, each with its Compose files)
- Test: `job/compose/load_test.go`
- Modify: `go.mod`, `go.sum` (compose-go v2.17.0)

**Interfaces:**
- Produces:
  ```go
  package compose
  type Options struct {
      Dir, RepoTop string            // discovery starts at Dir and stops at RepoTop
      Files        []string          // replaces discovery when set
      Service      string            // "" means "job"
      Command      []string          // replaces the job service's command
      Env          map[string]string // interpolation; nil means the process environment
  }
  type Result struct { Job job.Job; Files []string; Warnings []string }
  var ErrNoCompose = errors.New("compose: no Compose files found")
  type ServiceNotFoundError struct { Service string; Files []string }
  type Problem struct { Service, Field, Reason string }
  type RefusalError struct { Problems []Problem } // Error() lists every problem, one per line
  func Load(ctx context.Context, opts Options) (Result, error)
  ```
  `Load` returns a job that is not yet validated: `Image` may be empty and `Limits` are zero (the CLI fills them, then validates). This extends the spec's `Load(ctx, opts) (job.Job, error)` with the files read and the warnings, which the CLI prints.

- [ ] **Step 1: Write failing tests.**
  - `TestDiscovery`: `docker-compose.yml` found from a subdirectory; `compose.allmyram.yaml` beside it loaded last (its `image:` wins); `compose.override.yaml` merged per compose-go; nothing above `RepoTop` is read; no files → `ErrNoCompose`; `Files` set → only those, in order.
  - `TestSelection`: transpire's shape (copy of `transpire/docker-compose.yml` plus the spec's override in testdata) → services exactly `spanner-emulator-health`, `spanner-emulator`, `postgres` (transitive `depends_on`), in dependency order; `fake-gmail-server` (has `build:`) absent and not refused; profiles don't gate selection.
  - `TestMissingService`: `Service: "nope"` → `*ServiceNotFoundError` naming the files.
  - `TestInterpolation`: `${TAG}` from `Env`, and from the project's `.env` when `Env` lacks it; an `env_file:` inside the repo lands in the service's `Env`.
  - `TestJobService`: command replaced by `Command`; entrypoint kept unless set; `working_dir: /workspace/sub` → `WorkingDir "sub"`; `/elsewhere` → refused; the job service's Compose name becomes one of `Job.Aliases`.
  - `TestHealthcheckDefaults`: unset timings → 30s/30s/3 retries/0 start period/5s start interval; `test: NONE` and `disable: true` → `Healthcheck nil`.
  - `TestEntrypointForms`: `entrypoint: []` → `&[]string{}`; unset → nil; `command: []` on a service → `&[]string{}`.
- [ ] **Step 2: Run** `go test ./job/compose/` — expect FAIL.
- [ ] **Step 3: Implement** with `cli.NewProjectOptions`, `cli.WithWorkingDirectory`, `cli.WithDefaultConfigPath`, `cli.WithDotEnv`, the environment, and all profiles enabled; select with the project's `ForEachService([]string{svc}, …)` dependency walk, as nerdctl's `pkg/composer/run.go` does. Check every config file path is under `RepoTop`.
- [ ] **Step 4: Run** `go test ./job/compose/ && go vet ./...` — expect PASS; `CGO_ENABLED=0 go build ./...` succeeds.
- [ ] **Step 5: Commit** `compose: load a repo's Compose files into a job`, push.

### Task 9: `job/compose`: the field policy, ports and pads

**Files:**
- Create: `job/compose/fields.go`, `job/compose/pads.go`
- Test: `job/compose/fields_test.go`, `job/compose/pads_test.go`

**Interfaces:**
- Consumes: Task 8's `Problem`, `RefusalError`, `Result.Warnings`; `job.ParseBytes`, `job.ValidHostname`.
- Produces: no new exported names; `Load` applies the policy.

- [ ] **Step 1: Write failing tests**, one table each, using the spec's lists verbatim ('Translating a service').
  - `TestSilentFields`: published side of `ports`, `labels`, `restart: "no"`, `pull_policy: missing` and `if_not_present`, other `x-*` → no warning.
  - `TestWarnedFields`: `hostname`, `restart: always`, `mem_limit`, `cpus`, `deploy.resources`, `tmpfs`, a `tmpfs` volume, `init`, `stop_signal`, `stop_grace_period`, `logging`, `sysctls`, `ulimits`, `shm_size`, `security_opt`, `cap_drop`, `read_only`, and an unlisted field (e.g. `oom_score_adj`) → a warning `Ignoring: service db: <field>: <reason>`, and the job still loads; `hostname: dbhost` also lands in the service's `Aliases`.
  - `TestRefusedFields`: `build` with no image, a bind mount, `privileged`, `cap_add`, `devices`, `network_mode`, a non-default network, `pid`, `ipc`, `user`, `platform`, `extra_hosts`, `secrets`, `configs`, `condition: service_completed_successfully`, GPU `deploy.resources.reservations.devices`, `pull_policy: always` (and `never`, `build`, `daily`), a named volume at `/workspace` or `/workspace/cache` → `*RefusalError` whose single problem names the service and field; two refused fields in two services → both reported at once.
  - `TestDependsOnExtras`: `required: false` or `restart: true` on a dependency → warning, dependency kept.
  - `TestNames`: a service named `db_1` or `Main` → refused (not a DNS label / reserved); a `container_name` or alias failing `ValidHostname` → refused.
  - `TestPortClash`: `a` exposes 5432/tcp and `b` publishes `"5433:5432"` → refused, problem names both services and `5432/tcp`; 5432/tcp and 5432/udp → allowed.
  - `TestPads`: `volumes: {uv-cache: {x-allmyram: {pad: {scope: global, max: 10G}}}}` mounted `uv-cache:/cache/uv:ro` on the job service → `job.Pad{Name: "uv-cache", Scope: PadGlobal, Path: "/cache/uv", ReadOnly: true, SoftMaxBytes: 10 << 30}`; default scope `repo`; a pad volume on another service → refused; a non-pad volume on one service → nothing in the job, no warning; a non-pad volume on two selected services → refused ("shared between db and job").
- [ ] **Step 2: Run** `go test ./job/compose/` — expect FAIL.
- [ ] **Step 3: Implement** the three lists as one table in `fields.go` mapping each compose-go `ServiceConfig` field to silent, warn (with its reason text) or refuse (with its reason text), so the reference page (Task 11) can be checked against it.
- [ ] **Step 4: Run** `go test ./job/compose/` — expect PASS.
- [ ] **Step 5: Commit** `compose: warn about uncertain fields, refuse known ones, map pads`, push.

### Task 10: `allmyram run` reads Compose

**Files:**
- Modify: `cmd/allmyram/run.go`, `internal/snapshot/snapshot.go` (export `TopLevel`)
- Test: `cmd/allmyram/run_test.go`, `internal/snapshot/snapshot_test.go`

**Interfaces:**
- Consumes: `compose.Load`, `compose.ErrNoCompose`, `*compose.ServiceNotFoundError`, `job.ParseBytes`.
- Produces:
  ```go
  func TopLevel(ctx context.Context, dir string) (string, error) // internal/snapshot: git rev-parse --show-toplevel
  type padFlag struct { Pad job.Pad; SetRO, SetFresh, SetMax bool } // what parsePad now returns
  func mergePads(fromCompose []job.Pad, flags []padFlag) ([]job.Pad, error)
  ```
  New flags: `--compose-file FILE` (repeatable), `--no-compose`, `--service NAME` (default `job`), `--dry-run`.

- [ ] **Step 1: Write failing tests** (`parseRunFlags` against testdata repos made with `git init` in `t.TempDir()`).
  - `TestRunCompose`: in a repo with the spec's transpire-shaped files, `run --runner smaug -- just check` builds a job with image from `compose.allmyram.yaml`, command `[just check]`, three services; Compose warnings printed to stderr.
  - `TestRunFlagsOverCompose`: `--image`, `--env K=V`, `--workdir sub` replace or add to the job service's; `--memory 12G` sets limits.
  - `TestRunNoJobService`: Compose present, no `job` service, `--image x` → runs as today with stderr notice `found Compose files (docker-compose.yml) but no service named "job"; running --image without services`; with `--service job` given explicitly → refused.
  - `TestRunNoImage`: job service without `image:` and no `--image` → refused `service "job" has no image; set image: or pass --image` (Review Focus).
  - `TestRunNoCompose`: `--no-compose` ignores Compose files; no Compose files → as today.
  - `TestMergePads`: Compose pad `uv-cache` global max 10G + `--global-pad uv-cache:/cache/uv:fresh` → fresh, max kept; `--pad uv-cache:/cache/uv` (repo scope) → refused `scope mismatch`; a flag pad with a new name is appended.
  - `TestDryRun`: `run --dry-run -- true` with no `--runner` prints the job as JSON on stdout, exit 0, no network; the JSON decodes to the same `job.Job`.
  - `TestEntrypointKeptWithoutCompose`: `--no-compose --image x -- cmd` → `Entrypoint == nil`, `Command == [cmd]` (the command goes to the image's entrypoint, per the spec).
- [ ] **Step 2: Run** `go test ./cmd/allmyram/ ./internal/snapshot/` — expect FAIL.
- [ ] **Step 3: Implement.** `--runner` is required unless `--dry-run`; update `run`'s usage text to describe Compose discovery and the four flags.
- [ ] **Step 4: Run** `go test ./... && go vet ./...` — expect PASS.
- [ ] **Step 5: Commit** `cli: build run's job from the repo's Compose files`, push.

### Task 11: Documentation

**Files:**
- Create: `docs/reference/compose.md` (the used / silent / warned / refused lists, from `job/compose/fields.go`)
- Modify: `docs/how-to/run-a-job.md` (a "Run with your Compose services" section, the entrypoint change), `docs/reference/cli.md` (new flags; `waiting_for` and `WaitingForServices` in status), `docs/explanation/how-allmyram-runs.md` (shared localhost, readiness in the runner, hosts file, file-backed overlays), `docs/superpowers/specs/2026-11-22-allmyram-design.md` ('Follow-up designs': job spec format points to the Compose design), `zensical.toml` nav if pages are listed there

- [ ] **Step 1: Write the pages**, checking every field named in `docs/reference/compose.md` against `fields.go`'s table.
- [ ] **Step 2: Run** `just docs-build` — expect "No issues found".
- [ ] **Step 3: Commit** `docs: describe jobs that run with their Compose services`, push.

### Task 12: Acceptance on smaug and the Mac

**Files:**
- Create: `docs/acceptance/compose-jobs.md`

- [ ] **Step 1: Install** the branch's build on smaug (`deploy/linux/install.sh`; check the installed binary's `vcs.revision` matches the branch head) and on the Mac (`allmyram install`).
- [ ] **Step 2: Run, in a scratch repo** holding a `compose.yaml` with `db` (`postgres:18`, healthcheck `pg_isready`, a named volume for `/var/lib/postgresql`) and a `job` service (`postgres:18`, `depends_on: {db: {condition: service_healthy}}`, `PGPASSWORD`), `allmyram run --runner smaug -- psql -h db -U postgres -c 'select 1'`. Record: exit 0; `allmyram status` during the wait showed `WaitingForServices` with `waiting_for: ["db"]`; Ctrl-C during the wait gave exit 130 promptly; `--dry-run` output; one warned and one refused field's messages.
- [ ] **Step 3: Repeat on the Mac runner** without pads; record the same.
- [ ] **Step 4: In transpire**, run `allmyram run --dry-run -- just check` with the spec's override file and record the resolved services. Running `just check` itself waits on a toolchain image (out of scope); say so.
- [ ] **Step 5: Write** `docs/acceptance/compose-jobs.md`, `just docs-build`, commit `docs: record the Compose jobs acceptance`, push.
