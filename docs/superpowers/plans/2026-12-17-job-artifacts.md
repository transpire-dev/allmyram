# Job artifacts — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A job writes files into `$ALLMYRAM_ARTIFACTS`; when it ends they are archived, encrypted to the submitting laptop's client key, kept on the runner for a time that grows with the run's duration, and fetched, decrypted and unpacked by `allmyram run`, `attach` or `artifacts` on that laptop alone.

**Architecture:** A new package `internal/artifacts` does tar → zstd → age (to an `ssh-ed25519` recipient) and the reverse, with no cryptography of its own. The warden places a run-owned directory beside the workspace at Create, mounts it in the job's container, and after Stop archives it with an `O_NOFOLLOW` walk in a new `Artifacts` operation that writes only ciphertext into the staging root; on a native macOS guest the Mac side does the same from a `tar` stream read over `tart exec` before the guest is deleted. The runner records the submitter's key at submit, moves the ciphertext into its artifacts store at the run's end, serves it through two new SSH commands to the submitter alone, and deletes it on fetch, expiry, low disk or revocation; the client fetches it in the end-of-run path `run` and `attach` share, records the result in the ledger, and `runs` and Hoard show it.

**Tech Stack:** Go 1.27 (module `allmyram.org`), `filippo.io/age` and its `agessh` package (new), `github.com/klauspost/compress/zstd` (already in `go.mod`), `archive/tar`, `golang.org/x/sys/unix`, Swift 6 (`app/macos`), DuckDB SQL (`deploy/linux/sink.sql`), `just`.

**Spec:** `docs/superpowers/specs/2026-12-17-job-artifacts-design.md` (approved; read it whole before any task).

## Global Constraints

- Plaintext limit: at most 1 GiB (`1 << 30` bytes of regular-file content) per run. Over it nothing is kept and the run records exactly `artifacts over 1 GiB, not kept`; the job's result is unchanged.
- Expiry: 24 × the run's duration (`Finished − Created` on the run record), at least 1 hour and at most 7 days (168 h), counted from when the archive is stored.
- The archive is tar (regular files and directories only) → zstd (`github.com/klauspost/compress/zstd`) → age to the submitting laptop's `ssh-ed25519` client key (`filippo.io/age/agessh`). Nothing cryptographic is written here.
- The environment variable is `ALLMYRAM_ARTIFACTS`, set only in the job's own container (`job.MainContainer`), never in a service's, and on native macOS in the guest command's environment.
- Plaintext never leaves the warden (Linux, Lima VM) and never reaches the Mac's disk (native guest): only ciphertext is written outside the run's directory.
- The sink gets, per run, only whether there were artifacts, the file count and the archive's size: never a name or a byte of content.
- A fetch by any key but the submitter's gets exactly the answer a run with no artifacts gets.
- Degrade, don't refuse: no artifact failure (too large, disk short, warden error, restart) changes a job's outcome or `allmyram run`'s exit status; it is recorded with its reason and reported.
- Times: stored as Go `time.Time` in UTC at full nanosecond precision (never rounded); times in Hoard's API JSON go through `hoard.Time` (`internal/hoard/apijson.go`, fixed nine fractional digits).
- TDD for every task: the failing test first, run it, then the code. Tests exercise real behaviour: real archives, real keys (`ed25519.GenerateKey`), real files. The runner's and client's existing `fakeBackend` stand-in for the warden (`internal/runner/runner_test.go`, `internal/client/client_test.go`) is the project's pattern and stays; it must produce real ciphertext through `internal/artifacts`, never canned bytes. Test output pristine: an expected error is captured and asserted.
- Every new Go and Swift file carries the SPDX header (`just license-add`, checked by `just license-check`). `just license-check` checks headers only (`justfile`); no recipe vets dependency licences, so the task adding `filippo.io/age` reads its `LICENSE` in the module cache and names the licence in its commit message.
- Never invent a flag or API: where this plan names a third-party call, check it with `go doc` at the pinned version before using it, and say so in the commit if it differed.
- Commit subjects `subsystem: imperative summary` (never `feat:`/`fix:`), message ending with a blank line and `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`. Never skip hooks; read the roborev review the post-commit hook prints and answer it.
- Each task updates the reference, explanation and `CHANGELOG.md` (Unreleased) text for the behaviour it adds, and runs `just docs-build` when it touched `docs/`.
- No real host names, addresses or the owner's home path in tests, fixtures or docs.
- Wire compatibility: every new JSON field is optional and older readers ignore it (Go's default decoding), so this is a patch-level change (`CHANGELOG.md` header rule); a client asking an older runner for `artifacts` gets `unknown command` (exit 127, `internal/sshsrv/server.go` `runCommand`) and must say the runner is too old.

## Review Focus

1. **The Linux warden cannot read some of the job's files.** The warden on a Linux host holds no capabilities (`internal/warden/workspace_vm.go` header comment), and the job runs as the runner's uid, so a job that writes `0600` files or `0700` subdirectories hides them. Expect those entries left out and counted in `skipped`, the rest kept, and the client told how many were left out; a top directory the job made unreadable is given back its access by the runner first (Task 6 test `TestKeepRestoresArtifactsDirAccess`, Task 4 test `TestArchiveCountsUnreadable`).
2. **The destination already exists on the laptop** (a second `allmyram artifacts` after a fetch whose confirmation was lost, or two runs into one `--dir`). Expect nothing overwritten, an error naming the path, the job's exit status unchanged, and the fetch-later hint (Task 10 test `TestFetchRefusesExistingDestination`).
3. **The runner restarts, or the warden fails, mid-archive.** Expect no half archive ever served: the staged ciphertext left behind is removed, the run's ending is retried at the next start, and the artifacts are either archived then or recorded lost with the reason (Task 6 test `TestReconcileRetriesArtifactsAfterRestart`, Task 8 test `TestReconcileRemovesOrphanArchives`).
4. **Another laptop attaches to a run that has artifacts.** Expect its output and exit status as usual, no artifact figures in its final line or status, no fetch attempt, and an explicit `artifacts` command answered exactly as for a run with none (Task 7 test `TestOtherKeySeesNoArtifacts`).
5. **A hostile or corrupt archive reaches the laptop** (a compromised runner or guest can encrypt to the public client key). Expect unpacking to stop at 1 GiB, refuse absolute, `..`, link and special entries, and leave nothing at the destination on any error (Task 1 tests `TestUnpackRefusesEscapes`, `TestUnpackStopsAtLimit`, `TestUnpackLeavesNothingOnError`).

---

### Task 1: `internal/artifacts`: archive and unpack

**Files:**
- Create: `internal/artifacts/artifacts.go`, `internal/artifacts/unpack.go`, `internal/artifacts/artifacts_test.go`, `internal/artifacts/unpack_test.go`
- Modify: `go.mod`, `go.sum` (`go get filippo.io/age@latest`; record the version chosen in the commit)

**Interfaces:**
- Produces:
  ```go
  package artifacts
  const MaxPlaintextBytes int64 = 1 << 30
  const NotKeptTooLarge = "artifacts over 1 GiB, not kept"
  var ErrTooLarge = errors.New("artifacts: over 1 GiB")
  type Summary struct {
      Files          int   // regular files archived (or unpacked)
      PlaintextBytes int64 // their content, summed
      Skipped        int   // entries left out: links, special files, unsafe names, ones that changed or vanished
  }
  // NewWriter archives into dst, encrypted to recipient, one authorized_keys
  // line of type ssh-ed25519; any other key type is an error.
  func NewWriter(dst io.Writer, recipient string) (*Writer, error)
  func (w *Writer) Dir(name string) error
  // File copies exactly size bytes from r; fewer is io.ErrUnexpectedEOF.
  // ErrTooLarge once the run's total would pass the limit.
  func (w *Writer) File(name string, mode fs.FileMode, size int64, r io.Reader) error
  func (w *Writer) Skip()
  func (w *Writer) Close() (Summary, error)
  // ArchiveTar re-archives a tar stream into w: directories and regular
  // files kept, everything else and every unsafe name Skip()ped, the
  // stream's own "." and "./" entries dropped silently.
  func ArchiveTar(src io.Reader, w *Writer) error
  // Unpack decrypts, decompresses and unpacks src into dst, which must not
  // exist. It unpacks into a new sibling directory and renames it to dst
  // only when everything succeeded; on any error nothing is at dst.
  func Unpack(src io.Reader, identity age.Identity, dst string) (Summary, error)
  // ParseIdentity reads an unencrypted OpenSSH ed25519 private key (the
  // laptop's client key, laptopdir.ClientKeyFile).
  func ParseIdentity(keyPEM []byte) (age.Identity, error)
  ```
- Names: a valid name is relative, slash-separated, `path.Clean`-equal to itself, not `.`, with no `..` element; `Writer` and `Unpack` both apply it (`Writer` Skip()s, `Unpack` fails). Tar headers are written in PAX format, in the order the caller gives entries, mode `0o755` for directories and for files with any execute bit, `0o644` otherwise; uid/gid 0; no names of users or groups.
- An unexported `limit int64` (default `MaxPlaintextBytes`) on `Writer` and in `Unpack` lets the package's tests use a small limit.

- [ ] **Step 1: Add the dependency.** `go get filippo.io/age@latest`; read `$(go env GOMODCACHE)/filippo.io/age@<version>/LICENSE` and note the licence; check with `go doc filippo.io/age/agessh` that `ParseRecipient`, `ParseIdentity` (or `NewEd25519Identity`), `age.Encrypt` and `age.Decrypt` exist with the shapes used below. Run `go mod tidy` only after code imports it (Step 3).
- [ ] **Step 2: Write the failing tests.** In `artifacts_test.go` and `unpack_test.go`, with a fresh `ed25519.GenerateKey` key per test, its public key as `ssh.MarshalAuthorizedKey` text and its private key as `ssh.MarshalPrivateKey` PEM:
  - `TestRoundTrip`: Dir `a`, File `a/b.txt` (`"hello"`, 0o644), File `run.sh` (0o755) → `Close` → `Summary{Files: 2, PlaintextBytes: 5+len(run.sh)}`; `Unpack` into `t.TempDir()/out` gives the same bytes, `run.sh` executable, `b.txt` not.
  - `TestWrongKeyCannotOpen`: archive to key A, `Unpack` with key B → error, nothing at dst.
  - `TestCiphertextHoldsNoPlaintext`: a file whose content is a 64-byte marker string and whose name is another; neither appears in the written bytes.
  - `TestRefusesNonEd25519Recipient`: an `ecdsa` key's authorized-key line → `NewWriter` error.
  - `TestWriterSkipsUnsafeNames`: `../x`, `/abs`, `a/../../b`, `.` → each counted in `Skipped`, nothing archived.
  - `TestWriterStopsAtLimit`: `limit = 10`, File of 11 bytes → `errors.Is(err, ErrTooLarge)`.
  - `TestWriterShortFile`: size 10, reader of 4 bytes → `io.ErrUnexpectedEOF`.
  - `TestArchiveTarFilters`: build a tar stream by hand holding `./`, `./d/`, `./d/f`, a symlink, a hard link, a FIFO and a char device header and `../evil` → `Summary{Files: 1, Skipped: 5}` after `Close`, and unpacking gives `d/f` only.
  - `TestUnpackRefusesEscapes`: an archive made with a raw tar writer (bypassing `Writer`) holding `../x`, then one holding `/x`, then one holding a symlink → each `Unpack` errors and leaves nothing at dst or beside it.
  - `TestUnpackStopsAtLimit`: unpack `limit = 10` over an 11-byte file → `errors.Is(err, ErrTooLarge)`, nothing at dst.
  - `TestUnpackLeavesNothingOnError`: truncate a valid archive's ciphertext by one byte → error; `os.ReadDir` of dst's parent is empty.
  - `TestUnpackRefusesExistingDst`: dst exists → error naming dst, its contents untouched.
- [ ] **Step 3: Run** `go test ./internal/artifacts/` — expect compile failures (package missing).
- [ ] **Step 4: Implement** the interfaces above in `artifacts.go` (Writer, ArchiveTar, ParseIdentity) and `unpack.go`. `Writer` stacks `age.Encrypt(dst, recipient)` → `zstd.NewWriter` → `tar.NewWriter`, and `Close` closes them in reverse. `Unpack` stacks `age.Decrypt` → `zstd.NewReader` → `tar.NewReader`, makes its temp directory with `os.MkdirTemp(filepath.Dir(dst), "."+filepath.Base(dst)+".partial-")`, writes through `os.OpenRoot` on it (`Root.MkdirAll`, `Root.OpenFile` with `O_CREATE|O_EXCL|O_WRONLY`), counts bytes against `limit`, removes the temp directory on any error, and ends with `os.Rename(temp, dst)` after checking dst is absent.
- [ ] **Step 5: Run** `go test ./internal/artifacts/ && go vet ./internal/artifacts/ && just license-check` — all pass, no output beyond `ok`.
- [ ] **Step 6: Commit** `go.mod go.sum internal/artifacts/` — `artifacts: archive to an age recipient and unpack safely` (body names `filippo.io/age` vX.Y.Z and its licence).

### Task 2: `sshsrv`: give handlers the client key, and tell the runner of revocations

**Files:**
- Modify: `internal/sshsrv/server.go` (`Session`, `session`, `serveSession`, `Config`), `internal/sshsrv/trust.go` (`AddRevocations`)
- Test: `internal/sshsrv/server_test.go`, `internal/sshsrv/trust_test.go`

**Interfaces:**
- Produces:
  ```go
  // in Session:
  // ClientKey is the client key the session's certificate certifies.
  ClientKey() ssh.PublicKey
  // in Config:
  // OnRevoked, if set, is called with the client keys each AddRevocations
  // added, after the set is saved (or failed to save) and the server's
  // lock is released. It must not call back into the server.
  OnRevoked func(keys []ssh.PublicKey)
  ```
- The key is already parsed in `ServeConn` from `clientKeyExtension` (`server.go` ~line 322); pass it to `serveSession` and into `session`.

- [ ] **Step 1: Write the failing tests.** `TestHandlerSeesClientKey` in `server_test.go`: a handler that writes `ssh.FingerprintSHA256(s.ClientKey())` and `s.KeyID()` to stdout; a client with a certificate from `trust.DayKey.SignClient` → both lines equal `ssh.FingerprintSHA256(clientPub)`. `TestOnRevokedGetsAddedKeys` in `trust_test.go`: `AddRevocations` of two keys, one already in the set → `OnRevoked` called once with exactly the new key; a second call adding nothing → not called.
- [ ] **Step 2: Run** `go test ./internal/sshsrv/ -run 'ClientKey|OnRevoked'` — FAIL (no method / field).
- [ ] **Step 3: Implement** as in Interfaces. `AddRevocations` collects `fresh` keys under `s.mu` and calls `OnRevoked` after unlocking (move the `defer s.mu.Unlock()` into an inner function).
- [ ] **Step 4: Run** `go test ./internal/sshsrv/ ./internal/runner/ ./cmd/allmyram/` — PASS (no other `Session` implementations exist: `grep -rn "KeyID() string"` finds only `server.go`).
- [ ] **Step 5: Commit** — `sshsrv: give handlers the client key and report added revocations`.

### Task 3: The job's artifacts directory: job rules, warden protocol, placement and mount

**Files:**
- Modify: `job/job.go` (constants, `CheckEnvKey`, `padReservedPaths`), `job/job_test.go`
- Modify: `internal/warden/protocol.go` (`CreateRequest.Artifacts`, `ArtifactsRequest`, `ArtifactsResponse`, envelope, `count`, `Client.Artifacts`), `internal/warden/protocol_test.go`
- Modify: `internal/warden/podspec.go` (mount and env for the job's container), `internal/warden/podspec_test.go`
- Modify: `internal/warden/server.go` (`doCreate` places the directory; `stopRest` moves it back on Linux and leaves it in the VM), `internal/warden/workspace_vm.go` (`sweepWorkspaces` keeps a live run's directory), `internal/warden/server_test.go`, `internal/warden/workspace_vm_test.go`

**Interfaces:**
- Produces (job):
  ```go
  const (
      // ArtifactsStagingSuffix names a run's artifacts directory:
      // <stagingRoot>/<runID>.artifacts, and <workspaceRoot>/<runID>.artifacts while its sandbox exists.
      ArtifactsStagingSuffix = ".artifacts"
      // ArtifactsArchiveSuffix names the encrypted archive the warden leaves
      // for the runner: <stagingRoot>/<runID>.artifacts.age.
      ArtifactsArchiveSuffix = ".artifacts.age"
      ArtifactsEnv   = "ALLMYRAM_ARTIFACTS"
      ArtifactsMount = "/.allmyram-artifacts"
  )
  ```
  `CheckEnvKey` refuses `ALLMYRAM_ARTIFACTS` (any case, as it does the proxy variables) with `%q is set by the runner and cannot be overridden`; `padReservedPaths` gains `/.allmyram-artifacts`.
- Produces (warden protocol):
  ```go
  // in CreateRequest:
  // Artifacts asks for the run's artifacts directory. Off for the egress
  // self-check's probe (internal/selfcheck), which stages no directory.
  Artifacts bool `json:",omitempty"`

  // ArtifactsRequest asks the warden, after the run's Stop, to archive the
  // run's artifacts directory to Recipient (one authorized_keys line,
  // ssh-ed25519), leaving the ciphertext at <StagingRoot>/<RunID>.artifacts.age,
  // or with Discard to drop it unread.
  type ArtifactsRequest struct {
      RunID     string
      Recipient string `json:",omitempty"`
      Discard   bool   `json:",omitempty"`
  }
  type ArtifactsResponse struct {
      Files          int   // 0: no archive was written
      PlaintextBytes int64
      Skipped        int
      NotKept        string `json:",omitempty"` // why nothing was kept, fit for the client
      Error          string `json:",omitempty"`
      Detail         string `json:",omitempty"` // as in CreateResponse
  }
  // Artifacts archives a stopped run's artifacts directory. A refusal is an *Error.
  func (c Client) Artifacts(ctx context.Context, r ArtifactsRequest) (ArtifactsResponse, error)
  ```
  `request` gains `Artifacts *ArtifactsRequest`, counted in `count()`; Task 4 adds the server side.
- Placement (in `doCreate`, after the workspace and pads, with an undo step):
  - Linux host: `renameNoReplace(<StagingRoot>/<runID>.artifacts, <WorkspaceRoot>/<runID>.artifacts)`, as the workspace moves (`server.go` `doCreate`); undo moves it back.
  - In the runner's VM (`InRunnerVM`): `os.Root` on `WorkspaceRoot`, `Mkdir(<runID>.artifacts, 0o700)` and `Chown(RunnerUID, RunnerGID)` (the warden there holds `CAP_CHOWN`, `workspace_vm.go` header); undo `removeWorkspace(WorkspaceRoot, runID+ArtifactsStagingSuffix)`.
  - Only when `r.Artifacts`.
- Mount: `BuildPodSpec` looks for `<workspaceRoot>/<runID>.artifacts` the way `checkPads` checks a pad (`podspec.go`): absent → no mount and no variable; present and a real directory → mounted read-write at `job.ArtifactsMount` in the job's own container only, with `ALLMYRAM_ARTIFACTS=/.allmyram-artifacts` laid over the job's env with the proxy variables; present and anything else → error. Create and Start both build the job's container through `podSpec`, so a job that waits for its services gets the same mount from Start.
- Stop (`stopRest`): Linux moves it back with `moveBackIfPresent(<WorkspaceRoot>/<runID>.artifacts, <StagingRoot>/<runID>.artifacts, "artifacts directory")`; the VM leaves it for the `Artifacts` operation.
- Sweep (`sweepWorkspaces`): `job.ArtifactsStagingSuffix` joins `hostsSuffix`, `passwdSuffix`, `groupSuffix` in the suffixes trimmed to find a run ID, so a live run's directory survives a warden restart and a dead run's is removed.

- [ ] **Step 1: Write the failing tests.**
  - `job_test.go` `TestArtifactsEnvReserved`: `Validate` of a job with env `ALLMYRAM_ARTIFACTS` and `allmyram_artifacts` fails naming the key; `TestPadPathArtifactsReserved`: `CheckPadPath("/.allmyram-artifacts/x")` fails.
  - `protocol_test.go` `TestArtifactsRoundTrip`: a test socket server (as the existing protocol tests do) answers an `ArtifactsRequest` → `Client.Artifacts` returns its response; `Error`+`Detail` → `*warden.Error` with both.
  - `podspec_test.go` `TestArtifactsMountOnlyInJobContainer`: with `<root>/<runID>.artifacts` a directory and one service → the job's container has the mount (read-write) and the variable, the service has neither; `TestNoArtifactsDirNoMount`; `TestArtifactsDirSymlinkRefused`.
  - `server_test.go` (Linux build, fake CRI as the existing tests use) `TestCreatePlacesArtifactsDir`: staged directory moved into the workspace root, gone from staging; `TestCreateWithoutArtifactsPlacesNone`; `TestCreateUndoReturnsArtifactsDir`: a RunPod failure leaves it back in staging; `TestStopMovesArtifactsDirBack`.
  - `workspace_vm_test.go` `TestVMCreateMakesArtifactsDir` (owned by the runner uid, 0700); `TestVMStopLeavesArtifactsDir`; `TestSweepKeepsLiveArtifactsDir` and `TestSweepRemovesDeadArtifactsDir`.
- [ ] **Step 2: Run** `go test ./job/ ./internal/warden/` — FAIL. The warden's server tests build only on Linux: run them there with `just test-hoard RUNNER "./internal/warden/"`, or on a Linux host.
- [ ] **Step 3: Implement** per Interfaces.
- [ ] **Step 4: Run** `go test ./job/ ./internal/warden/` (Mac: the portable tests) and `just test-hoard RUNNER "./job/ ./internal/warden/"` — PASS. `go vet ./...`.
- [ ] **Step 5: Commit** — `warden: give a job an artifacts directory beside its workspace`.

### Task 4: The warden's `Artifacts` operation

**Files:**
- Create: `internal/warden/artifacts.go` (`//go:build linux`), `internal/warden/artifacts_test.go` (`//go:build linux`)
- Modify: `internal/warden/server.go` (`handle` dispatches `req.Artifacts`; `artifacts` is not cancelled by a Stop and takes the run's lock)
- Modify: `internal/warden/warden_integration_linux_test.go`

**Interfaces:**
- Consumes: `artifacts.NewWriter`, `Writer.Dir/File/Skip/Close`, `artifacts.ErrTooLarge`, `artifacts.NotKeptTooLarge` (Task 1); `ArtifactsRequest/Response`, the suffixes (Task 3).
- Produces: `func (s *server) artifacts(ctx context.Context, r ArtifactsRequest) ArtifactsResponse`, and internally
  ```go
  // archiveDir walks the directory open at dirFD into w, never following a
  // link: every open is openat(parent, name, O_RDONLY|O_NOFOLLOW|O_NONBLOCK|O_CLOEXEC)
  // relative to an already-open directory, then fstat decides: a directory
  // recurses, a regular file is copied, anything else (and ELOOP, ENOENT,
  // EACCES, a type that differs from the parent's listing) is w.Skip()ped.
  // Entries are taken in name order.
  func archiveDir(ctx context.Context, dirFD int, prefix string, w *artifacts.Writer) error
  ```
  O_NONBLOCK keeps a FIFO swapped in after the listing from blocking the open.
- Where the directory is: Linux `<StagingRoot>/<runID>.artifacts` (Stop moved it back; the runner removes it afterwards, as it removes a workspace, because the warden is neither its owner nor privileged); VM `<WorkspaceRoot>/<runID>.artifacts`, which the operation removes on every way out (`removeWorkspace`). Absent → `ArtifactsResponse{}`.
- Output: the ciphertext is created through `os.OpenRoot(StagingRoot)` as `<runID>.artifacts.age` with `O_CREATE|O_EXCL|O_WRONLY` and mode 0o640 (removing one left by an earlier attempt first), synced and closed; removed on any failure, on `ErrTooLarge` (→ `NotKept: artifacts.NotKeptTooLarge`), and when `Files == 0`. On Lima the staging root is the share (`internal/runner/runner.go` `Config.StagingRoot`), so the runner on the Mac reads it at the same name.
- Refusals: a bad run ID, a run with a pod still (`runPod` non-empty: Stop first), a recipient that `NewWriter` refuses (`Detail` says the client key is not ssh-ed25519). `Discard` removes the VM directory without opening it (Linux: nothing; the runner removes the staged one).
- Bounded by the request's context only (the runner bounds it); the `handle` read goroutine cancels it when the runner hangs up.

- [ ] **Step 1: Write the failing tests** in `artifacts_test.go`, on `t.TempDir()` roots with the fake CRI reporting no pod:
  - `TestArchiveKeepsFilesAndDirs`: tree `a/b.txt`, `c/`, `run.sh` → response `Files: 2`, `PlaintextBytes` their sum; `<staging>/<id>.artifacts.age` decrypts (Task 1 `Unpack` with the test key) to the same tree.
  - `TestArchiveLeavesOutLinksAndSpecials`: a symlink to `/etc/passwd`, a symlink to a directory outside, a FIFO (`unix.Mkfifo`) and a socket → `Skipped: 4`, none in the archive, and the call returns (the FIFO did not block).
  - `TestArchiveCountsUnreadable`: a `0o000` file and a `0o000` subdirectory → counted in `Skipped`, the rest kept. Skips itself, saying why, when run as root (`os.Geteuid() == 0`).
  - `TestArchiveOverLimit`: with the writer's limit lowered through an unexported hook on `server` (`artifactsLimit int64`) → `NotKept == "artifacts over 1 GiB, not kept"`, `Files == 0`, no `.artifacts.age` left.
  - `TestArchiveNothingWritesNothing`: empty directory, and absent directory → `Files == 0`, no file.
  - `TestArchiveRefusesWhilePodExists`; `TestArchiveRefusesBadRecipient`.
  - `TestVMArchiveRemovesDir` (`InRunnerVM`): after success, and after `TestArchiveOverLimit`'s failure, `<workspaceRoot>/<id>.artifacts` is gone; `TestVMDiscard` removes it without an archive.
  - `TestArchiveReplacesStaleOutput`: a `.artifacts.age` left from a killed attempt is replaced.
  - Integration, `warden_integration_linux_test.go` `TestJobArtifactsEndToEnd`: a real job on `docker.io/library/alpine:3.20` (the image the file already uses) runs `sh -c 'echo hi > "$ALLMYRAM_ARTIFACTS/out.txt"; ln -s /etc/passwd "$ALLMYRAM_ARTIFACTS/l"'`, with one service on the same image running `sh -c 'test -z "$ALLMYRAM_ARTIFACTS" && sleep 300'`; once the job exits 0 and the service is still running, Stop; `Artifacts` → `Files: 1, Skipped: 1`; unpack gives `out.txt` = `hi\n`.
- [ ] **Step 2: Run** them on Linux (`just test-hoard RUNNER "-run Archive ./internal/warden/"`) — FAIL.
- [ ] **Step 3: Implement** per Interfaces.
- [ ] **Step 4: Run** `just test-hoard RUNNER "./internal/warden/"` — PASS; the integration test with `just test-linux HOST ./internal/warden allmyram-warden` (the owner's Linux test host) — PASS.
- [ ] **Step 5: Commit** — `warden: archive a stopped run's artifacts to its submitter's key`.

### Task 5: Mac backends: Lima passthrough and native macOS guests

**Files:**
- Modify: `internal/limavm/backend.go` (`Backend.Artifacts`, `WardenView.Artifacts`), `internal/limavm/backend_test.go`
- Modify: `internal/tartvm/guest_darwin.go` (`unpackScript`, `runScript`, new `archiveScript`, `collect`), `internal/tartvm/backend_darwin.go` (`run.guestDir`, `Backend.Artifacts`), `internal/tartvm/guest_darwin_test.go`
- Modify: `docs/reference/mac-runner.md` (`## Native macOS jobs`: the artifacts directory, `$ALLMYRAM_ARTIFACTS`, archived before the guest is deleted; `## Files`: `artifacts/`)

**Interfaces:**
- Consumes: `warden.ArtifactsRequest/Response` (Task 3); `artifacts.NewWriter`, `ArchiveTar` (Task 1).
- Produces:
  - `func (b *Backend) Artifacts(ctx context.Context, r warden.ArtifactsRequest) (warden.ArtifactsResponse, error)` on `limavm.Backend` (refused with `needRunning`'s `*warden.Error` and `SandboxGoneDetail` when the VM is down, else the warden's answer) and `limavm.WardenView` (straight through).
  - On `tartvm.Backend`, the same signature. It runs **before** `Stop` (the runner orders it, Task 6), while the guest is up: for the current run only (else `*warden.Error{Detail: warden.SandboxGoneDetail}`), it runs `tart exec <id> /bin/bash -ec archiveScript archive <guestDir>` and feeds its stdout to `artifacts.ArchiveTar` into a `Writer` writing `<root>/macos-staging/<id>.artifacts.age`; on `ErrTooLarge` it cancels the exec, removes the file and answers `NotKept: artifacts.NotKeptTooLarge`; `Files == 0` removes the file. Discard does nothing (the guest goes at Stop).
  ```bash
  # archiveScript: the guest's own tar (bsdtar) does not follow symlinks
  # when creating unless asked (-H/-L); ArchiveTar drops what is not a
  # directory or a regular file.
  cd "$1/artifacts"
  exec /usr/bin/tar -cf - .
  ```
  - `unpackScript` makes `"$1/artifacts"` beside `"$1/work"`; `runScript` exports `ALLMYRAM_ARTIFACTS="$dir/artifacts"` before running the command. `execute` takes the guest directory from `Create` (which makes it with `rand.Text()` as today) so `run.guestDir` holds it.
- If the job is still running (a cancel or time limit), the archive is taken from the live tree; a file growing under bsdtar is archived as bsdtar reads it. That is the spec's accepted difference for guests (`Constraints`).

- [ ] **Step 1: Write the failing tests.** `guest_darwin_test.go` runs the scripts with the local `/bin/bash` and `/usr/bin/tar`, as `TestGuestWorkspace` does:
  - `TestGuestArtifactsEnv`: after `unpackScript`, `runScript` with `sh -c 'printf %s "$ALLMYRAM_ARTIFACTS" > out; echo x > "$ALLMYRAM_ARTIFACTS/a"'` → `out` names `<dest>/artifacts`, and `<dest>/artifacts/a` exists.
  - `TestGuestArchive`: `<dest>/artifacts` holding `d/f`, a symlink and a FIFO → `collect(exec.CommandContext(ctx, "/bin/bash", "-ec", archiveScript, "archive", dest), recipient, out)` gives `Files: 1, Skipped: 2`, and `out` unpacks to `d/f`. `collect` is the function `Backend.Artifacts` runs on its `tart exec` command:
    ```go
    // collect runs cmd, a tar stream on its stdout, and archives the stream
    // into out, encrypted to recipient; out is removed unless files were kept.
    func collect(cmd *exec.Cmd, recipient, out string) (warden.ArtifactsResponse, error)
    ```
  - `TestGuestArchiveOverLimit` with a lowered limit → `NotKept`, no output file.
  - `backend_test.go` (limavm) `TestArtifactsNeedsRunningVM`: VM stopped → `*warden.Error` with `SandboxGoneDetail`; running → the warden's answer (through the test's warden socket, as the other passthrough tests do).
- [ ] **Step 2: Run** `go test ./internal/tartvm/ ./internal/limavm/` — FAIL.
- [ ] **Step 3: Implement** per Interfaces, and the `mac-runner.md` text.
- [ ] **Step 4: Run** `go test ./internal/tartvm/ ./internal/limavm/ && just docs-build` — PASS.
- [ ] **Step 5: Commit** — `tartvm, limavm: archive a native guest's artifacts before it is deleted`.

### Task 6: The runner keeps a run's artifacts at its end

**Files:**
- Create: `internal/runner/artifacts.go`, `internal/runner/artifacts_test.go`
- Modify: `internal/runner/runner.go` (`Backend` and `Config.ArtifactsRoot`, `configFile`, `LoadConfig`'s derivation for Mac backends), `internal/runner/native.go` (`NativeBackend`), `internal/runner/store.go` (`Record`), `internal/runner/commands.go` (`cmdSubmit` sets the submitter), `internal/runner/lifecycle.go` (`start`, `endStep`, `ending`, `recordFinalEnd`, `restoreWorkspaceAccess`, `removeStaged`), `internal/runner/usage.go` (`runEnd`)
- Modify (fakes that implement the interfaces): `internal/runner/runner_test.go` `fakeBackend`, `internal/client/client_test.go` `fakeBackend`, `cmd/allmyram/egresscheck_test.go` `noBackend`, `cmd/allmyram/telemetry_stop_test.go` `runningBackend`
- Modify: `internal/telemetry/records.go` (`RunEnd.Artifacts`; attributes come in Task 9)
- Modify: `deploy/linux/runner.json` (`"artifacts_root": "{{.DataDir}}/runner/artifacts"`), `internal/hostinstall/dirs_linux.go` (`dirSpec{dataDir + "/runner/artifacts", "allmyram-runner", "allmyram-runner", 0o700}`), and the tests that pin either (`grep -rn "runner/pads" internal/hostinstall/*_test.go`)
- Modify: `docs/reference/linux-runner.md` (the files table row for `<data dir>/runner/artifacts`; `artifacts_root` in the config section), `docs/reference/mac-runner.md` (`runner.json` on a Mac: `artifacts_root` derived as `<state_dir>/artifacts`)

**Interfaces:**
- Consumes: `warden.ArtifactsRequest/Response`, `CreateRequest.Artifacts`, suffixes (Task 3); `Backend.Artifacts` implementations (Tasks 4, 5); `sshsrv.Session.ClientKey()` (Task 2).
- Produces:
  ```go
  // in Backend and NativeBackend:
  Artifacts(ctx context.Context, r warden.ArtifactsRequest) (warden.ArtifactsResponse, error)

  // in Config: ArtifactsRoot (artifacts_root) holds the runs' encrypted
  // archives, <ArtifactsRoot>/<runID>.age. Empty: <StateDir>/artifacts.
  // Install puts it on the staging root's filesystem, so storing an
  // archive is a rename and it counts against the free-space floor.
  ArtifactsRoot string

  // in SubmitRequest (never on the wire):
  ClientKey ssh.PublicKey `json:"-"` // the submitting session's client key; nil keeps no artifacts

  // in Record:
  ClientKey   string           `json:",omitempty"` // authorized_keys line, no newline
  ClientKeyID string           `json:",omitempty"` // ssh.FingerprintSHA256 of it
  Artifacts   *ArtifactsResult `json:",omitempty"`

  // ArtifactsResult is what became of a run's artifacts; nil when it had none.
  type ArtifactsResult struct {
      Files   int       `json:"files"`
      Bytes   int64     `json:"bytes"`             // the encrypted archive's size
      Skipped int       `json:"skipped,omitempty"` // entries left out
      Expires time.Time `json:"expires,omitzero"`
      NotKept string    `json:"not_kept,omitempty"` // why none were kept
      Gone    string    `json:"gone,omitempty"`     // GoneFetched, GoneExpired, GoneDisk, GoneRevoked, GoneMissing (Tasks 7, 8)
      GoneAt  time.Time `json:"gone_at,omitzero"`
  }
  const (GoneFetched = "fetched"; GoneExpired = "expired"; GoneDisk = "disk"; GoneRevoked = "revoked"; GoneMissing = "missing")
  // Available reports whether the archive is on the runner to fetch.
  func (a *ArtifactsResult) Available() bool // non-nil, Files > 0, NotKept == "", Gone == ""

  // keepFor is how long a run's archive is kept: 24 × its duration,
  // clamped to [1 h, 168 h].
  func keepFor(created, finished time.Time) time.Duration
  func (r *Runner) artifactPath(runID string) string // <ArtifactsRoot>/<runID>.age
  // keepArtifacts asks the backend to archive the run's artifacts and
  // stores the result in e. It returns an error only when the runner is
  // shutting down, so the ending is retried at the next start.
  func (r *Runner) keepArtifacts(e *ending) error

  // recordFinalEnd gains the artifacts, written like pads: only when the record has none yet.
  func (r *Runner) recordFinalEnd(runID string, o outcome, pads []PadResult, artifacts *ArtifactsResult, jobStarted bool) error

  // in telemetry.RunEnd:
  Artifacts *ArtifactCounts // nil when no archive was kept
  type ArtifactCounts struct{ Files, Bytes int64 }
  ```
- At submit: `cmdSubmit` sets `req.ClientKey = s.ClientKey()`; `Submit` writes `ClientKey` (`strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k)))`) and `ClientKeyID` on the new record when the key is `ssh-ed25519` (a client key is ed25519: `trust.Revocations.Merge` accepts only that type).
- At start (`start`, beside `stagePads`): for a non-native run with a client key, make `<StagingRoot>/<runID>.artifacts` (`os.Mkdir` 0o700, then `restoreDirAccess(dir, stagingGID)` as `stagePads` does) and send `CreateRequest{..., Artifacts: true}`. A native run sends `Artifacts: true` too (the guest makes its own directory).
- `endStep` order (the `ending` gains `artifactsDone bool`, `artifacts *ArtifactsResult`, `cleaned bool`):
  1. record the end; learn the log path (unchanged);
  2. native, and not `artifactsDone`: `keepArtifacts` (before the Stop deletes the guest);
  3. Stop (unchanged);
  4. non-native, stopped, not `artifactsDone`: `keepArtifacts` — on every attempt until done, since the staged directory it needs is removed only at step 5;
  5. not `cleaned`: `publishPads`, `cleanup`, `cleaned = true`;
  6. `recordFinalEnd(..., e.artifacts, ...)`.
  A damaged ending (a record that can't be read, so no key) calls `Artifacts` with `Discard: true` after its Stop and ignores the answer; a probe ending does not, since the self-check asks for no directory. Reconcile's native endings (`e.stopped = true`, guest already reaped) set `artifactsDone` with `NotKept: "any artifacts were lost: the runner restarted before archiving them"` unless the outcome is `StartFailed`.
- `keepArtifacts`: read the record (after step 1 its `Finished` is set). No `ClientKey` → `Discard`, no result. Otherwise, on Linux (`Config.Backend == BackendWarden`) first `restoreDirAccess(<StagingRoot>/<runID>.artifacts, gid)` (Review Focus 1); then `Artifacts` under `context.WithTimeout(r.ctx, r.artifactsTimeout)` (`defaultArtifactsTimeout = 10 * time.Minute`). Then:
  - `r.ctx` done → return an error (retried at the next start);
  - an error whose `*warden.Error` has `Detail == warden.SandboxGoneDetail` → `NotKept: "any artifacts were lost with the run's sandbox"`;
  - any other error → log it, `NotKept: "could not archive the artifacts (details in the runner's log)"`;
  - `NotKept` in the answer → that, with `Skipped`;
  - `Files == 0` → no result (`Skipped > 0` alone: `NotKept: "N entries were links, special files or unreadable; nothing was kept"`);
  - else move `<staging root of the run>/<runID>.artifacts.age` (native: `nativeRoot()`) to `artifactPath` with `os.Rename`, falling back on `EXDEV` to a copy through `renameio.NewPendingFile` and removing the source; stat its size; `Expires = time.Now().UTC().Add(keepFor(rec.Created, rec.Finished))`. A failed move → `NotKept: "could not store the artifacts (details in the runner's log)"`.
- `removeStaged` also removes `<StagingRoot>/<runID>.artifacts`, `<StagingRoot>/<runID>.artifacts.age` and native `<nativeRoot>/<runID>.artifacts.age` (`makeRemovable` first for the directory). `restoreWorkspaceAccess` adds `<WorkspaceRoot>/<runID>.artifacts` to its list.
- `runEnd` sets `Artifacts` from a record whose archive was stored (`Files > 0 && NotKept == ""`).
- `New` makes `ArtifactsRoot` (0o700) if missing; failing that it logs an error and carries on: each run that kept files then fails at the move above and records `could not store the artifacts (details in the runner's log)` — degrade, don't refuse.

- [ ] **Step 1: Teach the fakes.** `fakeBackend` in `internal/runner/runner_test.go` gains `artifacts map[string]map[string]string` (run → name → content) and an `Artifacts` that builds a real archive with `artifacts.NewWriter` from it into `<stagingRoot>/<id>.artifacts.age` (and records calls in `events` as `"artifacts"`), plus `artifactsErr error`. The other fakes return `warden.ArtifactsResponse{}`.
- [ ] **Step 2: Write the failing tests** in `internal/runner/artifacts_test.go`, with a client key on the `SubmitRequest`:
  - `TestKeepFor`: 30 s → 1 h; 10 min → 4 h; 1 h → 24 h; 7 h 1 min → 168 h; 0 → 1 h.
  - `TestSubmitRecordsClientKey`: record holds the authorized-key line and `ssh.FingerprintSHA256`; a submit with no key holds neither.
  - `TestRunKeepsArtifacts`: the job "writes" `out.txt`; after the end the record has `Files: 1`, `Bytes` = the file's size at `artifactPath`, `Expires` within a second of now + 1 h; the archive opens with the test key; the staged directory and `.artifacts.age` are gone; the events show `stop` before `artifacts` before the record's final end.
  - `TestNativeArchivesBeforeStop` (native fake): `artifacts` before `stop`.
  - `TestArtifactsOverLimitRecorded`: fake answers `NotKept: artifacts.NotKeptTooLarge` → record says so; the run's `ExitCode` and `Reason` are the job's.
  - `TestArtifactsWardenErrorRecorded`: `artifactsErr` → `NotKept: "could not archive the artifacts (details in the runner's log)"`, logged once, the run ends normally.
  - `TestNoClientKeyDiscards`: the fake sees `Discard: true`; no result.
  - `TestKeepRestoresArtifactsDirAccess` (`Backend: BackendWarden`; `restoreDirAccess` has Linux and other builds, `restore_linux.go`, `restore_other.go`): the staged directory chmodded `0o000` before the fake's `Artifacts` → it was `workspaceDirMode` when the fake ran.
  - `TestReconcileRetriesArtifactsAfterRestart`: close the runner while the fake's `Artifacts` blocks on its context (Close cancels `r.ctx`) → record still `TeardownPending`; a new runner's `Reconcile` archives and records `Files: 1`.
  - `TestArtifactsStoredAcrossFilesystemsByCopy`: unit-test the move helper with a fake `rename` returning `EXDEV` → content copied, source removed.
  - `TestRunEndReportsArtifactCounts`: `OnRunEnd` sees `Artifacts{Files: 1, Bytes: n}`; a run with none sees nil.
  - `TestLoadConfigArtifactsRoot` in the existing config tests: default `<state_dir>/artifacts`; set value kept; Mac backends derive it and refuse a set value, as for `staging_root`.
- [ ] **Step 3: Run** `go test ./internal/runner/ -run 'KeepFor|ClientKey|Artifacts|Archives|Discards|Reconcile' ` — FAIL.
- [ ] **Step 4: Implement** per Interfaces, including the install template and dir, and the docs rows.
- [ ] **Step 5: Run** `go test ./... && go vet ./... && just license-check && just docs-build` — PASS, pristine.
- [ ] **Step 6: Commit** — `runner: keep a run's artifacts encrypted to its submitter`.

### Task 7: The runner serves artifacts to their submitter alone

**Files:**
- Modify: `internal/runner/commands.go` (`Commands`, `cmdArtifacts`, `cmdArtifactsDone`, `statusLine`, `finalLine`, `waitForPadResults` → `waitForTeardownResults`), `internal/runner/lifecycle.go` (`artifactsWait` field and default)
- Test: `internal/runner/artifacts_test.go` (or `commands` tests beside the existing attach tests in `runner_test.go`, over the real SSH bridge those use)
- Modify: `docs/reference/cli.md` (`## allmyram status output`: `artifacts`)

**Interfaces:**
- Consumes: `Record.ClientKeyID`, `ArtifactsResult`, `artifactPath`, `Gone*` (Task 6); `Session.ClientKey()` (Task 2).
- Produces (wire):
  ```
  artifacts RUN       one JSON line, ArtifactsHeader, then, when available, exactly Bytes bytes of ciphertext
  artifacts-done RUN  confirms a fetch: the archive is deleted, the record says GoneFetched
  ```
  ```go
  // ArtifactsHeader is the first line of `artifacts`. To anyone but the
  // submitter, and for a run with no artifacts, it is exactly {"available":false}.
  type ArtifactsHeader struct {
      Available bool      `json:"available"`
      Bytes     int64     `json:"bytes,omitempty"`
      Files     int       `json:"files,omitempty"`
      Skipped   int       `json:"skipped,omitempty"`
      Expires   time.Time `json:"expires,omitzero"`
      Pending   bool      `json:"pending,omitempty"` // the run's teardown, and so its archive, is not done yet
      NotKept   string    `json:"not_kept,omitempty"`
      Gone      string    `json:"gone,omitempty"`
      GoneAt    time.Time `json:"gone_at,omitzero"`
  }
  // in statusLine and finalLine (only for the submitter's session; others get neither):
  Artifacts        *ArtifactsResult `json:"artifacts,omitempty"`
  ArtifactsPending bool             `json:"artifacts_pending,omitempty"` // finalLine only
  // ownsRun reports whether the session's client key submitted the run.
  func ownsRun(rec Record, s sshsrv.Session) bool // rec.ClientKeyID != "" && == ssh.FingerprintSHA256(s.ClientKey())
  ```
- Attach waits for the run's teardown results up to `padResultWait` when only pads may come, and up to `artifactsWait` (`defaultArtifactsWait = 2 * time.Minute`) when the session owns a run whose `ClientKey` is set and whose reason is not `StartFailed`; `ArtifactsPending` says it gave up waiting.
- A fetch of a run whose archive is missing from disk under a record that says available marks the record `Gone: GoneMissing` (now), logs it, and answers with that.
- `artifacts-done` for a non-owner or a run with nothing available succeeds and changes nothing.

- [ ] **Step 1: Write the failing tests** (two client certificates from the test day key, keys A and B; run submitted by A with artifacts):
  - `TestFetchServesSubmitter`: A's `artifacts RUN` → header `available`, `bytes` = file size, then exactly that many bytes, equal to the file; `artifacts-done` → file gone, record `Gone: "fetched"`, `GoneAt` set; a second `artifacts` → `{"available":false,"gone":"fetched","gone_at":...}`.
  - `TestOtherKeySeesNoArtifacts`: B's `artifacts RUN` stdout is byte-for-byte A's stdout for a run with no artifacts (`{"available":false}\n`); B's `attach` final line and `status` have no `artifacts` key; B's `artifacts-done` leaves the file.
  - `TestFetchPendingWhileTearingDown`: fake `Artifacts` held → A sees `pending: true`.
  - `TestAttachWaitsForArtifacts`: A's attach final line carries `artifacts.files == 1`; with the fake held past a shortened `artifactsWait` → `artifacts_pending: true`.
  - `TestFetchNotKept`: `not_kept` text passed to A.
  - `TestFetchUnknownRun`: `no run r-…` as other commands say (`getRun`).
- [ ] **Step 2: Run** — FAIL.
- [ ] **Step 3: Implement**; update `cli.md`'s status table.
- [ ] **Step 4: Run** `go test ./internal/runner/ && just docs-build` — PASS.
- [ ] **Step 5: Commit** — `runner: serve a run's artifacts to the laptop that submitted it`.

### Task 8: The runner deletes archives on expiry, low disk and revocation

**Files:**
- Modify: `internal/runner/artifacts.go`, `internal/runner/lifecycle.go` (`guardDisk`, `checkDiskFloor`, `Reconcile` starts the sweeper and removes orphans), `cmd/allmyram/runner.go` (`sshsrv.Config.OnRevoked: r.DropArtifactsOf`; after `Reconcile`, `r.DropArtifactsOf` the keys of `id.revs.List()`)
- Test: `internal/runner/artifacts_test.go`, `internal/runner/diskfloor_test.go`, `internal/client/client_test.go`
- Modify: `docs/explanation/how-allmyram-runs.md` (new section `## Artifacts`, after `## Scratch pads`: the directory, the archive, who can fetch, how long they wait, what deletes them early)

**Interfaces:**
- Consumes: `ArtifactsResult`, `Gone*`, `artifactPath` (Task 6); `Config.OnRevoked` (Task 2).
- Produces:
  ```go
  // sweepArtifacts deletes every archive past its Expires (Gone: GoneExpired, GoneAt: Expires).
  func (r *Runner) sweepArtifacts(now time.Time)
  // freeArtifactsForFloor deletes unfetched archives, nearest expiry first,
  // while the data filesystem is under its floor (Gone: GoneDisk, GoneAt: now),
  // and reports how many it deleted.
  func (r *Runner) freeArtifactsForFloor() int
  // DropArtifactsOf deletes the archives of runs submitted by any of keys (Gone: GoneRevoked).
  func (r *Runner) DropArtifactsOf(keys []ssh.PublicKey)
  // removeOrphanArchives deletes files in ArtifactsRoot that no record says are available.
  func (r *Runner) removeOrphanArchives()
  const defaultArtifactSweepEvery = time.Minute
  ```
- `guardDisk`: when low, `freeArtifactsForFloor` first, read again, and signal runs only if still low. `checkDiskFloor` (Submit) does the same before refusing.
- `Reconcile` ends with `removeOrphanArchives` and starts one goroutine (counted in `r.monitors`, ended by `r.ctx`) that calls `sweepArtifacts(time.Now())` every `artifactSweepEvery` (a field, so tests shorten it).
- A record whose archive file is already gone is marked, not an error. Every change goes through `r.update` (the run's lock).

- [ ] **Step 1: Write the failing tests:**
  - `TestSweepDeletesExpired`: two archives, one past `Expires` → file gone, `Gone: "expired"`, `GoneAt == Expires`; the other kept.
  - `TestFloorDeletesNearestExpiryFirst` (with `dataFloor` and the free-space reading replaced as `diskfloor_test.go` does): three archives, freeing the first suffices → only it deleted, `Gone: "disk"`; and in `guardDisk` no run is signalled when deleting archives was enough (`TestGuardFreesArchivesBeforeStoppingRuns`).
  - `TestSubmitFreesArchivesBeforeRefusing`.
  - `TestDropArtifactsOfRevokedKey`: runs by A and B; `DropArtifactsOf([A])` → A's gone with `Gone: "revoked"`, B's kept.
  - `TestReconcileRemovesOrphanArchives`: a `.age` with no record, and one whose record says `Gone` → both removed; one available → kept.
  - `TestRevocationDeletesArtifacts` in `internal/client/client_test.go`: the rig's `sshsrv.Config` (built in `rig.start`) gets `OnRevoked: r.DropArtifactsOf`, the same line `cmd/allmyram/runner.go` gets; a run's archive is kept, the laptop then holds a revocation of a second key that submitted another run, and its next command's trust exchange delivers it → that run's archive is deleted, the first kept. `cmd/allmyram/runner.go`'s one-line wiring has no test of its own (its tests start no SSH server); Task 13 Step 7 checks it on a real runner.
- [ ] **Step 2: Run** — FAIL.
- [ ] **Step 3: Implement**; write the explanation section.
- [ ] **Step 4: Run** `go test ./internal/runner/ ./cmd/allmyram/ && just docs-build` — PASS.
- [ ] **Step 5: Commit** — `runner: delete archives at expiry, for disk and on revocation`.

### Task 9: The sink counts each run's artifacts

**Files:**
- Modify: `internal/telemetry/records.go` (`RunEndLog`), `internal/telemetry/records_test.go`
- Modify: `deploy/linux/sink.sql` (`run_ends`: `artifact_files`, `artifact_bytes`; `api_runs`: the same), `internal/sinkquery/sinkquery.go` (`RunEnd.ArtifactFiles`, `RunEnd.ArtifactBytes`, `*int64`, `json:"artifact_files"`/`"artifact_bytes"`, null when none), `internal/sink/follow.go` (`readRunEnd`)
- Test: `internal/sink/follow_test.go`, `internal/sink/query_test.go`, `internal/sinkquery/follow_test.go`, `internal/sinkquery/sinkquery_test.go` (their exact JSON lines gain the two nulls)
- Modify: `docs/reference/sink-queries.md` (`runs` columns), `docs/reference/linux-runner.md` (the sentence naming what `run_ends` has)

**Interfaces:**
- Consumes: `telemetry.RunEnd.Artifacts` (Task 6).
- Produces: run-end log attributes `artifact_files` and `artifact_bytes` (int), present only when an archive was kept; the view and API columns above.

- [ ] **Step 1: Write the failing tests:** `records_test.go` `TestRunEndLogArtifacts` (present with values; absent when nil); `follow_test.go` and `query_test.go` (the DuckDB one skips itself, saying so, without `duckdb`) read them back and give null for a record without them.
- [ ] **Step 2: Run** `go test ./internal/telemetry/ ./internal/sink/ ./internal/sinkquery/` — FAIL.
- [ ] **Step 3: Implement**; update the docs.
- [ ] **Step 4: Run** the same, with DuckDB on the PATH so the SQL tests run (`just test-race` puts it there on a runner), and `just docs-build` — PASS.
- [ ] **Step 5: Commit** — `sink: count each run's artifacts and their size`.

### Task 10: The client fetches artifacts when a run ends

**Files:**
- Create: `internal/client/artifacts.go`, `internal/client/artifacts_test.go`
- Modify: `internal/client/client.go` (`finalLine`, `conclude`, `recordEnded`, `Client.artifactsDir` and `SetArtifactsDir`)
- Modify: `internal/client/client_test.go` (`fakeBackend.Artifacts` writes a real archive, as Task 6's does)
- Modify: `internal/ledger/ledger.go` (`End.Artifacts`), `internal/ledger/runs.go` (`mergeEnds` keeps the client's), `internal/ledger/runs_test.go`

**Interfaces:**
- Consumes: `runner.ArtifactsHeader`, `runner.ArtifactsResult`, `finalLine.Artifacts/ArtifactsPending` (Task 7); `artifacts.Unpack`, `artifacts.ParseIdentity` (Task 1).
- Produces:
  ```go
  // in ledger:
  type Artifacts struct {
      Files   int       `json:"files"`
      Bytes   int64     `json:"bytes"`
      Skipped int       `json:"skipped,omitempty"`
      Expires time.Time `json:"expires,omitzero"`
      NotKept string    `json:"not_kept,omitempty"`
  }
  // in ledger.End:
  Artifacts *Artifacts `json:"artifacts,omitempty"` // as the runner reported them when the run ended; mergeEnds keeps the client's

  // in client:
  const DefaultArtifactsDir = "allmyram-artifacts"
  // SetArtifactsDir sets where fetched artifacts go: <dir>/<run-id>/.
  // "" is DefaultArtifactsDir in the current directory.
  func (c *Client) SetArtifactsDir(dir string)
  // Fetched is a fetch that unpacked.
  type Fetched struct{ Path string; Files int; Bytes int64 }
  // ErrNoArtifacts: the runner holds none for this laptop.
  var ErrNoArtifacts = errors.New("no artifacts")
  // GoneError says what became of an archive that was kept.
  type GoneError struct{ Header runner.ArtifactsHeader }
  func (e *GoneError) Error() string // "fetched already at T", "expired at T", "removed at T to free the runner's disk", "removed at T: the client key that ran it was revoked", "missing from the runner since T", or the NotKept text
  // FetchArtifacts fetches, decrypts and unpacks a run's artifacts into
  // <dir>/<runID>, then confirms with artifacts-done. The unpack is complete
  // before the confirmation; a failed confirmation is reported but the files stay.
  func (c *Client) FetchArtifacts(ctx context.Context, runID string) (Fetched, error)
  ```
- Streaming: a session like `attachOnce`'s (`client.go`), reading the header line with a `bufio.Reader`, then `io.LimitReader(rest, header.Bytes)` straight into `artifacts.Unpack`; the identity from `os.ReadFile(c.keyPath)`; `c.call` is not used because it buffers stdout.
- An older runner's `unknown command` (refusal with status 127) → error `runner %q is older than this client and keeps no artifacts`.
- `conclude`: after `recordEnded` (which now writes `End.Artifacts` from `final.Artifacts`) and the pad warnings, before the exit-status switch:
  - `final.Artifacts` available → `FetchArtifacts`; success prints `allmyram: run R's artifacts (N files, SIZE) are in PATH`, plus `M entries were left out (links, special files or unreadable)` when `Skipped > 0`; failure prints `allmyram: could not fetch run R's artifacts: ERR; fetch them until TIME with: <allmyram artifacts --runner NAME R>` (built with `c.command`).
  - `NotKept` → `allmyram: run R's artifacts were not kept: TEXT`.
  - `ArtifactsPending` → `allmyram: run R's artifacts are still being archived; fetch them with: …`.
  - The return value is never changed by any of these.

- [ ] **Step 1: Write the failing tests** over the rig (`client_test.go` `newRig`), with the fake warden holding artifacts:
  - `TestRunFetchesArtifacts`: `Run` in a temp working directory → exit status the job's; `allmyram-artifacts/<run-id>/out.txt` holds the content; stderr names the path; the runner's archive is gone (`artifacts-done` happened); the ledger's ended line has `artifacts.files == 1`.
  - `TestAttachFetchesArtifacts`: the same through `Attach` with `SetArtifactsDir(t.TempDir())`.
  - `TestFetchFailureKeepsExitStatus`: the artifacts directory's parent is read-only → exit status still the job's (e.g. 3), stderr has the `fetch them until` hint with `--runner smaug`, the archive is still on the runner.
  - `TestFetchRefusesExistingDestination`: `<dir>/<run-id>` exists with a file → error naming it, the file untouched, archive kept.
  - `TestFetchLater`: after a failed fetch, `FetchArtifacts` → success.
  - `TestFetchGone`: after a fetch, again → `*GoneError` whose text starts `fetched already at`.
  - `TestNotKeptReported` and `TestArtifactsPendingReported`.
  - `TestOldRunnerHasNoArtifactsCommand`: the rig's `wrapCommands` deletes `artifacts` → the error says the runner is older.
  - `runs_test.go` `TestMergeEndsKeepsClientArtifacts`: sink end + client end with artifacts → merged has the client's.
- [ ] **Step 2: Run** `go test ./internal/client/ ./internal/ledger/` — FAIL.
- [ ] **Step 3: Implement** per Interfaces.
- [ ] **Step 4: Run** `go test ./... && go vet ./...` — PASS, pristine.
- [ ] **Step 5: Commit** — `client: fetch a run's artifacts when it ends`.

### Task 11: The commands: `run --artifacts-dir`, `attach --artifacts-dir`, `allmyram artifacts`, `runs` and Hoard's JSON

**Files:**
- Modify: `cmd/allmyram/run.go` (`--artifacts-dir` for run; `runCommandFlags` gains an `extra func(*flag.FlagSet)` parameter that attach uses for `--artifacts-dir`; new `runArtifacts`), `cmd/allmyram/main.go` (usage line; `case "artifacts"`), `cmd/allmyram/runs.go` (an `ARTIFACTS` column), `cmd/allmyram/run_test.go`, `cmd/allmyram/runs_test.go`
- Modify: `internal/hoard/apijson.go` (`endJSON.Artifacts` with `Expires *Time`), `internal/hoard/*_test.go` that pin the end's JSON
- Modify: `docs/reference/cli.md` (`run`'s flag table: `--artifacts-dir`; `### What run prints when the job ends`: the artifacts lines; a new `## allmyram artifacts`; `## allmyram runs`: the column; the `--json` field), `docs/reference/hoard-json.md` (`end.artifacts`, and its full example), `CHANGELOG.md` (Unreleased › The client and › Runners: job artifacts, one entry each)

**Interfaces:**
- Consumes: `Client.SetArtifactsDir`, `FetchArtifacts`, `GoneError`, `ErrNoArtifacts` (Task 10); `ledger.End.Artifacts`.
- Produces (CLI):
  - `allmyram run … --artifacts-dir DIR` and `allmyram attach --runner NAME [--artifacts-dir DIR] RUN`: fetched artifacts go to `DIR/<run-id>/`; default `./allmyram-artifacts/<run-id>/`.
  - `allmyram artifacts [--runner NAME] [--dir DIR] RUN`: fetches later. Without `--runner`, the runner is the one the ledger (`ledger.Open(dir).Read(time.Time{})` folded by `ledger.Runs`) records for `RUN`; a run the ledger does not hold needs `--runner` (exit 2 with that message). Exit 0 fetched; 1 none, gone (with `GoneError`'s words) or failed.
  - `runs` table: `ARTIFACTS` between `MEMORY` and `REPO`: `N files, SIZE, until 2006-01-02 15:04` (local time, the table's own display choice), `none kept` when `NotKept` is set, `-` otherwise; `--json` carries `end.artifacts` unchanged.
  - Hoard JSON: `end.artifacts` = `{"files":N,"bytes":N,"skipped":N?,"expires":"<TimeLayout>"?,"not_kept":"…"?}`.

- [ ] **Step 1: Write the failing tests:** `run_test.go` `TestParseRunFlagsArtifactsDir` (default empty; set value made absolute), `TestAttachArtifactsDirFlag`, `TestArtifactsCommandUsage` (no run ID → 2; unknown run without `--runner` → 2 naming `--runner`), `TestArtifactsCommandFetches` (end to end over the in-process rig `cmd/allmyram` tests already use for `run`); `runs_test.go` `TestRunsShowsArtifacts` (the three cell forms); `internal/hoard` `TestEndJSONArtifacts` (nine fractional digits on `expires`).
- [ ] **Step 2: Run** `go test ./cmd/allmyram/ ./internal/hoard/` — FAIL.
- [ ] **Step 3: Implement**; write the docs and CHANGELOG entries.
- [ ] **Step 4: Run** `go test ./... && just docs-build` — PASS (the reference-example tests that parse `hoard-json.md` pass with the new example).
- [ ] **Step 5: Commit** — `cmd: fetch artifacts later, and show them in runs`.

### Task 12: Hoard shows a run's artifacts

**Files:**
- Modify: `app/macos/Sources/HoardKit/Models.swift` (`End.artifacts: EndArtifacts?`; `struct EndArtifacts: Codable, Hashable, Sendable { files: Int; bytes: Int64; skipped: Int?; expires: APITime?; notKept: String? }`), `app/macos/Sources/HoardUI/RunDetail.swift` (a `FieldGroup(title: "Artifacts")` after "Ending": `Files` "N files, SIZE", `Kept until` the time, `Left out` when skipped; or `Not kept` with the reason)
- Modify: `app/macos/Tests/HoardKitTests/Fixtures.swift`, `ModelTests.swift`; `app/macos/Tests/HoardUITests/RunsTests.swift` (`RunDetail` groups); `app/macos/Sources/HoardFixtures/Fixtures.swift` if the previews' runs should show it

**Interfaces:**
- Consumes: the JSON from Task 11. Hoard shows; it does not fetch (spec).

- [ ] **Step 1: Write the failing tests:** `ModelTests` decodes `end.artifacts` from the fixture (and its absence); a `RunDetail` test finds the "Artifacts" group with `Files` = `"3 files, 1.0 KiB"` and `Kept until`, and one with `Not kept` = the reason.
- [ ] **Step 2: Run** `just app-test --filter 'ModelTests|RunDetail'` — FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `just app-test && just app` — PASS, no warnings.
- [ ] **Step 5: Commit** — `app: show a run's artifacts in its details`.

### Task 13: Acceptance on real runners (the owner runs it)

**Files:**
- Create: `docs/acceptance/job-artifacts.md` (what ran, on which commit and binaries, what was seen; no host names, as `docs/acceptance/serve.md` writes them)
- Modify: `docs/superpowers/index.md` (`## Job artifacts`: the acceptance record)

Before it: install the branch's build on one Linux runner, one Mac runner with Lima and native macOS jobs enabled (`docs/how-to/upgrade-runners-with-ansible.md`), and use a client from the same commit.

- [ ] **Step 1: Linux.** `allmyram run --runner L --no-compose --image docker.io/library/alpine:3.20 -- sh -c 'mkdir -p "$ALLMYRAM_ARTIFACTS/d"; head -c 1048576 /dev/urandom > "$ALLMYRAM_ARTIFACTS/d/r.bin"; ln -s /etc/passwd "$ALLMYRAM_ARTIFACTS/l"; echo ok > "$ALLMYRAM_ARTIFACTS/x.txt"; chmod 600 "$ALLMYRAM_ARTIFACTS/x.txt"; exit 3'` → exit 3; the files in `./allmyram-artifacts/<run-id>/` (`r.bin` byte-identical to a `sha256sum` the job printed); the link and, if the warden could not read it, `x.txt` counted as left out; `runs` shows the row; on the runner `<data dir>/runner/artifacts` is empty and `<data dir>/staging` holds nothing of the run.
- [ ] **Step 2: The runner's disk holds only ciphertext.** Same job with `--time-limit` long, `allmyram cancel` it, then before fetching (run with `--artifacts-dir` pointing at a read-only directory so the fetch fails), read `<run-id>.age` on the runner as root: `age` header present, the marker string the job wrote absent (`grep -c`); then `allmyram artifacts --runner L RUN` fetches it.
- [ ] **Step 3: Another laptop.** From a second client key (a second laptop, or a second config made with `allmyram join`), `allmyram artifacts --runner L RUN` of an unfetched run → "no artifacts"; `attach` shows no artifacts.
- [ ] **Step 4: Over the limit and disk.** A job writing 1.1 GiB of `/dev/urandom` → job result unchanged, "artifacts over 1 GiB, not kept". With `data_free_floor_bytes` raised above free space for a moment, an unfetched archive is deleted with "removed … to free the runner's disk" and no job is stopped while archives remained.
- [ ] **Step 5: Mac with Lima.** Step 1's job on the Mac runner → fetched; the Mac's share and `<state_dir>/artifacts` hold only `.age` files at any point (`find … -newer`), none left after the fetch.
- [ ] **Step 6: Native macOS guest.** `allmyram run --runner M --target macos -- /bin/bash -ec 'echo hi > "$ALLMYRAM_ARTIFACTS/hi.txt"; ln -s /etc "$ALLMYRAM_ARTIFACTS/etc"'` → `hi.txt` fetched, the link left out; and the Hoard UI tests' `.xcresult` bundle written to `$ALLMYRAM_ARTIFACTS` by the existing `TestSubmitTartUI` probe opens in Xcode on the laptop.
- [ ] **Step 7: Revocation and expiry.** Revoke a throwaway client key that has an unfetched archive (`allmyram revoke`), connect with the owner's laptop so the runner learns it → archive deleted, the run's record says revoked. Leave one short run's archive unfetched past its hour → `allmyram artifacts` says `expired at …`.
- [ ] **Step 8: Write the record and list it; commit** — `docs: record job artifacts on a Linux runner, a Mac runner and a macOS guest`. Run `just docs-build` first.
