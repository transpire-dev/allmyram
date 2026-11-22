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
- **Snapshot:** git plumbing (temporary `GIT_INDEX_FILE`, `commit-tree`, push a
  ref), not jj.
- **Tracker:** optional, BitTorrent sense. Answers "what's going on?" at a
  glance and never sits in a job's path.
- **Not precluded:** cloud workers and cloud agents.

## Hosts

| Host | OS | Arch | GPU | Sandbox |
|---|---|---|---|---|
| smaug | Debian | x86 | none | gVisor |
| gaming desktop | Bazzite | x86 | RTX 3080 | gVisor (+ nvproxy, unverified) |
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

Deliberately left out: `schema-control-test-spanner-emulator` only combines
#4–#6 (a final check, not an experiment), and `scripts-test-emulator` adds
Postgres, which is not an open question under gVisor.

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

Not run yet.

## 3. Snapshot

Not run yet.

## 4. Real suite

Not run yet.

## 5. One service

Not run yet.

## 6. Job + service

Not run yet.
