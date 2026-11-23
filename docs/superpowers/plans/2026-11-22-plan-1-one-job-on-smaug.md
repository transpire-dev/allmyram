# Plan 1: One Job on smaug — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** From the laptop, run Transpire's `meristem` unit tests as a batch job on smaug inside gVisor, with forced egress, per-job limits, streamed output and the real exit code, and nothing allmyram ships running as root.

**Architecture:** One Go module with two binaries. `allmyram` is the client and the runner (an SSH server reached over tailcat, certificate-authenticated). `allmyram-helper` runs as its own unprivileged user holding containerd's socket and the delegated job slice; it builds every pod spec itself from a constrained job description. The runner owns run state on disk, runs the egress proxy, checks egress at start-up, and reconciles sandboxes after a restart.

**Tech Stack:** Go 1.27; `github.com/tailscale/tailcat` v0.7.0; `golang.org/x/crypto/ssh`; `k8s.io/cri-api` (CRI v1) over gRPC; containerd 1.7.24 + gVisor `release-20261116.0` on Debian 13; nftables; CNI bridge plugin.

**Spec:** `docs/superpowers/specs/2026-11-22-allmyram-design.md` (approved). Evidence: `docs/experiments.md` (#n below).

## Global Constraints

- Module path `allmyram` (my call; renamed when the repo gets a public home). `go 1.27.1` in `go.mod` (tailcat v0.7.0 requires it).
- Linux binaries are built on the laptop with `GOOS=linux GOARCH=amd64 CGO_ENABLED=0`; smaug has Go 1.24, too old for tailcat.
- Nothing allmyram ships runs as root after the one-time install. Users: `allmyram-runner`, `allmyram-helper`.
- The helper builds pod specs itself; it accepts only a `job.Job` (Task 1) plus a run ID and a workspace path. Always: runtime handler `runsc`, the job's own cgroup as `cgroup_parent`, no added capabilities, not privileged, no host namespaces, exactly one host mount (the run's workspace at `/workspace`).
- Job limits go on the job's cgroup: `memory.max`, `memory.swap.max` = `0`, `cpu.max`, `pids.max`, and `cpu.idle` = `1` (#7: a container's own limit does nothing under gVisor).
- Egress network `allmyram-egress`, bridge `allmyram-e0`, subnet `10.78.0.0/24`, gateway/proxy `10.78.0.1:3128`, pods from `10.78.0.10`; no route out, no masquerade (#13).
- Proxy policy: allow only if every resolved address is globally routable (`netip.Addr` checked against the same exclusions as Python's `is_global`: private, loopback, link-local, `100.64.0.0/10`, ULA, multicast, unspecified, reserved); decide on the resolved address and dial that address; refuse to listen on `0.0.0.0`/`::`.
- Job env: `HTTP_PROXY` and `HTTPS_PROXY` = `http://10.78.0.1:3128`; `NO_PROXY` = `localhost,127.0.0.1,::1` plus service names.
- Default batch time limit: 2 h (runner config `default_time_limit`).
- Client certificates: principal `client`, valid 24 h. Runner host certificates: principal = runner name, valid 30 days.
- Snapshot transfer uses `git send-pack`, never `git push` (no push hooks, #3). LFS-tracked paths in the snapshot tree refuse the job, listing the paths.
- Run IDs are unique (`r-` + 16 lowercase hex chars from crypto/rand); the content hash and the idempotency key are separate fields.
- Every proxy decision is one JSON log line with `time`, `run_id`, `client`, `host`, `port`, `resolved`, `decision`, `rule`.

## Review Focus

1. **Output without a trailing newline, or split across CRI log lines** (CRI's `P` partial tag): the client must print exactly the bytes the job wrote. Test in Task 9.
2. **The laptop sleeps mid-run:** reattaching with offsets must print nothing twice and lose nothing. Test in Task 9 (offset reads) and Task 11 (client resume).
3. **Snapshotting from a git worktree** (Transpire's agents all work in worktrees), and with a detached HEAD: must work, and must not touch the main checkout's index. Test in Task 2.
4. **Two submissions with the same idempotency key at the same moment:** exactly one run. Test in Task 10.
5. **A job printing gigabytes fast:** the runner and client stream from disk; their memory stays flat. Test in Task 9 (bounded reader) and measured in Task 14.

---

### Task 1: Module, job description, run IDs, project commands

**Files:**
- Create: `go.mod`, `justfile`, `internal/job/job.go`, `internal/job/job_test.go`

**Interfaces:**
- Produces:
  - `type Limits struct { MemoryBytes int64; CPUMillis int64; Pids int64 }`
  - `type Service struct { Name, Image string; Command []string; Env map[string]string; ReadyTCPPort int }`
  - `type Job struct { Image string; Command []string; Env map[string]string; WorkingDir string; Limits Limits; TimeLimit time.Duration; Services []Service }` (JSON field names: snake_case)
  - `func (j Job) Validate() error`
  - `func (j Job) ContentHash(snapshotSHA string) string` (hex sha256 over canonical JSON of the job plus the snapshot SHA)
  - `func NewRunID() string`

- [ ] **Step 1: Write the failing tests**

```go
func TestValidateRejects(t *testing.T) {
	ok := Job{Image: "docker.io/library/alpine:3.20", Command: []string{"true"},
		Limits: Limits{MemoryBytes: 256 << 20, CPUMillis: 1000, Pids: 512}}
	cases := map[string]func(*Job){
		"empty image":        func(j *Job) { j.Image = "" },
		"empty command":      func(j *Job) { j.Command = nil },
		"zero memory":        func(j *Job) { j.Limits.MemoryBytes = 0 },
		"zero pids":          func(j *Job) { j.Limits.Pids = 0 },
		"absolute workdir":   func(j *Job) { j.WorkingDir = "/etc" },
		"escaping workdir":   func(j *Job) { j.WorkingDir = "../x" },
		"bad service name":   func(j *Job) { j.Services = []Service{{Name: "Bad_Name", Image: "x"}} },
		"duplicate service":  func(j *Job) { j.Services = []Service{{Name: "db", Image: "x"}, {Name: "db", Image: "y"}} },
		"proxy env override": func(j *Job) { j.Env = map[string]string{"HTTPS_PROXY": "http://evil"} },
	}
	if err := ok.Validate(); err != nil { t.Fatalf("valid job rejected: %v", err) }
	for name, mutate := range cases {
		j := ok; mutate(&j)
		if j.Validate() == nil { t.Errorf("%s: accepted", name) }
	}
}

func TestContentHashStableAndSensitive(t *testing.T) {
	j := Job{Image: "a", Command: []string{"x"}, Env: map[string]string{"B": "2", "A": "1"}}
	k := Job{Image: "a", Command: []string{"x"}, Env: map[string]string{"A": "1", "B": "2"}}
	if j.ContentHash("s1") != k.ContentHash("s1") { t.Error("map order changed the hash") }
	if j.ContentHash("s1") == j.ContentHash("s2") { t.Error("snapshot not in hash") }
}

func TestNewRunID(t *testing.T) {
	re := regexp.MustCompile(`^r-[0-9a-f]{16}$`)
	seen := map[string]bool{}
	for i := 0; i < 1000; i++ {
		id := NewRunID()
		if !re.MatchString(id) || seen[id] { t.Fatalf("bad or repeated id %q", id) }
		seen[id] = true
	}
}
```

Service names must be DNS labels (`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`). `Validate` rejects env keys `HTTP_PROXY`, `HTTPS_PROXY`, `NO_PROXY` in any case (the helper sets them).

- [ ] **Step 2: Run to see them fail:** `go test ./internal/job/` → compile errors (types undefined).
- [ ] **Step 3: Implement `internal/job/job.go`** with `go.mod` (`module allmyram`, `go 1.27.1`). Canonical JSON: `encoding/json` already sorts map keys.
- [ ] **Step 4: Write `justfile`** with recipes `test` (`go test ./...`), `vet` (`go vet ./...`), `build-linux` (both binaries for linux/amd64, CGO off, into `dist/linux-amd64/`), and `test-smaug PKG` (cross-compile `go test -c -tags integration` for PKG, `scp` to `smaug:allmyram-test/`, run it there with `-test.v`, print the result). Each recipe has a one-line comment saying when to use it.
- [ ] **Step 5: Run:** `just test` → PASS; `just vet` → no output.
- [ ] **Step 6: Commit** `job: describe a job and give each run an ID`.

### Task 2: Snapshot a working tree (client)

**Files:**
- Create: `internal/snapshot/snapshot.go`, `internal/snapshot/snapshot_test.go`

**Interfaces:**
- Produces:
  - `func Take(ctx context.Context, repoDir, message string) (commitSHA string, err error)` (port of `spike/snapshot.py`, #3)
  - `func LFSPaths(ctx context.Context, repoDir, treeish string) ([]string, error)` (paths in the tree whose `git check-attr filter` is `lfs`)
  - `func RepoKey(ctx context.Context, repoDir string) (string, error)` (the lexically first root commit SHA: `git rev-list --max-parents=0 HEAD`; identifies a repo across clones and worktrees)

- [ ] **Step 1: Write the failing tests**, each building a real repo with `git` in `t.TempDir()`:
  - `TestTakeIncludesUntrackedExcludesIgnored`: a committed file, a modified tracked file, an untracked file, and an ignored file; `git ls-tree -r --name-only <sha>` lists the first three, not the ignored one; `git show <sha>:modified.txt` has the modified content.
  - `TestTakeLeavesUserStateAlone`: record `git rev-parse HEAD`, `git status --porcelain`, the index file's bytes and `git stash list` before; identical after.
  - `TestTakeInWorktree`: `git worktree add ../wt`, change a file in `wt`, `Take(wt)`; the snapshot has the worktree's change and the main checkout's index bytes are unchanged.
  - `TestTakeDetachedHead`: `git checkout --detach`; `Take` succeeds and its parent is HEAD.
  - `TestLFSPaths`: `.gitattributes` with `*.bin filter=lfs diff=lfs merge=lfs -text`, a committed `a.bin` and `b.txt`; `LFSPaths` returns `["a.bin"]`; with no LFS attributes returns empty.
  - `TestRepoKeySameAcrossWorktree`: equal for the repo and its worktree.
- [ ] **Step 2: Run:** `go test ./internal/snapshot/` → FAIL (undefined).
- [ ] **Step 3: Implement.** Temporary index via `GIT_INDEX_FILE`, seeded by copying `git rev-parse --path-format=absolute --git-path index`; `add --all`, `write-tree`, `commit-tree -p HEAD`. For `LFSPaths`, list with `git ls-tree -r -z --name-only` and feed `git check-attr -z --stdin filter` with `--source=<treeish>`.
- [ ] **Step 4: Run:** PASS.
- [ ] **Step 5: Commit** `snapshot: capture a working tree without touching the user's state`.

### Task 3: Egress proxy

**Files:**
- Create: `internal/egress/policy.go`, `internal/egress/proxy.go`, `internal/egress/policy_test.go`, `internal/egress/proxy_test.go`

**Interfaces:**
- Produces:
  - `func Decide(addrs []netip.Addr) (allowed bool, rule string)` (rules: `public`, `no-address`, `not-global:<addr>`)
  - `type Resolver interface { LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) }` (`*net.Resolver` satisfies it)
  - `type Proxy struct { Listen netip.AddrPort; Resolver Resolver; Dial func(ctx context.Context, network, addr string) (net.Conn, error); Log io.Writer; RunIDFor func(client netip.Addr) string; MaxConnsPerClient int; IdleTimeout time.Duration }`
  - `func (p *Proxy) Serve(ctx context.Context) error` (handles `CONNECT host:port` and absolute-form `http://` requests; 403 with a reason on deny; 429 over the per-client cap)

- [ ] **Step 1: Write the failing tests**

```go
func TestDecide(t *testing.T) {
	deny := []string{"10.1.2.3", "172.16.0.1", "192.168.1.1", "127.0.0.1", "::1",
		"169.254.1.1", "fe80::1", "100.64.0.1", "100.97.207.72", "fd7a:115c:a1e0::53",
		"224.0.0.1", "0.0.0.0", "::", "240.0.0.1", "10.78.0.1"}
	for _, s := range deny {
		if ok, rule := Decide([]netip.Addr{netip.MustParseAddr(s)}); ok || rule != "not-global:"+s {
			t.Errorf("%s: got %v %q", s, ok, rule)
		}
	}
	for _, s := range []string{"1.1.1.1", "2606:4700:4700::1111", "104.20.23.154"} {
		if ok, _ := Decide([]netip.Addr{netip.MustParseAddr(s)}); !ok { t.Errorf("%s denied", s) }
	}
	if ok, _ := Decide([]netip.Addr{netip.MustParseAddr("1.1.1.1"), netip.MustParseAddr("10.0.0.1")}); ok {
		t.Error("mixed answer allowed")
	}
	if ok, rule := Decide(nil); ok || rule != "no-address" { t.Error("empty allowed") }
}
```

  Proxy tests run a real `Proxy` on `127.0.0.1:0` with a test `Resolver` (a map) and a `Dial` that records the address it was given and connects to a local `httptest` server:
  - `TestConnectAllowedDialsCheckedAddress`: resolver maps `example.test` → `93.184.216.34`; `CONNECT example.test:443` gets `200`, and `Dial` received `93.184.216.34:443`.
  - `TestHostnameResolvingPrivateRefused`: `inside.test` → `192.168.1.5`; response `403`; body contains `not-global:192.168.1.5`; `Dial` never called.
  - `TestNoRebinding`: a resolver that answers public first and private on any later call; exactly one lookup per request, and `Dial` gets the public address.
  - `TestAbsoluteHTTPForwarded`: `GET http://example.test/x HTTP/1.1` reaches the upstream with request line `GET /x HTTP/1.1` and no `Proxy-*` headers.
  - `TestLogLines`: each request writes one JSON line with keys `time, run_id, client, host, port, resolved, decision, rule`; `run_id` comes from `RunIDFor`.
  - `TestPerClientCap`: with `MaxConnsPerClient: 2`, a third concurrent CONNECT from the same client gets `429`.
  - `TestIdleTimeout`: with `IdleTimeout: 200*time.Millisecond`, an idle tunnel is closed within 1 s.
  - `TestRefusesWildcardListen`: `Serve` with `Listen` `0.0.0.0:3128` or `[::]:3128` returns an error without listening.
  - The proxy writes decisions to the runner's structured log (stdout, collected by journald, whose size caps bound it); it keeps no in-memory history.
- [ ] **Step 2: Run:** FAIL.
- [ ] **Step 3: Implement.** `Decide` uses `netip.Addr` methods (`IsPrivate`, `IsLoopback`, `IsLinkLocalUnicast`, `IsLinkLocalMulticast`, `IsMulticast`, `IsUnspecified`) plus explicit prefixes `100.64.0.0/10`, `240.0.0.0/4`, `0.0.0.0/8`, `fc00::/7`. Tunnels copy in both directions with deadlines refreshed on traffic.
- [ ] **Step 4: Run:** PASS.
- [ ] **Step 5: Commit** `egress: add the forced-egress proxy`.

### Task 4: Job cgroups (Linux)

**Files:**
- Create: `internal/cgroup/cgroup_linux.go`, `internal/cgroup/cgroup_linux_test.go`, `internal/cgroup/cgroup_integration_linux_test.go` (`//go:build integration`)

**Interfaces:**
- Consumes: `job.Limits`
- Produces: `func Create(root, runID string, l job.Limits) (path string, err error)`; `func Remove(path string) error`; `func Peak(path string) (int64, error)` (reads `memory.peak`)

- [ ] **Step 1: Write the failing tests.**
  - Unit (`TestCreateWritesLimits`, a `t.TempDir()` standing in for the delegated root): after `Create(root, "r-1", Limits{256<<20, 1500, 512})`, the files hold exactly `memory.max` = `268435456`, `memory.swap.max` = `0`, `cpu.max` = `150000 100000`, `pids.max` = `512`, `cpu.idle` = `1`.
  - `TestCreateRejectsEscapingRunID`: run IDs that aren't `^r-[0-9a-f]{16}$` are refused.
  - Integration (smaug, under `/sys/fs/cgroup/allmyram` from `spike/install_cgroup_parent.sh`): create, read the five files back from cgroupfs, `Remove`, the directory is gone.
- [ ] **Step 2: Run** `go test ./internal/cgroup/` → FAIL; then `just test-smaug ./internal/cgroup/` → FAIL.
- [ ] **Step 3: Implement.** `mkdir` then write each file. In a temp dir the files don't exist, so `Create` opens with `O_CREATE` only when the parent isn't a cgroupfs (check `statfs` magic `CGROUP2_SUPER_MAGIC`); on cgroupfs it writes existing files.
- [ ] **Step 4: Run both:** PASS.
- [ ] **Step 5: Commit** `cgroup: create per-job cgroups with limits`.

### Task 5: Pod specs the helper builds itself

**Files:**
- Create: `internal/helper/podspec.go`, `internal/helper/podspec_test.go`

**Interfaces:**
- Consumes: `job.Job`
- Produces:
  - `type PodSpec struct { Sandbox *runtimeapi.PodSandboxConfig; Services []*runtimeapi.ContainerConfig; Main *runtimeapi.ContainerConfig }`
  - `func BuildPodSpec(runID string, j job.Job, cgroupParent, workspace, workspaceRoot, logDir string) (PodSpec, error)`
  - constants `RuntimeHandler = "runsc"`, `ProxyURL = "http://10.78.0.1:3128"`, `LabelRunID = "allmyram.run-id"`

- [ ] **Step 1: Write the failing tests**
  - `TestPodSpecIsConfined`: for a job with one service, every container config has `Linux.SecurityContext` with no `Capabilities.AddCapabilities`, `Privileged == false`, namespace options `Network`, `Pid`, `Ipc` all `NamespaceMode_POD`; no `HostPath` other than `workspace`, which is mounted only on `Main`, at `/workspace`; `Sandbox.Linux.CgroupParent == cgroupParent`; `Sandbox.Labels[LabelRunID] == runID`.
  - `TestPodSpecEnv`: `Main` has `HTTP_PROXY` and `HTTPS_PROXY` = `ProxyURL` and `NO_PROXY` = `localhost,127.0.0.1,::1,<service names>`; job env passes through; `WorkingDir` is `/workspace/<j.WorkingDir>`.
  - `TestPodSpecRefusesWorkspaceOutsideRoot`: `workspace` not under `workspaceRoot` (after `filepath.Clean`, including `..` and symlink tricks resolved with `filepath.EvalSymlinks`) is an error.
  - `TestPodSpecRefusesInvalidJob`: an invalid `job.Job` returns `Validate`'s error.
  - `TestServicesBeforeMain`: `Services` keep the job's order; log paths are `<name>.log` and `main.log` under `logDir`.
- [ ] **Step 2: Run:** FAIL.
- [ ] **Step 3: Implement** with `k8s.io/cri-api/pkg/apis/runtime/v1` types. The runtime handler is passed at `RunPodSandbox` time (Task 6), never taken from the job.
- [ ] **Step 4: Run:** PASS.
- [ ] **Step 5: Commit** `helper: build confined pod specs from a job description`.

### Task 6: The helper: CRI calls, socket, peer check, binary

**Files:**
- Create: `internal/cri/client.go`, `internal/helper/server.go`, `internal/helper/protocol.go`, `internal/helper/server_test.go`, `internal/helper/helper_integration_linux_test.go` (`//go:build integration`), `cmd/allmyram-helper/main.go`

**Interfaces:**
- Consumes: `BuildPodSpec`, `cgroup.Create/Remove/Peak`
- Produces (the runner's view, JSON over a unix socket, one request per connection):
  - `type CreateRequest struct { RunID string; Job job.Job; Workspace string }` → `type CreateResponse struct { PodIP string; Error string }`
  - `type StopRequest struct { RunID string }` → `{ Error string }`
  - `type StatusRequest struct { RunID string }` → `type StatusResponse struct { State string /* "running" | "exited" | "unknown" */; ExitCode int; Reason string /* CRI reason, e.g. "Completed", "Error", "OOMKilled" */; MemoryPeak int64; LogPath string; Error string }`
  - `type Client struct { Socket string }` with `Create(ctx, CreateRequest) (CreateResponse, error)`, `Stop(ctx, runID) error`, `Status(ctx, runID) (StatusResponse, error)`
  - `func Serve(ctx context.Context, cfg ServerConfig) error`, `type ServerConfig struct { Socket, CRISocket, CgroupRoot, WorkspaceRoot, LogRoot string; AllowedUID uint32 }`

- [ ] **Step 1: Write the failing tests.**
  - Unit `TestPeerUIDRefused`: `checkPeer(conn, allowedUID)` over a real `socketpair` returns an error when `allowedUID` differs from `os.Getuid()`, nil when equal.
  - Unit `TestRequestValidation`: `Create` with a run ID not matching `^r-[0-9a-f]{16}$` or an invalid job is refused before any CRI call (`ServerConfig.CRISocket` points at a nonexistent path; the error is the validation error, not a dial error).
  - Integration on smaug (`just test-smaug ./internal/helper/`), against the real containerd CRI with the spike's install: `TestCreateRunsInGVisor` (job `alpine:3.20` running `cat /proc/version`; status reaches `exited` with exit 0; the log contains `gVisor`), `TestLimitEnforced` (#7's test: 256 MiB limit, `python:3.13-alpine` writing 512 MiB → `OOMKilled`, exit 137; the 128 MiB control → exit 0), `TestStopRemovesSandboxAndCgroup` (after `Stop`, `crictl pods` has no pod labelled with the run ID, and the cgroup directory is gone).
- [ ] **Step 2: Run:** unit FAIL; integration FAIL.
- [ ] **Step 3: Implement.** `internal/cri` wraps `RuntimeServiceClient`/`ImageServiceClient` over `unix://<CRISocket>`: pull if absent, `RunPodSandbox` with `RuntimeHandler`, create and start services in order, then `Main`. `Status` reads the main container's status and the cgroup's `memory.peak`. The peer check uses `SO_PEERCRED` (`unix.GetsockoptUcred`).
- [ ] **Step 4: Run:** PASS (unit locally, integration on smaug).
- [ ] **Step 5: Commit** `helper: run confined jobs through containerd's CRI`.

### Task 7: Certificates (CA) and SSH over tailcat

**Files:**
- Create: `internal/ca/ca.go`, `internal/ca/ca_test.go`, `internal/sshsrv/server.go`, `internal/sshsrv/server_test.go`, `internal/transport/tailcat.go`, `internal/transport/tailcat_integration_test.go` (`//go:build integration`)

**Interfaces:**
- Produces:
  - `func NewCA() (ssh.Signer, []byte /* private key PEM */, error)`
  - `func SignClient(ca ssh.Signer, pub ssh.PublicKey, keyID string, now time.Time) (*ssh.Certificate, error)` (principal `client`, `ValidBefore = now+24h`, `ValidAfter = now-5m`)
  - `func SignHost(ca ssh.Signer, pub ssh.PublicKey, runnerName string, now time.Time) (*ssh.Certificate, error)` (host cert, principal `runnerName`, 30 days)
  - `type Handler func(ctx context.Context, s Session) error`; `type Session interface { Args() []string; Stdin() io.Reader; Stdout() io.Writer; Stderr() io.Writer; KeyID() string }`
  - `func NewServer(ca ssh.PublicKey, host ssh.Signer, commands map[string]Handler) *Server`; `func (s *Server) ServeConn(ctx context.Context, c net.Conn)`
  - `func Listen(ctx context.Context, keyFile string, allowed []key.NodePublic, onConn func(net.Conn)) (tailcat.Addr, error)` (port 22; key persisted as JSON of `tailcat.PrivateKey`, created if absent; address must stay valid across restarts, so the DERP region is pinned when the key is created)
  - `func Dial(ctx context.Context, addr tailcat.Addr, clientKeyFile string) (net.Conn, error)`

- [ ] **Step 1: Write the failing tests** (`sshsrv` tests use a loopback TCP listener, not tailcat):
  - `TestClientCertAccepted`: a cert from the CA runs command `echo-args a b` (a test handler) and the client reads `a b`.
  - `TestRejected`: a cert from another CA, an expired cert (`now-48h`), a cert with principal `runner`, and a plain key without a cert are each refused at authentication.
  - `TestUnknownCommand`: exits with status 127 and stderr `unknown command`.
  - `TestHostCertVerifiedByClient`: the client's `HostKeyCallback` (a `ssh.CertChecker` with `IsHostAuthority` for the CA) accepts the runner's host cert for its name and refuses another name.
  - `TestCertLifetimes` (`ca`): client cert `ValidBefore-ValidAfter` = 24h05m; host cert = 30 days + 5 m.
  - Integration `TestSSHOverTailcat` (needs the internet for DERP): `Listen` + `Dial` in one process; an SSH session over it runs `echo-args`; a client key not in `allowed` can't connect within 10 s.
- [ ] **Step 2: Run:** FAIL.
  - `TestAddressNeverLoggedInFull` (`transport`): `Listen` writes the full tailcat address only to `<keyFile>.addr` (mode `0600`); anything it logs contains at most the first 12 characters.
- [ ] **Step 3: Implement** with `golang.org/x/crypto/ssh` (`CertChecker.Authenticate` as `PublicKeyCallback`); exec requests route on the first word of the command line (split with `shlex`-style quoting so `git-receive-pack '/x'` parses).
- [ ] **Step 4: Run:** PASS (integration with `go test -tags integration ./internal/transport/` on the laptop).
- [ ] **Step 5: Commit** `ssh: certificate-authenticated SSH over tailcat`.

### Task 8: `allmyram ca` and key commands

**Files:**
- Create: `cmd/allmyram/main.go`, `cmd/allmyram/ca.go`, `cmd/allmyram/ca_test.go`

**Interfaces:**
- Consumes: `ca.*`
- Produces CLI: `allmyram ca init --dir DIR`; `allmyram ca sign-client --ca DIR --key PUBFILE --id ID` (writes `<PUBFILE minus .pub>-cert.pub`); `allmyram ca sign-host --ca DIR --key PUBFILE --name NAME`; `allmyram keygen --out FILE` (ed25519 SSH key pair, `0600`).

- [ ] **Step 1: Write the failing test** `TestCAFlow`: run the commands in-process (`run(args []string, stdout, stderr io.Writer) int`) in a temp dir; the signed client cert parses, has principal `client`, and validates against the CA public key; `ca init` refuses to overwrite an existing CA (exit 1, message names the file).
- [ ] **Step 2: Run:** FAIL. **Step 3: Implement** (standard `flag` subcommands; CA private key written `0600`). **Step 4: Run:** PASS.
- [ ] **Step 5: Commit** `cli: add CA and key commands`.

### Task 9: Runner run store and log streaming

**Files:**
- Create: `internal/runner/store.go`, `internal/runner/store_test.go`, `internal/crilog/crilog.go`, `internal/crilog/crilog_test.go` (its own package so the runner and the self-check can both use it)

**Interfaces:**
- Produces:
  - `type State string` with `Starting, Running, Exited, Stopped` and `type Record struct { RunID, ContentHash, IdempotencyKey, Repo, Snapshot string; Job job.Job; State State; ExitCode int; Reason string /* "Completed" | "Error" | "OOMKilled" | "TimedOut" | "Cancelled" | "RunnerRestarted" | "StartFailed" */; PodIP string; Created, Finished time.Time }`
  - `type Store struct { Dir string }`; `func (s *Store) Put(Record) error` (atomic: write temp, `rename`); `Get(runID) (Record, error)`; `List() ([]Record, error)`; `FindByIdempotencyKey(key string) (Record, bool, error)`
  - in `internal/crilog`: `type Frame struct { Stream string /* "stdout" | "stderr" */; Offset int64; Data []byte }` (JSON: `{"stream","offset","data"}` with `data` base64)
  - `func ParseCRILine(line []byte) (stream string, partial bool, content []byte, err error)` (CRI format `<RFC3339Nano> <stdout|stderr> <F|P> <content>`)
  - `func ReadFrames(ctx context.Context, criLog string, from map[string]int64, follow func() bool, emit func(Frame) error) error` (streams frames after the given per-stream byte offsets; offsets count job output bytes, not log-file bytes; `follow` reports whether to keep waiting for more)

- [ ] **Step 1: Write the failing tests**
  - `TestStoreRoundTripAndAtomic`: `Put` then `Get` equal; a leftover `*.tmp` file in `Dir` is ignored by `List`.
  - `TestParseCRILine`: `2026-11-22T10:00:00.000000001Z stdout F hello` → `stdout, false, "hello"`; a `P` line → partial; malformed → error.
  - `TestFramesReassemblePartials`: a log with `stdout P ab`, `stdout F c`, `stderr F e` yields stdout bytes `"abc\n"` and stderr `"e\n"` (each `F` line ends one written line; a `P` line contributes no newline) — so output without a trailing newline (only `P` lines at the end) yields exactly the written bytes.
  - `TestFramesFromOffsets`: reading from `{"stdout": 2}` yields only bytes after the first two; concatenating a read from 0 to 5 and a read from 5 to the end equals one full read (the reattach guarantee: nothing twice, nothing lost).
  - `TestFramesBoundedMemory`: a 200 MiB CRI log streams through `ReadFrames` with `runtime.ReadMemStats` `HeapInuse` staying under 32 MiB.
- [ ] **Step 2: Run:** FAIL. **Step 3: Implement** (buffered line reader with a 64 KiB max line; follow mode polls the file every 100 ms). **Step 4: Run:** PASS.
- [ ] **Step 5: Commit** `runner: store runs on disk and stream their output`.

### Task 10: Runner service: lifecycle, commands, receive-pack, reconcile, time limits

**Files:**
- Create: `internal/runner/runner.go`, `internal/runner/commands.go`, `internal/runner/workspace.go`, `internal/runner/runner_test.go`, `cmd/allmyram/runner.go`

**Interfaces:**
- Consumes: `helper.Client`, `Store`, `crilog.ReadFrames`, `sshsrv`, `transport.Listen`, `egress.Proxy`, `job.*`
- Produces:
  - `type Backend interface { Create(ctx context.Context, r helper.CreateRequest) (helper.CreateResponse, error); Stop(ctx context.Context, runID string) error; Status(ctx context.Context, runID string) (helper.StatusResponse, error) }` (`helper.Client` satisfies it)
  - `type Config struct { Name, StateDir, RepoDir, WorkspaceRoot, HelperSocket string; DefaultTimeLimit time.Duration; ProxyListen string; Allowed []string }` (loaded from `/etc/allmyram/runner.json`; `DefaultTimeLimit` default 2h, `ProxyListen` default `10.78.0.1:3128`)
  - `func New(cfg Config, b Backend) *Runner`; `func (r *Runner) Reconcile(ctx) error`; `func (r *Runner) Submit(ctx, SubmitRequest) (runID string, err error)`; `Cancel(ctx, runID) error`
  - `type SubmitRequest struct { Job job.Job; Repo, Snapshot, IdempotencyKey string }`
  - SSH commands: `submit` (SubmitRequest JSON on stdin; prints `{"run_id": ...}`), `attach RUN [STDOUT_OFFSET STDERR_OFFSET]` (Frames as JSON lines, then `{"state":..,"exit_code":..,"reason":..}`), `status RUN`, `cancel RUN`, `git-receive-pack REPO` (`REPO` must match `^[0-9a-f]{40}$`, the repo key; bare repo under `RepoDir` created on first use)
  - CLI: `allmyram runner --config FILE`

- [ ] **Step 1: Write the failing tests** (a test `Backend` that records calls and lets the test choose statuses; these assert the runner's behaviour, not the fake's):
  - `TestSubmitPersistsBeforeCreate`: the record is `Starting` in the store before `Backend.Create` is called (so a crash in between leaves a record to reconcile).
  - `TestIdempotencyKey`: two concurrent `Submit` calls with the same key return the same run ID; `Create` called once.
  - `TestTimeLimit`: a job with `TimeLimit: 300*time.Millisecond` whose status stays `running` is stopped and recorded `Exited`/`TimedOut` within 2 s.
  - `TestReconcileStopsOrphans`: records in `Starting` and `Running` at start-up are stopped via `Backend.Stop` and recorded `Stopped`/`RunnerRestarted`; `Exited` records are untouched.
  - `TestWorkspaceIsSnapshot`: `git-receive-pack` into the repo, then `prepareWorkspace` produces a directory under `WorkspaceRoot/<runID>` whose files equal `git ls-tree` of the snapshot.
  - `TestLFSRefused`: a snapshot with an LFS-tracked path fails `Submit` with an error naming the path; nothing is created.
  - `TestRejectsBadRepoKey`: `git-receive-pack ../../etc` is refused.
- [ ] **Step 2: Run:** FAIL.
- [ ] **Step 3: Implement.** Workspace via `git --git-dir=<bare> archive <sha> | tar -x -C <ws>` (use `archive/tar` in-process, not `tar`). The proxy runs inside the runner with `RunIDFor` mapping pod IPs from records. `submit` refuses (with an error, not a hang) while the egress self-check (Task 12) hasn't passed.
- [ ] **Step 4: Run:** PASS.
- [ ] **Step 5: Commit** `runner: run jobs, persist state, reconcile after restarts`.

### Task 11: Client commands: run, attach, status, cancel, git-ssh

**Files:**
- Create: `cmd/allmyram/run.go`, `cmd/allmyram/gitssh.go`, `internal/client/client.go`, `internal/client/client_test.go`

**Interfaces:**
- Consumes: `snapshot.*`, `transport.Dial`, SSH commands from Task 10
- Produces CLI:
  - `allmyram run --runner ADDR [--image IMG] [--memory 4G] [--cpus 4] [--pids 4096] [--time-limit 2h] [--workdir DIR] [--env K=V]... -- CMD...` — snapshot, LFS check, `git send-pack` the snapshot to `refs/allmyram/<run-tag>` via `GIT_SSH_COMMAND="<self> git-ssh"`, submit with a fresh idempotency key, attach, print output to the matching local stream, exit with the job's exit code. allmyram's own failures exit `125`; a job reported `RunnerRestarted` exits `126` with a message naming the runner and the time it was last heard from.
  - `allmyram attach|status|cancel --runner ADDR RUN`
  - `allmyram git-ssh HOST CMD` (git's SSH transport hook: dials the runner and runs CMD, piping stdin/stdout)
  - Client identity files: `~/.config/allmyram/client` (SSH key + cert), `~/.config/allmyram/tailcat.json` (tailcat key)

- [ ] **Step 1: Write the failing tests** against an in-process runner (Task 10's `Runner` with the test backend, served by `sshsrv` on loopback; `Dial` swapped for a loopback dialer):
  - `TestRunStreamsAndExits`: the backend's job writes `out\n` to stdout and `err\n` to stderr and exits 3; `run` prints them to the right streams and returns 3.
  - `TestResumeAfterDisconnect`: the test drops the client's connection mid-stream after 3 frames; the client reattaches with its offsets and the concatenated output equals the job's output exactly.
  - `TestRunnerGoneExit`: the record ends `Stopped`/`RunnerRestarted`; exit 126 and the message contains the runner name.
  - `TestSendPackUsesNoHooks`: a `pre-push` hook in the client repo that writes a marker file is never run.
- [ ] **Step 2: Run:** FAIL. **Step 3: Implement** (reattach with backoff 1 s → 30 s, giving up after 10 minutes with exit 126). **Step 4: Run:** PASS.
- [ ] **Step 5: Commit** `cli: run jobs remotely and reattach after disconnects`.

### Task 12: Egress self-check at runner start-up

**Files:**
- Create: `internal/selfcheck/selfcheck.go`, `internal/selfcheck/probe.py` (embedded with `//go:embed`), `internal/selfcheck/selfcheck_test.go`

**Interfaces:**
- Create also: Modify `internal/runner/runner.go` to add `func (r *Runner) SetEgressReport(rep selfcheck.Report)`.
- Consumes: `crilog.ReadFrames`; helper request/response types
- Produces: `type Backend interface` with the same three methods as `runner.Backend` (declared here so `selfcheck` doesn't import `runner`); `func Run(ctx context.Context, b Backend, lanGateway, tailnetPeer string) (Report, error)`; `type Report struct { Passed bool; Checks []Check }`; `type Check struct { Name, Expected, Outcome string; OK bool }`

The probe is `spike/forced_egress_check.py`'s check list, run as a job on `docker.io/library/python:3.13-alpine`: direct TCP to `1.1.1.1:443`, the LAN gateway and the tailnet peer must fail; `https://example.com` through the proxy must return 200; CONNECT to the LAN gateway, the tailnet peer, `localhost` and `10.78.0.1:22` must return 403. The LAN gateway is read from the host's default route; the tailnet peer is a configured address.

- [ ] **Step 1: Write the failing tests:** `TestParseReport` (probe JSON lines → `Report`; one failing check makes `Passed` false), `TestRunnerRefusesSubmitUntilPassed` (Task 10's runner: `submit` errors with `egress self-check has not passed` until a passing report is set).
- [ ] **Step 2: Run:** FAIL. **Step 3: Implement**; the runner runs the check at start and every 6 hours, and logs the full report. **Step 4: Run:** PASS.
- [ ] **Step 5: Commit** `runner: check forced egress before accepting jobs`.

### Task 13: Linux install

**Files:**
- Create: `deploy/linux/install.sh`, `deploy/linux/allmyram-helper.service`, `deploy/linux/allmyram-runner.service`, `deploy/linux/allmyram-egress.service`, `deploy/linux/allmyram.slice`, `deploy/linux/egress.nft`, `deploy/linux/05-allmyram-egress.conflist`, `deploy/linux/containerd-cri-1.7.toml`, `deploy/linux/README.md`

What it installs, once, as root (each item from the spec or an experiment):
- containerd, gVisor `runsc` + shim + `gvisor-bin/` in `/usr/local/bin` (root-owned), CRI runtime entries for **both** `runc` and `runsc` (#7), containerd `[grpc] gid` = group `allmyram-helper`.
- Users `allmyram-helper` and `allmyram-runner`; `allmyram.slice` with `Delegate=yes` owned by `allmyram-helper`; `allmyram-helper.service` (`User=allmyram-helper`, `Slice=allmyram.slice`, `Delegate=yes`); `allmyram-runner.service` (`User=allmyram-runner`); `allmyram-egress.service` (oneshot: bridge `allmyram-e0` with `10.78.0.1/24`, loads `egress.nft` with `nft -f`; never enables Debian's `nftables.service`, #13).
- Log root `/var/lib/allmyram/logs` with a default ACL giving `allmyram-helper` and `allmyram-runner` read access, so CRI logs written by containerd (root) are readable.

- [ ] **Step 1: Write `deploy/linux/README.md`** (what the install does, how to undo it, the root-once promise).
- [ ] **Step 2: Remove the spike's state on smaug first** (Task 14 needs a clean host): the runsc debug wrapper (`enable_runsc_debug.sh --off`), `/etc/sudoers.d/allmyram-spike`, the spike nft tables and bridges, `/sys/fs/cgroup/allmyram`, the spike CNI configs; restore `/etc/containerd/config.toml.before-allmyram`. Gavin runs this with `sudo`.
- [ ] **Step 3: Write the files and `install.sh`** (bash is right here: apt, users, systemd units). It is idempotent and ends by printing `systemctl is-active` for the three units and `ps -o user,comm` for allmyram processes.
- [ ] **Step 4: Gavin runs** `sudo bash deploy/linux/install.sh` on smaug. Expected: all three units `active`; no allmyram process owned by `root`; the runner logs `egress self-check passed` with every check OK.
- [ ] **Step 5: Commit** `deploy: install a Linux runner with root used once`.

### Task 14: Acceptance on smaug

No new code; this is the plan's exit gate. Record every result in `docs/acceptance/plan-1.md`.

- [ ] **Step 1: The real suite.** From the laptop, in a Transpire worktree:
  `allmyram run --runner <smaug addr> --image ghcr.io/astral-sh/uv:0.12.0-python3.14-trixie-slim --memory 4G --cpus 4 --workdir meristem -- uv run pytest -q -m "not real_spanner" tests --ignore=tests/integration`
  Expected: `128 passed`, exit 0, output streamed while it runs (#4).
- [ ] **Step 2: A failure is reported faithfully:** the same with `-- false` exits 1; a 512 MiB allocation under `--memory 256M` reports `OOMKilled` and exits 137.
- [ ] **Step 3: Egress from a real job:** a job running the self-check probe by hand shows the same results as #13.
- [ ] **Step 4: Disconnect and resume:** start the suite, kill the client's network (`ifconfig` down for 30 s or `kill -STOP` the client), restore it; the client resumes and the final output has no duplicated or missing lines (compare against a run with no interruption).
- [ ] **Step 5: Runner restart:** start a long job (`sleep 600`), `sudo systemctl restart allmyram-runner` on smaug; the job is reported `RunnerRestarted`, the client exits 126, and `crictl pods` shows no leftover pod.
- [ ] **Step 6: Footprint:** record `VmRSS` of `allmyram runner` and `allmyram-helper` idle and during the suite (the spec's small-footprint goal; plan 5's shipper is not yet present).
- [ ] **Step 7: Root check:** `ps -eo user,comm | grep allmyram` shows only `allmyram-runner` and `allmyram-helper`.
- [ ] **Step 8: Commit** `docs: record plan 1 acceptance on smaug`.
