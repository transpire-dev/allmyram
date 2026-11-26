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
  `0770` (this did not hold later; see the correction below).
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
  point. Jobs can write their workspace whatever uid they run as (wrong for
  gVisor; see the correction below).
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

### Correction (2026-11-24)

The claim above that a gVisor job running as uid 1000 wrote into a `0:0`
`0770` workspace on the share did not hold under Task 9a's probes, and what
was actually observed then is unknown. On a real Mac runner a job running
as `allmyram-job` (uid 994) failed to start: `failed to find initial working
directory "/workspace/meristem": permission denied`. The VM's kernel
enforces no permissions on the share, but gVisor checks mode bits itself
against the `0:0` it is shown, so a job that isn't uid 0 is refused a
`0770` directory there. Opening the modes doesn't help: with `/workspace`
at `0777`, a directory the job makes reads back `0:0` `0755` and the job
can't write into it.

So a running workspace can't live on the share. The warden in the VM copies
a run's staged workspace onto the VM's own disk
(`/var/lib/allmyram/warden/workspaces`), owned by the job's uid, and removes
it at Stop. Its unit gains `CAP_CHOWN`, `CAP_FOWNER` and `CAP_DAC_OVERRIDE`
in the VM only. The share keeps `staging/`, `logs/` and `pods/`; it has no
`workspaces/`.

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

## 22. An immutable VM OS under Lima

The Mac runner's VM is Debian 13 provisioned at first boot by `install.sh
--vm`, from an image that Lima's template fetches unpinned. Gavin
(2026-11-24): make the VM an image we build, a digest-pinned Fedora bootc
base plus our bits, read-only root, with `/var` on its own disk that the
runner can throw away after an unclean stop. This asks whether that works
under Lima. The stack inside (containerd, gVisor, SELinux enforcing, a
composefs root) is #15's, so the questions are Lima's side.

### Predictions

Written before running. Lima 2.3.0, `vmType: vz`, arm64, 4 CPUs, 8 GiB.
The image: `quay.io/fedora/fedora-bootc:45` by digest, plus cloud-init,
containerd, gVisor, `deploy/linux`'s units and egress files and the
`allmyram` binaries, built in a throwaway Fedora VM by osbuild's
`image-builder` as a raw disk. Lima boots that file only; `/var` is a
second Lima disk the image formats when blank.

| Question | Expected |
|---|---|
| 1. Boots under Lima vz: guest agent, warden socket forwarded, share mounted and writable, SELinux enforcing | yes, after one or two fixes: cloud-init's user home and the guest agent's install prefix on a fresh `/var`, and an SELinux label on the blank disk's root |
| 2. A gVisor job with forced egress (`spike/lima_egress_check.py`'s probe) | passes as in #18; the image's own `allmyram proxy` replaces the spike's proxy |
| 3. Blank `/var` disk: services come up; first-boot time | yes; first boot 15–25 s (mkfs, cloud-init's per-instance work, tmpfiles) |
| 4. Hard-kill mid-job, recreate the `/var` disk, boot | root intact (read-only, nothing written to it); the next job works after pulling its image again |
| 5a. Warm start until a gVisor pod has exited (#17: 5.8–7.1 s) | similar, 6–9 s |
| 5b. Start with a blank `/var` until the pod has exited (image pulled again) | 20–30 s |
| 5c. Fresh instance (create, then start) until the pod has exited | 25–40 s (Lima copies the raw image, then 5b) |
| 5d. Idle footprint at 8 GiB (#18: about 700 MB) | about the same, 650–750 MB |
| 5e. Image size | raw about 10 GiB apparent, 2–3 GiB used; zstd about 1 GiB |
| 6a. Build time | 5–10 min the first time (base pull, dnf, image-builder), 2–4 min cached |
| 6b. Reproducible from the pinned base | no: `dnf install` takes the day's packages, so the same Containerfile gives a different image later; byte-identical even on the same day is unlikely |

### Setup (2026-11-24)

- The MacBook and Lima 2.3.0 as in #17. Every VM in its own scratch
  `LIMA_HOME` under `/private/tmp/claude-501/` (`v22b` for the build VM,
  `v22` for the spike VM); nothing in `~/.lima` or the runner's state.
- **Base:** `quay.io/fedora/fedora-bootc:45`, pinned by its manifest list
  `sha256:d440aea898005f376bbf0bbe06c216abdba68dcdb6dfa5cb0fa246cd03fa8d8a`
  (linux/arm64 manifest
  `sha256:44a2bbcd559f277e7580e25c2b056b5406d3ed6d9f265d5044b30b9286d38251`),
  the `45` tag on 2026-11-24. Kernel 7.3.4-300.fc45, systemd 262.1,
  bootc 1.17.1, ostree 2026.4; composefs root, read-only sysroot.
- **Image** (`spike/vmimage/Containerfile`): dnf adds cloud-init 26.2,
  containerd 2.4.2, containernetworking-plugins 1.10.0, cri-tools 1.29.0
  and rsync (openssh-server and nftables are in the base). gVisor
  release-20261116.0 aarch64 (install.sh's sha512) and the `allmyram`
  binaries (linux/arm64, `-trimpath`) go to `/usr/local/bin`, which in this
  base is a plain directory of the read-only `/usr`, not Bazzite's link to
  `/var/usrlocal`. Users from `sysusers.d` with fixed ids
  (allmyram-warden 880, allmyram-proxy 881, allmyram-job 882, group
  allmyram-share 883), so `warden.json` (allowed_uid 0, runner 882) and
  containerd's config (socket gid 880) are baked in whole. containerd's
  config is `containerd-cri-1.7.toml` in config version 3 with Fedora's
  `/usr/libexec/cni`. `deploy/linux`'s units, `egress.nft` and CNI
  conflist unchanged, plus install.sh's warden drop-in and `@SHARE@`.
  tmpfiles.d makes `/var/lib/allmyram` and the warden's directories and
  removes stale CNI results at every boot. `bootc container lint` passes.
- **Build** (`spike/vmimage/build.sh`): a Fedora 45 Lima VM
  (`spike/vmimage/build-vm.yaml`, 4 CPUs, 8 GiB) with podman 6.1.3 and
  image-builder 89.0.0 (osbuild 193), `sudo podman build`, then
  `sudo image-builder build raw --bootc-ref localhost/allmyram-vm:latest
  --bootc-default-fs xfs` (the base names no default filesystem), zstd -10,
  copied out over virtiofs and unpacked on the Mac.
- **Lima** (`spike/lima_bootc.yaml`): `images:` the local raw only, no
  `base:`; 4 CPUs, 8 GiB, `disk: 20GiB`; the share, socket forward and
  ports rule of `internal/limavm/template.yaml`; `additionalDisks:
  [{name: x22-var, format: false, mount: false}]`, a 20 GiB raw disk from
  `limactl disk create`.
- **Scripts:** `spike/lima_bootc_var.py` (`check`, `warm`, `blank-var`,
  `fresh`, `kill`; its job is a real warden run through the forwarded
  socket on the Mac: a workspace staged on the share, alpine 3.20 in gVisor
  as allmyram-job, the CRI log read on the Mac);
  `spike/lima_egress_check.py --image` (#18's probe, against the image's
  own egress units and the real `allmyram proxy`);
  `spike/lima_start_stop.py --instance x22` (#17's method, now picking the
  instance's own `Virtualization.framework` process when several VMs run).

### Raw results

**What it took to boot.** The first image booted and SSH worked, but Lima
reported DEGRADED: four fixes, each now in the image or template.

| Problem | Evidence | Fix |
|---|---|---|
| Guest agent not installed | `install: cannot create regular file '/usr/local/bin/lima-guestagent': Read-only file system` | `guestInstallPrefix: /var/usrlocal` |
| Lima's boot script installs rsync | `dnf install ... rsync`: `this bootc system is configured to be read-only` | rsync in the image |
| `/var` stayed on the root disk | the image's `/etc/fstab` was gone: bootc's install writes its own (`/boot` only), and ostree-system-generator then bind-mounts the deployment's `var` | a `var.mount` unit in `/etc/systemd/system` (outranks the generator's) on `/dev/vdb`, after a oneshot running `systemd-makefs xfs /dev/vdb`, which formats only a disk with no filesystem |
| Guest agent dead after a new `/var` | Lima's unit in `/etc` survives, its binary on `/var` doesn't: it fails at boot, hits `start-limit-hit`, and the boot script's `systemctl start` is refused | drop-in `ConditionPathExists=/var/usrlocal/bin/lima-guestagent`: skipped at boot, started by the boot script |

A blank filesystem's root has no SELinux label; the mount's
`rootcontext=system_u:object_r:var_t:s0` gives it `var_t`. vz attaches the
root disk at PCI slot 6 (`vda`), the additional disk at 7 (`vdb`), cidata at
8 (`vdc`); the disks carry no serial. Lima's boot script runs `growpart` and
`fsck` on `/dev/vdb1` of an unformatted disk (`format: false`); with the
filesystem on the whole disk there is no `vdb1` and it touches nothing.

**1. Boot, share, socket, SELinux** (`lima_bootc_var.py check`):

- SELinux `Enforcing`. `/` is `composefs` `ro`; `touch /usr/bin/x`:
  read-only file system. `/var` is `/dev/vdb` xfs. `bootc status`: booted
  `localhost/allmyram-vm:latest`.
- Lima mounts the share with `context=system_u:object_r:nfs_t:s0` (its
  boot script adds that under SELinux). VM root wrote a file there; the Mac
  read it.
- The warden socket on the Mac: `0600`, the Mac user's. A warden job
  through it: exit 0, `Completed`; the job read the Mac's file from its
  workspace and ran as uid 882 inside gVisor; its CRI log on the share was
  read on the Mac.
- `containerd`, `allmyram-egress`, `allmyram-warden`, `allmyram-proxy`
  active. AVC denials in a normal boot: 0 (no auditd in the image; counted
  in the journal).
- `allmyram-proxy` fails once at every boot and starts 5 s later on
  `Restart=`: `Failed to set up mount namespacing: /run/containerd: No such
  file or directory` (its `InaccessiblePaths=/run/containerd` before
  containerd has made it; the unit has no ordering against containerd).

**2. Forced egress** (`lima_egress_check.py --image`): as #18.

| Probe from a gVisor pod | Outcome |
|---|---|
| `https://example.com` through `10.78.0.1:3128` | 200; the real proxy logged `"decision":"allow","rule":"public"` |
| Direct TCP 1.1.1.1:443, `[2606:4700:4700::1111]:443` | network unreachable |
| Direct TCP to the canary at the gateway (192.168.5.2), the VM (192.168.5.15), the Mac's two LAN and its tailnet addresses, the VM's sshd | network unreachable |
| Direct TCP `10.78.0.1:22` and `:53` | timed out; nft's `iifname "allmyram-e0" drop` counted 44 packets |
| Canary connections on the Mac | none |

**3. Blank `/var`.** Every fresh and blank-`/var` boot came up with all
four units active and the job passing. `systemd-makefs` took 13 ms; the
guest reached `cloud-final` 2.7 s into userspace; `systemd-analyze`:
kernel 0.2 s, initrd 1.4 s, userspace 2.8–8.1 s (the 8.1 s includes the
proxy's 5 s restart). cloud-init treats a blank `/var` as a new instance
(its state is in `/var/lib/cloud`) and rewrites the user's home and keys.

**4. Hard kill, new `/var`** (`lima_bootc_var.py kill`: a warden job
`sleep 600` running, `kill -9` of the VM's process, `limactl stop
--force`, `limactl disk unlock` (nothing to unlock: the stop had), `disk
delete`, `disk create`, `limactl start`):

| Kill | Next boot |
|---|---|
| 60 s after the VM's start | fine: same image digest, same machine-id, `ostree fsck` "84 commits ... no errors", the old `/var` marker gone, next job exit 0, the killed run `unknown` to the warden; warden reachable 8.9 s after `limactl start` |
| ~13 s and ~20 s after the start (two runs) | **no SSH**: Lima's `SSH connection` step got `Permission denied (publickey)` until it gave up; Lima never became ready |

The second case, from the failed boot's journal: cloud-init's `passwd -l
<user>` failed (`/etc/passwd.lock: Permission denied`; AVC `denied { write }
... comm="passwd" name="passwd.lock" ... tcontext=...:etc_t`), so
`users_groups` failed and neither the home directory nor the SSH key was
written. A `passwd.lock` survived the crash on the root disk, labelled
`etc_t` instead of passwd's own type. Every boot writes `/etc` (cloud-init
rewrites `/etc/shadow`; Lima's boot scripts write units and config), and an
`/etc` file written a second before the kill came back empty or missing.
xfs had not yet written that back. Restarting once more (same new `/var`)
booted fine, and the stale lock was gone.

**5. Times and footprint.**

| Case | `limactl start` (s) | start → warden job exited (s) |
|---|---|---|
| Warm (5) | 8.35–9.87 | 8.61–10.12 |
| Blank `/var` (3; prepare: stop + disk recreate 1.7 s) | 8.56–8.70 | 12.43–12.86 (alpine pulled again) |
| Fresh instance (3; `limactl create` 0.34–0.38 s) | 12.49–12.96 | 16.50–16.88 |

#17's method (`lima_start_stop.py --instance x22`, a `crictl` gVisor pod):
stop 1.55–1.59 s, start 8.65–9.04 s, start → pod exited 9.66–10.06 s
(#17's Debian: 4.58–6.77 and 5.76–9.87). The guest is up in ~4.3 s; GRUB
waits `timeout=1` in this image. The rest of the gap to Debian was not
traced.

| VM running (8 GiB) | Host footprint |
|---|---|
| Idle, 30 / 60 / 90 s after a start | 1314 / 1314 / 1314 MB |
| Idle after #17's cycles | 1440 MB |
| During a job holding 2 GiB, and 60 s after | 3506 / 3506 MB |
| Stock Fedora 45 cloud image (Lima's `_images/fedora-45`, no containerd), 30 / 60 s after a start | 1053 / 1053 MB |

The guest itself reported 464 MiB used and 383 MiB cache. The uv image
pulled in 4.29 s fresh, 0.50 s cached.

Image: raw 10 GiB apparent (image-builder's default), 2.8 GiB allocated in
the build VM; zstd -10 1,258,592,401 bytes. On the Mac, `zstd -d --sparse`
left 7.0 GiB allocated, and Lima's clone of it into the instance shows the
same. Partitions: EFI 501 MiB, `/boot` 1 GiB xfs, root xfs. bootc's
`bootc-generic-growpart.service` grew the root to fill `disk: 20GiB`
(19 GiB, 3.0 GiB used); cloud-init's own resizefs gives up on composefs
(`Device '/dev/composefs' did not exist`), harmlessly.

**6. Build.**

| Build | Total | Build VM | `podman build` | image-builder | zstd, copy out, unpack |
|---|---|---|---|---|---|
| First (build VM already up, base not pulled) | 555 s | — | 391 s | ~100 s | ~34 s |
| Cached, after a Containerfile change near the end | 386 s | — | 276 s | 77 s | 30 s |
| Cold: new build VM, `--no-cache` | 840 s | 32 s | 670 s | 105 s | 31 s |

Creating and provisioning the build VM by hand earlier: 20.5 s create
(Fedora cloud image download) and 37.7 s start with `dnf install podman
image-builder zstd`. Most of `podman build` is podman committing each
layer of a 2.7 GB image and the final `bootc container lint`. A cached
build still rebuilt from `COPY allmyram ...` on: Go embeds the VCS
revision, so every commit changes the binaries.

Same day, same Containerfile, cached build vs cold `--no-cache` build: the
same 567 packages (`rpms.txt` identical), different image IDs
(`c5e7cd26…` vs `d155a233…`), different raw images (sha256 `d77073d6…` vs
`3d00b46d…`).

### What we learned

- **The gate passes: Fedora bootc boots under Lima vz arm64 with
  everything Plan 2's VM needs**, SELinux enforcing, no denials in a normal
  boot. Four small fixes, all predictable once seen: the guest agent's
  install prefix, rsync, `/var` as a mount unit rather than an fstab line,
  and a condition on Lima's guest agent unit.
- **Forced egress holds unchanged**, with the real proxy and the units from
  `deploy/linux`. Nothing about gVisor, containerd 2.4 or the CNI network
  needed changing beyond #15's config layout.
- **A blank `/var` works and costs nothing at boot**: mkfs takes 13 ms,
  tmpfiles and cloud-init rebuild the rest; the only cost is pulling images
  again.
- **The root is not only the read-only image.** `/usr` is immutable and
  survived every kill (`ostree fsck` clean), but `/etc` lives on the root
  disk and is written at every boot, by cloud-init and by Lima. A hard kill
  within ~20 s of a start left a stale, mislabelled `/etc/passwd.lock`; the
  next boot couldn't set up the Lima user, so Lima never got SSH. Two kills
  out of two at 13–20 s did this; one at 60 s was fine. Throwing away
  `/var` alone does not undo it.
- **A fresh instance is cheap**: `limactl create` from the local raw is
  0.35 s (Lima clones the file), and start to a finished job is 16.5–16.9 s,
  against 12.4–12.9 s for a blank `/var` on the old root.
- **Slower and bigger than Debian.** Warm start 8.4–9.9 s against #17's
  4.6–6.8 s; idle footprint 1314 MB against #18's 700 MB. Most of the
  memory is Fedora's: a stock Fedora 45 cloud VM idles at 1053 MB. GRUB's
  `timeout=1` accounts for at most 1 s of the start; the rest was not
  traced.
- **The build is repeatable, not reproducible.** The pinned base fixes
  what we start from, but `dnf` takes the day's packages; the same day gave
  the same package set and different bytes. 14 min cold, 6.5 min cached.
- The image is 1.26 GB compressed (zstd -10), 10 GiB apparent.

### What it changes

- **An unclean stop recreates the whole instance** (delete, then create
  from the cached raw), not just the `/var` disk: it costs ~4 s more and
  also resets `/etc`. With that, a separate `/var` disk buys nothing the
  runner uses, so Tasks 11+ can drop `additionalDisks`, `var.mount` and the
  guest agent condition, and keep `/var` on the root disk. (If a separate
  disk comes back for another reason, `/etc` needs its own answer, such as
  ostree's transient `/etc`, untried here.)
- Tasks 11+ build from this Containerfile: `/usr/local/bin` for binaries,
  units unchanged, users from `sysusers.d` with fixed ids, `warden.json`
  baked in (only `registries` is per-VM), `guestInstallPrefix:
  /var/usrlocal`, rsync. The Mac runner must create `staging/`, `logs/` and
  `pods/` in the share itself; `install.sh --vm` did that in the VM.
- `deploy/linux/allmyram-proxy.service` should order itself after
  containerd (`After=containerd.service`): its `InaccessiblePaths=/run/containerd`
  fails the first start at every boot of the image. Debian's VM has the same
  unit; whether it hits this at boot there was not checked.
- containerd 2.4 warns that config version 3 is migrated (its default is
  version 4); the version 3 layout works.
- Publishing: 1.26 GB per image. Each build differs in bytes, so the
  runner pins the sha512 of the published file, not of a rebuild.
- Gavin to weigh before Tasks 11+: about 600 MB more memory per running VM
  and ~3 s more per start than Debian, the trade for a pinned, read-only OS.
  The plan's fallback (a baked Debian raw, reset by recreating the
  instance) should keep #17's numbers (not measured here), and this
  experiment's recreate-the-instance answer fits it equally.

## 23. The smallest VM image

#22's image (`fedora-bootc:45` standard, 567 packages with sssd,
NetworkManager, podman, rpm-ostree and dnf5) idles at 1314 MB against
Debian's 700 MB. Gavin (2026-11-24): build up from what the VM must hold
instead of trimming a distribution. The base keeps systemd and glibc, so
`deploy/linux`'s units carry over (Alpine is out). After #22, an unclean
stop recreates the whole instance from the cached raw, so the separate
`/var` disk goes.

### What Fedora's bootc tooling offers

Read from the pinned base itself
(`quay.io/fedora/fedora-bootc@sha256:d440aea8…`) and from
`bootc-base-imagectl`'s source and documentation
(gitlab.com/fedora/bootc/base-images, `bootc-base-imagectl.md`):

- The standard image carries `/usr/libexec/bootc-base-imagectl`, whose
  `build-rootfs --manifest=NAME [--install PKG]... [--exclude PKG]...
  [--no-docs] SOURCE_ROOT TARGET` composes a root filesystem with
  rpm-ostree from the manifests in
  `/usr/share/doc/bootc-base-imagectl/manifests`. Its documented use is a
  builder stage, then `FROM scratch` and `COPY --from=builder
  /target-rootfs/ /`, plus `LABEL containers.bootc 1` and `CMD
  ["/sbin/init"]`.
- `bootc-base-imagectl list` in this base: `minimal` ("Effectively just
  bootc, systemd, kernel, and dnf as a starting point"), `standard` (#22's
  base), `iot`, `fedora-eln`, and a hidden `minimal-plus` (minimal plus
  podman, NetworkManager, openssh, sudo, rpm-ostree, linux-firmware, fwupd
  and others).
- `minimal` is: kernel, systemd, systemd-pam, dbus, bootc, ostree,
  nss-altfiles, bootupd with grub2-efi-aa64, shim and efibootmgr,
  xfsprogs, e2fsprogs, dosfstools, coreutils, dnf, selinux-policy-targeted,
  container-selinux, tpm2-tools, and from Fedora's own include
  fedora-repos-archive, systemd-resolved and kmscon; weak dependencies off;
  composefs root, read-only sysroot; a generic initramfs (`hostonly=no`).

### What Lima 2.3.0's boot requires

Read from Lima's v2.3.0 source (`pkg/cidata/cidata.TEMPLATE.d/`,
`pkg/hostagent/requirements.go`, `pkg/driver/vz/vz_driver_darwin.go`):

- **The host waits for three things over SSH**, as the instance's user with
  Lima's key: an SSH connection, `/run/lima-ssh-ready` holding this boot's
  instance ID, and `/run/lima-boot-done` holding it. The first is sshd; the
  other two are written by Lima's boot scripts (`07-etc-environment.sh` and
  `boot.sh`). The host pins whatever host key the guest shows on its first
  boot.
- **Something must read the cidata disk.** It is an ISO labelled `cidata`
  holding cloud-init NoCloud data: `user-data` (the user with its uid,
  home, shell, `NOPASSWD:ALL` sudo, locked password and SSH keys; an fstab
  line per virtiofs mount; a per-boot script at
  `/var/lib/cloud/scripts/per-boot/00-lima.boot.sh` that mounts the disk
  and runs its `boot.sh`; a `ssh_deletekeys: false` drop-in),
  `network-config` (DHCP on the NIC matched by MAC, DNS 192.168.5.3 under
  vz), `meta-data` (instance ID, hostname). Lima ships no other reader for
  Linux guests (its `noCloudInit` path is WSL2's). cloud-init is the reader
  Lima is written for; a few lines of shell reading the same files would
  also do, at the price of tracking Lima's `user-data` by hand.
- **`boot.sh` runs every script in `boot.Linux/`.** For this template
  (`vz`, virtiofs, no containerd, no additional disks, no provisioning,
  passwordless sudo) they need: `modprobe` (kmod), `sed`, `grep`, `awk`,
  `find`, `mount`, `sha256sum`, `install`, `sysctl` (procps-ng),
  `systemctl` and `loginctl` with `systemd-logind` running (it enables
  linger for the Lima user), `usermod` (shadow-utils) when the user's uid
  is under 1000, `semodule` only under SELinux when present, and `sudo` (the
  guest agent is installed with `sudo lima-guestagent install-systemd`).
  `30-install-packages.sh` installs rsync and tar through dnf when they are
  missing, and does nothing when no package manager it knows is present.
  `09-host-dns-setup.sh` needs iptables only when the host resolver has a
  local port, which vz never sets (DNS is the gateway's 192.168.5.3).
- **The guest agent** (Lima's `lima-guestagent`, installed from cidata
  under `guestInstallPrefix` at every boot, run by systemd as root) carries
  the warden socket's forward to the Mac.
- **`limactl stop`** asks the VM to stop through Virtualization.framework
  and waits; it falls back to `shutdown -h now` over SSH only when the
  request cannot be made. The guest must act on that request
  (systemd-logind's power key handling).

### The must-have list

Each package or unit, and why the VM holds it. Anything else must justify
itself; dependencies come with what needs them.

| Package or unit | Why |
|---|---|
| kernel, systemd (with udev, journald, logind), dbus, glibc, bash, coreutils | kernel and init; logind for Lima's linger and the stop request; dbus for systemctl and logind |
| bootc, ostree, bootupd, grub2-efi-aa64, shim, nss-altfiles | the bootc image itself: `image-builder` installs it with `bootc install`, the boot loader and the composefs root come from these |
| selinux-policy-targeted, container-selinux | SELinux enforcing, #15's and #22's stance; container-selinux labels containerd's and the pods' files |
| cloud-init | reads Lima's cidata: the user and its SSH key, the share's fstab line, the per-boot hook that runs Lima's `boot.sh` |
| systemd-networkd, systemd-resolved | DHCP on Lima's NIC and DNS (in place of NetworkManager); cloud-init renders `network-config` to networkd |
| openssh-server | Lima's only way in |
| sudo | Lima's boot script installs the guest agent through `sudo`; cloud-init writes the user's `NOPASSWD` rule; `limactl shell <vm> sudo` |
| shadow-utils, procps-ng, util-linux, kmod, sed, grep, gawk, findutils | what cloud-init and Lima's boot scripts call (above) |
| containerd, containernetworking-plugins (`bridge`, `host-local`, `loopback`) | the CRI runtime and the jobs' network (`05-allmyram-egress.conflist`) |
| runsc, containerd-shim-runsc-v1 (gVisor, from the pinned tarball) | every job runs in gVisor |
| `allmyram-warden`, `allmyram` (proxy) | the warden and the egress proxy |
| nftables, iproute | `allmyram-egress.service`: the bridge (`ip`) and `egress.nft` |
| `allmyram.slice`, `allmyram-egress`, `allmyram-warden`, `allmyram-proxy` units, `warden-vm.conf`, `warden.json`, sysusers and tmpfiles | `deploy/linux` as #22 baked it, with the proxy ordered after containerd |
| ca-certificates | containerd pulls images over TLS |
| Lima's guest agent (from cidata, under `/var/usrlocal`) | the warden socket's forward |

Off the list, compared with #22: NetworkManager, sssd, podman, skopeo,
crun, criu, rpm-ostree, dnf5, cri-tools, rsync, linux-firmware, fwupd,
polkit, lvm2, cryptsetup, zram-generator, `var.mount` and its formatter,
the guest agent drop-in, and the second disk. `minimal` keeps dnf,
tpm2-tools and kmscon; whether `--exclude` can drop them is part of the
build.

### Predictions

Written before running. Lima 2.3.0, `vmType: vz`, arm64, 4 CPUs, 8 GiB,
footprint from `footprint <pid>` of the instance's
`Virtualization.framework` process, as #17, #18 and #22.

| Question | Expected |
|---|---|
| 1a. Floor: `minimal` as Fedora ships it, no Lima reader (the VM boots, Lima never gets SSH), idle | 250–350 MB (8 GiB's page structures ~128 MB, the kernel, a generic initramfs unpacked then freed, systemd) |
| 1b. Stock Debian 13 Lima image, idle | 450–550 MB |
| 1c. Stock Fedora 45 Lima image, idle (#22: 1053 MB) | 1000–1100 MB |
| 2. Where #22's 1314 MB goes | the guest's own count (#22: 464 MiB used, 383 MiB cache) leaves ~450 MB the guest touched and freed (boot, initramfs, dnf and cloud-init's Python) plus the page structures; of the units, containerd, NetworkManager, sssd and the guest agent are the largest at 20–60 MB each |
| 3. Smallest image: checks 1, 2 and 4 of #22 (boot with SELinux enforcing, a gVisor job with forced egress, hard kill mid-job then recreate the instance from the cached raw and the next job works) | passes after one to three small fixes (cloud-init's network rendering without NetworkManager; a tool Lima's boot scripts call that `minimal` lacks) |
| 4a. Its idle footprint | 450–600 MB |
| 4b. Warm start (`limactl start`), and start → warden job exited (#22: 8.4–9.9 s, 8.6–10.1 s) | 6–8 s, 6.5–8.5 s |
| 4c. Fresh instance (create, start) → warden job exited (#22: 16.5–16.9 s) | 12–15 s |
| 4d. Packages (#22: 567) | 230–290 |
| 4e. Image: raw allocated, zstd -10 (#22: 2.8 GiB in the build VM, 1.26 GB) | 1.5–2 GiB, 550–750 MB |
| 5. Proxy with `After=containerd.service` | no failed first start at any boot |

### Setup (2026-11-24)

- The MacBook (32 GB) and Lima 2.3.0 as in #22. VMs in scratch
  `LIMA_HOME`s (`/private/tmp/claude-501/v23b` for the build VM,
  `/private/tmp/claude-501/v23` for the rest); one VM running at a time
  while measuring.
- **Images**, all from `spike/vmimage-min/Containerfile` on the same
  pinned base as #22, built by `spike/vmimage/build.sh --image-dir
  spike/vmimage-min` (which gained `--image-dir`, `--target`, and per-image
  `podman-build.args` and `image-builder.args`):
  - **floor**: `--target floor`, `bootc-base-imagectl build-rootfs
    --manifest=minimal` exactly as Fedora composes it. No sshd and no
    cidata reader, so Lima never reaches it; it boots and idles.
  - **B**: `allmyram-manifest.yaml` (minimal less dnf and kmscon, plus rpm,
    which the compose needs) with the must-have list added by
    `--install`, then #22's users, gVisor, binaries, config and units, the
    proxy ordered after containerd, networkd enabled, bootupd's
    `bootloader-update.service` disabled.
  - **C** (the result): B plus an initramfs for this VM only
    (`dracut-lima.conf`), Lima's SELinux module installed at build
    (`lima-sshd-session.cil`), and `systemd-networkd-wait-online` disabled.
- **Lima**: `spike/lima_vmimage_min.yaml`, #22's template without the
  second disk: 4 CPUs, 8 GiB, `disk: 20GiB`, `guestInstallPrefix:
  /var/usrlocal`, the share, the socket forward, the ports rule. Stock
  images: `spike/lima_stock.yaml` (`template:_images/debian-13` or
  `fedora-45`, Lima's containerd off, no mounts). #22's image rerun from
  its raw in `/private/tmp/claude-501/v22out` with `spike/lima_bootc.yaml`.
- **Scripts:** `spike/lima_footprint.py idle` reads `footprint` of the
  instance's `Virtualization.framework` process 30, 60 and 90 s after
  `limactl start` returns (for the floor, after the VM process appears),
  after a stop and start unless said otherwise; `inside` lists
  `/proc/meminfo` and each cgroup's memory. `spike/lima_vm_reset.py`
  (`check`, `warm`, `fresh`, `kill`) is `lima_bootc_var.py` without the
  `/var` disk: an unclean stop is answered by `limactl delete` and
  `limactl create` from the cached raw. `spike/lima_egress_check.py
  --image --tools-dir` runs #18's probe with crictl 1.29.0 (cri-tools'
  release tarball, sha256 checked) from the share, since the image has
  no crictl.

### Raw results

**What it took** (each now in the Containerfile or the build files):

| Problem | Evidence | Fix |
|---|---|---|
| `build-rootfs` can't run in a plain `podman build` | `bwrap: Creating new namespace failed: Operation not permitted` | `--cap-add=all --security-opt=label=type:container_runtime_t --device=/dev/fuse` |
| image-builder runs osbuild inside the image, which has no Python | `bwrap: execvp /run/osbuild/runner/org.osbuild.linux: No such file or directory` | `--bootc-build-ref` the pinned base (by a local tag: given the digest, image-builder looks for the arm64 manifest's digest and doesn't find it) |
| no `tar` in the image | `tar: command not found` | gVisor unpacked in a builder stage |
| no network, so no SSH | Lima waited on `192.168.5.15:22`; Fedora's presets leave `systemd-networkd` disabled | enable it |
| dnf in the image | Lima's `30-install-packages.sh` runs `dnf install tar rsync` whenever dnf exists; it fails on the read-only root, and Lima's boot script and `cloud-init-main` fail with it | a manifest without dnf (`--exclude dnf5` fails: minimal names `/usr/bin/dnf`) |
| `bootloader-update.service` fails at every boot | `bootupctl: Parsing "/sysroot/.bootc-aleph.json": invalid type: null`: bootc writes a null timestamp for an image with no `org.opencontainers.image.created` label | disabled; the VM is never updated in place |

**Packages** (`rpm -qa` from the image's database): floor 239; C 271 (#22:
567). C over the floor: cloud-init and 26 Python packages, openssh-server,
sudo, systemd-networkd, containerd, runc, containernetworking-plugins,
nftables, iproute, shadow-utils and their libraries; the floor's dnf5 and
its 9 libraries, fedora-repos-archive, kmscon and its 3 libraries are gone.

**1. Boot, share, socket, SELinux** (image C, `lima_vm_reset.py check`,
fresh instance): SELinux enforcing; `/` composefs read-only, `touch
/usr/bin/x` refused; `/var` is the deployment's `var` on the root disk;
the share mounted `context=nfs_t`, written by VM root and read on the Mac;
the socket `0600` on the Mac; a warden job exit 0, `Completed`, uid 882 in
gVisor, its CRI log read on the Mac; containerd, egress, warden, proxy,
cloud-final and the guest agent active; no failed units; AVC denials 0.
Lima reached SSH through vsock (systemd's `sshd-vsock.socket`, from
systemd-ssh-generator): "Detected SSH server is listening on the vsock
port".

**2. Forced egress** (`lima_egress_check.py --image`): as #18 and #22.
`https://example.com` through the proxy 200 (the real proxy logged
`"decision":"allow","rule":"public"`); 1.1.1.1:443 and IPv6 network
unreachable; the canary at the gateway, the VM and the Mac's three
addresses, and the VM's sshd network unreachable; `10.78.0.1:22` and `:53`
timed out (`iifname "allmyram-e0" drop` counted 25 packets); the canary saw
nothing.

**4. Hard kill, recreate the instance** (`lima_vm_reset.py kill`: a warden
job `sleep 600` running, `kill -9` of the VM's process, `limactl delete
--force`, `limactl create` from the cached raw, `limactl start`). Twice:
once ~70 s into the VM's life, once 15 s after a start (where #22's
`/etc` broke). Both: recreate 0.30–0.31 s, warden reachable 7.8–8.8 s
after `limactl start`, same image digest, a new machine-id, the next job
exit 0, the killed run `unknown` to the warden.

**5. The proxy after containerd.** No failed start in any boot of C (a
fresh boot and two warm boots checked in the journal): the proxy's main
process started ~1 ms after containerd became active.

**Times** (image C):

| Case | `limactl start` (s) | start → warden job exited (s) |
|---|---|---|
| Warm (4) | 7.73–7.79 | 7.98–8.06 |
| Fresh instance (4; `limactl create` 0.26–0.34 s; alpine pulled each time) | 7.82–9.92 | 11.78–14.13 |

In the guest (`systemd-analyze`, warm): kernel 0.09–0.12 s, initrd
1.36–1.56 s, userspace 3.3–3.9 s. Image B's fresh start took 14.3 s with
9.7 s of userspace: Lima's boot script rebuilt the SELinux policy to add
its module (~4 s) and `systemd-networkd-wait-online` took 1.7 s.

**Idle footprint at 8 GiB** (MB, `footprint`; warm boots unless said):

| VM | 30 / 60 / 90 s |
|---|---|
| Floor: `minimal` as Fedora ships it, first boot | 927 / 927 / 927 |
| Floor, warm (two boots) | 806 / 806, and 831 (plateau of a sampled boot) |
| Stock Debian 13 (Lima's image, no containerd) | 664 / 666 / 665 |
| Stock Fedora 45 (Lima's image, no containerd) | 1097 / 1097 / 1097 |
| #22's image, this method (two boots) | 1364 / 1364 / 1364, 1350 / 1350 |
| B (two boots) | 1150 / 1150 / 1150, 1170 / 1170 / 1170 |
| C (three boots) | 1102 / 1101 / 1101, 1095 / 1095 / 1095, 1067 / 1067 / 1067 |
| C, a fresh instance's first boot | 1198 / 1198 / 1198 |

**Where the memory goes** (`lima_footprint.py inside`, warm, idle, no job
yet; MiB unless said):

| | Debian 13 stock | #22 | C |
|---|---|---|---|
| Outside the guest's MemTotal (kernel, page structures, reserved) | 252 | 287 | 287 |
| Guest used (MemTotal − MemFree) | 311 | 686 | 573 |
| of which page cache | 133 | 355 | 312 |
| of which anonymous | 49 | 167 | 115 |
| of which slab | 42 | 90 | 82 |
| Host footprint (MB) | 665 | 1350–1364 | 1067–1102 |
| Footprint the guest can't see (≈ footprint − the two above) | ~100 | ~380 | ~225 |
| Initramfs (compressed, as freed at boot) | 17.6 MB | 95.5 MB | 18.2 MB |

C's cgroups: containerd 100 (71 of it file pages: its 37 MB binary and its
data), systemd itself 110 (75 file), the proxy 31 (28: its 30 MB binary),
the guest agent 30, udevd 23, the user session 16, the warden 14, journald
12, logind 9, sshd 10; the rest of `system.slice`'s 220 file pages (~70)
belongs to units that have exited: cloud-init's Python and Lima's boot
scripts. `cloud-init-main` (which runs every stage in cloud-init 26) peaks
at 143–170 MB per boot; on a fresh instance of B, where Lima's boot script
rebuilt the SELinux policy inside it, at 390 MB. #22 has the same core plus
NetworkManager 16, udisks2 23, polkit 10, chronyd 9, kmscon 8, irqbalance,
gssproxy and avahi.

**The host keeps what the guest touched.** vz's balloon (Lima attaches
`VZVirtioTraditionalMemoryBalloonDevice`) offers feature bits 0 and 2 only
(`/sys/bus/virtio/devices/virtio7/features`), no free page reporting. In C,
`echo 3 > drop_caches` freed ~360 MiB in the guest and the footprint stayed
at 1124 MB. So boot-time work counts in full: the footprint of a floor
boot, sampled every 0.5 s, was 144 MB before the kernel (firmware, GRUB),
572 MB half a second into the kernel (page structures for 8 GiB, the 61 MB
generic initramfs unpacked to 110 MB with 1894 modules), then 831 MB once
userspace settled. Freed pages count until the guest reuses them.

**Image** (C): raw 10 GiB apparent, 1.63 GiB allocated in the build VM,
zstd -10 614,875,471 bytes (B 637,110,025; floor 469,750,846; #22
1,258,592,401). `zstd -d --sparse` on the Mac left 4.46 GiB allocated.
Partitions as #22. Build with the base and layers cached: 230 s
(`podman build` 73 s, image-builder 115 s, unpack 31 s); no cold build
was timed.

**Other findings.** gVisor (the pinned release-20261116.0 and master)
supports host pages of 4K and 64K only (`hostarch.IsSupportedPageSize`), so
Fedora's 16K-page kernel, which would match the Mac's 16K pages, can't run
the jobs. Regenerating the initramfs in the Containerfile logs
`dracut-install: ERROR: installing '/root'` (in this base `/root` links to
`/var/roothome`); the image boots regardless. One start of the build VM
hung after SSH was found on vsock and needed `limactl stop --force`; the
next start was fine.

### What we learned

- **The smallest image passes the gate's checks**: boot with SELinux
  enforcing, forced egress unchanged, a hard kill answered by recreating the
  instance. Six small fixes, all in the build or one unit each.
- **Fedora's floor is above Debian's whole VM.** `minimal`, kernel and
  systemd only, idles at 806–927 MB; stock Debian 13 idles at 665 and #18's
  Debian with containerd and gVisor at 700. Fedora's boot (a generic 110 MB
  initramfs, 35 MiB more outside MemTotal than Debian's cloud kernel) costs
  ~150–250 MB before anything of ours runs.
- **C idles at 1067–1102 MB**, 250–300 MB under #22 (1350–1364 by this
  method) and ~150–300 MB over the floor. Above the floor: containerd 100,
  the proxy 31, the guest agent 30, the warden 14, sshd and the session 25,
  and cloud-init (a 143–170 MB peak each boot, ~70 MB of Python left in the
  cache). C's changes over B (mostly the VM's own initramfs, 61 → 18 MB
  compressed) saved 50–100 MB warm; baking Lima's SELinux module cut a
  fresh instance's start by ~4 s and cloud-init's peak from 390 to 170 MB.
- **What the guest touches at boot stays on the Mac.** No free page
  reporting under vz, so transient work (initramfs, cloud-init, a policy
  rebuild) is paid for as long as the VM runs. Smaller means touching
  less, not only holding less.
- **C starts faster than #22:** warm 7.7–7.8 s (#22 8.4–9.9 s, #17's
  Debian 4.6–6.8 s), fresh instance to a finished job 11.8–14.1 s (#22
  16.5–16.9 s). 271 packages, 615 MB compressed.

### What it changes

- For Gavin before Tasks 11+: a Fedora bootc VM can be cut to ~1.1 GB idle,
  not to Debian's 0.7 GB; the floor alone is 0.8–0.9 GB. Choices: take C
  (~400 MB more than Debian per running VM, for a pinned read-only OS); try
  replacing cloud-init with a small cidata reader (an estimated 100–150 MB,
  not built here, at the cost of tracking Lima's `user-data` by hand); or
  the plan's fallback, a baked Debian raw reset by recreating the instance.
- If C goes forward, Tasks 11+ build from `spike/vmimage-min`: its own
  manifest, the must-have list, the VM's own initramfs, Lima's SELinux
  module baked in, networkd, no dnf, no second disk, the proxy after
  containerd (which `deploy/linux/allmyram-proxy.service` should get too).
- The build needs extra podman privileges and a separate build root for
  image-builder; both are in `spike/vmimage-min/*.args`.

### Why Fedora holds more than Debian (2026-11-25)

Gavin (2026-11-25): why does a Fedora VM hold almost twice the memory of a
Debian VM on the Mac? The above broke image C down but measured Debian as
a total only. This gives stock Debian 13 and the floor image the same
breakdown, then changes one thing at a time.

#### Setup

- Same Mac, Lima 2.3.0, vz, 4 CPUs, 8 GiB, scratch `LIMA_HOME`
  `/private/tmp/claude-501/v23c`, one VM running at a time while measuring.
- **Images**: stock Debian 13 (`debian-13-genericcloud-arm64-20261103-2651`)
  and stock Fedora 45 (`Fedora-Cloud-Base-Generic-45-1.4`), copied from
  Lima's download cache and booted by path through
  `spike/lima_image_file.yaml` (`lima_stock.yaml`'s settings, a local image
  file; the cache was unchanged afterwards). The floor from
  `/private/tmp/claude-501/v23out/floor` with `disk: 20GiB` as before.
- **Footprint through boot**: `lima_footprint.py idle --from-process
  --every 0.5 --until 90` (the floor: `--no-ready ... --until 120`), the
  `footprint` of the VM process every 0.5 s from its appearance. The
  figure below is the one at 90 s.
- **Inside**: `lima_footprint.py inside` over SSH for Debian and Fedora,
  just after the 90 s sample: `/proc/meminfo`, the kernel's boot memory
  lines, the LSMs and SELinux state, each cgroup's `memory.current` (anon,
  file, kernel) and `memory.peak`. The floor has no sshd, so
  `spike/floor_probe.sh install-probe` put the same script
  (`lima_footprint.py probe`) in the deployment's `/etc`, run by
  `amr-probe.service`, which sleeps 95 s and writes to `/dev/hvc0`;
  `lima_footprint.py serial` reads it from `serialv.log`, which Lima
  truncates at each start. The probe unit itself holds 2–4 MiB.
- **Kernel and initramfs**: `lima_footprint.py describe` (in the VM, or on
  the floor's root mounted in a helper VM): the kernel package, its config
  file, and the initramfs unpacked in `/var/tmp`.
- **Changes**: `spike/floor_probe.sh` attaches the stopped floor's disk on a
  loop device in a helper VM (stock Fedora 45 with the Lima home mounted)
  and edits the boot entry's options or swaps the initramfs. Debian's
  generic kernel came from `apt-get install linux-image-arm64`, which also
  brought the cloud kernel to the same version (6.12.118), measured first;
  `GRUB_DEFAULT` then picked the generic one.
- Stock images and the floor: a fresh instance's first boot (not
  counted), then three boots, each after a stop (for the floor, which Lima
  never reaches, `limactl stop --force`). The floor's changes: three boots
  each, starting right after the change. Debian's kernels: one boot after
  the change not counted, then three.
  "Unseen" is the footprint less the guest's used memory (MemTotal −
  MemFree) and the memory outside MemTotal (8192 MiB − MemTotal): pages the
  guest touched and has since freed, plus the VZ process's own.
- Raw output: `/private/tmp/claude-501/v23c-out/` (`<case>-boot<N>.jsonl`,
  `<case>-inside<N>.jsonl`, `*-describe.jsonl`, kernel configs,
  `summary.md`).

#### Raw results

**Side by side** (three boots each, range; MiB unless said):

| | Debian 13 stock | Fedora floor | Fedora 45 stock |
|---|---|---|---|
| Footprint at 90 s (MB) | 666–680 (mean 673) | 831–870 (853) | 1081–1112 (1094) |
| First boot (MB) | 1146 | 920 | 1233 |
| Outside MemTotal | 252 | 287 | 286 |
| Guest used (MemTotal − MemFree) | 286–303 | 285–293 | 578–589 |
| page cache (Cached) | 130–131 | 124 | 312 |
| Buffers | 12 | 3 | 2 |
| anonymous (AnonPages) | 53–63 | 43–46 | 94–99 |
| slab | 42 | 61–62 | 85–87 |
| of which unreclaimable | 30–31 | 47–48 | 64–66 |
| VmallocUsed | 8 | 10 | 39 |
| KernelStack, PageTables, Percpu, Shmem | 1, 1, 1, 0 | 1–2, 1, 1, 0 | 2, 2, 1, 0 |
| Unseen (MB) | 88–116 | 223–270 | 163–206 |

**Kernel and initramfs:**

| | Debian 13 stock | Fedora floor | Fedora 45 stock |
|---|---|---|---|
| Kernel package | linux-image-6.12.115+deb13.1-cloud-arm64 | kernel-core-7.3.4-300.fc45 | kernel-core-7.2.11-300.fc45 |
| Config `=y` / `=m` | 1900 / 1085 | 3582 / 5712 | 3552 / 5646 |
| Modules on disk | 1083 | 5648 | 2912 |
| Image: code + rwdata + rodata + init + bss (`Memory:` line) | 30.2 MiB | 76.1 MiB | 74.8 MiB |
| Reserved at boot (`Memory:` line) | 270 MiB | 360 MiB | 348 MiB |
| Per-CPU area | 34 pages/CPU | 59 pages/CPU | 58 pages/CPU |
| Initramfs (zstd) | 18.0 MB | 60.9 MB | 49.8 MB |
| Unpacked: bytes, files, modules | 46.6 MB, 416, 280 | 109.4 MB, 3370, 1894 | 101.4 MB, 3047, 1551 |
| Modules loaded at idle | 68 | 19 | 45 |
| LSMs | lockdown, capability, landlock, yama, apparmor, tomoyo, bpf, ipe, ima, evm | lockdown, capability, yama, selinux, bpf, landlock, ipe, ima, evm | as the floor |
| SELinux | absent | enforcing | enforcing |
| `mem auto-init` | heap alloc on, free off | the same | the same |

Debian's initramfs-tools already uses `MODULES=most`; its cloud kernel has
few modules to include. Config lines that differ and touch memory (none
tested): `NR_CPUS` 512 / 4096, `NODES_SHIFT` 4 / 9, `HZ` 250 / 1000,
transparent huge pages `always` / `madvise`, `DEFERRED_STRUCT_PAGE_INIT` y
/ n, `PAGE_OWNER` n / y (off unless `page_owner=on`), `ZSWAP` n / y. Both
have `INIT_ON_ALLOC_DEFAULT_ON`, `SHUFFLE_PAGE_ALLOCATOR`, 4K pages and a
64 MiB CMA area and 64 MB swiotlb buffer.

**Cgroups** (current / peak, MiB, three boots):

| | Debian 13 stock | Fedora floor | Fedora 45 stock |
|---|---|---|---|
| `init.scope` (PID 1 and generators) | 3.7–3.8 / 13.7–15.4 | 96.8–98 / 100–102 (anon 17–18, file 73.5) | 66.8–67.7 / 86–88 (anon 18–19, file 42.7) |
| `system.slice` | 158–170 / 189 | 88–93 / 176–216 | 234–238 / 411–433 |
| `systemd-udevd` | 6.1 / 17–18 | 25–26 / 100–139 | 23 / 120–139 |
| `systemd-journald` | 4.4–5.4 / 12–13 | 17–19 / 26–28 | 10–12 / 18–20 |
| Lima's guest agent | 37–47 | – | 28.5–29.4 |
| NetworkManager, kmscon, chronyd | – | –, 10–11, – | 25, 15.5–19, 9.4–9.7 |

On the floor, page cache by place (one more boot with `probe --diag`,
`fincore`): composefs's
backing objects 92 MB (the largest a fully cached 15.9 MB object, the size
of `/usr/bin/bootc`; the floor runs `bootc-systemd-generator` at every
boot), `/etc` 18 MB (`/etc/udev/hwdb.bin` 13.9 MB, written by the first
boot because `/usr` is read-only; the SELinux policy 3.9 MB), `/var` 17 MB
(the journal). Through the composefs mount `fincore` sees nothing.

**Through boot.** Every boot shows the same shape in the 0.5 s samples:
~145 MB in the firmware and GRUB, a jump as the kernel starts (page
structures for 8 GiB, the kernel, the initramfs) to a level held for
0.5–1.5 s, then growth as the real root's userspace starts, then flat
from 5–7 s on. Per case, three boots (MB):

| Case | Held after the kernel starts | Settled | Userspace added |
|---|---|---|---|
| Debian 13 stock (cloud kernel 6.12.115) | 552–569 | 664–680 | ~110 |
| Debian, cloud kernel 6.12.118 | 549–574 | 663–680 | ~105 |
| Debian, generic kernel 6.12.118 | 696–700 | 796–801 | ~100 |
| Fedora floor | 563–597 | 831–870 | ~270 |
| Floor, `selinux=0` | 583–602 | 700–733 | ~120 |
| Floor, image C's initramfs | 476–488 | 787–789 | ~300 |
| Floor, both | 464–488 | 620–656 | ~155 |
| Fedora 45 stock (no clear level: it keeps rising) | ~550–600 | 1081–1112 | ~500 |

**One change at a time** (footprint at 90 s, three boots each):

| Change | Footprint (MB) | vs its base | Guest used (MiB) | Unseen (MB) |
|---|---|---|---|---|
| Floor as built | 831–870 (853) | | 285–293 | 223–270 |
| Floor, `selinux=0` | 700–733 (717) | −136 | 260–266 | 126–158 |
| Floor, image C's initramfs (18.6 MB, 49 MB unpacked, 68 modules) | 787–789 (788) | −65 | 277–286 | 186–198 |
| Floor, both | 622–658 (642) | −211 | 261–266 | 42–80 |
| Debian, cloud kernel 6.12.118 | 663–680 (670) | | 284–304 | 92–101 |
| Debian, generic kernel 6.12.118 (37.7 MB initramfs, 68 MB unpacked, 1330 modules) | 796–801 (798) | +128 | 312–317 | 197–200 |

With SELinux off: `systemd-udevd`'s peak 100–139 → 37–41 MiB,
`system.slice`'s peak 176–216 → 98–104, PID 1's anonymous memory 17–18 →
5, slab 61–62 → 49–50, `init.scope` file pages 73.5 → 69; the level held
after the kernel starts is unchanged, the userspace phase adds ~150 MB
less. The small initramfs changed none of the cgroups (they start after
it); it lowered the level held after the kernel starts by ~90–110 MB, and
userspace then added ~30 MB more than before, so ~65 MB stayed saved (the
guest reuses pages it freed before touching new ones, so a lower early
level is partly refilled later). Debian's generic kernel left the cgroups
as they were (`udevd` peak 18 → 22, 68 → 85 modules loaded); all of its
128 MB is in the level held after the kernel starts, 5 MiB of it outside
MemTotal.

#### What we learned

- **The floor holds what Debian holds; it touched more getting there.**
  Inside, both use ~290 MiB at idle, with similar page cache. The floor's
  extra ~180 MB is boot work the guest freed and the Mac kept (unseen
  223–270 MB against 88–116), plus 35 MiB more outside MemTotal.
- **SELinux is the largest single part: ~136 MB.** Enforcing at boot,
  udevd's cgroup peaks 60–100 MiB higher, PID 1 keeps 13 MiB more
  anonymous memory, and the kernel 12 MiB more slab. Which code in udevd
  allocates that peak was not traced.
- **The generic initramfs costs ~65 MB on Fedora,** and the reverse holds:
  Debian with its generic kernel and a 38 MB initramfs costs 128 MB more.
  Both land as the kernel starts, before any unit runs. On Fedora the
  early saving is ~100 MB, of which userspace later refills ~30.
- **The floor's gap to Debian opens in userspace.** The level held after the kernel starts is only ~10–30 MB above
  Debian's; userspace then adds ~270 MB on the floor against ~110 on
  Debian, and ~120 on the floor without SELinux.
- **Fedora's kernel is larger:** 76 MiB of image against 30, 59 per-CPU
  pages against 34, 35 MiB more outside MemTotal. Not changed here (it
  would mean building a kernel).
- **Without SELinux and with a small initramfs the floor idles at
  622–658 MB**, under stock Debian's 666–680 (which also runs cloud-init,
  sshd and Lima's guest agent).
- **Stock Fedora's "almost twice" (1094 against 673) is mostly its
  userspace:** ~300 MB more held in the guest (page cache +180 MiB, anon
  +40, slab +44, vmalloc +31; units Debian doesn't run, such as
  NetworkManager 25, kmscon 16–19 and chronyd 9, and `system.slice` and
  `init.scope` holding ~140 MiB more between them), ~85 MB more unseen, 34
  MiB more outside MemTotal. Its userspace phase adds ~500 MB against
  Debian's ~110. Image C already dropped most of that userspace; what C still carries
  over Debian's base is SELinux, the larger kernel, and our own services.
- First boots cost more on every image (Debian 1146, Fedora 1233, floor
  920 MB). Debian's first probe found 404 MiB of page cache in
  `system.slice`, against ~103 on later boots; the floor's first boot
  writes `/etc/udev/hwdb.bin`.

## 24. Garden Linux under Lima

#23 put Fedora's floor (806–927 MB idle, kernel and systemd only) above
Debian with our whole stack (~700 MB, #18). Gavin (2026-11-25): try Garden
Linux, which is built from Debian, publishes pinned release images, has a
`lima` platform feature, and takes custom features through its builder.

### What Garden Linux offers

Read from github.com/gardenlinux/gardenlinux at tag `2150.15.0` (commit
`fb5e4ef5`, released 2026-11-12), github.com/gardenlinux/builder at the
commit that tag's `build` script pins (`0196add0`), and docs.gardenlinux.org:

- **Releases** carry `lima-arm64-2150.15.0-fb5e4ef5.tar.xz` (GitHub release
  asset, sha256 `7e185d67…`): a qcow2, the package manifest, and a
  `.requirements` file saying `arch=arm64`, `uefi=false`,
  `secureboot=false`. No `.lima.yaml` is in the release; `bin/generate-lima-yaml.py`
  writes one from `glrd`, the release database. Its features
  (`.release`): `lima`, `cloud`, `cloudInit`, `server`, `base`, `ssh`,
  `log`, `_legacy`, `_fwcfg`, `_slim`; 298 packages: Debian-derived
  packages from Garden Linux's own apt suite `2150.15.0`, kernel
  `linux-image-6.18.63-cloud-arm64`, systemd 259.11, cloud-init 26.1,
  openssh-server, sudo, auditd, qemu-guest-agent.
- **`features/lima`** (`info.yaml`) includes `cloud` and `cloudInit`, and
  excludes `sap`, `firewall` and `_selinux`. `pkg.include` adds
  openssh-server, qemu-guest-agent, sshfs, efibootmgr and friends;
  `convert.qcow2` turns the raw disk into qcow2; `exec.config` writes a
  `.lima.yaml` beside the build (`containerd` off, `mounts: ["~"]`
  read-only, `mountTypesUnsupported: [9p]`, no `vmType`). The docs'
  how-to and the feature reference name no VM type; the sample manifests
  name none either, so Lima's default (vz on this Mac) applies.
- **Boot** (`_legacy`'s `exec.late`): dracut `--no-hostonly` with
  `kernel-modules` and `kernel-modules-extra`, xz-compressed, then
  `kernel-install` and `bootctl install` into the ESP: systemd-boot on EFI
  (syslinux only on amd64). The kernel command line comes from
  `/etc/kernel/cmdline.d` (`console=ttyS0`, `cgroup_enable=memory
  swapaccount=1`, `TIMEOUT=1`).
- **Disk** (`base/fstab`): an ESP labelled `EFI` and an ext4 `ROOT`, `rw`;
  the builder's `makepart` lays out partitions deepest first, adds
  `x-systemd.growfs` to `/`, and `cloud`'s `repart.d/root.conf` lets
  systemd-repart grow it.
- **Read-only:** the `_readonly` flag was deleted in September 2024
  (commit `b1291007`, "deprecate _secureboot, _readonly, _trustedboot");
  `_prod`'s README still names it, and `_nopkg` is only a README and an
  `info.yaml`. What remains is the `gardener` feature's `fstab.mod`: `/usr`
  on its own ext4 partition labelled `USR`, mounted `ro`.
- **The builder** runs in a container (`ghcr.io/gardenlinux/builder`,
  pinned by commit in `build`); docs.gardenlinux.org's building-images page
  asks for rootless or rootful Podman or rootless Docker and 8 GiB. A build
  is `./build <platform>-<features>-<arch>`; `mmdebstrap` bootstraps from
  `packages.gardenlinux.io/gardenlinux` with the suite named by `VERSION`
  (`2150.15.0`), so the version fixes the package set. A feature is a
  directory: `info.yaml`, `pkg.include`/`pkg.exclude`, `file.include` (copied
  to `/`, root-owned, the exec bit kept), `file.include.stat`, then
  `exec.config` and `exec.late` in the root, `file.exclude`, `fstab.mod`
  (the docs' features reference and `builder/configure.chroot`).
- **Packages for the must-have list** in the `2150.15.0` suite (arm64):
  containerd 2.3.7, runc 1.4.3, containernetworking-plugins 1.1.1 (Debian's,
  as in #18), nftables 1.1.6, rsync 3.3.0.

Lima 2.3.0's `30-install-packages.sh` runs `apt-get update` and `apt-get
install rsync` at boot whenever rsync is missing; the release image has no
rsync.

### Predictions

Written before running. Lima 2.3.0, `vmType: vz`, arm64, 4 CPUs, 8 GiB,
footprint as #23 (`spike/lima_footprint.py`).

| Question | Expected |
|---|---|
| 1. The published `lima-arm64-2150.15.0` image under vz: guest agent up, share mounted and writable | yes, unchanged; the first boot spends 10–20 s on Lima's `apt-get install rsync` |
| 2a. Stock Garden Linux idle | 600–750 MB: Debian's cloud kernel, but a generic xz initramfs with every module (Debian's cloud image: 17.6 MB) and auditd |
| 2b. Stock Debian 13 idle, same day (#23: 664–666) | 640–700 MB |
| 2c. Breakdown | outside MemTotal within 20 MiB of Debian's 252; guest used 280–380 MiB; the initramfs is the largest difference |
| 3. Our flavor (`lima` + `allmyram`, `/usr` read-only as `gardener` does it) passes #22's checks 1, 2 and 4 | yes after one to three fixes (the guest agent's prefix on a read-only `/usr`; CNI's plugin directory; something in `cloud`'s sysctls or modprobe blocklist) |
| 4a. Its idle footprint | 700–850 MB |
| 4b. Warm start; start to warden job exited (#17 Debian 4.6–6.8 s; #23 C 7.7–8.1 s) | 5–7 s; 5.5–7.5 s |
| 4c. Fresh instance to job exited (#23 C 11.8–14.1 s) | 9–13 s |
| 4d. Packages (#23 C 271, stock 298) | 300–330 |
| 4e. Image: qcow2 and zstd -10 of the raw (#23 C: 615 MB zstd) | qcow2 550–700 MB; zstd 350–450 MB |
| 4f. Build time | first 10–20 min (builder image, bootstrap), cached 5–10 min |

### Setup (2026-11-25)

- The MacBook (32 GB) and Lima 2.3.0 as in #23. VMs in scratch
  `LIMA_HOME`s (`/private/tmp/claude-501/v24b` for the build VM,
  `/private/tmp/claude-501/v24` for the rest). Every image a local file
  (the release qcow2, the build's raw, and the Debian 13 cloud image Lima's
  `_images/debian-13` pins, downloaded and sha512-checked by hand), so
  nothing went into Lima's download cache. Another agent ran its own Lima
  VMs on the Mac at the same time: footprints are per process, but start
  times are noisy and are given as ranges over repeats.
- **Stock Garden Linux**: the release qcow2 with
  `spike/gardenlinux/lima-stock.yaml` (4 CPUs, 8 GiB, a writable virtiofs
  share, containerd and port forwards off); stock Debian 13 with the same
  template.
- **Our flavor** (`spike/gardenlinux/feature/allmyram`, built by
  `spike/gardenlinux/build.sh` as `lima-allmyram-arm64`):
  - `pkg.include`: containerd, runc, containernetworking-plugins,
    nftables, rsync (so Lima's boot script never runs apt);
    `pkg.exclude`: qemu-guest-agent and sshfs (no use under vz with
    virtiofs) and sshguard (the `ssh` feature's).
  - `file.include`: #23's sysusers, tmpfiles, warden drop-in, proxy
    drop-in (`After=containerd.service`), `warden.json` and containerd
    config (CNI plugins in Debian's `/usr/lib/cni`), and a kernel command
    line drop-in with `init_on_free=0` (below). `build.sh` stages
    `deploy/linux`'s units (`@SHARE@` substituted), `egress.nft` and the
    CNI conflist, gVisor release-20261116.0 (install.sh's sha512) and the
    `allmyram` binaries into it.
  - `exec.config`: `systemd-sysusers`, `containerd config dump`, enable
    containerd and the three allmyram units, mask `nftables.service`,
    `cni-dhcp.socket` and `cni-dhcp.service`.
  - `fstab.mod`: the `gardener` feature's, `/usr` on its own ext4
    partition mounted `ro`.
- **Lima** (`spike/gardenlinux/lima.yaml`): #23's template with the raw
  from the build: 4 CPUs, 8 GiB, `disk: 20GiB`, `guestInstallPrefix:
  /var/usrlocal` (`/usr/local` is read-only), the share, the socket
  forward, the ports rule.
- **Build** (`spike/gardenlinux/build.sh`): a Debian 13 Lima VM
  (`build-vm.yaml`, 4 CPUs, 8 GiB, Debian's podman, nftables for podman's
  netavark, qemu-utils); `git clone --branch 2150.15.0` with the commit
  checked; a check that the tag's `build` pins
  `ghcr.io/gardenlinux/builder:0196add0…`; the feature copied to
  `features/allmyram`; `sudo ./build lima-allmyram-arm64`; the raw
  zstd -10'd and copied out with the qcow2, the package manifest and the
  `.lima.yaml`.
- **Scripts:** `spike/lima_footprint.py` (`idle`, `inside`) and
  `spike/lima_egress_check.py --image --tools-dir` (crictl 1.29.0 from the
  share) as #23; `spike/lima_vm_reset.py` gained `--template` and reads the
  image's name from `/etc/os-release` when there is no bootc.

### Raw results

**1. The published image under vz** boots unchanged: a fresh instance was
ready 12.3 s after `limactl start`, guest agent running, the share
`virtiofs rw`, written from the VM and read on the Mac. The firmware loads
systemd-boot from the ESP although the release's `.requirements` says
`uefi=false`. Lima's boot script installed rsync with apt on the first
boot (about 2 s, `/var/log/apt/history.log`).

**2. As shipped, its footprint is the whole VM.** The kernel is built with
`CONFIG_INIT_ON_FREE_DEFAULT_ON=y` (`/boot/config-6.18.63-cloud-arm64`);
dmesg: `mem auto-init: stack:all(zero), heap alloc:on, heap free:on` and
`clearing system memory may take some time...`. The kernel zeroes every
free page at boot, so the guest touches all 8 GiB, and vz keeps every
touched page (#23: no free page reporting).

| VM (8 GiB, idle, MB) | 30 / 60 / 90 s |
|---|---|
| Stock Garden Linux 2150.15.0 as shipped (first boot, then two warm boots) | 8207; 8206 / 8206 / 8206 twice |
| Stock Garden Linux, `init_on_free=0` added to its boot entry only (three warm boots) | 630 / 630 / 630, 627 / 631 / 631, 617 / 617 / 617 |
| Stock Debian 13 (three warm boots) | 667 / 669 / 669, 669 / 671 / 671, 677 at 60 s |
| Our flavor, final image (three warm boots) | 776 / 776 / 776, 771 / 771 / 771, 786 / 789 / 789 |
| Our flavor, final image, a fresh instance's first boot | 837 / 843 / 843 |
| Our flavor before dropping sshguard and cni-dhcp (three warm boots) | 791 / 791 / 793, 787 / 787 / 787, 807 / 809 / 809 |

**Where the memory goes** (`lima_footprint.py inside`, warm, idle, no job
yet; MiB unless said):

| | Debian 13 stock | Garden Linux stock, `init_on_free=0` | Our flavor | #23 C |
|---|---|---|---|---|
| Outside the guest's MemTotal | 252 | 257 | 257 | 287 |
| Guest used (MemTotal − MemFree) | 284–298 | 310–314 | 458 | 573 |
| of which page cache | 134–135 | 154 | 271 | 312 |
| of which anonymous | 55–69 | 48–52 | 78 | 115 |
| of which slab | 42 | 45–46 | 46 | 82 |
| Host footprint (MB) | 667–677 | 617–631 | 771–789 | 1067–1102 |
| Footprint the guest can't see (≈ footprint − the two above) | ~90–110 | ~20–35 | ~20–35 | ~225 |
| Initramfs (as freed at boot) | 17.6 MB | 15.8 MB | 15.8 MB | 18.2 MB |

Our flavor's cgroups: containerd 92 (78 of it file pages), Lima's guest
agent 49, systemd itself 40, the proxy 33 (28 file), udevd 18, the warden
18, the user session 12, sshd 12, journald 10, resolved 6, networkd 4.
Stock Garden Linux has the same guest agent, systemd, udevd, session, sshd
and journald, plus sshguard 5. Debian's: guest agent 53,
unattended-upgrades 13, session 12, sshd 11, resolved 9, udevd 6, journald
6. Above stock Garden Linux, our flavor holds ~150 MB: containerd, the
proxy and the warden (~145 MiB with their file pages).

**3. Our flavor passes #22's checks 1, 2 and 4** on its first build, with
no fix to the boot:

- Check 1 (`lima_vm_reset.py check`): `/usr` is `/dev/vda1 ext4 ro`,
  `touch /usr/bin/x` refused; `/` ext4 rw, grown to 18.9 GiB; containerd,
  allmyram-egress, -warden, -proxy, cloud-final and the guest agent active;
  no failed units; no failed proxy start; the share written by VM root and
  read on the Mac; the socket `0600` on the Mac; a warden job exit 0,
  `Completed`, uid 882 in gVisor, its CRI log read on the Mac. No SELinux
  (the `lima` feature excludes `_selinux`); the kernel's LSM list includes
  AppArmor.
- Check 2 (`lima_egress_check.py --image`), on both builds: as #18, #22
  and #23. `https://example.com` through the proxy 200 (`"decision":
  "allow","rule":"public"`); 1.1.1.1:443 and IPv6 network unreachable; the
  canary at the gateway, the VM, the Mac's three addresses and the VM's
  sshd network unreachable; `10.78.0.1:22` and `:53` timed out
  (`iifname "allmyram-e0" drop` counted 5 and 7 packets); the canary saw
  nothing.
- Check 4 (`lima_vm_reset.py kill`), twice on each build: once minutes into
  the VM's life, once 15 s after a start. Every time: recreate 0.22–0.41 s,
  warden reachable 8.3–11.4 s after `limactl start`, the same image
  (`GARDENLINUX_CNAME`), a new machine-id, the next job exit 0, the killed
  run `unknown` to the warden.

What the first build got wrong, found by reading the boot, not by a failed
check:

| Problem | Evidence | Fix |
|---|---|---|
| The proxy's unit was mode 0600 | systemd: `allmyram-proxy.service is marked world-inaccessible`; the `sed -i` of `@SHARE@` in `exec.config` left the file 0600 | substitute in `build.sh` while staging |
| `nftables.service` enabled although `exec.config` disabled it | `systemctl is-enabled`: enabled. Debian's unit loads `/etc/nftables.conf`, which flushes every ruleset. The `ssh` feature's `exec.config`, finding nftables installed, makes sshguard `Requires=nftables.service`; and a fresh instance's first boot runs systemd's preset-all (journal: `Failed to preset all unit: …`). Which of the two enabled it was not separated | mask it; drop sshguard |
| `cni-dhcp.service` running (11 MiB) | containernetworking-plugins ships `cni-dhcp.socket` enabled; it serves the `dhcp` IPAM plugin, and allmyram's network uses `host-local` | mask both units |

Lima's own guest agent unit is 0600 too (the same warning for
`/etc/systemd/system/lima-guestagent.service`); harmless.

**4. Times** (final image unless said; noisy, see Setup):

| Case | `limactl start` (s) | start → warden job exited (s) |
|---|---|---|
| Warm (3; a fourth pulled alpine first: 15.5) | 8.73–10.10 | 9.39–10.47 |
| Fresh instance (4; `limactl create` 0.35–0.59 s; alpine pulled each time) | 9.70–13.35 | 13.99–17.84 |
| Fresh instance, the build before (4) | 8.43–10.35 | 12.60–14.98 |

Same day, `limactl start` returned 5.8–8.8 s after the command for stock
Debian, 6.9–11.6 s for stock Garden Linux and 9.2–10.1 s for our flavor
(the `idle` runs above). In the guest (`systemd-analyze`, warm): firmware
0.5 s, loader 0.1 s, kernel 0.7 s, initrd 2.4 s, userspace 4.4 s. The
critical chain runs through `systemd-networkd-wait-online` (1.9 s), which
`cloud-init-network.service` waits on; #23 disabled it and saved 1.7 s.
Not tried here.

**Packages:** 298 (stock 298; #23 C 271). Added: containerd,
containernetworking-plugins, runc, nftables, libnftables1, libjansson4,
rsync. Gone: qemu-guest-agent, sshfs, fuse3, libfuse3-4, libnuma1,
liburing2, sshguard. Stock already carries iptables, python3 (for
cloud-init), auditd, rsyslog (disabled), sysstat, systemd-cron, rng-tools5
and nvme-cli.

**Image:** qcow2 809,041,920 bytes (stock 427,622,400); raw 2,216,689,664
bytes apparent, 822 MB allocated on the Mac; zstd -10 285,138,851 bytes
(#23 C 614,875,471). Partitions: `USR` 1 GiB ext4 (the builder sizes a
partition at 1.5 × its content), `EFI` 78 MiB, `ROOT` last, grown at first
boot to fill `disk:` (`x-systemd.growfs`).

**Build** (`build.sh`):

| Build | Total | Build VM | Clone | Builder | Copy out, unpack |
|---|---|---|---|---|---|
| Cold: new build VM, builder image pulled | 237 s | 99 s | 2 s | 114 s | 17 s |
| Build VM and builder image cached | 105 s | 0 s | 4 s | 80 s | 17 s |

The builder bootstraps from the release's apt suite on every build; nothing
inside it is cached between builds. Byte reproducibility was not tested:
the Go binaries embed the VCS revision, and each build here had a
different feature or revision.

### What we learned

- **Garden Linux runs under Lima vz unchanged**, and with our feature it
  passes the gate's checks on the first build: boot, forced egress, a hard
  kill answered by recreating the instance. `/usr` is read-only the
  `gardener` way.
- **One kernel default decides everything.** As shipped, the image idles
  at 8.2 GB: `init_on_free` zeroes all of RAM at boot, and vz keeps it.
  With `init_on_free=0` stock Garden Linux idles at 617–631 MB, ~45 MB
  under stock Debian (667–677). The guest also touches less it then
  frees (~25 MiB unseen against Debian's ~100).
- **Our flavor idles at 771–789 MB warm, 843 MB on a fresh instance's
  first boot**: ~300 MB under #23 C, ~110 MB over stock Debian and ~80 MB
  over #18's Debian with the stack (~700 MB). The stack itself costs
  ~150 MB over stock Garden Linux, almost all of it containerd (92), the
  proxy (33) and the warden (18), much of it their binaries' file pages.
- **Starts are not faster.** Warm 8.7–10.1 s and a fresh instance to a
  finished job 12.6–17.8 s, about #23 C's (7.7–7.8 s, 11.8–14.1 s) and
  above #17's Debian. The guest's initrd (2.4 s) and
  `systemd-networkd-wait-online` (1.9 s) are the visible costs.
- **Small and quick to build**: 285 MB compressed (#23 C 615 MB), 298
  packages, 4 min cold and under 2 min cached, with the package set fixed
  by the release's apt suite.

### What it changes

- For Gavin before Tasks 11+: a Garden Linux VM at ~0.78 GB idle against
  #23's Fedora at ~1.1 GB, with a pinned release, a pinned builder and a
  read-only `/usr`; it gives up SELinux (`lima` excludes it). Debian with
  the stack (#18, ~0.7 GB) stays ~80 MB lower.
- If Garden Linux goes forward, Tasks 11+ build from
  `spike/gardenlinux`: the `allmyram` feature, `init_on_free=0`,
  `guestInstallPrefix: /var/usrlocal`, masks rather than disables, and the
  unit substitutions done before the builder sees the files. Worth trying
  next, not measured here: disabling `systemd-networkd-wait-online`, a
  host-only initramfs, and dropping more of stock's daemons (auditd,
  sysstat, systemd-cron, rng-tools5).
- Any distribution's kernel needs `init_on_free` checked before its
  footprint means anything under vz.

## 25. Two sandboxes sharing one directory (scratch pads)

**Learning goal:** whether jobs in separate gVisor sandboxes can share a
host directory the way processes on one machine share a disk, which is what
named scratch pads need (Gavin, 2026-11-25: pads shared between concurrent
jobs are the job creator's choice, "the same thing that happens on a normal
system"). Two things decide it: whether one sandbox sees another's writes
promptly, and whether file locks taken in one sandbox block the other.
cargo (its registry and `target/`) and uv (its cache) rely on `flock()` to
stay consistent under concurrent use; if locks don't cross sandboxes, two
jobs on one pad can corrupt it even though both tools are written to cope.

**Method:** `spike/cri_shared_mount.py` on smaug (gVisor
release-20261116.0, runsc with no `runsc.toml`, so its defaults), as the
developer set up by `deploy/linux/dev-host.sh`. Two CRI pods, each its own
sandbox, mount one fresh host directory at `/pad` and run as the
developer's uid. A takes an exclusive `flock()` and `lockf()`; B tries both
without blocking, and also a `flock()` the host holds; A then rewrites a
file B has already read, and B times how long until it reads the new
content; finally B takes the `flock()` blocking while A still holds it.
runc is the baseline, where everything is one kernel.

**Predictions:**

| Question | runsc | runc |
|---|---|---|
| A new file from one sandbox seen by the other | within 0.1 s | at once |
| A rewritten file's new content seen by the other | within 1 s (bind mounts are revalidated against the host by default, unconfirmed) | at once |
| B's `flock()` while A holds it | **acquired**: locks live in each sandbox's kernel, not the host's (unconfirmed) | blocked |
| B's `lockf()` while A holds it | acquired, as `flock()` | blocked |
| B's `flock()` while the host holds it | acquired | blocked |
| B's blocking `flock()` | returns at once | waits ~8 s for A's release |

### Raw results

One run per handler, 2026-11-25, both probes exit 0. Times are from one
sandbox's event to the other's.

| Question | runsc | runc |
|---|---|---|
| A new file from one sandbox seen by the other | 0.0 s (B saw `a-ready` on its first look); A saw `b-ready` 0.135 s after starting to poll | 0.0 s; 0.192 s |
| A rewritten file's new content seen by the other | 0.003 s | 0.004 s |
| B's `flock()` while A holds it | **acquired** | blocked (`EAGAIN`) |
| B's `lockf()` while A holds it | **acquired** | blocked |
| B's `flock()` while the host holds it | **acquired** | blocked |
| B's blocking `flock()` | returned at once | waited 7.996 s, until A released |

`runsc flags` on smaug has no option about file locks.
`--file-access-mounts` defaults to `shared` ("filesystem validation" for
mounts other than the root), which fits the prompt reads.

### What we learned

- **Files cross between sandboxes as on one machine.** A write in one is
  readable in the other within milliseconds, new files and rewrites alike.
- **File locks do not cross sandboxes, or reach the host.** gVisor keeps
  `flock()` and POSIX locks inside each sandbox's own kernel: two jobs each
  get an exclusive lock on the same file at the same time, silently. The
  predictions held throughout.

### What it changes

- Two jobs using one pad at once are less safe than two processes on one
  machine: cargo and uv lock their caches and `target/` against concurrent
  use, and under gVisor those locks protect nothing between jobs. Anything
  that relies on locking (cargo's build directory, uv's cache, git's
  `index.lock`) can be corrupted by concurrent writers, with no error.
- So if the runner should give pads the safety a normal machine gives, it
  has to coordinate writers itself; the sandboxes can't.

## 26. What a pad costs: copy on first write without root, and eager clones

**Learning goal:** whether a job's pad can be copy-on-first-write (Gavin:
"a userspace file system that only makes the copy of the file via a
reflink if something from gvisor actually tries to write to the file"),
without root; and if not, what the eager design (a reflink clone of the
whole pad per job) costs on real caches. A job that never writes its pad
pays for the clone anyway (Gavin: "if the job does NOTHING with that
directory that an insane amount of waste").

What was ruled out before running, from gVisor's source: an overlay
mounted inside the sandbox copies up with a 32 KiB read/write loop
(`vfs.CopyRegularFileData`), and gVisor answers `FICLONE` with
`EOPNOTSUPP`, so in-sandbox copy-up is a byte copy. Kernel overlayfs copies
up by reflink (since Linux 4.10) but needs root to mount where containerd
can see it.

### A. A rootless kernel overlay, reached through /proc/PID/root

**Method:** on smaug (Linux 6.12, ZFS 2.4.4), as the developer, mount
kernel overlayfs in a new user and mount namespace (`unshare -Urm`,
`-o userxattr`) with lower, upper and work directories on
`minipool/allmyram-dev`, and keep a process alive inside it. Then start a
runc pod and a runsc pod with a bind mount whose host path is
`/proc/<that process>/root/<merged dir>`, the way root could reach a
mount in another namespace.

No predictions were written down before this part ran; the risks named
beforehand were whether containerd and runsc accept a `/proc/<pid>/root`
mount source, and whether a rootless overlay works on ZFS.

**Results (2026-11-25):**

- The rootless overlay mounts on ZFS and behaves as overlayfs should: reads
  come from the lower layer, a new file lands in the upper layer, and a
  deleted lower file becomes a whiteout (a 0,0 character device) in the
  upper layer, all owned by the developer outside the namespace.
- runc refuses the mount: `error mounting
  "/proc/4059208/root/var/lib/allmyram-dev/ovl26/merged" to rootfs at
  "/pad" ... flags: 0x5000: invalid argument`. The kernel won't bind-mount
  a mount that belongs to another mount namespace.
- runsc fails the same step in its gofer: the container start reads an
  empty mounts file (`reading mounts file: error unmarshaling mounts:
  unexpected end of JSON input`). Its task then wouldn't delete until
  `ctr task delete -f`.

**What we learned:** a mount made in a user namespace can't be handed to
containerd: the bind mount fails with `EINVAL` across mount namespaces,
and moving a mount into the host's namespace (`open_tree`, `move_mount`)
needs `CAP_SYS_ADMIN` there, which is root. Copy on first write without
root is out by this route.

### B. Eager reflink clones of real caches

**Method:** `spike/pad_clone_cost.py` on `minipool/allmyram-dev`: a real
cargo `target/` (a debug build of a project depending on tokio, serde,
reqwest, clap, regex and sqlx), Go's build cache and pip's cache from the
developer's home directory. Each is copied once into the dataset as a
"published version"; then, three times, it is cloned with `cp -a
--reflink=always`, walked (stat of every entry, as measuring a pad's size
would), flushed with `sync -f`, and deleted.

**Predictions:**

| Question | Prediction |
|---|---|
| cargo `target/` size | 1–3 GB, 5,000–20,000 entries |
| Clone time | grows with files and blocks: ~1–3 s for the cargo `target/`, under 1 s for pip's cache |
| Clone shares blocks | yes: `bcloneused` rises by about the tree's size, and free space barely moves |
| Walk | 0.1–0.3 s |
| `sync -f` after a clone | under 1 s |
| Delete | about the clone's time |

**Results (2026-11-25, `minipool/allmyram-dev`, medians of three runs):**

| Pad | Entries | Apparent size | Clone | Walk | `sync -f` | Delete |
|---|---|---|---|---|---|---|
| Transpire's webhooks `target/` (`cargo test --no-run`, 26 dependencies; cold build 37 s) | 3,867 | 1.88 GB | 0.375 s | 0.020 s | 0.011 s | 0.157 s |
| The made-up cargo project's `target/` (cold build 20 s) | 1,942 | 777 MB | 0.179 s | 0.011 s | 0.009 s | 0.079 s |
| Go's build cache | 7,344 | 942 MB | 0.658 s | 0.032 s | 0.023 s | 0.289 s |
| pip's cache | 886 | 297 MB | 0.093 s | 0.012 s | 0.005 s | 0.043 s |

Clones share blocks: after a ZFS commit, cloning the 777 MB `target/`
took 1.1 MB of pool space and raised the pool's `bclonesaved` by 334 MB
(its compressed size); a `--reflink=never` copy took 277 MB. The
script's `bcloneused` counter showed 0 because its "version" was itself
made by `cp -a` on the same filesystem, which reflinks by default
(coreutils 9.7), so the blocks were already shared. A dataset's own `used`
charges cloned blocks in full: the reflink and plain copies each raised
it by 336 MB.

### What we learned

- **An eager clone costs a fraction of a second.** Cloning cost grows with
  entries and blocks, about 0.1 ms per entry plus the blocks; a real Rust
  service's 1.9 GB `target/` clones in 0.38 s, against a 37 s cold build.
- **A job that never touches its pad wastes about half a second** for that
  `target/` (clone 0.38 s, deleting the replaced version 0.16 s, flush
  0.01 s), about 1% of what the pad saves.
- **Copy on first write without root isn't possible through a host-side
  overlay** (part A), and in-sandbox overlays copy bytes.
- **ZFS quotas count clones in full**, since a dataset's `used` does.

### What it changes

- The eager reflink clone stands. Its waste on an untouched pad is too
  small to justify an overlay even if one were possible.
- A ZFS quota on the runner's data dataset would fill at the apparent
  size of all its clones, not their real disk use; worth saying in the
  deployment guide (kata m6tj).

### C. A parallel clone, with a library

Gavin, after part B: try a parallel clone, and first look for a small,
well-used library. `github.com/otiai10/copy` (MIT, ~1,300 importing
modules) copies a tree with a pool of workers (`NumOfWorkers`) and keeps
modes and times (`PreserveTimes`). It has no reflink option, but with
default options it copies each file through Go's `io.Copy` into an
`*os.File`, which on Linux is `copy_file_range`, which ZFS (2.2+ with block
cloning), XFS and btrfs turn into a clone. (opencoff/go-fio's `clone.Tree`
calls `FICLONE` directly, but it has one importer and a GPL-2.0 licence.)

**Method:** `spike/padclone` (otiai10/copy) and
`spike/pad_clone_parallel.sh` on `minipool/allmyram-dev`, three runs each,
against `cp -a --reflink=always`. For comparison only, a hand-written
version (a walk plus `FICLONE` per file across 16 workers, keeping hard
links) ran alongside; it was then removed from the spike. Block sharing
is read from the pool's `bclonesaved` after a ZFS commit.

**Results (2026-11-25):**

| | webhooks `target/` (3,868 entries, 1.9 GB; cold build 34 s) | Go build cache (7,345 entries, 942 MB) |
|---|---|---|
| `cp -a --reflink=always` | 0.39–0.40 s (2.7 s on the first, cold run) | 0.65–0.66 s |
| otiai10/copy, 1 worker | 0.44–0.46 s | 0.72–0.73 s |
| otiai10/copy, 4 workers | 0.15 s | 0.24–0.27 s |
| otiai10/copy, 16 workers | **0.10–0.14 s** | **0.16–0.18 s** |
| hand-written `FICLONE`, 16 workers | 0.13 s | 0.22–0.26 s |

- **The library's copies are full clones.** 2,000 files of 20 KB each:
  the library and `FICLONE` each shared 40.96 MB of blocks
  (`bclonesaved`). One 300 MiB file with a partial last block: each shared
  314.6 MB. Identical to the byte.
- **Cargo treats a library-cloned `target/` as up to date:** put in the
  original's place, `cargo test --no-run` recompiled 0 crates.
- **A misreading, corrected:** the first check of the `target/` read the
  pool's free space, which fell 103 MB against 951 MB shared, and looked
  like 10% copied. minipool holds other busy datasets, so its free space
  moves on its own: in the small-file and big-file test it came out
  negative. Only `bclonesaved` is a reliable measure on a shared pool.

### What part C changes

- Pads clone with otiai10/copy at 16 workers: a 1.9 GB `target/` in about
  0.1 s, 3–4 times faster than `cp`.
- Its differences from a direct `FICLONE`: hard links become separate files
  (sharing blocks, so free on disk, but counted twice in apparent sizes);
  extended attributes aren't copied; and where cloning is impossible,
  `copy_file_range` quietly copies bytes instead of failing, so the
  runner's startup check, not the copy, is what proves cloning works. In
  return, `copy_file_range` works across two mounts of one filesystem,
  where `FICLONE` returns `EXDEV`, which matters under systemd's per-path
  bind mounts.
