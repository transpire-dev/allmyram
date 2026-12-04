# Job Slices Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Move each job's cgroup out of the warden's unit into a transient systemd slice, so a warden or containerd restart with jobs running comes back at once (kata allmyram#befb).

**Architecture:** containerd and runsc switch to the systemd cgroup driver. The warden asks systemd over D-Bus for `allmyram-jobs-r_<hex>.slice` (under a static `allmyram-jobs.slice`) with the job's limits, passes its name as the pod's `cgroup_parent`, and stops it after teardown. A polkit rule lets the unprivileged `allmyram-warden` user start and stop exactly those slices. Install, uninstall, the Mac VM image and the integration tests follow.

**Tech Stack:** Go, `github.com/coreos/go-systemd/v22/dbus` on `github.com/godbus/dbus/v5`, systemd, polkit, containerd 2.4.2, runsc release-20261116.0.

**Spec:** `docs/superpowers/specs/2026-12-03-job-slices-design.md`. Evidence and exact settings: `docs/experiments/32-job-cgroups-in-systemd-slices.md` (read its "Question 1" and "What it changes").

## Global Constraints

- Static parent slice: `allmyram-jobs.slice`. Job slice: `allmyram-jobs-r_<16 hex>.slice`, the run ID `r-<16 hex>` with its dash as `_`.
- Job slice properties: `MemoryMax` = `MemoryBytes`, `MemorySwapMax` = 0, `CPUQuotaPerSecUSec` = `CPUMillis` × 1000, `CPUWeight` = 0, `TasksMax` = `Pids`, all D-Bus type `t` (uint64).
- polkit rule: `/etc/polkit-1/rules.d/50-allmyram.rules`, the experiment's rule verbatim: user `allmyram-warden`, action `org.freedesktop.systemd1.manage-units`, unit `^allmyram-jobs-r_[0-9a-f]{16}\.slice$`, verb `start` or `stop`.
- containerd: `SystemdCgroup = true` under the runc runtime's `options`. runsc: `systemd-cgroup = "true"` under `[runsc_config]`. They ship with the warden change, never apart.
- `allmyram-warden.service` loses `Delegate=yes`, `DelegateSubgroup=warden`, `KillMode=process`. `allmyram-containerd.service` keeps `KillMode=process` and `Delegate=yes`.
- `runner.json`: `jobs_cgroup` = `/sys/fs/cgroup/allmyram.slice/allmyram-jobs.slice`, `warden_cgroup` = `/sys/fs/cgroup/allmyram.slice/allmyram-warden.service`.
- Warden config: `job_slice` (required) replaces `cgroup_root` and `self_cgroup`.
- No dev host: `deploy/linux/dev-host.sh` and `internal/devhost` are deleted; integration tests run on an installed runner as `allmyram-warden` / `allmyram-runner`.
- Commits: `subsystem: imperative summary`, ending `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`. Never skip hooks. Push `wip/job-slices` after each commit; never push main. Answer each roborev review.
- Linux integration tests run with `just test-linux HOST PKG USER` (Task 5); the hosts are `smaug` (Debian 13, systemd 257, ZFS) and `onyx` (Bazzite, systemd 262, SELinux enforcing, btrfs).

## Review Focus

1. A job slice whose Start succeeded but whose Create fails later: the undo stops the slice; no slice is left loaded (Task 2 test `TestCreateFailureStopsSlice`).
2. Stop on a run whose slice is already gone (a retried Stop, or a run that never got one): succeeds, no error (Task 1 `TestStopAbsentSliceIsNil` on hosts, Task 2 `TestStopWithoutSlice`).
3. polkit refusing a name outside the rule (a warden bug or a hostile config): the start fails with an error naming the slice, not a hang (Task 1 integration `TestStartOutsideRuleRefused`).
4. An upgrade with a job running under the old layout: the runner records `RunnerRestarted`, the warden comes back `active` (Task 6 acceptance, step 3).
5. `CPUWeight=0` on systemd 257 (smaug) writes `cpu.idle` 1 (Task 1 integration `TestSliceCarriesLimits`, run on smaug).

---

### Task 1: `internal/jobslice`

**Files:**
- Create: `internal/jobslice/jobslice_linux.go`, `internal/jobslice/usage_linux.go`
- Create: `internal/jobslice/jobslice_linux_test.go`, `internal/jobslice/jobslice_integration_linux_test.go` (build tag `integration`)
- Move: `ReadUsage`/`Usage` and their tests from `internal/cgroup` into `usage_linux.go` (delete `internal/cgroup` in Task 2, once nothing imports it)
- Modify: `go.mod`, `go.sum` (`github.com/coreos/go-systemd/v22`)

**Interfaces:**
- Produces:
  - `func Name(parent, runID string) string` — `Name("allmyram-jobs.slice", "r-0123456789abcdef") == "allmyram-jobs-r_0123456789abcdef.slice"`
  - `func Dir(parent, runID string) string` — the slice's cgroup directory under `/sys/fs/cgroup`, nesting by dashes as systemd does: `/sys/fs/cgroup/allmyram.slice/allmyram-jobs.slice/allmyram-jobs-r_0123456789abcdef.slice`
  - `func ValidParent(parent string) error` — accepts `^[a-z0-9]+(-[a-z0-9]+)*\.slice$`
  - `func Properties(runID string, l job.Limits) []dbus.Property` — `Description` "allmyram job <runID>" plus the Global Constraints properties
  - `type Slices struct` with `func Open(ctx context.Context, parent string) (*Slices, error)` (system bus), `Start(ctx, runID string, l job.Limits) error`, `Stop(ctx, runID string) error`, `Name(runID string) string`, `Dir(runID string) string`, `Close() error`
  - `type Usage struct{ MemoryPeak, MemoryCurrent, CPUUsec int64 }`, `func ReadUsage(dir string) (Usage, error)` (unchanged behaviour)

- [ ] **Step 1: Write the failing unit tests** in `jobslice_linux_test.go`: `TestName`, `TestDir` (the values above, and parent `a-b.slice` → `/sys/fs/cgroup/a.slice/a-b.slice/a-b-r_….slice`), `TestValidParent` (accepts `allmyram-jobs.slice`; refuses `""`, `allmyram-jobs`, `-x.slice`, `a/b.slice`, `a--b.slice`), `TestProperties` (for `Limits{MemoryBytes: 268435456, CPUMillis: 500, Pids: 128}`: `MemoryMax`=268435456, `MemorySwapMax`=0, `CPUQuotaPerSecUSec`=500000, `CPUWeight`=0, `TasksMax`=128, each a `uint64` variant). Move the existing `ReadUsage` tests over.
- [ ] **Step 2: Run** `go test ./internal/jobslice/` — Expected: FAIL (undefined names).
- [ ] **Step 3: Implement.** `Start` calls `StartTransientUnitContext(ctx, name, "fail", props, ch)` and waits for the job result on `ch` (or `ctx`); a result other than `"done"` is an error naming the slice and result. `Start` and `Stop` refuse a run ID not matching `^r-[0-9a-f]{16}$`. `Stop` calls `StopUnitContext(ctx, name, "replace", ch)` and waits; a `org.freedesktop.systemd1.NoSuchUnit` D-Bus error is success.
- [ ] **Step 4: Run** `go test ./internal/jobslice/ && go vet ./internal/jobslice/` — Expected: PASS.
- [ ] **Step 5: Write the integration tests** (run in Task 5, once installs carry the rule), each reading `job_slice` from `/etc/allmyram/warden.json`: `TestSliceCarriesLimits` (Start with the Step 1 limits; the files in `Dir` read `memory.max` 268435456, `memory.swap.max` 0, `cpu.max` `50000 100000`, `cpu.idle` 1, `pids.max` 128; Stop; `Dir` is gone), `TestStopAbsentSliceIsNil`, `TestStartOutsideRuleRefused` (a `Slices` opened with parent `allmyram-other.slice`: Start fails within 10 s with an error containing the slice's name). Check they compile: `GOOS=linux go vet -tags integration ./internal/jobslice/`.
- [ ] **Step 6: Commit** `jobslice: start and stop a job's systemd slice`.

### Task 2: The warden uses job slices

**Files:**
- Modify: `internal/warden/config.go` (`JobSlice string \`json:"job_slice"\``; drop `CgroupRoot`, `SelfCgroup`), `internal/warden/server.go`, `internal/warden/podspec.go` (comment only if it names cgroupfs), `internal/warden/server_test.go`, `internal/warden/workspace_vm_test.go`
- Modify: `internal/vmpayload/vmpayload.go` (+ its test), `deploy/linux/warden.json`, `internal/hostrender/testdata/runner/warden.json`, `deploy/vmimage/check.sh` (its heredoc warden.json)
- Delete: `internal/cgroup/`

**Interfaces:**
- Consumes: Task 1's `jobslice.Open`, `Slices`, `ReadUsage`, `ValidParent`.
- Produces: `type jobSlices interface { Start(ctx context.Context, runID string, l job.Limits) error; Stop(ctx context.Context, runID string) error; Name(runID string) string; Dir(runID string) string }`; `func newServer(cfg ServerConfig, api criAPI, slices jobSlices) *server`. The test double `dirSlices` (in `server_test.go`) makes and removes `Dir` under a temp root and records calls; it replaces `cgroup.AllowPlainDirForTests`.

- [ ] **Step 1: Write the failing tests.** Rework the tests that used `CgroupRoot`, `AllowPlainDirForTests` or `cgroupParent` onto `dirSlices`; add:
  - `TestCreatePassesSliceAsCgroupParent`: the sandbox config's `CgroupParent` equals `slices.Name(run)`.
  - `TestCreateFailureStopsSlice`: a CRI `RunPod` failure leaves `dirSlices` with Start then Stop for the run.
  - `TestStopWithoutSlice`: Stop on a run with no slice dir returns zero usage and no error, and calls `slices.Stop`.
  - `TestStopReturnsFinalUsage` reads usage from `slices.Dir(run)` before `Stop`.
  - `validateConfig` cases: missing `job_slice` → "job_slice is not configured"; `job_slice` "x" → refused via `ValidParent`.
  - The vmpayload test expects `JobSlice: "allmyram-jobs.slice"`; the hostrender golden `warden.json` has `"job_slice": "allmyram-jobs.slice"` and no cgroup fields.
- [ ] **Step 2: Run** `go test ./internal/warden/ ./internal/vmpayload/ ./internal/hostrender/` — Expected: FAIL.
- [ ] **Step 3: Implement.** `Serve` opens `jobslice.Open(ctx, cfg.JobSlice)` after `validateConfig` and closes it on return. Create calls `slices.Start` where `cgroup.Create` was, with `slices.Stop` as its undo; `podSpec` passes `slices.Name(runID)` as the cgroup parent; `runUsage` and `stopRest` read `jobslice.ReadUsage(slices.Dir(runID))` (stopRest only when the dir exists, as now) and `stopRest` always calls `slices.Stop`. Delete `enterLeafCgroup`, `enableControllers`, `jobControllers`, `cgroupParent`, `cgroupMount`, and `internal/cgroup`.
- [ ] **Step 4: Run** `go test ./... && GOOS=linux go vet -tags integration ./... && GOOS=darwin go build ./...` — Expected: PASS except `internal/vmimage`'s staged-sources test if `check.sh` is in it (it isn't today; if it fails, note it for Task 4).
- [ ] **Step 5: Commit** `warden: put each job in its own systemd slice`.

### Task 3: Deploy files, install and uninstall

**Files:**
- Create: `deploy/linux/allmyram-jobs.slice` (`[Unit]` with `Description=allmyram: the confined jobs, one slice each`), `deploy/linux/50-allmyram.rules` (the experiment's rule, with a comment saying what it allows and why)
- Modify: `deploy/linux/containerd.toml`, `deploy/linux/allmyram-runsc.toml`, `deploy/linux/allmyram-warden.service`, `deploy/linux/allmyram.slice` (description and comment: the warden and, under `allmyram-jobs.slice`, the jobs; drop the Delegate note), `deploy/linux/runner.json`
- Modify: `internal/hostrender/hostrender.go` (`Runner` adds `/etc/systemd/system/allmyram-jobs.slice` and `/etc/polkit-1/rules.d/50-allmyram.rules`, both 0644; `MacImage` adds `usr/lib/systemd/system/allmyram-jobs.slice` and `etc/polkit-1/rules.d/50-allmyram.rules`), its testdata and test
- Modify: `internal/hostinstall/plan.go` / `facts_linux.go` (runner needs `pkcheck` on PATH; the existing `missingTools` message), `internal/hostinstall/apply_runner_linux.go`, `internal/hostinstall/uninstall_linux.go`, their tests
- Modify: `docs/reference/linux-runner.md`

**Interfaces:**
- Produces: `func endOldLayoutJobs(stdout io.Writer) (ended bool, err error)` in `apply_runner_linux.go`; `oldJobsCgroup = "/sys/fs/cgroup/allmyram.slice/allmyram-warden.service/jobs"`.

- [ ] **Step 1: Write the failing tests:** hostrender goldens for every changed file and the two new ones in `Runner` and `MacImage`; `TestRunnerNeedsPkcheck` (plan with `Tools["pkcheck"]=false` for a runner fails with "missing commands: pkcheck"; a sink-only plan doesn't ask for it); `runnerUnitFiles` includes `allmyram-jobs.slice`; the runner's uninstall removes `/etc/polkit-1/rules.d/50-allmyram.rules`.
- [ ] **Step 2: Run** `go test ./internal/hostrender/ ./internal/hostinstall/` — Expected: FAIL.
- [ ] **Step 3: Implement.** In `ApplyRunner`, after the files are written and before `restartUnits`: if `oldJobsCgroup` exists, `endOldLayoutJobs` stops `allmyram-runner` (its shutdown records active runs as `RunnerRestarted`), calls `removePods`, prints `ended the old layout's jobs: removed N pods` (make `removePods` return its count), and ensures `allmyram-runner` is in `restart` when joined so it starts again. Update `uninstallRunner`'s ordering comment (shims sit in `allmyram-containerd.service`, sandboxes in job slices). `go test ./internal/vmimage/` now fails on staged sources: expected, Task 4 repins.
- [ ] **Step 4: Run** `go test ./... > /tmp/t3-test.log 2>&1; echo exit=$?` (any writable path) and read every `FAIL` line — Expected: the only failing package is `internal/vmimage`: `TestStagedSourcesArePinned` and `TestImageBuiltFromCurrentInputs`, both passing again after Task 4.
- [ ] **Step 5: Commit** `deploy: run jobs in systemd slices on Linux runners and the Mac VM`.

### Task 4: Rebuild and repin the Mac VM image

Run on the laptop (it builds through Lima). **Publishing is outward-facing: stop and ask Gavin before Step 4.**

**Files:**
- Modify: `deploy/components.toml` (image `mac`'s revision 3 → 4), `internal/vmimage/vmimage.go` (`File`, `URL`, `SHA512`, `ComponentsDigest`, `RenderedDigest`, comment's revision, `stagedSources`)

- [ ] **Step 1:** Bump the revision; `just vm-image` — Expected: `dist/vmimage/allmyram-vm-2150.15.0-4.raw.zst`, and `manifest.txt` lists `polkitd`.
- [ ] **Step 2:** `just vm-image-check` — Expected: its checks pass with the new warden (check.sh's `job_slice` config from Task 2), including the warden `active`.
- [ ] **Step 3:** Repin `internal/vmimage` to revision 4: `File`, `URL`, `SHA512`, `ComponentsDigest`, `RenderedDigest` (build.sh prints them) and the new staged-source hashes; `go test ./...` — Expected: PASS, all packages.
- [ ] **Step 4 (with Gavin's go-ahead):** `just vm-image-publish`.
- [ ] **Step 5: Commit** `vmimage: rebuild the Mac image with job slices`.

### Task 5: Integration tests on installed runners

**Files:**
- Delete: `deploy/linux/dev-host.sh`, `internal/devhost/`; the `dev-host.sh` line in `deploy/linux/README.md`
- Modify: `justfile` (`test-linux HOST PKG USER`: as now, but the last step runs the binary through `sudo -u {{USER}}` from a directory that user can read, e.g. `/tmp/allmyram-test-<pkg>` copied there and removed after; `test-gpu` runs as `allmyram-warden` the same way), `internal/warden/warden_integration_linux_test.go`, `internal/warden/warden_gpu_integration_linux_test.go`, `internal/runner/pads_integration_linux_test.go`

- [ ] **Step 1: Rewrite the tests.** `startDevWarden` → `startTestWarden`: reads the installed `/etc/allmyram/warden.json` with `ParseConfig`; uses its `cri_socket`, `job_slice` (and `gpu` for the GPU test); staging, workspaces and logs in `os.MkdirTemp("/var/lib/allmyram/warden", "test-")`, removed in cleanup; `AllowedUID`/`RunnerUID`/`RunnerGID` = the test's own uid/gid (`allmyram-warden`). Assertions that checked `CgroupRoot/<run>` check `jobslice.Dir(jobSlice, run)` instead. The pads test makes its dir with `os.MkdirTemp("/var/lib/allmyram/runner", "pads-test-")`. A missing `warden.json` fails with "run allmyram-warden install on this host first".
- [ ] **Step 2: Run locally** `GOOS=linux go vet -tags integration ./... && go test ./...` — Expected: PASS.
- [ ] **Step 3: Commit** `test: run the Linux integration tests on an installed runner`. Running them needs Task 6's installs.

### Task 6: Acceptance on onyx, smaug and the Mac mini

Record every step's commands and output in `docs/acceptance/job-slices.md`. Gavin runs anything needing his sudo password or Touch ID.

- [ ] **Step 1:** `just build-linux`; on each host start a long job through the runner (old layout), then stage the new binaries and run `sudo …/allmyram-warden install`. Expected: `ended the old layout's jobs: removed N pods`, the job recorded `RunnerRestarted`, all units `active`, `egress self-check: passed`, `/etc/polkit-1/rules.d/50-allmyram.rules` present.
- [ ] **Step 2:** `just test-linux HOST ./internal/jobslice allmyram-warden`, `… ./internal/warden allmyram-warden`, `… ./internal/runner allmyram-runner` on both hosts — Expected: PASS.
- [ ] **Step 3:** A real job running; `systemctl restart allmyram-warden`, then `systemctl restart allmyram-containerd`. Expected: both `active` at once, no "Device or resource busy" in the journal, the job finishes with its own exit code; `systemd-cgls /allmyram.slice` shows its sandbox under `allmyram-jobs.slice`; onyx: 0 AVC denials since the install.
- [ ] **Step 4:** Runner metrics: the sink shows job memory/CPU for the run.
- [ ] **Step 5:** `sudo allmyram-warden uninstall --role runner` on onyx, then reinstall. Expected: no `allmyram-jobs*` unit, no rule file after uninstall; reinstall `active`.
- [ ] **Step 6:** smaug: remove `/var/lib/allmyram-dev` (and its ZFS dataset `minipool/allmyram-dev`, with Gavin's OK), `rmdir /sys/fs/cgroup/allmyram-dev`, `gpasswd -d <Gavin's user> allmyram-warden`.
- [ ] **Step 7:** Mac mini: install the darwin build, run a job, `limactl shell` into the VM and restart the warden mid-job. Expected as Step 3.
- [ ] **Step 8: Commit** `docs: record the job slices acceptance runs`.
