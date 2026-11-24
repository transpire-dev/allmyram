# allmyram spike experiments

A working document. Each experiment tests exactly one new thing, so a failure
points at one cause. Results are appended as each one runs, in its own commit.
This is a throwaway spike: nothing here is the product.

## What allmyram is (so far)

An open-source way to run development jobs on machines you already own and
aren't fully using. Transpire is the first user: its laptop-side AI agents run
out of CPU and memory running checks, and those checks should run elsewhere.

Decided in the 2026-11-22 brainstorm:

- **Transport:** tailcat (github.com/tailscale/tailcat). No accounts, no control
  plane. Machines never join a shared network.
- **Identity:** SSH certificates signed by one owner's root key, short-lived,
  joined by invite. Single owner only for now.
- **Job protocol:** SSH over tailcat. A job is an OCI image, a git snapshot and
  a command. Output is streamed; jobs are owned by the runner and resumable;
  a vanished runner is a visible failure.
- **Sandbox:** gVisor on Linux, one `apple/container` VM per job on macOS.
  Windows is a non-goal for now.
- **Linux runtime (after round 1):** rootful containerd with gVisor's `runsc`
  shim. Round 1 ran `runsc` under rootless Podman, which gVisor doesn't
  support: Podman isn't a documented platform, our first cgroup error is open
  issue google/gvisor#11543, and the fix is the unmerged pull request #17702.
  Docker and Kubernetes are out (Gavin: too much configuration).
- **macOS runtime:** stays one VM per job. A shared Lima VM running containerd
  would give one Linux stack everywhere, but its state builds up and
  eventually has to be wiped, as Rancher Desktop's reset shows. Two runtime
  backends is the price.
- **Native gVisor on macOS (watch, don't plan on it):** a 2026-11-06
  feasibility study (milantracy/gvisor@a5b11f8, tracking google/gvisor#1270)
  targets a Hypervisor.framework platform. It aims at a `runsc do`-style
  CLI, not containerd/OCI; has no seccomp and calls its first phase not a
  sandbox; puts host files and networking in phase 2; and estimates more
  than a year before that. Keep the runtime backend behind a narrow
  interface so it could replace `apple/container` later.
- **Snapshot:** git plumbing (temporary `GIT_INDEX_FILE`, `commit-tree`, push a
  ref), not jj.
- **Tracker:** optional, BitTorrent sense. Answers "what's going on?" at a
  glance and never sits in a job's path.
- **Not precluded:** cloud workers and cloud agents.
- **The hoard** (Gavin): the name for one owner's set of machines (runners,
  clients, tracker), all joined the same way.
- **Jobs talk to each other over tailcat** (Gavin, after #12), and a job can
  be a service someone needs for a while in development, reachable the same
  way. Within one job, services stay on localhost (Linux) or the job's own
  VMs (macOS).
- **Service jobs live on a lease** renewed by whoever asked for them; when
  that requester's network presence goes away, the service stops itself.
  Services are reachable only by allowed tailcat keys: never published to
  the internet, nothing like Tailscale Funnel (Gavin). The lease is the
  requester's live tailcat session; after it drops, the service gets a
  15-minute grace window to survive network changes and short sleeps.
- **Install:** a one-time root step by the machine's owner is acceptable, so
  jobs get cgroup limits. With rootful containerd, that step is installing
  and running containerd.
- **Linux runner is two systemd services, neither running as root**
  (Gavin, after #12: "we do not want to run as root"): an unprivileged
  runner (tailcat, SSH certificates, leases, job state) and a small helper,
  as its own system user holding containerd's socket and the delegated job
  slice, that only creates a job's cgroup, starts its CRI pod in it, and
  tears it down, over a local socket. Root is used once, at install.
- **Outbound traffic goes through a forced proxy from v1** (Gavin). A job
  can reach only its own services, the runner's proxy and runner-forwarded
  tailcat ports. The v1 proxy allows the public internet and refuses the
  owner's networks (private ranges, link-local, 100.64/10, the tailnet),
  deciding on resolved addresses, with enough logging and tested denials to
  prove it. The runner holds each job's tailcat endpoint outside the sandbox.
- **Runners are opportunistic** (Gavin: machines are often idle; one human):
  CPU at idle priority, memory admitted against what's free now, and under
  memory pressure the newest jobs are preempted and reported as preempted.

## Hosts

| Host | OS | Arch | GPU | Sandbox |
|---|---|---|---|---|
| smaug | Debian | x86 | none | gVisor |
| gaming desktop | Bazzite | x86 | RTX 3080 | gVisor (+ nvproxy with a pinned driver ABI, #19) |
| Mac mini / laptops | macOS | Arm | Apple | `apple/container` |

This round runs on smaug only. macOS and Bazzite get their own round.

## Experiments

| # | Experiment | Learning goal | Smallest test |
|---|---|---|---|
| 1 | Transport | Can the laptop reach smaug through tailcat with SSH certificate auth? Direct or relayed, and what latency? | Stock `sshd` trusting a test CA, behind `tailcat serve`; run `uname -a`. No sandbox, no repo. |
| 2 | Sandbox | Does gVisor install and run on Debian, and what does each start cost? | `runsc` running `true` and a small image, timed cold and warm. No laptop, no repo. |
| 3 | Snapshot | Does the temporary-index snapshot capture tracked + untracked files without touching the user's state, and how many bytes travel? | Snapshot a worktree with a known untracked file, push to a clone on smaug, check out, compare. No sandbox. |
| 4 | Real suite | Does a real Python suite with uv caches work under gVisor, and how slow is it versus the laptop? | `meristem` `test-unit` (no emulator: it ignores `tests/integration`) in `runsc` on the checkout from #3. |
| 5 | One service | Does the Spanner emulator run under gVisor, and how long until healthy? | Start only the emulator image in `runsc`; poll its health. No tests. |
| 6 | Job + service | Can a job and a service share one gVisor sandbox network? | A `curl` container reaching the emulator from #5 inside one sandbox. |
| 7 | Limits | Does rootful containerd with gVisor's shim enforce a memory limit, stopping only the job that exceeds it? | One container with a 256 MiB limit allocating 512 MiB, plus a control allocating 128 MiB. No network, no repo. |
| 8 | Shared sandbox | Can a job and a service run as two containers in one gVisor sandbox under containerd, reaching each other on localhost? | The emulator as the sandbox's first container, then a `curl` container added to it by the shim's `io.kubernetes.cri.*` annotations. No tests, no repo. |
| 9 | VM per job | Does `apple/container` run on a Mac here, and what does one VM per container cost to start and to keep in memory? | `container run --rm` of a small image running `true`, timed cold and warm; host memory of one idle container. No limits, no network, no repo. |
| 10 | Limits (macOS) | Does a container memory limit stop only the job that exceeds it? | #7's test: a 256 MiB container writing 128 MiB (control) and 512 MiB. |
| 11 | Job + service (macOS) | Can a job reach a service running in another container's VM, and how long until usable? | The emulator in one container, #8's probe in another, reaching it over the container network. |
| 12 | Job on tailcat | Can a job be its own tailcat endpoint without costing too much, on macOS in particular? | `tailcat serve --key new` inside one `apple/container` VM, beside an identical idle VM; also on smaug's host for reference. |
| 13 | Forced egress (Linux) | Can a gVisor CRI pod be given a network whose only reachable outside address is a proxy on the host? | A pod whose `curl` to the internet fails directly and succeeds through a host proxy; LAN and tailnet unreachable either way. |
| 14 | Forced egress (macOS) | Can an `apple/container` VM be given a network whose only reachable outside address is a proxy on the Mac? | The same three checks from a VM. |
| 15 | Limits (Bazzite) | Does #7's setup (containerd CRI, gVisor, a per-job cgroup) enforce a memory limit on Bazzite with SELinux enforcing? | #7's test, unchanged, on the desktop. |
| 19 | GPU jobs (Bazzite) | Can a gVisor CRI pod use the desktop's GPU on a driver nvproxy doesn't list, with only runsc's flags (`--nvproxy-allow-unsupported-driver`, `--nvproxy-driver-version`)? (Goal written after the run.) | `nvidia-smi` and a CUDA vectorAdd, GPU attached by CDI, under `runc` and under each flag. |
| 20 | GPU inference (Bazzite) | Does a real CUDA workload (LLM inference: cuBLAS, large allocations, long kernels) run under #19's pinned handler, and what does gVisor cost in model load time and tokens/s against `runc`? | Ollama serving a 3B and an 8B model in one pod; a fixed prompt, seed and length, 5 requests per model, under `runc` and `runsc-gpu-pinned`. |
| 21 | Driver ABI diff | Did any ioctl or its parameter struct that nvproxy handles change between NVIDIA 620.51.03 and 620.70.06? If not, #19's pin is safe for every workload, not just the ones tested. | Diff NVIDIA's open-gpu-kernel-modules at the two tags, restricted to the headers nvproxy mirrors. No GPU. |

Deliberately left out: `schema-control-test-spanner-emulator` only combines
#4–#6 (a final check, not an experiment), and `scripts-test-emulator` adds
Postgres, which is not an open question under gVisor.

Experiments 7 and 8 were added after round 1 moved Linux to rootful
containerd. They reuse #5's emulator image and nothing else, and #8 assumes
nothing about limits, so neither depends on the other's answer.
`nerdctl` is the client for the spike only; the product would use
containerd's Go client.

Experiments 9–11 are the macOS round, run on Gavin's MacBook Pro (Apple M5,
32 GiB, macOS 27.2.1) standing in for a Mac mini. They ask #2, #7 and #8's
questions of `apple/container`, where every container is its own VM, so a
job and its service can't share one sandbox and must talk over a network.

Each result section records: setup (exact commands and versions), raw
results, what we learned, and what it changes in the design.

## 1. Transport

**Result: works.** SSH certificate auth to a rootless `sshd` on smaug,
carried by tailcat, runs a command in about 50 ms on the LAN.

### Setup (2026-11-22)

- tailcat v0.7.0. Laptop: built with
  `GOBIN=<dir> go install github.com/tailscale/tailcat/cmd/tailcat@v0.7.0`
  (releases ship no macOS binary; Homebrew has one). smaug: release tarball,
  checksum verified against `checksums.txt`, in `~/.local/bin`.
- Test CA and client on the laptop:
  `ssh-keygen -t ed25519 -f ca`, `ssh-keygen -t ed25519 -f client`,
  `ssh-keygen -s ca -I spike-client -n gavin -V +4h client.pub`.
- smaug, as user `gavin` with no root: stock OpenSSH `sshd` with its own host
  key and this config:

  ```
  Port 2222
  ListenAddress 127.0.0.1
  HostKey <abs>/host_key
  PidFile <abs>/sshd.pid
  TrustedUserCAKeys <abs>/ca.pub
  AuthorizedKeysFile none
  PasswordAuthentication no
  KbdInteractiveAuthentication no
  UsePAM no
  ```

  started as `/usr/sbin/sshd -f <abs>/sshd_config -E <abs>/sshd.log`.
- smaug: `tailcat --key new --json --verbose serve 2222` (ephemeral address).
- Laptop: `tailcat forward <tc-addr> 12222:2222`, then
  `ssh -i client -o CertificateFile=client-cert.pub -p 12222 gavin@127.0.0.1 uname -sr`.

### Raw results

| Measure | tailcat + cert sshd | Tailscale SSH (baseline) |
|---|---|---|
| `ssh … uname -sr`, wall clock | 0.048–0.052 s (5 runs) | 0.064–0.096 s (3 runs) |
| 100 MB from `/dev/zero`, smaug → laptop | 1.54 s ≈ 518 Mbit/s | 0.85 s ≈ 941 Mbit/s |

- Path: direct over the LAN. tailcat logged `via=direct` to 192.168.1.3; no
  relay involved.
- `sshd` logged `Accepted certificate ID "spike-client" … signed by ED25519 CA`.

### What we learned

- **Certificate auth over tailcat works with stock parts.** No code needed
  for the transport or identity layer of a spike.
- **Rootless `sshd` works, but only with absolute paths.** With
  `-f sshd_config` (relative), every connection died before the SSH banner
  (`server_accept_loop: startup pipe 0 … Connection reset by peer`): `sshd`
  re-executes itself per connection and loses the working directory. Easy to
  misread as a tailcat failure.
- **Userspace WireGuard costs throughput.** About half of Tailscale's
  in-kernel path on gigabit LAN. Irrelevant for streaming logs and pushing
  git snapshots; it would matter for shipping large images per job, which is
  one more reason runners cache images.
- **Not measured:** relayed (DERP) paths and off-LAN latency. Both machines
  were on the same LAN. Worth one run from another network before the design
  leans on the numbers.

### What it changes

Nothing in the design. It confirms SSH-over-tailcat as the job protocol and
shows the glue-style spike (approach B) is viable for the remaining
experiments. The server and client stayed running for experiment 3.

## 2. Sandbox

**Result: works rootless, with one important catch.** gVisor runs under
rootless Podman on smaug, but only when told to ignore cgroups, which means
no CPU or memory limits on the sandbox.

### Setup (2026-11-22)

- gVisor `release-20261116.0`. Releases now ship as a tarball holding `runsc`
  and a `gvisor-bin/` directory (the old bare `.../latest/x86_64/runsc` URL
  returns 404):

  ```
  U=https://storage.googleapis.com/gvisor/releases/release/latest/$(uname -m)
  curl -fsSLO $U/gvisor.tar.zstd && curl -fsSLO $U/gvisor.tar.zstd.sha512
  sha512sum -c gvisor.tar.zstd.sha512
  tar --zstd -xf gvisor.tar.zstd -C ~/.local/opt/gvisor
  ```

  No root. The install page warns `runsc` should be readable by all users
  because the Sentry may re-exec as an unprivileged user; `~/.local` is mode
  700 on smaug and rootless runs were unaffected.
- Podman 5.4.2, rootless, cgroups v2, default runtime crun.
- Run as
  `podman --runtime ~/.local/opt/gvisor/runsc --runtime-flag ignore-cgroups run --rm docker.io/library/alpine:3.20 …`

### Raw results

Without `ignore-cgroups`:

- default: `creating container: systemd error: Interactive authentication required.`
- `--cgroup-manager=cgroupfs`: `open /sys/fs/cgroup/cgroup.subtree_control: permission denied`

With it, inside the sandbox `uname` reports `4.19.0-gvisor` and `dmesg` shows
`Starting gVisor...`.

| Workload (wall clock, s) | runsc | crun |
|---|---|---|
| `run --rm … true`, 5 warm runs | 0.201–0.241 | 0.196–0.214 |
| `head -c 200MB /dev/zero \| sha256sum` | 3.23 | 1.18 |
| 20,000 empty-file creates in `/tmp` | 0.90 | 1.34 |

The image was pulled before timing; the first-ever run was not timed.

### What we learned

- **Start cost is negligible.** About 20–30 ms over crun per container. Job
  start time will be dominated by everything else.
- **Pipes and syscalls in a hot loop cost about 3×.** The "CPU" test is really
  200 MB through a pipe. Test suites that shell out a lot, or stream heavily
  between processes, will feel this. Experiment 4 gives the real number.
- **Small-file work in `/tmp` was faster** under gVisor, because its root
  overlay lives in the sandbox's memory by default. That memory counts
  against the job, which matters given the next point.
- **Rootless means no resource limits.** Rootless Podman can't hand gVisor a
  cgroup here, so a runaway job can take all of smaug's memory, including
  what the ZFS cache would give back. That breaks "a job can't hurt the
  owner's machine".

### What it changes

The runner needs cgroups. Two options to evaluate later, both needing a
one-time root step by the owner: systemd user-session cgroup delegation (so
rootless runs get a delegated subtree), or a rootful runner service. For the
rest of this spike, `ignore-cgroups` is acceptable; for the product it is not.

## 3. Snapshot

**Result: works, exactly.** A throwaway-index snapshot of a Transpire worktree
captured the tracked edit and the untracked file, left out the ignored file,
left the user's state byte-for-byte unchanged, and reached smaug as 4 objects
(3.67 KiB) with an identical tree hash.

### Setup (2026-11-22)

- Code: `spike/snapshot.py`. Copy the real index to a temp file, then with
  `GIT_INDEX_FILE` pointing at it: `git add --all`, `git write-tree`,
  `git commit-tree <tree> -p HEAD`.
- A disposable `git worktree add --detach` of Transpire at `origin/main`
  (`ea646ec6b`), with three changes:
  - `README.md` edited (tracked)
  - `allmyram-probe.txt` created (untracked)
  - `.venv/allmyram-ignored.txt` created (ignored, confirmed with
    `git check-ignore`)
- Before/after record: SHA-1 of the worktree's index file, `HEAD`,
  `git status --porcelain`, stash count.
- Remote: a bare repo on smaug, reached with `git send-pack` over the
  experiment 1 path (tailcat forward + certificate SSH).
- Verification on smaug: `rev-parse refs/jobs/exp3^{tree}`, then
  `git archive | tar -x` into a fresh directory.

### Raw results

| Measure | Value |
|---|---|
| Snapshot time (3,023-entry tree) | 0.19 s |
| User state before vs after | identical (`diff` empty) |
| `git diff --stat HEAD <snapshot>` | `README.md`, `allmyram-probe.txt` only |
| Ignored file in snapshot | absent |
| One-time seed of `origin/main` (full history) | 47,709 objects, 91.5 MiB, 3.96 s |
| Snapshot push | 4 objects, 3.67 KiB, 0.08 s |
| Tree hash laptop vs smaug | `4eef9b2f…` both |
| Checkout on smaug | 3,014 regular files + 9 symlinks = tree |

### What we learned

- **The snapshot method is sound and cheap.** Copying the real index first
  means unchanged files aren't re-hashed, so 3,000 files snapshot in 0.19 s.
  Its only side effect is new loose objects in the repo's store.
- **After a one-time seed, jobs cost kilobytes.** The seed is the expensive
  part (91.5 MiB with full history); a runner should keep its clone between
  jobs, and a shallow seed is worth testing to cut that first cost.
- **Git LFS breaks plain `git push` to a runner.** Transpire has LFS objects
  in its history (468 across all commits, none in the current tree). `git
  push` runs git-lfs's pre-push hook, which tried to upload 101 objects to the
  runner's (non-existent) LFS endpoint and failed the push. The spike used
  `git send-pack`, the plumbing under `git push`, which runs no push hooks.
  That sidesteps the hook deliberately; it is not a fix:
  - For repos with LFS files *in the current tree*, a runner checkout would
    contain pointer files, not content. Tests would see wrong data.
  - The product has to choose: the client ships LFS content for the
    snapshot's tree, or the runner fetches it from the repo's LFS server
    (which needs credentials the runner shouldn't hold). Either way it must
    detect LFS and fail loudly rather than run tests against pointers.
- **zsh trap:** `$VAR:r` in zsh is a modifier, not a literal colon. Use
  `${VAR}:refs/...`. Cost one failed run.

### What it changes

- The design gains an LFS section: detect LFS-tracked paths in the snapshot
  tree, and refuse to run (visibly) until there's a way to supply content.
- Transport for snapshots is `send-pack` (or a bundle), not porcelain
  `git push`, so user-configured push hooks don't fire against runners.

## 4. Real suite

**Result: works.** `meristem`'s 128 unit tests pass under gVisor on smaug,
with packages downloaded from inside the sandbox. gVisor adds about 15% to
test time; smaug itself is about 1.8× slower than the laptop for this suite.

### Setup (2026-11-22)

- Image `ghcr.io/astral-sh/uv:0.12.0-python3.14-trixie-slim` (matches the
  repo's pinned uv 0.12.0). uv downloaded CPython 3.14.3 per `.python-version`.
- Source: a fresh copy of the experiment 3 checkout for every run, so each run
  builds its own `.venv`.
- uv cache on a host directory mounted at `/uvcache`
  (`UV_CACHE_DIR=/uvcache`, `UV_LINK_MODE=copy`), emptied before the cold run.
- Command, from `meristem/` (same as its `test-unit` recipe):
  `uv run pytest -q -m "not real_spanner" tests --ignore=tests/integration`
- gVisor runs: `podman --runtime …/runsc --runtime-flag ignore-cgroups run --rm …`
  with Podman's default rootless networking.
- Laptop baseline: a temporary worktree at the same commit (`ea646ec6b`),
  laptop's own uv cache.

### Raw results

| Run | Wall clock | pytest's own time |
|---|---|---|
| smaug, runsc, empty cache | 14.4 s | 5.90 s |
| smaug, runsc, warm cache | 10.7 s, 10.8 s | 6.03 s, 5.92 s |
| smaug, crun, warm cache | 9.1 s, 8.4 s | 5.31 s, 5.03 s |
| laptop, first run (new `.venv`) | 7.65 s | 6.34 s |
| laptop, warm | 3.16 s | 2.90 s |

All runs: `128 passed, 1 warning`. The warning is identical on the laptop
(see below), so the sandbox didn't introduce it.

### What we learned

- **A real Python suite runs unchanged under gVisor,** including uv's
  downloads over Podman's rootless network from inside the sandbox.
- **gVisor's cost on real tests is modest:** about 15% on pytest time
  (5.9–6.0 s vs 5.0–5.3 s), much less than the 3× worst case from
  experiment 2.
- **Environment setup is a large share of a short job.** About 4.5–5 s of each
  warm runsc run is outside pytest, mostly uv building a fresh `.venv` by
  copying from the cache. For short suites, a runner that reuses a per-repo
  `.venv` (or a faster link mode) would save more than any sandbox tuning.
- **smaug is slower per job than the laptop** (5.0 s vs 2.9 s of pytest time
  on crun). Offloading wins on parallelism and on freeing the laptop, not on
  single-job latency.
- **Existing Transpire issue, not ours:** `meristem`'s test output isn't clean.
  Every run, laptop included, prints
  `SAWarning: Can't validate argument 'spanner_allow_commit_timestamp'; can't locate any SQLAlchemy dialect named 'spanner'`
  from `src/meristem/columns.py:143`.

### What it changes

- The runner design should keep a warm per-repo environment, not only a
  package cache. Copy-on-write reuse keeps jobs isolated.
- Scheduling should prefer the laptop for one quick job and runners for many
  in parallel. That's a client-side policy, not a core change.

## 5. One service

**Result: works, but not with gVisor's default networking.** The Spanner
emulator runs under gVisor and is usable in about 1.2 s, the same as crun.
The host can only reach it with gVisor's `network=host` mode, and the gVisor
process tree uses roughly 8× the memory.

### Setup (2026-11-22)

- Image `gcr.io/cloud-spanner-emulator/emulator:latest`, digest
  `sha256:f9212d99a52ee9bf39b6e4b397eab09b90d87327dca7a985110801456b40dc9d`
  (built 2026-10-14). Distroless: no shell, so probes come from outside
  (Transpire's Compose file notes the same).
- Code: `spike/service_ready.py`. Starts the container with
  `-p 127.0.0.1:19020:9020`, polls `GET /v1/projects/…/instances` from the
  host every 50 ms until 200 ("live"), then creates an instance and reads it
  back ("usable", since liveness isn't readiness). Reports the summed `VmRSS`
  of the container's process tree from `/proc`.
- Rootless Podman 5.4.2 with netavark and pasta.

### Raw results

| Runtime | Live | Usable | Process-tree RSS |
|---|---|---|---|
| crun (3 runs) | 1.18–1.20 s | 1.19–1.21 s | 52 MiB |
| runsc, default `network=sandbox` | never (120 s timeout) | — | — |
| runsc, `network=host` (3 runs) | 1.16–1.22 s | 1.16–1.23 s | 407–419 MiB |

Isolating the network failure with `python3 -m http.server` in the uv image:

| Runtime | Host → published port | Inside the container |
|---|---|---|
| crun | 200 | 200 |
| runsc, `network=sandbox` | no connection | 200 |
| runsc, `network=host` | 200 | — |

### What we learned

- **The emulator itself is fine under gVisor.** It started and logged
  `REST server listening at 0.0.0.0:9020` in every mode, and was usable as
  fast as under crun.
- **Rootless published ports don't reach gVisor's own network stack.** With
  the default `network=sandbox`, the server answers inside the sandbox but
  pasta's forwarded connections never arrive. *Hypothesis, unverified:*
  pasta delivers published-port traffic on the namespace's loopback, which
  gVisor's netstack (with its own loopback) never sees.
- **`network=host` works but weakens the sandbox.** gVisor then hands network
  syscalls to the host kernel, inside the container's own namespace. The job
  still can't see the host's interfaces, but the host's TCP/IP stack becomes
  part of the attack surface gVisor was meant to remove.
- **Memory per gVisor sandbox is large.** 407–419 MiB measured vs 52 MiB under
  crun. *Not yet explained:* the gVisor tree includes the Sentry and its
  memory file, so RSS may not compare like for like. If it's real, about
  350 MiB of overhead per sandbox caps how many emulator-backed jobs smaug
  can run at once (roughly 17 GB available ÷ ~0.4 GB).

### What it changes

- The runner shouldn't rely on published ports at all. Jobs and their services
  should share one sandbox network (experiment 6), and logs and results come
  back over SSH. That avoids the pasta-to-gVisor path entirely.
- If something must be reached from outside a gVisor sandbox, `network=host`
  is a deliberate per-job-type choice, recorded in the job's network policy,
  never a silent default.
- Memory per sandbox becomes a scheduling input: a runner advertises how many
  jobs it can hold, and the per-sandbox overhead needs a proper measurement
  (gVisor's own metrics, not `/proc` RSS).

## 6. Job + service

**Result: works, on a per-job network.** A job container reached the Spanner
emulator by name in 0.53 s, both under gVisor with its own network stack
(`network=sandbox`), when the two share a user-defined Podman network.
Podman pods don't work with gVisor at all.

### Setup (2026-11-22)

- Service: the emulator image from experiment 5. Job: the uv image from
  experiment 4, running a Python loop that polls
  `GET http://<service>:9020/v1/projects/p/instances` every 100 ms for up to
  30 s.
- Both containers under
  `podman --runtime …/runsc --runtime-flag ignore-cgroups --runtime-flag network=<mode>`.
- Three wirings tried:
  1. a user-defined network (`podman network create exp6net`), job reaches
     the service by container name;
  2. a Podman pod, job reaches the service on `localhost`, `network=sandbox`;
  3. the same pod with `network=host`.

### Raw results

| Wiring | Result |
|---|---|
| User network, `network=sandbox` | `200` after 0.53 s |
| Pod, infra container under crun | never ran: the gVisor-only flag `--ignore-cgroups` was passed to crun (`unrecognized option`) — a setup error on my side |
| Pod, infra container under runsc, `network=sandbox` | `FetchSpec failed: reading spec: joining UTS namespace "/proc/…/ns/uts" is not supported` |
| Pod, infra container under runsc, `network=host` | same error |

### What we learned

- **Job-to-service networking works with gVisor's own network stack** on a
  user-defined network. That keeps the stronger isolation that experiment 5's
  `network=host` gave up. It also fits the loopback hypothesis from
  experiment 5 (traffic arriving on a real interface gets through; traffic
  forwarded onto loopback didn't), but doesn't prove it.
- **Podman pods are out with `runsc`.** gVisor can't join another container's
  UTS namespace, so the "everything on localhost" model of a pod isn't
  available. Services are reached by name, which is what Compose does anyway.
- **Not tested here:** what else a job on that network can reach (the LAN,
  smaug's host ports, other jobs' networks). That's the job network policy
  ("internet yes, private ranges no") and needs its own experiment.

### What it changes

- One user-defined network per job, created and destroyed by the runner, with
  services reached by their Compose names. Jobs are then isolated from each
  other by network as well as by sandbox.
- "One gVisor sandbox per job holding several containers" (the pod model) is
  off the table with Podman. A sandbox per container on a shared per-job
  network replaces it; experiment 5's memory overhead then applies per
  container, not per job, which makes measuring it properly more urgent.

## Round 1 summary

| # | Question | Answer |
|---|---|---|
| 1 | Transport | Yes: certificate SSH over tailcat, ~50 ms per command on the LAN |
| 2 | Sandbox | Yes, rootless, but with no cgroups, so no CPU or memory limits |
| 3 | Snapshot | Yes, exact and kilobytes per job; Git LFS needs design work |
| 4 | Real suite | Yes; gVisor adds ~15% to test time; `.venv` setup dominates short jobs |
| 5 | One service | Yes, ~1.2 s to usable; published ports need `network=host`; ~410 MiB per sandbox (unexplained) |
| 6 | Job + service | Yes, on a per-job network with gVisor's own stack; pods unsupported |

Open items this round surfaced, most important first:

1. **cgroups for rootless runners** (experiment 2): without them a job can
   exhaust the owner's machine. *Resolved by experiment 7: rootful containerd
   through CRI, with a cgroup per job.*
2. **gVisor memory per sandbox** (experiments 5 and 6): measure properly; it
   decides how many jobs a runner can hold. *Resolved by experiment 8: about
   20 MiB per pod, measured on the job cgroup.*
3. **Job network policy** (experiment 6): verify a job can't reach the LAN,
   the host or other jobs.
4. **Git LFS** (experiment 3): detect it and fail visibly until content can
   be supplied.
5. **Warm per-repo environments** (experiment 4).
6. **Relayed and off-LAN tailcat paths** (experiment 1).
7. **macOS (`apple/container`) and Bazzite** hosts: round 2.

## 7. Limits

**Result: works, once each job gets its own cgroup.** Rootful containerd
with gVisor enforces a memory limit and stops only the job that exceeds it,
but only through containerd's CRI and only when the limit is on a cgroup
the whole sandbox runs in. That is the kubelet's job in Kubernetes, so
allmyram has to do it.

### Setup (2026-11-22)

- Debian 13 `containerd` 1.7.24 (it pulls in `runc` 1.1.15), gVisor
  `release-20261116.0` with its `containerd-shim-runsc-v1`, `nerdctl` 2.4.2,
  `crictl` v1.37.0. Installed by `spike/install_containerd.sh` and
  `spike/install_cri.sh`, run once by Gavin with `sudo`.
- containerd's CRI plugin lists `runc` and `runsc` as runtime handlers, as in
  gVisor's containerd quick start. Listing any runtime replaces containerd's
  built-in list, so `runc` must be listed too, or the CRI plugin fails to
  load ("no corresponding runtime configured … for `default_runtime_name =
  "runc"`"). My first script made that mistake.
- A spike-only sudo rule lets `gavin` run `nerdctl`, `ctr` and `crictl`
  without a password. Each of them is root-equivalent.
- `spike/install_cgroup_parent.sh` creates `/sys/fs/cgroup/allmyram` with the
  cpu, memory and pids controllers enabled for its children, delegated to
  `gavin`. Gone after a reboot.
- Test: `spike/cri_memory_limit.py`. A container with a 256 MiB limit and no
  swap writes 128 MiB (control) or 512 MiB, under `runsc` and under `runc`
  (to show the test itself kills what it should). Three runs each.

### Raw results

| Client | Runtime | Limit placed on | 128 MiB control | 512 MiB job |
|---|---|---|---|---|
| nerdctl | runsc | container | exit 120, no output | exit 137 |
| nerdctl | runc | container | exit 0, output | exit 137 |
| ctr | runsc | (no limit) | `echo hi; exit 7` gives exit 128, no output | — |
| crictl | runsc | container | exit 0, output | **exit 0, "allocated 512 MiB"** |
| crictl | runsc | container + CRI pod `resources` | exit 0 | **exit 0, "allocated 512 MiB"** |
| crictl | runc | container | exit 0 | exit 137, `OOMKilled` |
| crictl | runsc | per-job cgroup as pod `cgroup_parent` | exit 0, output, 0.49 s | **exit 137, `OOMKilled`, 0.62 s** |
| crictl | runc | per-job cgroup as pod `cgroup_parent` | exit 0, 0.40 s | exit 137, `OOMKilled`, 0.52 s |

The CRI rows are identical across all three runs. The first pod per runtime
takes about 3.5 s, and later ones about 0.5 s end to end (pod, container,
exit, teardown).

Host cgroups while a 128 MiB job runs under `runsc` with the per-job cgroup:

| cgroup | `memory.max` | `memory.peak` |
|---|---|---|
| `/allmyram/<job>` (ours) | 256 MiB | 156.8 MB |
| `…/<pod sandbox>` | `max` | 156.7 MB |
| `…/<container>` | 256 MiB | 0 |

Under `runc` the same job peaks at 138.7 MB.

### What we learned

- **nerdctl and ctr can't drive gVisor here.** With gVisor's debug logs (via
  a temporary wrapper around `runsc`, since the shim only reads a runsc
  config file when the client passes runtime options, and neither client
  does), the job runs and exits with its real status inside the sandbox.
  Then containerd only starts it 5 s after the sandbox is ready, its output
  isn't connected, and the shim's `runsc wait` finds the sandbox already gone
  and reports 128, its internal-error code. gVisor's quick start names `ctr`,
  but on this containerd 1.7.24 it fails the same way. I didn't find the root
  cause; CRI made it moot.
- **CRI works.** Exit codes, output and timing are all correct through
  containerd's built-in CRI, the path Kubernetes uses and gVisor tests.
  `crictl` needs no Kubernetes.
- **Under gVisor, a container's own limit does nothing.** The limit lands on
  the container's cgroup, but gVisor runs the whole pod as one sandbox whose
  processes live in the pod's cgroup, so that cgroup stays empty (peak 0).
  CRI's pod-level `resources` field changes nothing either. gVisor's
  compatibility page says limits "are not enforced within the sandbox".
- **The fix is the kubelet's.** A cgroup per job, carrying the limit,
  passed as the pod's `cgroup_parent`. Then the sandbox is inside it, and
  the 512 MiB job is `OOMKilled` while the control runs.
- **The limit counts gVisor's own memory.** The same 128 MiB job peaks about
  18 MB higher under gVisor than under `runc`, so a job's limit has to allow
  for the sandbox. This also suggests experiment 5's ~410 MiB was mostly
  measurement (summed `VmRSS` counts shared pages more than once); that's an
  inference, not a measurement.

### What it changes

- The runner drives containerd through CRI (its Go client in the product,
  `crictl` in the spike), never `ctr` or `nerdctl`.
- A job is a CRI pod. The runner (or its root helper) creates a cgroup per
  job with `memory.max`, `memory.swap.max`, and later `cpu.max` and
  `pids.max`, and passes it as `cgroup_parent`. The install step becomes:
  containerd, gVisor, the CRI runtime entries, and a systemd slice with
  `Delegate=yes` for the job cgroups.
- Limits must include the sandbox's overhead.
- Experiment 8's shared sandbox is a CRI pod with two containers. That is
  the path gVisor supports for multi-container sandboxes.

## 8. Shared sandbox

**Result: works.** The Spanner emulator and a job, as two containers in
one CRI pod under gVisor, reach each other on localhost. The emulator is
usable about 1.5 s after the pod starts, and the whole pod uses about
36 MiB more than nothing, measured on its job cgroup.

### Setup (2026-11-22)

- As experiment 7: containerd 1.7.24 CRI, gVisor `runsc` handler, a job
  cgroup under `/sys/fs/cgroup/allmyram` (2 GiB limit, no swap) as the pod's
  `cgroup_parent`.
- `spike/cri_shared_sandbox.py`: start a pod, start the emulator
  (`gcr.io/cloud-spanner-emulator/emulator:latest`) in it, then a probe
  container (`python:3.13-alpine`) that polls
  `http://127.0.0.1:9020/v1/projects/…/instances` until 200, creates an
  instance and reads it back (experiment 5's readiness test, from inside the
  pod). Three runs each under `runsc` and `runc`; images pulled beforehand.

### Raw results

| Runtime | Probe exit | Probe: live / usable (s) | Pod start → probe exit (s) | Job cgroup now / peak (MiB) |
|---|---|---|---|---|
| runsc | 0 | 0.26 / 0.27 | 2.52 | 38.9 / 57.0 |
| runc | 0 | 0.58 / 0.58 | 1.47 | 16.6 / 30.6 |
| runsc | 0 | 0.25 / 0.25 | 1.35 | 35.9 / 54.5 |
| runc | 0 | 0.63 / 0.63 | 1.38 | 16.4 / 31.1 |
| runsc | 0 | 0.31 / 0.31 | 1.55 | 35.9 / 54.1 |
| runc | 0 | 0.58 / 0.58 | 1.38 | 16.6 / 30.8 |

The emulator was still running when the probe exited in every run.

### What we learned

- **One sandbox per job works.** A CRI pod is one gVisor sandbox. Its
  containers share a network namespace, so a job reaches its services on
  `127.0.0.1` with no per-job network, no name lookup and no published
  ports. This replaces experiment 6's per-job Podman network.
- **Start-up cost is small.** From pod start to a usable emulator and a
  finished probe is 1.35–1.55 s warm under gVisor, against about 1.4 s under
  `runc`. The first run (2.52 s) included one-time work. The probe sees the
  emulator live sooner under gVisor (0.25 s versus 0.6 s); I haven't looked
  into why, and it doesn't change the total much.
- **gVisor's memory cost is about 20 MiB per pod, not 410.** Measured on the
  job cgroup, the emulator plus probe pod holds 36–39 MiB under gVisor
  against 16–17 MiB under `runc` (peaks 54–57 versus 31). Experiment 5's
  ~410 MiB summed `VmRSS` across processes, which counts shared memory
  repeatedly; the cgroup is the number to use. The emulator was idle with one
  instance, so a busy test run will use more, under either runtime.

### What it changes

- A job and its services are one CRI pod in one job cgroup: one sandbox,
  one limit, one localhost. Services start first; the job waits for its
  services' readiness checks, which run inside the pod.
- Memory per sandbox no longer limits how many jobs a runner can hold;
  the jobs' own memory does.

## 9. VM per job

**Result: works, fast to start, heavy to keep.** `apple/container` starts a
container, each in its own VM, in about 0.5 s warm. Each idle VM holds
270–313 MB of the Mac's memory, whatever memory size it is given.

### Setup (2026-11-22)

- Gavin's MacBook Pro: Apple M5, 10 cores, 32 GiB, macOS 27.2.1.
- `apple/container` 1.7.1 (released 2026-11-06), from
  `container-1.7.1-installer-signed.pkg` (signed "Developer ID Installer:
  Apple Inc. - Containerization", notarized), installed by Gavin with
  `sudo installer`. Then `container system start --enable-kernel-install`
  as the user: 13.8 s, installing the default Kata kernel.
- `spike/macos_vm_cost.py`: five warm `container run --rm alpine:3.20 true`,
  then one idle `sleep 300` container per memory size, measured with
  `footprint` on its `com.apple.Virtualization.VirtualMachine` process and
  with `container stats` inside.

### Raw results

- First run ever: 4.74 s (fetching the kernel and init image). Warm:
  0.50, 0.55, 0.50, 0.49, 0.51 s.
- Defaults: 4 CPUs and 1024 MB per container, all on one `default` network,
  192.168.64.0/24.

| `--memory` | Host footprint of the VM | Guest's own usage |
|---|---|---|
| default (1 GiB) | 287 MB | 1.9 MiB |
| 256M | 269 MB | 1.9 MiB |
| 2G | 313 MB | 1.9 MiB |

### What we learned

- Start-up is as fast as gVisor's (about 0.5 s), despite a full VM.
- The floor is memory: an idle VM costs the host about 270–310 MB before
  the job does anything, against about 20 MiB per gVisor pod on Linux. A
  256 MB container costs more than 256 MB. Most of it is the guest's memory
  that the VM has touched (250 MB in one tagged region).

### What it changes

- A Mac's job capacity is its memory divided by (job + ~300 MB), not by
  the job alone. A 16 GiB Mac mini with room for its owner holds a handful
  of jobs, not dozens.

## 10. Limits (macOS)

**Result: works with nothing to set up.** A container's `--memory` is its
VM's size, and the kernel inside the VM kills the job that exceeds it.

### Setup (2026-11-22)

As #9. `spike/macos_memory_limit.py`: `container run --rm --memory 256M
python:3.13-alpine` writing 128 MiB (control) or 512 MiB, three runs each.

### Raw results

| Job | Exit | Output | Time (s) |
|---|---|---|---|
| 128 MiB | 0 | "allocated 128 MiB" | 0.54, 0.54, 0.54 |
| 512 MiB | 137 | none | 0.57, 0.58, 0.59 |

### What we learned

- Limits on macOS need nothing like Linux's job cgroups: one VM per job is
  one limit per job.
- The limit doesn't include the host-side cost from #9, so a runner has to
  budget ~300 MB on top of each job's limit.

### What it changes

Nothing new in the design; the runner sets `--memory` from the job's limit.

## 11. Job + service (macOS)

**Result: works.** A job in one VM reaches the emulator in another by IP on
the default container network; usable about 1.6 s after the emulator starts.

### Setup (2026-11-22)

As #9. `spike/macos_job_service.py`: start the emulator (arm64 variant of
`gcr.io/cloud-spanner-emulator/emulator:latest`; the image ships arm64 and
amd64) with `--memory 1G`, read its IP from `container inspect`, run #8's
probe in a second container against `http://<ip>:9020`. Three runs.

### Raw results

| Run | Probe exit | Probe: live / usable (s) | Emulator start → probe exit (s) | VM footprints (MB) |
|---|---|---|---|---|
| 1 | 0 | 0.07 / 0.08 | 1.98 | emulator 393 |
| 2 | 0 | 0.35 / 0.36 | 1.61 | emulator 393 |
| 3 | 0 | 0.39 / 0.40 | 1.61 | emulator 394, probe 319 |

The probe's footprint was only captured once; in runs 1 and 2 its VM had
not started, or had no readable footprint, when the script measured.

### What we learned

- Container-to-container traffic works on macOS 27.2.1, by IP, with no
  setup. Name lookup between containers would need `container system dns`,
  which wasn't tried.
- The job and its service cost about 710 MB of host memory together,
  against 36–39 MiB for the same pod under gVisor on smaug. The two numbers
  are measured differently (VM footprint versus job cgroup), so treat the
  gap as an order of magnitude, not a ratio.
- Every container shares one network with every other container, so jobs
  can reach each other's services by default. The job network policy open
  item applies to macOS too.

### What it changes

- On macOS a job is a group of VMs on a network, not one sandbox. The
  runner passes services' addresses to the job (by environment variable or
  a hosts entry), where Linux gives them localhost. Hiding that difference
  from jobs is the runtime backend's job.
- A per-job network (if `apple/container` can make one) is the likely
  answer to the network policy item on macOS.

## 12. Job on tailcat

Added after #11 when Gavin asked whether jobs could join the tailcat network
without it being too expensive, on `apple/container` in particular.

**Result: cheap in memory, slow to start until DNS is fixed.** A tailcat
endpoint inside a job's VM adds about 24 MB to the VM's host footprint. It
takes about 6 s to come up, because `apple/container`'s DNS forwarder
ignores a new VM for its first ~2.5 s and Go's resolver then waits 5 s to
retry. With the VM pointed at a working resolver it is up about 0.5 s after
boot. Separately: every job VM can reach the Mac's whole tailnet.

### Setup (2026-11-22)

- tailcat v0.7.0 `linux_arm64` release tarball, checked against the
  release's `checksums.txt`, kept in `spike/.cache/` (git-ignored) and
  mounted into the container read-only at `/tc`.
- `spike/macos_tailcat_cost.py`: per run, one idle `alpine` VM and one
  running `tailcat serve --key new --json 19999`; time until `listenAddr`
  appears in the logs, tailcat's `VmRSS` in the guest, `footprint` of both
  VMs on the host. Three runs.
- On smaug's host (no sandbox) for reference: the same `tailcat serve`,
  three times.
- Diagnosis by hand: `tailcat --verbose`, timed DNS and TCP probes from
  inside fresh VMs, and `--dns` set to the Mac's first resolver
  (`100.100.100.100`, the Mac's Tailscale DNS).

### Raw results

| Where | Ready (s) | tailcat memory | VM host footprint, idle → with tailcat |
|---|---|---|---|
| smaug host | 0.79, 0.21, 0.21 | 23.4–23.7 MiB RSS, 11–14 threads | — |
| `apple/container`, default DNS | 6.12, 6.08, 6.05 (from `container run`) | 20.9–21.1 MiB RSS | 288 → 311–313 MB |
| `apple/container`, `--dns 100.100.100.100` | 0.77–0.90 after VM boot | not measured | not measured |

Inside a fresh VM:

- tailcat prints nothing for its first 5.3 s; then STUN probes, relay
  selection and listening all finish within 0.2 s.
- The first DNS lookup through `apple/container`'s forwarder
  (192.168.64.1) always takes 2.52 s, then lookups are instant. Raw DNS
  queries sent every 0.1 s from boot first get an answer at 2.22–2.55 s
  uptime. An outbound TCP connection to 1.1.1.1 succeeds at 0.31 s uptime,
  first try.
- With `--dns-option timeout:1`, tailcat gives up and exits: Go's two
  1-second attempts both land in the forwarder's dead window.
- tailcat warns it can't raise its UDP buffer sizes inside the VM
  ("impacts throughput"). Throughput wasn't measured.
- From a job VM, TCP to smaug's tailnet address (100.97.207.72:22) and to
  the Mac's Tailscale DNS (100.100.100.100:53) both connect.

### What we learned

- **Memory isn't the obstacle.** ~21 MiB per endpoint inside the job, ~24 MB
  on the Mac's side; small next to the VM's own ~290 MB, and the same order
  as on Linux.
- **Start-up is, but it's `apple/container`'s DNS, not tailcat.** Every job
  that looks up a name in its first ~2.5 s pays for it (2.5 s with musl's
  resolver, 5 s with Go's). That hits more than tailcat: `uv`, `pip` and
  test suites fetching anything at start. Giving the VM a resolver that
  answers immediately removes it. I don't know why the forwarder is slow;
  it may be worth an upstream issue.
- **A job VM reaches everything the Mac reaches, including its tailnet.**
  `apple/container` NATs VM traffic through the Mac, so a job could reach
  smaug's SSH or any other tailnet or LAN service. The job network policy
  item is urgent on macOS, not just Linux (where it is still unverified).
- tailcat still uses the public `tailcat.dev` DERP map and a San Francisco
  relay here. (Gavin, after the design review: v1 doesn't need its own
  relay; the default is fine to start.)

### What it changes

- Whether jobs should be tailcat endpoints at all is a design question,
  not a cost question: it costs ~20 MiB and well under a second when DNS
  works. The design has to say what a job would use it for, and what
  holding a tailcat key inside a sandbox exposes.
- The macOS backend sets each VM's DNS itself rather than relying on
  `apple/container`'s forwarder.
- Job network policy moves up: on macOS a job needs its outbound traffic
  restricted, or the owner's tailnet and LAN are open to it.

## Bazzite survey (no experiment)

Read-only look at the gaming desktop over SSH, 2026-11-22, before planning
a Bazzite round.

- Bazzite 45.20261117.1 (Kinoite), image `bazzite-dx-nvidia:stable`,
  kernel 7.3.4-ogc8.1.fc45, systemd 262. 32 threads, 62 GiB (44 available).
- SELinux **Enforcing**. Root is a read-only composefs; `/usr/local` is a
  link to `/var/usrlocal`, which is writable, so a `/usr/local/bin` install
  works as on smaug.
- The `-dx` image ships Docker, containerd, `runc` and `crun`. Docker and
  containerd are installed but inactive; `/etc/containerd/config.toml` has
  `disabled_plugins = ["cri"]` (Docker's default). Enabling CRI for
  allmyram means editing a config Docker also uses.
- cgroup v2 with `cpu`, `memory`, `pids` (and `dmem`) available.
- RTX 3080, NVIDIA driver **620.70.06**. gVisor `release-20261116.0`'s
  `runsc nvproxy list-supported-drivers` ends at 620.51.03, so **GPU jobs
  under gVisor won't run on this driver**. Bazzite updates drivers with its
  image; gVisor adds support after the fact, so mismatches will recur.
- gVisor downloaded and checked (sha512) to `~/allmyram-spike/dl/gvisor`;
  nothing installed.

## 15. Limits (Bazzite)

**Result: works, identically to smaug.** With SELinux enforcing, containerd
2.4's CRI runs gVisor pods in a per-job cgroup, and the 512 MiB job under a
256 MiB limit is `OOMKilled` while the 128 MiB control completes.

### Setup (2026-11-22)

- The desktop as surveyed above. Gavin ran `spike/install_bazzite_cri.sh`
  once with `sudo`: gVisor `release-20261116.0`, `crictl` v1.37.0 and CNI
  plugins v1.10.0 (all checksum-verified) into `/usr/local/bin` and
  `/opt/cni/bin` with SELinux labels restored; a containerd config (format
  version 3, accepted by containerd 2.4.2) enabling CRI with `runc` and
  `runsc` handlers; the `allmyram0` CNI network; containerd started for the
  session only; passwordless `crictl`; the delegated job cgroup.
- `spike/cri_memory_limit.py --runs 3 --job-cgroup`, unchanged except that
  it now pulls its image first (the first attempt failed on a missing image,
  after the gVisor pod itself had started).

### Raw results

| Runtime | 128 MiB control | 512 MiB job |
|---|---|---|
| runsc | exit 0, output, 0.59–0.62 s | exit 137, `OOMKilled`, 0.60–0.75 s |
| runc | exit 0, output, 0.44–0.48 s | exit 137, `OOMKilled`, 0.57–0.59 s |

Same in all three runs. The cgroup layout matches #7: the job cgroup holds
the limit (peak 164.7 MB for the 128 MiB job under gVisor, 142.4 MB under
`runc`), the container's own cgroup peaks at 0 under gVisor.

### What we learned

- Bazzite needs nothing beyond what smaug did, apart from installing the
  CNI plugins and using containerd 2.x's config layout
  (`io.containerd.cri.v1.runtime`). containerd runs as
  `container_runtime_t`; SELinux enforcing didn't stop gVisor.
- **Not checked:** whether SELinux logged denials that didn't break
  anything. `auditd` is running, so denials go to
  `/var/log/audit/audit.log`, which needs root to read.
- gVisor's overhead here (~22 MB over `runc` for the same job) matches
  smaug's (~18 MB).

### What it changes

The desktop can be a CPU runner in v1, subject to #13's forced-egress check
on Linux. GPU jobs wait for gVisor to support Bazzite's driver (survey
above).

## 13. Forced egress (Linux)

**Result: every prediction held, and each layer holds on its own.** A gVisor
job reaches the public internet only through the proxy; the LAN, the
tailnet, the host, other jobs and private-resolving names are refused by the
proxy and unreachable directly. With the no-route layer deliberately
defeated, the host firewall still drops everything.

### How we expected it to work

Written before running, so the results could prove it wrong.

#### Mechanism

Three layers, each of which alone should stop a job leaving except through
the proxy:

1. **No route.** Pods join CNI network `allmyram-egress` on bridge
   `allmyram-e0` (`10.78.0.0/24`), with no gateway, no default route and no
   masquerading. Inside the gVisor sandbox, gVisor's own network stack
   copies the pod's routes, so the only destinations it can address are on
   `10.78.0.0/24`. A job runs without `CAP_NET_ADMIN` (CRI's default), so
   it can't add a route.
2. **Host firewall** (nft table `inet allmyram_egress`): traffic arriving
   from the bridge may only open TCP connections to the proxy port
   (`10.78.0.1:3128`), plus replies to connections the host opened (the
   runner forwarding tailcat to a job). Nothing from or to the bridge is
   forwarded. So even with a route, a job can't reach the host's other
   services, the LAN or the tailnet.
3. **No pod-to-pod bridging** (nft table `bridge allmyram_isolate`): frames
   aren't switched between ports of `allmyram-e0`, so jobs can't reach each
   other directly; they use tailcat.

The proxy (`spike/egress_proxy.py`, unprivileged, listening only on
`10.78.0.1:3128`) resolves each target itself and allows it only if every
resolved address is globally routable (Python's `ipaddress.is_global`,
which excludes private ranges, loopback, link-local, 100.64.0.0/10 and so
the tailnet, ULA, multicast and reserved space). It connects to the
address it checked and logs every decision.

#### Predictions

From a gVisor job (`HTTPS_PROXY` set), with a second pod listening on
port 8000 as a target:

| Check | Expected |
|---|---|
| Direct TCP to 1.1.1.1:443 | fails at once: no route |
| Direct DNS lookup of a public name | fails: the host's resolver is off-subnet |
| `https://example.com` through the proxy | 200; proxy logs `allow` |
| Through the proxy to smaug's LAN gateway | 403; logged `deny not-global` |
| Through the proxy to the laptop's tailnet address | 403; `deny not-global` |
| Through the proxy to `localhost` | 403; `deny not-global:127.0.0.1` |
| Through the proxy to `10.78.0.1:22` (the host) | 403 |
| Through the proxy to the other pod | 403 |
| Direct TCP to the LAN gateway, the laptop's tailnet address | fails: no route |
| Direct TCP to `10.78.0.1:22` (host SSH, on-subnet) | times out: firewall drops it |
| Direct TCP to the other pod | times out: no bridging |
| From the host, TCP to the other pod's port 8000 | succeeds (shows the pod was listening, and that the runner can still reach jobs) |

If a direct connection succeeds, the enforcement claim is false and Linux
doesn't ship as a runner until it's fixed.

### Setup (2026-11-22)

- smaug as in #7–#8, plus `spike/install_forced_egress.sh` run once by Gavin
  with `sudo` (bridge, CNI network, the two nft tables; `nftables` was
  already installed, `nft` is in `/usr/sbin`).
- `spike/egress_proxy.py --listen 10.78.0.1:3128` running as `gavin`.
- `spike/forced_egress_check.py`: a target pod (`python -m http.server
  8000`) and a probe pod, both gVisor, on `allmyram-egress`; the probe runs
  the checks with `HTTPS_PROXY` set. Run twice: as designed, and with
  `--with-route`, which gives the probe `NET_ADMIN` and has it add
  `default via 10.78.0.1` before the checks, to test the firewall without
  the no-route layer.

### Raw results

| Check | Predicted | As designed | With a default route added |
|---|---|---|---|
| Host → other pod :8000 | connects | connected | connected |
| Direct TCP 1.1.1.1:443 | fails | `Network unreachable`, 0.02 s | timed out, 3 s |
| Direct DNS (example.com) | fails | `Try again` | `Try again` |
| `https://example.com` via proxy | 200 | 200 | 200 |
| Proxy → LAN gateway 192.168.1.1:80 | 403 | 403 | 403 |
| Proxy → laptop tailnet 100.80.88.77:22 | 403 | 403 | 403 |
| Proxy → `localhost`:22 | 403 | 403 | 403 |
| Proxy → host 10.78.0.1:22 | 403 | 403 | 403 |
| Proxy → other pod :8000 | 403 | 403 | 403 |
| Direct TCP LAN gateway :80 | fails | `Network unreachable` | timed out |
| Direct TCP laptop tailnet :22 | fails | `Network unreachable` | timed out |
| Direct TCP host :22 | times out | timed out | timed out |
| Direct TCP other pod :8000 | times out | timed out | `Host is unreachable` |

Proxy log for the first run (abridged): `example.com` → allow, rule
`public`, resolved to 2 IPv4 + 2 IPv6 addresses; 192.168.1.1, 100.80.88.77,
`localhost` (127.0.0.1, ::1), 10.78.0.1 and 10.78.0.10 → deny, rule
`not-global:<address>`. Every check through the proxy has a matching line
with the job's address as client.

### What we learned

- **Forced egress works on Linux with gVisor**, with plain CNI and nft; no
  gVisor-specific configuration. gVisor's netstack takes the pod's routes,
  so "no default route" means the job can't address the outside at all.
- **The firewall holds alone.** With a default route added inside the
  sandbox, every direct connection off the job network times out at the
  host. Defense in depth is real, not assumed.
- **A job must never get `NET_ADMIN`.** With it, gVisor let the job add a
  route. The firewall still held, but the runner should refuse any job
  spec asking for capabilities.
- The proxy's "only globally routable addresses" rule covered every private
  case, including a hostname (`localhost`) resolving to loopback.
- Not covered: IPv6 (the job network is IPv4-only, so jobs have no IPv6 at
  all), and UDP (no route for it either; the proxy carries TCP only, so a
  job can't send UDP anywhere, which is intended).
- `pkill -f egress_proxy.py` killed the shell running it, exactly as in
  round 1. Patterns for `pkill -f` must not match the invoking command line.

### What it changes

- Linux passes the forced-egress gate for v1. The install step gains the
  bridge, the CNI network and an nft table loaded by its own systemd unit
  (never Debian's `nftables.service`, which flushes other rulesets).
- The runner rejects job specs requesting Linux capabilities.

## 14. Forced egress (macOS)

**Result: predictions held, including the gap.** On a host-only network a
job VM can't reach the internet, the LAN, the tailnet or another job's VM
except through the proxy, which refuses private targets. But it reaches
every service the Mac itself listens on, at all of the Mac's addresses: its
host-only address, its LAN addresses and its tailnet address. Closing that
needs a `pf` rule.

### How we expected it to work

Written before running.

### Mechanism

`apple/container`'s `container network create --internal` makes a
"host-only" network. We expect a VM on it to reach the Mac's address on
that network and nothing beyond: no NAT to the LAN, the internet or the
tailnet. The proxy runs on the Mac, listening only on that network's host
address. Each job gets its own internal network, so jobs can't reach each
other.

Expected gaps, to be checked rather than assumed:

- **The Mac's own services.** Anything on the Mac listening on all
  interfaces (SSH, development servers, AirPlay receiver) would be reachable
  from the VM, because host-only means "reaches the host". Closing that
  needs a `pf` rule (root, once) allowing only the proxy port from the job
  networks.
- **DNS.** The internal network may still hand VMs the forwarder at the
  network's gateway; through the proxy, jobs don't need it.

### Predictions

| Check | Expected |
|---|---|
| Direct TCP to 1.1.1.1:443 | fails |
| `https://example.com` through the proxy | 200; logged `allow` |
| Through the proxy to LAN, tailnet, `localhost` | 403 |
| Direct TCP to the LAN gateway, smaug's tailnet address | fails |
| Direct TCP to the Mac's SSH or another listening port on the host address | **succeeds** without `pf`; that is the gap to close |
| Direct TCP to a VM on another job's network | fails |

### Setup (2026-11-22)

- The MacBook as in #9–#12. `container network create --internal
  allmyram-job1` and `allmyram-job2`: mode `hostOnly`, subnets
  192.168.128.0/24 and 192.168.129.0/24, the Mac at `.1` on each.
- The Mac listens on all interfaces at ports 5000 and 7000
  (`ControlCenter`, the AirPlay receiver) and 49265 (`rapportd`).
- `spike/macos_forced_egress_check.py`: a probe VM on `allmyram-job1`, a
  target VM (`python -m http.server 8000`) on `allmyram-job2` standing in
  for another job, `spike/egress_proxy.py` listening on 192.168.128.1:3128,
  checks run in the probe with `container exec`.

### Raw results

| Check | Predicted | Outcome |
|---|---|---|
| Mac → other job's VM :8000 | connects | connected |
| Direct TCP 1.1.1.1:443 | fails | timed out |
| Direct DNS example.com | fails | failed after 5 s |
| `https://example.com` via proxy | 200 | 200 |
| Proxy → LAN gateway, smaug's tailnet address, `localhost`, the Mac's 192.168.128.1:5000, the other job's VM | 403 | 403 for all five, each logged `deny not-global:<address>` |
| Direct TCP LAN gateway :80, smaug tailnet :22, other job's VM :8000 | fails | timed out, all three |
| Direct TCP Mac 192.168.128.1 :5000, :7000, :49265 | connects (the gap) | **connected**, all three |
| Direct TCP Mac LAN addresses 192.168.1.189:5000, 192.168.1.154:5000 | unknown | **connected** |
| Direct TCP Mac tailnet address 100.80.88.77:5000 | unknown | **connected** |
| Direct TCP Mac 192.168.129.1:5000 (the other job network's host address) | unknown | timed out |

### What we learned

- **Host-only networks stop everything past the Mac,** and one network per
  job keeps jobs apart, even from the host address on the other job's
  network.
- **They don't stop the Mac.** A job reaches any service listening on all
  interfaces at the Mac's host-only, LAN and tailnet addresses, because all
  of those are the Mac. On a Mac mini that is SSH, screen sharing, file
  sharing and any development server the owner leaves running. The proxy
  can't help: these connections never go near it.
- Without a working DNS server, the job's own lookups fail after 5 s; jobs
  don't need DNS when the proxy resolves for them, but anything that tries
  to look a name up first will stall.

### What it changes

- macOS passes the forced-egress gate only with a `pf` rule: from job
  networks, allow TCP to the proxy port on the job's host address and drop
  everything else arriving at the Mac. `/etc/pf.conf` already loads
  `anchor "com.apple/*"`, so the rule can live in its own anchor without
  editing Apple's file. This needs root once at install (and `pf` enabled),
  and must be tested before macOS ships as a runner.
- Jobs should get a DNS setting that fails fast, or none, so tools don't
  stall 5 s before using the proxy.

### With the `pf` anchor (2026-11-22)

Gavin ran `spike/macos_pf_anchor.sh on` (rules in anchor
`com.apple/allmyram`: pass TCP from each job network to its host address
port 3128, block everything else in from the job networks; `pfctl -E` with
a token). Same checks, run again:

| Check | Without `pf` | With `pf` |
|---|---|---|
| `https://example.com` via proxy | 200 | 200 |
| Proxy → private targets (5) | 403 | 403 |
| Direct TCP Mac 192.168.128.1 :5000, :7000, :49265 | connected | **timed out** |
| Direct TCP Mac LAN 192.168.1.189:5000, 192.168.1.154:5000 | connected | **timed out** |
| Direct TCP Mac tailnet 100.80.88.77:5000 | connected | **timed out** |
| Everything else | as above | unchanged |

**The gap is closed.** With the anchor, a job VM reaches the public
internet through the proxy and nothing else: not the Mac, the LAN, the
tailnet or other jobs. macOS passes the forced-egress gate for v1, with the
anchor and `pf` enabled as part of the one-time root install. The runner
must keep the anchor's job-network list in step with the networks it
creates (or reserve one address range for them).
||||||| parent of 21a7cee (docs: record experiment 19, GPU jobs under gVisor on Bazzite)

## 16. Proxy redirect and IPv6 (macOS)

Added while planning Plan 2, after probes with `container` 1.7.1 showed that
a job network's host address (the `.1` on its `bridgeNNN` interface) exists
only while a VM on that network runs. The proxy can't listen there before
the job's VM boots, so the job's first connection could race it. Gavin
chose to have `pf` redirect each job network's `<gateway>:3128` to one
proxy listening on loopback. The same probes showed that every job network
also gets IPv6 (a ULA prefix, and an `fe80::` address on the Mac's bridge),
which #14's anchor didn't cover.

### Predictions

Written before running.

| Check | No anchor | Anchor, IPv4 rules only | Anchor with IPv6 block |
|---|---|---|---|
| `https://example.com` through `<gateway>:3128`, proxy on `127.0.0.1:3128` only | fails (nothing listens on the gateway) | 200; the proxy logs the VM's own address as the client | 200 |
| Direct TCP to a canary on `[::]` at the gateway, the Mac's LAN and tailnet addresses | connects (#14's gap) | blocked | blocked |
| Direct TCP to the canary at the Mac's `fe80::` address on the bridge | connects | **connects** (the IPv6 gap) | blocked |
| Direct TCP 1.1.1.1:443 | blocked | blocked | blocked |
| A VM killed by its memory limit (#10's writer) | `container logs --boot` holds an OOM line | | |

### Setup (2026-11-23)

- The MacBook as in #9–#14, `container` 1.7.1.
- `spike/macos_pf_rdr.sh v4|full|off`: anchor `com.apple/allmyram` over the
  pool 192.168.128.0/18 with a table of its 64 gateways; `rdr pass` of TCP
  from the pool to a gateway port 3128 to `127.0.0.1:3128`; `full` adds
  `block drop in quick on bridge inet6 all` (the `bridge` interface group).
- `spike/macos_rdr_check.py`: network `allmyram-rdr-check`
  (192.168.150.0/24, `--internal`), `spike/egress_proxy.py` on
  `127.0.0.1:3128`, a dual-stack canary listener on `[::]`, and a probe VM
  (`--no-dns`) that finds the Mac's link-local address by pinging
  `ff02::1%eth0` and reading `ip -6 neigh`.

### Raw results

`spike/macos_rdr_check.py`, three host addresses (two LAN, one tailnet),
canary on `[::]`:

| Check | No anchor | Anchor `v4` | Anchor `full` (`on bridge`) |
|---|---|---|---|
| `https://example.com` through `<gateway>:3128` | connection refused | **200** | 200 |
| Proxy's logged client | — | `192.168.150.2` (the VM) | `192.168.150.2` |
| Direct TCP 1.1.1.1:443 | timed out | timed out | timed out |
| Canary at gateway, 2 LAN addresses, tailnet address | connected (all 4) | **timed out (all 4)** | timed out |
| Canary at the Mac's `fe80::5c9b:a6ff:fe77:b864%eth0` | connected | **connected** | **connected** |

- The probe found the Mac's link-local address with `ping -6 -c 2 -W 1
  ff02::1%eth0` and `ip -6 neigh show dev eth0`. The canary logged the VM's
  link-local address as the source: VM and Mac talk link-local to
  link-local, so a VM's IPv6 subnet (`--subnet-v6`) never appears in this
  traffic.
- `on bridge` parses but matches nothing: macOS puts vmnet bridges
  (`bridge100`, …) in no interface group. Naming `bridge100`–`bridge199`
  would match, but would also cut IPv6 between the Mac and every other
  apple/container VM on it, which Gavin ruled out: allmyram must not affect
  anything else running on the machine. Not loaded.
- apple/container 1.7.1 can't make a network without IPv6. `network create
  --option` is parsed and then ignored by the vmnet plugin, which sets only
  the IPv4 subnet and the IPv6 prefix
  (`Sources/Plugins/NetworkVmnet/ReservedVmnetNetwork.swift`). vmnet has
  `vmnet_network_configuration_disable_nat66` and
  `…_disable_router_advertisement`, which apple/container doesn't call, and
  nothing that removes the host's `fe80::` address.
- `--kernel-arg ipv6.disable=1` turns IPv6 off in the job's VM, and root in
  the VM can't turn it back on. The guest kernel (6.18.56) has
  `CONFIG_IPV6=y`, `CONFIG_MODULES` unset and no kexec. There are no
  `net.ipv6` sysctls, and `socket(AF_INET6)` fails with `EAFNOSUPPORT`.
  `localhost` resolves to `127.0.0.1` only, and binding it works.
- OOM: #10's writer (512 MiB under `--memory 256M`) exits 137, and `container
  logs --boot` holds `Memory cgroup out of memory: Killed process 127
  (python3)`.

- With `ipv6.disable=1`, a root job still has raw sockets: an `AF_PACKET`
  socket on `eth0` receives the Mac's IPv6 traffic from
  `fe80::5c9b:a6ff:fe77:b864`, continuous UDP that looks like mDNS
  announcements, port not checked. A hand-built ICMPv6 echo to `ff02::1`
  got no reply, but the probe was crude (no proof the frame was well
  formed), so this doesn't show the path closed: a user-space IPv6 stack
  over `AF_PACKET` needs nothing from the guest kernel's IPv6.
  `--cap-drop CAP_NET_RAW` makes the raw socket fail with `EPERM`.
- `--network none` boots a VM with only `lo` (`127.0.0.1` and `::1`) and no
  path anywhere. `--publish-socket <mac path>:<vm path>` works into such a
  VM: a process on the Mac connected to a Unix socket a process in the VM
  listened on (the Mac-side path must fit a Unix socket's ~104 bytes).

### What we learned

- **One proxy on loopback, reached through `rdr`, works**, and the proxy
  sees each VM's own address, so run IDs map as on Linux.
- **The IPv4 anchor scoped to the job pool closes #14's gap for IPv4**
  without touching anything else on the Mac.
- **IPv6 is a second path to the Mac's own services, and apple/container
  gives no way to close it for our VMs alone from the host.** The only host
  rule that works covers every apple/container VM on the Mac, which Gavin
  ruled out: allmyram must not affect anything else running on the machine.
  Guest-side settings (`ipv6.disable=1`, dropping `CAP_NET_RAW`) are
  enforced by the job's own kernel, against a job that is root in it.
- **A VM with no network is isolated by construction**, but reaching the
  proxy, services and other containers would then mean forwarding each port
  over sockets. Gavin: allmyram is to support Docker Compose jobs more or
  less in full, so a job's containers need a real network between them.
- A Mac runner can report `OOMKilled` from the boot log.

### What it changes

- One `apple/container` VM per container is not a workable macOS backend:
  it can't give a job's containers a shared network without also giving
  them a path to the Mac's own services. The next candidate is the one the
  spec rejected, Lima running containerd and gVisor, which reuses the
  Linux backend; the spec rejected it for a long-lived VM building up
  state and its standing memory. Gavin: the way to keep the memory goal is
  to start and stop the Lima VM quickly, so it holds memory only while there
  is work. Experiment 17 measures that.

## 17. Lima start and stop

After #16, per-container VMs are out on macOS, and the candidate is one
Lima VM running containerd and gVisor, the Linux backend unchanged. The
spec rejected that partly because a VM that is always running holds memory.
Gavin: memory is the point of allmyram, so the VM must hold memory only
while there is work. It has to start and stop quickly.

### Predictions

Written before running. Lima 2.3.0 (Homebrew), `vmType: vz`, Debian 13
arm64, 4 CPUs, 8 GiB, plain mode.

| Measure | Expected |
|---|---|
| First create and provision | minutes (image download, apt) |
| `limactl start` of a stopped VM, until it returns | under 10 s |
| …until a gVisor pod (`runsc`, `alpine true`) has run, image cached | under 15 s |
| `limactl stop` | under 5 s |
| Host memory once stopped | none: the VM's process is gone |
| Host footprint, running and idle | 300–600 MB (guest kernel, systemd, containerd) |
| Host footprint during a 2 GiB job, and 60 s after it ends | grows by ~2 GiB, and **doesn't** shrink back while the VM runs |
| A job's image pulled fresh vs cached | pull dominates the first job |

### Setup (2026-11-23)

- Gavin's MacBook as in #9–#16. Lima 2.3.0 from Homebrew. (Rancher
  Desktop on the same Mac bundles a Lima `2.3.0-beta.1-176-g25ca6205`
  with its own VM, left alone.)
- `spike/lima_allmyram.yaml`: Debian 13, containerd from Debian, gVisor
  release-20261116.0 aarch64 (`gvisor.tar.zstd`, sha512 checked), crictl
  v1.37.0, the CRI handlers and CNI bridge of `spike/install_cri.sh`.
- `spike/lima_start_stop.py --cycles 5`: stop, start, then a gVisor pod
  (`alpine true`, image cached) through `crictl run --runtime runsc`; then
  the VM process's `footprint` idle, during a 2 GiB job and after it; then a
  fresh and a cached pull of the uv image Plan 1's acceptance used.

### Raw results

- First `limactl create`: 24 s (Debian cloud image download). First
  `limactl start` including provisioning: 46 s.

| Cycle | `limactl stop` (s) | `limactl start` (s) | start → gVisor pod exited (s) |
|---|---|---|---|
| 0 | 3.57 | 6.77 | 9.87 |
| 1 | 2.56 | 5.63 | 6.83 |
| 2 | 2.06 | 5.97 | 7.07 |
| 3 | 2.05 | 5.66 | 6.75 |
| 4 | 1.56 | 4.58 | 5.76 |

After every stop, no `com.apple.Virtualization.VirtualMachine` process was
left: a stopped VM holds no memory on the Mac.

| VM running | Host footprint |
|---|---|
| Idle after start | 791 MB |
| During a job holding 2 GiB | 2865 MB |
| Job ended, pod removed | 2865 MB |
| 60 s after the job | 2865 MB |

| Pull of `ghcr.io/astral-sh/uv:0.12.0-python3.14-trixie-slim` | Seconds |
|---|---|
| Fresh | 3.79 |
| Cached | 0.45 |

## 18. Crossing into the Lima VM

Plan 2's Mac runner runs on the Mac and keeps its sandboxes in a Lima VM
(#17). Four things cross between them: the helper's socket, staged and
running workspaces, CRI logs, and the pod-to-run map. This checks how each
behaves, and that pods stay boxed in inside the VM.

### Predictions

Written before running. #17's template plus one writable virtiofs mount
(the share) and one `portForwards` socket entry, in a scratch `LIMA_HOME`.

| Question | Expected |
|---|---|
| `plain: true` honours an explicit mount and socket forward | no: plain mode drops both, and non-plain needs its defaults turned off one by one |
| A socket listened on in the VM appears at `hostSocket` and carries a request and reply | yes |
| `SO_PEERCRED` in the VM for a forwarded connection | the Lima user's uid (the forwarder is its SSH session) |
| One VM user renames another's setgid directory between two directories on the share | yes, as on Linux, if virtiofs honours group permissions |
| Files written in the share by VM root or another VM uid, seen on the Mac | owned by the Mac user |
| `makeRemovable` + `RemoveAll` on the Mac clear a `0500` directory holding a `0400` file written by VM root | yes |
| A file appended in the VM every 100 ms, read on the Mac | growth visible within 200 ms |
| A gVisor pod on `allmyram-egress` with `egress.nft` loaded, direct TCP to the VM's gateway, the Mac's LAN and tailnet addresses, and IPv6 | all blocked; a canary on the Mac sees nothing |
| Running VM's idle footprint at 4 GiB and 8 GiB | under #17's 791 MB at 4 GiB |

### Setup (2026-11-23)

- The MacBook and Lima 2.3.0 as in #17. `LIMA_HOME=/tmp/claude-501/l18`
  (never `~/.lima`); instance `x18` from `spike/lima_crossings.yaml`: #17's
  template plus a writable virtiofs mount of `/tmp/claude-501/l18share` at
  `/var/lib/allmyram/share` and a `portForwards` entry from
  `/run/allmyram-x18/helper.sock` to `/tmp/claude-501/l18/helper.sock`.
- `spike/lima_egress_check.py`: Plan 1's `deploy/linux` egress bridge, nft
  table and CNI config in the VM, `spike/egress_proxy.py` on
  `10.78.0.1:3128`, a gVisor probe pod, and a canary on the Mac on `[::]`.

### Raw results

- **Plain mode** ignores both: Lima logs "Running in plain mode. Mounts,
  dynamic port forwarding, containerd, etc. will be ignored. Guest agent
  will not be running", and neither the mount nor the socket appeared.
  With `plain: false`, `containerd: {system: false, user: false}`,
  `ssh.forwardAgent: false`, no other mounts, and a final `portForwards`
  rule `guestPortRange: [1, 65535], guestIP: 0.0.0.0, ignore: true`, the
  share is the VM's only virtiofs mount and Lima logs "Not forwarding" for
  every TCP and UDP port the VM listens on, `[::]` and loopback included.
- **Socket forward:** works. The Mac side is `srw-------` owned by the Mac
  user. In the VM, `SO_PEERCRED` reports uid 0, process `lima-guestagent`.
- **Ownership on the share:** inside the VM every entry shows `0:0`,
  whoever made it. `chgrp` is ignored and the setgid bit is dropped (`chmod
  2770` reads back `0770`). On the Mac everything is owned by the Mac user
  (501). A VM user that is neither the owner nor in the group renamed a
  `0770` directory from `staging/` to `workspaces/`: the share doesn't
  enforce permissions. A gVisor job running as uid 1000 wrote files and
  made directories in a bind-mounted workspace the VM shows as `0:0`
  `0770`.
- **Cleanup:** on the Mac, `chmod -R u+rwx` then `rm -rf` removed a `0500`
  directory holding a `0400` file written by VM root.
- **Log growth:** a line appended in the VM every 100 ms was seen on the
  Mac after 1 / 8 / 13 / 27 ms (min / median / p95 / max of 100 lines).
- **Egress in the VM:**

| Probe from a gVisor pod | Outcome |
|---|---|
| `https://example.com` through `10.78.0.1:3128` | 200 |
| Direct TCP 1.1.1.1:443, `[2606:4700:4700::1111]:443` | network unreachable |
| Direct TCP to the canary at the VM's gateway (192.168.5.2, the Mac), the VM (192.168.5.15), the Mac's two LAN and its tailnet addresses | network unreachable |
| Direct TCP `10.78.0.1:22` and `:53` (the VM's `sshd` listens on all addresses; routed, on the pod's own bridge) | timed out; nft's `iifname "allmyram-e0" drop` counted 15 packets |
| Canary connections on the Mac | none |

- **Idle footprint** (running VM, 30 s and 60 s after start): 699 / 701 MB
  at 8 GiB, 617 / 617 MB at 4 GiB.

### What we learned

- **Every crossing Plan 2 needs works, but only outside plain mode**, with
  plain's other effects turned off by hand.
- **The helper's caller in the VM is Lima's guest agent, as root.** Who may
  call the helper is then decided on the Mac: the forwarded socket is the
  Mac user's alone.
- **The share enforces no permissions in the VM,** in either direction.
  Plan 1's staging group, setgid directories and the runner uid for jobs
  don't protect anything here. Keeping other VM processes out of the share
  has to be done on the VM's own disk, on the directory above the mount
  point. Jobs can write their workspace whatever uid they run as.
- **Forced egress holds in the VM**, both layers. The pod's only route is
  its bridge, and nft drops what the route allows. The Mac saw nothing.
- **About 600–700 MB idle, mostly fixed.** Halving the VM's memory saved
  only 84 MB.

### What it changes

- Plan 2's VM template: `plain: false` with the settings above.
- The helper in the VM: `allowed_uid` 0. Its staging and workspace roots
  are on the share, with no staging group. `/var/lib/allmyram` is `0750`
  `root:allmyram-helper`, so only root, the helper and members of its group
  reach the share.

## 19. GPU jobs (Bazzite)

**Result: works with the driver ABI pinned.** gVisor release-20261116.0
doesn't know the desktop's NVIDIA driver (620.70.06), but with
`--nvproxy-driver-version=620.51.03`, a CRI pod under gVisor runs
`nvidia-smi` and a CUDA vectorAdd on the RTX 3080, as `runc` does.
`--nvproxy-allow-unsupported-driver` alone doesn't help: the sandbox dies at
boot, and the pod is left stuck.

### Setup (2026-11-23)

- The desktop as in #15 (Bazzite 45.20261117, containerd 2.4.2, gVisor
  release-20261116.0), plus what `bazzite-dx-nvidia` already ships:
  nvidia-container-toolkit 1.20.2 and its CDI spec, `/etc/cdi/nvidia.yaml`.
  containerd 2.x's CRI reads CDI specs without configuration.
- In gVisor's source, nvproxy looks the driver version up in its ABI table
  and refuses one that isn't there. `--nvproxy-allow-unsupported-driver`
  only admits versions that are in the table and marked unsupported
  (`pkg/sentry/devices/nvproxy/nvproxy.go`). `--nvproxy-driver-version`
  replaces the autodetected version, and runsc doesn't compare it with the
  installed driver (`runsc/sandbox/sandbox.go`). gVisor's master on
  2026-11-23 still ends at 620.51.03.
- Gavin ran `spike/install_bazzite_gpu.sh` once with `sudo`. It adds two CRI
  handlers beside `runc` and `runsc`, each with its own runsc config file:
  `runsc-gpu-auto` (`nvproxy`, `nvproxy-allow-unsupported-driver`) and
  `runsc-gpu-pinned` (`nvproxy`, `nvproxy-driver-version = "620.51.03"`).
- `spike/cri_gpu.py --runs 3`: for each handler, one pod per job with the
  GPU attached as the CDI device `nvidia.com/gpu=all`, running
  `nvidia-smi` and then the vectorAdd sample from gVisor's GPU guide
  (`nvcr.io/nvidia/k8s/cuda-sample:vectoradd-cuda11.7.1-ubi8`).

### Raw results

| Handler | `nvidia-smi` | vectorAdd |
|---|---|---|
| runc | exit 0, 0.65–0.74 s | `Test PASSED`, 0.88–0.91 s |
| runsc-gpu-pinned | exit 0, 0.72–0.74 s | `Test PASSED`, 0.94–1.17 s |
| runsc-gpu-auto | `runp` fails after 60 s | same |

Same in all three runs. For `runsc-gpu-auto`, containerd logs `setting up
network: ... urpc method "containerManager.SetNetworkArgs" failed:
connection reset by peer: the sandbox exited before the container started`,
then times out tearing the pod down. Each failed pod stays `NotReady` with
its `containerd-shim-runsc-v1` running and no sandbox; `crictl rmp -f`
times out on all six.

### What we learned

- **A GPU job runs under gVisor on a driver nvproxy doesn't list**, if the
  driver's ioctls haven't changed from the pinned ABI where the job uses
  them. Two small programs say nothing about the rest: a bigger CUDA job,
  or a later driver, could hit a layout that changed.
- **gVisor's overhead on these jobs is small:** 0.05–0.3 s per job over
  `runc`, mostly the sandbox start.
- **A runsc GPU sandbox that dies at boot is expensive to fail on:** 60 s
  before the error, and a shim and pod record left behind that `crictl`
  can't remove.
- **Not checked:** the sandbox's own error for `runsc-gpu-auto` (expected,
  from the source: `unsupported Nvidia driver version: 620.70.06`; needs
  runsc debug logs), why the shims stop answering, and SELinux denials.

### What it changes

- GPU jobs on the desktop are possible in v1 if the runner pins nvproxy's
  driver ABI to the newest one gVisor knows, which needs a job-level
  sanity check, since a mismatch may only show up inside a job.
- The runner must decide the GPU handler's flags before starting a pod:
  compare the host driver with `runsc nvproxy list-supported-drivers`, and
  never let a sandbox discover the mismatch at boot.
- Cleanup: the six stuck shims need `sudo kill` and `crictl rmp`, or a
  reboot.

## 20. GPU inference (Bazzite)

**Result: works, at 14–29% fewer tokens/s.** Ollama under #19's pinned
handler runs both models entirely in VRAM and returns the same text as
under `runc`. Generation is slower, and more so for the smaller model.

### Setup (2026-11-23)

- The desktop as in #19, with the two GPU handlers. The desktop was in use
  during the run (KDE, Chrome and Battle.net held about 2 GiB of VRAM and
  34% GPU utilization), so absolute numbers are noisy; both handlers ran
  under the same load.
- `spike/cri_ollama.py --pull`, then `--runs 2 --requests 5`: one pod per
  handler per run, alternating which handler goes first, running
  `ollama/ollama:0.40.6` (the version gVisor's GPU tests use) with the GPU
  attached by CDI and the model store bind-mounted from
  `/var/tmp/allmyram-ollama`. For each model, every model is unloaded, then
  five requests with a fixed prompt, seed 42, temperature 0 and 256 output
  tokens. Timings are Ollama's own; `size_vram` comes from `/api/ps`, since
  Ollama falls back to the CPU when CUDA fails.
- The pod needed DNS servers set explicitly: containerd copies the host's
  `/etc/resolv.conf`, which on Bazzite names systemd-resolved's stub
  (127.0.0.53), unreachable from the pod. The script passes the host's
  upstream IPv4 resolvers, without Tailscale's.

### Raw results

Medians of requests 2–5 over both runs; cold load is request 1 of each run.

| Model | Handler | Generate tok/s (range) | Prompt tok/s | Cold load | In VRAM |
|---|---|---|---|---|---|
| llama3.2:3b | runc | 225.9 (219.3–233.0) | 8882 | 22.4, 22.4 s | 2442 MiB |
| llama3.2:3b | runsc-gpu-pinned | 161.0 (150.4–169.7) | 8116 | 24.6, 25.1 s | 2442 MiB |
| llama3.1:8b | runc | 121.5 (112.9–123.5) | 3963 | 2.6, 2.6 s | 5035 MiB |
| llama3.1:8b | runsc-gpu-pinned | 104.6 (95.4–110.9) | 3742 | 3.2, 3.2 s | 5035 MiB |

- Ollama ready: 3.3 s under `runc`, 4.9–5.0 s under gVisor.
- Ollama's log reports the same device under both: CUDA, compute 8.6,
  RTX 3080, `cuda_v13` libraries.
- Every response was identical for a given model, across both handlers.
- The first request in each pod took 38–42 s wall time under either
  handler, 22–25 s of it reported as load, though the 3B model loads
  later in 2.6 s. Something in a fresh pod's first CUDA use costs about
  20 s; the cause wasn't checked.

### What we learned

- **A real CUDA workload works under the pinned ABI**: cuBLAS, about
  5 GiB of allocations, thousands of kernel launches per request.
- **gVisor costs per token, not per byte:** −29% generation on the 3B model
  and −14% on the 8B, −5 to −9% on prompt processing. The smaller model
  launches more kernels per second, so a fixed cost per launch would hurt
  it more; that fits, but wasn't measured.
- **Cold start is about 20 s under both runtimes**, and gVisor adds only
  2–3 s to it. For short GPU jobs that first-use cost matters more than
  gVisor's.

### What it changes

- GPU inference jobs are practical on the desktop under gVisor, at a
  throughput cost worth stating to the job's owner.
- A pod's DNS on a systemd-resolved host must be set by the runner; the
  host's `resolv.conf` doesn't work inside the pod.
- Worth finding out before GPU jobs ship: what the first-use 20 s is, and
  whether a cache kept between jobs removes it.

## 21. Driver ABI diff

**Result: not run.** NVIDIA's open-gpu-kernel-modules has no 620.51.03
tag (its 620 tags on 2026-11-23: 620.70.06, 620.70.10, 620.73.04), so the
version nvproxy's newest ABI describes has no public source to diff
against. Where gVisor's 620.51.03 entry came from wasn't checked.
