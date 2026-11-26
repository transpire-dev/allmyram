# Scratch Pads Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Jobs on Linux runners can name scratch pads that carry files over between jobs, each job getting its own copy-on-write clone that becomes the pad's next version when it ends.

**Architecture:** The runner owns a pad store under `/var/lib/allmyram/runner/pads`. Before Create it clones each requested pad into `<staging>/<runID>.pads/<name>`; the warden moves that directory in and out beside the workspace and bind-mounts each pad into the main container. After the sandbox is stopped, the runner sanitizes, flushes and publishes each writable clone, records the results on the run record, and deletes old versions while free space is under a floor.

**Tech Stack:** Go; `github.com/otiai10/copy` v1.14.1 (already in go.mod) for cloning; `golang.org/x/sys/unix` for `FICLONE` and `statfs`; `github.com/google/renameio/v2` (already in go.mod) for pointer files.

**Spec:** `docs/superpowers/specs/2026-11-25-scratch-pads-design.md`. Evidence: experiments 25 and 26 in `docs/experiments.md`.

## Global Constraints

- Nothing about pads needs root at run time.
- Pads are Linux-only: a runner with no `pads_root` in its config refuses any job that asks for a pad, with a reason. (macOS runners, on Plan 2's branch, set none.)
- Pad names: `^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`. At most 8 pads per job. A name appears once per job, across both scopes.
- Pad paths: absolute and `path.Clean`-clean; not `/`, `/tmp`, `/workspace`, under `/workspace`, an ancestor of `/workspace`, or under `/proc`, `/sys`, `/dev`; no two pads' paths equal or nested. `fresh` with `ro` is refused (nothing would be published).
- Branch: at most 255 bytes, no NUL or control characters; empty means a detached HEAD.
- Cloning: `copy.Copy(src, dst, copy.Options{NumOfWorkers: 16, PreserveTimes: true})`.
- Publish on Completed, Error, OOMKilled and TimedOut; never on Cancelled, StartFailed or RunnerRestarted.
- Free-space floor for pads: the smaller of 10% of the pads filesystem and 40 GiB, overridable by `pads_free_floor_bytes` in the runner config.
- `attach` waits at most 30 s after the output for pad results.
- Commit subjects are `subsystem: imperative summary`, never Conventional Commits. Test output must be pristine.

## Review Focus

- A job leaves a Unix socket or FIFO in a writable pad (sccache, dmypy): the published version has no such entry, and the next clone succeeds. Test in Task 2.
- A job leaves a `0000` directory, or a `0555`/`0444` tree like Go's module cache, in a pad: publishing, cloning that version, and deleting it all succeed as the runner's user. Test in Task 2.
- Two runs on one branch publish in turn while a third is cloning from the first's version: the later publish is the branch's latest, the replaced version is deleted only after the clone finishes, and no pointer ever names a missing version. Test in Task 2.
- The runner dies mid-publish: the next start removes the unfinished publish directory, and the pad's pointer still names a complete version. Test in Task 2 (sweep) and Task 3 (Reconcile calls it).
- Free space is under the floor and the only version left that could go is the one just published: it is kept and the runner logs that pads are over budget. Test in Task 2.

---

### Task 1: The pad list on a job

**Files:**
- Modify: `internal/job/job.go` (Job, jobWire, Validate)
- Test: `internal/job/job_test.go`

**Interfaces:**
- Produces:
  ```go
  type PadScope string
  const (PadRepo PadScope = "repo"; PadGlobal PadScope = "global")
  const MaxPads = 8
  type Pad struct {
      Name         string   `json:"name"`
      Scope        PadScope `json:"scope"`
      Path         string   `json:"path"`
      ReadOnly     bool     `json:"read_only,omitempty"`
      Fresh        bool     `json:"fresh,omitempty"`
      SoftMaxBytes int64    `json:"soft_max_bytes,omitempty"` // 0: the runner's default
  }
  // Job gains: Pads []Pad `json:"pads,omitempty"`
  func ValidBranch(branch string) error
  ```

- [ ] **Step 1: Write the failing tests.** `TestValidatePads`, table-driven over `Job.Validate()` with one valid pad as the base: accepts repo and global pads, `ro`, `fresh`, `SoftMaxBytes > 0`; refuses with an error naming the pad: a bad name (`""`, `"Uv"`, `"-x"`, 64 chars), an unknown scope, 9 pads, a duplicate name across scopes, paths `relative`, `/a/../b` (not clean), `/`, `/tmp`, `/workspace`, `/workspace/x`, `/proc/x`, `/sys`, `/dev/shm`, two pads at `/a` and `/a/b`, `fresh` with `ReadOnly`, negative `SoftMaxBytes`. `/workspace-cache` and `/tmpcache` are accepted. `TestPadsSurviveJSON`: a job with pads round-trips through `json.Marshal`/`Unmarshal` unchanged, and `ContentHash` differs when a pad differs. `TestValidBranch`: accepts `""`, `main`, `feat/x`; refuses 256 bytes, `a\x00b`, `a\nb`.
- [ ] **Step 2: Run** `go test ./internal/job/` → FAIL (no `Pad`).
- [ ] **Step 3: Implement** the types, `Validate` rules (in a `validatePads` helper) and `ValidBranch`; add `Pads` to `jobWire` and both JSON methods.
- [ ] **Step 4: Run** `go test ./internal/job/` → PASS.
- [ ] **Step 5: Commit** `job: describe the scratch pads a job asks for`.

### Task 2: The pad store

The store knows nothing of runs: it clones versions out, publishes clones in, and keeps the disk above a floor.

**Files:**
- Create: `internal/runner/pads.go`, `internal/runner/pads_linux.go` (`canReflink`, `syncfs`), `internal/runner/pads_other.go` (`canReflink` returns false; `syncfs` is a no-op)
- Test: `internal/runner/pads_test.go`

**Interfaces:**
- Consumes: `job.Pad`, `job.PadScope` (Task 1); `makeRemovable(dir string) error` (existing, `lifecycle.go`).
- Produces:
  ```go
  type padStore struct {
      root      string
      log       *slog.Logger
      floor     func() (uint64, error)   // bytes that must stay free; production: floorFor(root, override)
      freeBytes func() (uint64, error)   // production: statfs on root
      clone     func(src, dst string) error // production: cloneTree; tests may block it
      // unexported: mu, inUse map[string]int (version dir -> clones in flight)
  }
  type padRef struct{ Scope job.PadScope; Repo, Name, Branch string } // Repo "" for global; Branch ignored for global
  type PadResult struct {
      Name        string       `json:"name"`
      Scope       job.PadScope `json:"scope"`
      Published   bool         `json:"published"`
      Bytes       int64        `json:"bytes,omitempty"`
      OverSoftMax bool         `json:"over_soft_max,omitempty"`
      Copied      bool         `json:"copied,omitempty"` // the filesystem can't clone
      Error       string       `json:"error,omitempty"`  // why it wasn't published; no host paths
  }
  func newPadStore(root string, log *slog.Logger, floorOverride uint64) (*padStore, error) // creates root
  func (p *padStore) cloneOut(ctx context.Context, ref padRef, fresh bool, dst string) error
  func (p *padStore) publish(ref padRef, clone string, softMax int64) (bytes int64, err error)
  func (p *padStore) enforceFloor(keep string) // keep: the version dir the caller just published
  func (p *padStore) sweepUnfinished() error
  func floorFor(path string, override uint64) (uint64, error) // min(10% of fs, 40 GiB) unless override > 0
  func cloneTree(src, dst string) error                      // the Global Constraints' copy.Copy call
  func canReflink(dir string) bool                           // FICLONE of a flushed 64 KiB file between two temp files in dir
  ```

**Decisions:**
- Layout: `<root>/repo/<repo>/<name>/` and `<root>/global/<name>/`, each with `versions/<id>/` (id: unix nanoseconds plus 4 random hex, so names sort by age), `pointers/<key>` files holding a version id, and `tmp/`. Pointer keys: `branch-<hex of branch>`, `detached`, `global`. Pointers are written with `renameio.WriteFile`.
- Source (`cloneOut`): `fresh` → empty dir; global → `pointers/global`; repo → `pointers/branch-<hex>` (or `detached`), else the newest named-branch pointer's version by pointer mtime (never `detached`), else empty. A pointer naming a missing version is ignored. The source version is held in `inUse` for the duration of the clone, and its directory mtime set to now (last used).
- `publish`: walk the clone with `filepath.WalkDir` (no symlink following): remove sockets, FIFOs and devices; `chmod` files to add `u+r` and directories `u+rx`; sum sizes counting each `(dev, ino)` once. Then `syncfs(root)`, `os.Rename(clone, versions/<new id>)`, write the pointer, and delete the replaced version unless it is in `inUse` (then it is left to `enforceFloor`). Returns the apparent size.
- `enforceFloor`: while `freeBytes() < floor()`, delete the least recently used version (by version dir mtime), versions over their pad's soft max first (`publish` records over-ness in `versions/<id>.over`, an empty marker), never `keep` or a version in `inUse`; deleting removes every pointer naming it first, then `makeRemovable` + `os.RemoveAll`. If nothing is left to delete, log `pads are over their free-space floor` once per call.
- `sweepUnfinished`: remove every `tmp/*` and every version no pointer names and not in `inUse`.

- [ ] **Step 1: Write the failing tests** (byte copies stand in for clones on the laptop; nothing here needs reflink):
  - `TestCloneOutPicksTheSource`: branch version wins; another branch's newer version when the branch has none; `detached` never seeds a named branch; `fresh` gives an empty dir; global uses `pointers/global`; a pointer to a missing version falls through.
  - `TestPublishBecomesLatest`: two publishes on one branch → the pointer names the second; the first version dir is gone.
  - `TestPublishWaitsForClonesInFlight`: start `cloneOut` from v1 with a `cloneTree` stub blocked on a channel, publish v2, assert v1 still exists, release, `enforceFloor("")` with a large free space → v1 removed by `sweepUnfinished`.
  - `TestPublishSanitizes`: a clone holding a Unix socket (`net.Listen("unix", ...)`), a FIFO (`syscall.Mkfifo`), a `0000` dir with a file, and a `0555` dir holding a `0444` file → published version has no socket or FIFO, the `0000` dir is `0500`, the `0555`/`0444` modes are unchanged; then `cloneOut` of that version and deleting it both succeed.
  - `TestPublishCountsHardLinksOnce`: two links to one 1000-byte file → `bytes == 1000`.
  - `TestEnforceFloor`: with `freeBytes` stubbed low, versions over soft max go first, then oldest; `keep` and in-use versions survive; their pointers are removed with them; when only `keep` remains the log holds `pads are over their free-space floor`.
  - `TestSweepUnfinished`: a leftover `tmp/x` and an unpointed version are removed; a pointed version stays.
  - `TestFloorFor`: override wins; else min(10%, 40 GiB) from a stubbed statfs.
- [ ] **Step 2: Run** `go test ./internal/runner/ -run 'Pad|Floor|Sweep'` → FAIL.
- [ ] **Step 3: Implement** per the Decisions.
- [ ] **Step 4: Run** `go test ./internal/runner/` and `GOOS=linux go vet ./internal/runner/` → PASS, clean.
- [ ] **Step 5: Commit** `runner: keep scratch pad versions, clone them out and publish them back`.

### Task 3: Runs clone and publish their pads

**Files:**
- Modify: `internal/runner/runner.go` (Config `PadsRoot`, `PadsFreeFloorBytes`; configFile `pads_root`, `pads_free_floor_bytes`; `SubmitRequest.Branch`), `internal/runner/store.go` (Record `Branch`, `PadResults []PadResult`), `internal/runner/lifecycle.go` (Submit, start, endStep, removeStaged, Reconcile, New/startup check)
- Test: `internal/runner/lifecycle_test.go`, `internal/runner/runner_test.go` (config)

**Interfaces:**
- Consumes: Task 1; Task 2's `padStore`, `padRef`, `PadResult`, `canReflink`.
- Produces: `Record.PadResults` set before `TeardownPending` is cleared; `<staging>/<runID>.pads/<name>` staged (dir mode `0o2770`, setgid, like the workspace) before Create; `func (r *Runner) padsDir(runID string) string`.

**Decisions:**
- `New`: if `cfg.PadsRoot != ""`, build the store, run `canReflink(cfg.PadsRoot)` once and log `pads are cloned` or `pads are plain copies on this filesystem (<fstype>): slower and full-size`; keep the answer for `PadResult.Copied`.
- `Submit`: a job with pads on a runner with no store → refused: `this runner has no scratch pads (no pads_root in its config)`. `job.ValidBranch(req.Branch)` checked.
- `start`: after the workspace is staged and before Create, `cloneOut` each pad into `padsDir(id)/<name>` under `ctl.createCtx`; cancellation is handled like extraction; any other failure is StartFailed with detail `could not prepare scratch pad "<name>"` (the error goes to the log).
- `endStep` (run records only): after `stopSandbox` succeeds and before `cleanup`, if the outcome publishes, `publish` each writable pad, then `enforceFloor(keep)` once per pad; collect `PadResult`s (read-only pads appear with `Published: false` and no error); store them with the same `update` that clears `TeardownPending`.
- `removeStaged` removes `padsDir(id)` too; `Reconcile` calls `sweepUnfinished`.

- [ ] **Step 1: Write the failing tests** with the existing rig (fake backend; set `cfg.PadsRoot` to a temp dir):
  - `TestPadsNeedAPadsRoot`: no `PadsRoot` → Submit refused with that message.
  - `TestRunPublishesItsPad`: the fake backend's Create writes `hello` into `<staging>/<id>.pads/target/f` (as the job would, through the warden's move); the run completes → `Record.PadResults == [{target, repo, Published: true, Bytes: 5}]`; a second run on the same branch finds `f` staged before its Create.
  - `TestPublishByOutcome`: table over Completed, Error, OOMKilled, TimedOut (published) and Cancelled (not); StartFailed and RunnerRestarted publish nothing.
  - `TestReadOnlyPadIsNotPublished`.
  - `TestPadCloneFailureFailsTheStart`: a pads root whose source version is unreadable → StartFailed with the detail above; staging is empty afterwards.
  - `TestReconcileSweepsPads`: a leftover `<staging>/<id>.pads` and a pad `tmp/x` are gone after Reconcile.
  - `TestConfigPads`: `pads_root` and `pads_free_floor_bytes` load.
- [ ] **Step 2: Run** `go test ./internal/runner/` → FAIL.
- [ ] **Step 3: Implement** per the Decisions.
- [ ] **Step 4: Run** `go test ./...`, `GOOS=linux go vet ./...` → PASS, clean.
- [ ] **Step 5: Commit** `runner: clone a run's pads before Create and publish them after Stop`.

### Task 4: The warden mounts pads

**Files:**
- Modify: `internal/warden/server.go` (doCreate, doStop), `internal/warden/podspec.go` (BuildPodSpec, a `checkPads` beside `checkWorkspace`)
- Test: `internal/warden/server_test.go`, `internal/warden/podspec_test.go`, `internal/warden/warden_integration_linux_test.go`

**Interfaces:**
- Consumes: `job.Pad` (Task 1); the staged `<staging>/<runID>.pads/<name>` layout (Task 3).
- Produces: `<workspace root>/<runID>.pads` while the sandbox exists; one CRI mount per pad on Main, `Readonly: pad.ReadOnly`.

**Decisions:**
- doCreate: after the workspace rename, if the job has pads, `renameNoReplace(<staging>/<id>.pads, <workspace>/<id>.pads)` with its undo appended.
- `checkPads(workspaceRoot, runID string, pads []job.Pad) ([]string, error)`: `Lstat` `<root>/<id>.pads` and each `<root>/<id>.pads/<name>`, each a real directory (not a symlink), returning host paths in pad order.
- doStop: move the workspace and the pads directory back independently, each only if present; return the first error after trying both.

- [ ] **Step 1: Write the failing tests:** `TestPodSpecMountsPads` (two pads, one read-only → two extra mounts with the right paths and `Readonly`); `TestPodSpecRefusesUnsafePads` (missing `.pads`, a symlink at `.pads`, a symlink at `.pads/<name>`, a file at `.pads/<name>`); `TestCreateMovesPadsAndUndoes` and `TestStopMovesPadsBackIndependently` (workspace already back, pads not → pads moved; the reverse too) with the existing fake CRI. Integration (`warden_integration_linux_test.go`): `TestPadMountedInGVisor` stages a pad holding `in`, runs `sh -c 'cat /pad/in && echo out > /pad/out'` in a real gVisor pod, and after Stop finds `out` in `<staging>/<id>.pads/p/`.
- [ ] **Step 2: Run** `go test ./internal/warden/` → FAIL.
- [ ] **Step 3: Implement** per the Decisions.
- [ ] **Step 4: Run** `go test ./internal/warden/` → PASS; `just test-smaug ./internal/warden` → PASS (needs `dev-host.sh` run since smaug's last reboot).
- [ ] **Step 5: Commit** `warden: move a run's pads in beside its workspace and mount them`.

### Task 5: Attach and status report pad results

**Files:**
- Modify: `internal/runner/commands.go` (finalLine, statusLine, cmdAttach)
- Test: `internal/runner/lifecycle_test.go` (attach tests use the SSH rig)

**Interfaces:**
- Consumes: `Record.PadResults`, `TeardownPending` (Task 3).
- Produces: `finalLine.Pads []PadResult \`json:"pads,omitempty"\``, `finalLine.PadsPending bool \`json:"pads_pending,omitempty"\``; `statusLine.Pads []PadResult \`json:"pads,omitempty"\``; `const padResultWait = 30 * time.Second` (a Runner field in tests).

**Decisions:** after the output is read, if the record's job has a writable pad and its reason publishes, poll every `r.poll` until `TeardownPending` is false or `padResultWait` passes; send the results, or `PadsPending: true` on time-out.

- [ ] **Step 1: Write the failing tests:** `TestAttachCarriesPadResults` (a completed run with a slow Stop: attach's final line arrives after the Stop and holds the published result); `TestAttachSaysPadsPending` (Stop never finishes, `padResultWait` 100 ms → `pads_pending: true`); `TestAttachDoesNotWaitWithoutWritablePads` (read-only pad, slow Stop → final line before the Stop ends); `TestStatusShowsPadResults`.
- [ ] **Step 2: Run** → FAIL. **Step 3: Implement.** **Step 4: Run** `go test ./internal/runner/` → PASS.
- [ ] **Step 5: Commit** `runner: tell the client how a run's pads were published`.

### Task 6: `allmyram run --pad` and `--global-pad`

**Files:**
- Modify: `cmd/allmyram/run.go` (flags, help), `internal/client/client.go` (Branch in the submit, pad warnings in `conclude`), `internal/snapshot/snapshot.go` (`CurrentBranch`)
- Test: `cmd/allmyram/run_test.go`, `internal/client/client_test.go`, `internal/snapshot/snapshot_test.go`

**Interfaces:**
- Consumes: `job.Pad` (Task 1); `runner.PadResult`, `finalLine` fields (Task 5); `runner.SubmitRequest.Branch` (Task 3).
- Produces: `func parsePad(scope job.PadScope, s string) (job.Pad, error)` in `cmd/allmyram/run.go`; `func CurrentBranch(ctx context.Context, dir string) (string, error)` (`git symbolic-ref --short -q HEAD`; `""` with no error when detached).

**Decisions:** `NAME:PATH[:OPTION...]`, options `ro`, `fresh`, `max=SIZE` (via `parseMemory`); the client validates through `job.Validate` before snapshotting. Warning lines at the end of a run, one per pad result that needs one:
- `allmyram: warning: pad "<name>" is <size>, over its soft maximum of <max>; it is first in line for clean-up`
- `allmyram: warning: pad "<name>" was a plain copy: this runner's filesystem can't clone, so pads are slower and use full disk` (once per run, not per pad)
- `allmyram: warning: pad "<name>" was not published: <error>`
- `allmyram: pads are still being published on runner "<runner>"; see allmyram status --runner <runner> <run>`

- [ ] **Step 1: Write the failing tests:** `TestParsePad` (valid forms, each option, unknown option, missing path, bad size); `TestRunSendsPadsAndBranch` (the rig's runner sees the pads and the branch, `main` from a test repo, `""` when detached); `TestPadWarnings` (each line above from a final line); `TestCurrentBranch`.
- [ ] **Step 2: Run** → FAIL. **Step 3: Implement.** **Step 4: Run** `go test ./...` → PASS.
- [ ] **Step 5: Commit** `client: add --pad and --global-pad, and warn about pads at the end of a run`.

### Task 7: Install, unit and docs

**Files:**
- Modify: `deploy/linux/allmyram-runner.service` (one `ReadWritePaths=/var/lib/allmyram`, with the warden unit's comment on why), `deploy/linux/install.sh` (create `$lib/runner/pads` as `allmyram-runner:allmyram-runner 0700`; `"pads_root": "$lib/runner/pads"` in runner.json), `deploy/linux/README.md` (the file table; data directory on ZFS, btrfs or XFS for clones, `move-to-zfs.sh`), `docs/explanation/how-allmyram-runs.md` (a short section on pads, from the spec)

- [ ] **Step 1:** Make the changes. **Step 2: Run** `bash -n deploy/linux/install.sh`, `just docs-build` → no warnings.
- [ ] **Step 3:** Deploy to smaug (`just build-linux`, copy `deploy/linux/*` and the binaries to `smaug:allmyram-install/`, Gavin runs `sudo bash allmyram-install/install.sh`). Expected: `egress self-check: passed`, and the runner's log says `pads are cloned`.
- [ ] **Step 4: Commit** `deploy: give the runner a pads directory on one systemd mount`.

### Task 8: Acceptance on smaug

No new code. Needs Gavin's laptop on the join-by-invite config (`allmyram init`, then smaug rejoined) to submit jobs. Record results in `docs/acceptance/scratch-pads.md`.

- [ ] **Step 1:** From a Transpire checkout, `allmyram run --runner smaug --image docker.io/library/rust:<pinned> --pad target:/work/target --global-pad cargo-home:/cache/cargo --env CARGO_TARGET_DIR=/work/target --env CARGO_HOME=/cache/cargo --workdir webhooks -- cargo test` twice. Expected: both pass; the second compiles no dependencies and is much faster; record both times.
- [ ] **Step 2:** The same with `target:/work/target:fresh`: compiles everything again, and the run after it is warm.
- [ ] **Step 3:** Two of those runs at once on different branches: both pass; each branch's next run is warm.
- [ ] **Step 4:** A job that ends with `sleep 3600` cancelled with Ctrl-C: its pad changes are not published.
- [ ] **Step 5: Commit** `docs: record scratch pads acceptance on smaug`, and close kata `jyck` with the commit as evidence.
