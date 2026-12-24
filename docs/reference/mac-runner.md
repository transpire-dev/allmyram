# Mac runner

What `allmyram install` sets up on an Apple-silicon Mac, the VM the runner
keeps, and how the Linux setup inside that VM differs from a Linux runner.
To install one, see [How to add a Mac runner](../how-to/add-a-mac-runner.md).

## Processes

| Process | Runs as | Does |
|---|---|---|
| `allmyram runner` | the Mac's owner, as the LaunchAgent `name.allmyram.runner` | serves clients over tailcat, keeps run records and repos, and creates, starts, stops and recreates the VM |
| Lima's host agent and the VM | the Mac's owner | one Lima VM (Garden Linux arm64, `vz`) in the runner's own Lima home |
| `allmyram-warden`, `allmyram proxy`, containerd | in the VM | the Linux runner's sandbox side; see [Inside the VM](#inside-the-vm) |

Nothing runs as root on the Mac, and nothing outside `~/Library` changes.
The runner calls `limactl` by the absolute path it was installed with, never
through `PATH` or `~/.lima`, so any other Lima on the Mac is untouched.

## Files

The state directory is `~/Library/Application Support/allmyram`.

| Path | Purpose |
|---|---|
| `bin/allmyram` | the runner: a copy of the binary `install` ran from |
| `runner.json` | runner config, mode 0600 |
| `runner-host-key`, `.pub` | the runner's SSH host key |
| `host-cert.pub`, `revocations` | what the join saves |
| `trust.json` | the owner key and the allowed client node keys, mode 0600; owned by the Mac's owner, as the rest of the directory is |
| `runner-name`, `limactl`, `registries` | the flags given to `install`, kept so a rerun can omit them |
| `repos/` | pushed repos |
| `cache/` | the VM image, downloaded once and checked against its pin: the `.raw.zst` and the raw unpacked from it; at each start the runner removes the files of older image revisions and the `gvisor.tar.zstd` older runners kept, and leaves any other file |
| `vm-bin/` | what the runner hands the VM: its linux/arm64 binaries and `warden.json`, assembled at each start from what the runner binary carries |
| `lima/` | the VM's `LIMA_HOME`, including the job data disk |
| `vm-share/` | the share: the one Mac directory the VM sees |
| `macos-staging/` | a native job's staged snapshot, and its artifacts archive `<run>.artifacts.age`, encrypted to the submitting laptop's key, until the run ends (see [Native macOS jobs](#native-macos-jobs)) |
| `artifacts/` | each run's artifacts, `<run>.age`: an archive encrypted to the key of the laptop that submitted the run, moved here from `macos-staging/` or the share's `staging/` when the run ends, and deleted as on Linux (see the [Linux runner's files](linux-runner.md#files)) |
| `~/Library/LaunchAgents/name.allmyram.runner.plist` | the agent: `KeepAlive`, `ExitTimeOut` 150 s so the runner can stop its jobs and the VM on the way down, and `PATH` (see [Host tools](#host-tools)) |
| `~/Library/Logs/allmyram/runner.log` | the runner's stdout and stderr |

The runner adds run records, its tailcat identity and the VM's files when it
runs.

## The VM

- **Image.** A Garden Linux disk image pinned by URL and sha512 in the
  binary. The runner downloads it the first time, checks it, keeps it in
  `cache/` and looks there first. Once the pinned image is in place, the runner
  removes the cache's older `allmyram-vm-<tag>-<rev>.raw.zst` and `.raw`
  files (matched by exact name), so an upgrade leaves one image, not one
  per revision. A newer image staged there by `just vm-image-cache` stays. See [Mac VM image](mac-vm-image.md).
- **Binaries.** The runner's own linux/arm64 `allmyram` and
  `allmyram-warden`, embedded in the darwin binary, and the warden's
  `warden.json` reach the VM through the share at every boot. The VM checks
  them before the warden and the proxy start.
- **Lifecycle.** The runner starts the VM when it starts and for a job when
  it is stopped, and stops it after `vm_idle_stop` (5 minutes) with no
  runs. It recreates the VM from the cached image when the VM is broken,
  when its template changed (a new binary or image pin, so every upgrade),
  after any stop that wasn't a clean shutdown, and after a failed start-up
  egress self-check, which it then runs again.
- **Size.** `vm_cpus` (default 4) and `vm_memory` (default `8GiB`) in
  `runner.json`. A job cannot have more memory than the VM has, whatever
  `HOARDABLE` says: for a Linux job the runner accepts a `--memory` above
  `vm_memory` without a word, and the VM's memory, less what the VM's own system
  uses, is then the most the job can have.
- **Job data disk.** A 100 GiB sparse Lima disk, `allmyram-data`, formatted
  XFS in the VM and mounted at `/var/lib/allmyram/warden`. Lima keeps it
  apart from the instance, so it survives a recreate. There is no
  `--data-dir` on a Mac: the disk's place is Lima's. The runner's
  [free-space floor](linux-runner.md#the-free-space-floor) measures the Mac
  volume that holds `state_dir`, whose staging directory is where each
  workspace is prepared, and which also holds the VM's sparse disks, so a
  job can still fill the 100 GiB data disk without the floor seeing it; the
  job then gets ENOSPC. Below the floor the runner deletes what it would on
  Linux, unfetched artifacts and then finished runs' logs: a container
  run's `vm-share/logs/<run>`, which it deletes on the Mac without starting
  the VM, and a native run's `macos-logs/<run>.log`.
  `data_free_floor_bytes` in `runner.json` sets that floor, as on
  Linux (the Mac installer has no flag for it, and rewrites `runner.json` on each install, so a value set by hand is dropped), and a refused submit and a stopped run look the same. containerd's
  image store is in the VM, on its system disk, and is not measured either.
- **Network.** The runner forwards the warden's socket out of the VM to
  `lima/warden.sock`. No change is made to the Mac's firewall.

## Inside the VM

The VM runs `deploy/linux`'s units, egress rules and CNI network, built
into its image; `allmyram-warden install` doesn't set the VM up. What
differs from a Linux runner:

- **The share.** The Mac's `vm-share/`, mounted by virtiofs at
  `/var/lib/allmyram/share`. The warden's staging and logs are `staging/`
  and `logs/` under it, the runner writes `pods/<pod ip>` files naming
  each pod's run, and `host-networks` lists the Mac's networks for the
  proxy. The share enforces no permissions in the VM (every entry
  reads `0:0`; [experiment 18](../experiments/18-crossing-into-lima-vm.md)),
  so there is no `allmyram-stage` group and no setgid staging.
  `/var/lib/allmyram`, above the mount point, is `0750 root:allmyram-share`,
  a group of just the warden and the proxy, which keeps other VM processes
  off the share.
- **The proxy.** `allmyram-proxy.service` runs
  `allmyram proxy --listen 10.78.0.1:3128 --pods <share>/pods
  --host-networks <share>/host-networks` as
  `allmyram-proxy`, which reaches the share through `allmyram-share`. It
  isn't in `allmyram-warden`, containerd's socket group, and its unit hides
  `/run/allmyram/containerd`.
- **The Mac's networks.** The proxy refuses the networks of the VM and of
  the Mac as the host's own. It cannot see the Mac's interfaces, so the
  runner lists them in the share's `host-networks`, one prefix per line,
  before the VM starts, and every 2 seconds reads them again and rewrites
  the file when they changed or when the file was removed or altered. The
  list is each Mac interface address's on-link prefix; as on Linux, a
  prefix shorter than /8 (IPv4) or /32 (IPv6) counts as the address alone.
  A Mac has no `/proc` route tables, so the list leaves out what only the
  Mac's routing table shows: an on-link prefix that none of the Mac's
  addresses is in, and a router whose global address is outside the Mac's
  prefixes. A network the Mac joins is refused up to 2 seconds after the
  Mac has an address on it. The proxy reads the file for every request and,
  while it can't, refuses every request (`local-networks-unknown`); the
  runner removes the file when it can't read the Mac's interfaces or
  write the list. The egress self-check also fails if the proxy opens a
  tunnel to any of the Mac's own addresses (all but loopback and
  link-local) on its canary port.
- **The VM's network.** The runner's Lima template sets no `networks`, so
  the VM is on Lima's built-in user-mode network: `192.168.5.0/24`, with
  the Mac at `192.168.5.2`. Measured on 2026-12-19 (Lima 2.3.1, image
  revision 5, a Mac with a global IPv6 /64 on two interfaces): the
  VM has IPv4 only, an IPv6 link-local address and no IPv6 route out, and a
  TCP connection to a LAN neighbour's or the Mac's global IPv6 address fails
  with `Network is unreachable`, while one to a LAN neighbour's IPv4
  address succeeds. So over IPv4 the VM reaches whatever the Mac reaches,
  its LAN included, and the proxy's rules are what keep a job off it.
- **Image pulls.** The VM's containerd pulls through the proxy with the
  Linux runner's drop-in, built into the image as
  `/usr/lib/systemd/system/allmyram-containerd.service.d/50-egress-proxy.conf`:
  it sets `HTTP_PROXY` and `HTTPS_PROXY` to `http://10.78.0.1:3128` and
  unsets `NO_PROXY`, so a fetch from a registry, its redirects and a
  layer's URLs go through the proxy and are held to the same checks as a
  job's request; the proxy logs them with client `10.78.0.1`, and while it
  is down they fail. Go never sends `localhost` or a loopback address to a
  proxy, so containerd fetches those directly, from the VM's own loopback,
  proxy or no proxy.
- **The warden.** `allowed_uid` is `0`: Lima's guest agent, as root,
  forwards the warden's socket to the Mac, so it is the one caller.
  `warden.json` sets `"in_runner_vm": true`, the only setting under which
  the warden accepts `allowed_uid` 0. The drop-in
  `allmyram-warden.service.d/vm.conf` replaces `SupplementaryGroups=` with
  `allmyram-share`, clears `InaccessiblePaths=`, and grants `CAP_CHOWN`,
  `CAP_FOWNER` and `CAP_DAC_OVERRIDE` (`CapabilityBoundingSet=` and
  `AmbientCapabilities=`), which the warden needs to copy
  workspaces; it already holds containerd's root-equivalent socket.
- **The workspaces.** gVisor checks mode bits itself and refuses a job that
  isn't root a workspace on the share. The warden's `workspace_root` is
  `/var/lib/allmyram/warden/workspaces` on the job data disk
  (`0711 allmyram-warden`). Create copies a run's staged workspace there,
  never following a symlink, gives every entry to the job's uid and gid with
  its permission bits, and removes the staged copy; Stop removes the
  workspace. When the warden starts, it removes every workspace whose run
  has no pod: a VM stopped under a run leaves workspaces only the VM can
  delete.
- **The job's user.** Jobs run as `allmyram-job`, an unprivileged system
  user (the warden's `runner_uid` and `runner_gid`).

## Not yet on a Mac

- Scratch pads: a Mac runner refuses jobs that ask for pads, and a
  `runner.json` that configures them.
- Some host readings in heartbeats. A Mac sends the host's hoardable
  memory, memory available for jobs, idle cores and memory pressure level
  (`allmyram.host.memory.pressure_level`), and its runner's own memory. It
  does not send the VM's footprint on the host, the warden's memory (the
  warden runs inside the VM) or pressure stall percentages, which macOS
  does not have. Because the host cannot yet measure the VM, hoardable
  memory (`TOTAL`) does not add back what running jobs hold, as it does on
  Linux: it falls while a job runs. For the same reason idle cores count
  the CPU the VM uses, its jobs' included, as busy. See
  [Heartbeat metrics](linux-runner.md#heartbeat-metrics).

## Host tools

The runner runs git for every snapshot it receives, and limactl for its VM.
`allmyram install` and the runner at each start check both, so that a Mac
where every job would fail is refused up front.

| Tool | Found | Needs | Why |
|---|---|---|---|
| git | on the agent's `PATH`, which its plist sets to launchd's default for an agent, `/usr/bin:/bin:/usr/sbin:/sbin`: so `/usr/bin/git`, which runs the git of the developer directory `xcode-select -p` prints | 2.40 or later | the runner checks each snapshot for Git LFS paths with `git check-attr --source`, which git 2.40 added; every other git command and option the runner uses is in git 2.39 |
| limactl | at `--limactl`, never on `PATH` | Lima 2.3.0 or later | the VM's Lima template sets `minimumLimaVersion: 2.3.0`, the only Lima the runner is verified with |

- **Install** checks git as the agent will run it, on the agent's `PATH`
  and with none of your shell's other variables (`DEVELOPER_DIR`, for one,
  would pick another git), and limactl at `--limactl`, before it changes
  anything. A tool that is missing, fails `--version` or is too old stops it
  with exit status 1 and a message that says which (the `PATH` searched or
  the path given, or the tool's path and what `--version` said or the
  version it reported), the version needed and the fix. `--limactl` must
  name an executable file, by absolute path. A version it can't read is printed
  as a `warning:` and install goes on.
- **The runner**, at each start, checks before it serves anything. For a
  refusal it logs `host tools: refusing to start problem="..."`, waits a
  minute and exits, and launchd starts it again, so a fixed Mac is noticed
  within about a minute. An install waiting for the self-check reports
  `egress self-check: not reached: the runner refused to start over its host
  tools` and prints the line. A warning is logged as `host tools: warning`
  and the runner goes on.

An example refusal:

```
allmyram install: git 2.39.5 at /usr/bin/git is too old. The runner needs git 2.40.0 or later: it receives each snapshot with git receive-pack and checks it for Git LFS paths with `git check-attr --source`, which git 2.40 added. To fix it: /usr/bin/git runs the git of the developer directory that `xcode-select -p` prints. Point it at an Xcode with a newer git: `sudo xcode-select -s /Applications/Xcode.app/Contents/Developer`; without Xcode, install the Command Line Tools: `xcode-select --install`.
```

## `allmyram install`

| Flag | Meaning |
|---|---|
| `--join` | join by invite, read from the terminal or one line of stdin, never an argument, so `ps` and shell history never hold it; never kept |
| `--limactl PATH` | absolute path of limactl, Lima 2.3 or later |
| `--name NAME` | runner name; default the short host name, lowercased |
| `--host-key FILE` | use this host key and `FILE.pub`; a new key needs a new join |
| `--registries FILE` | registry allowlist, one `host[:port]` per line (`#` comments allowed), given to the VM's warden; read as [on Linux](linux-runner.md#allmyram-warden-install) |

`--limactl`, `--name`, `--host-key` and `--registries` are kept for reruns.
`install` first checks the [host tools](#host-tools), then waits up
to 5 minutes for the runner's egress self-check, counted from when the VM image is
ready: on a first start it first waits up to 40 minutes for the runner to download
the image. It exits 0 when the check
passed; 1 on a host tool the runner can't use, a failed join, a failed check (after the runner rebuilt the VM
and checked again), a stopped agent, no verdict in 5 minutes (or the image in 40), or any other
failure; and 2 when the runner hasn't joined.

## `runner.json` on a Mac

`install` writes it with `"backend": "lima"`. The runner refuses a Mac
`runner.json` that sets any of these:

| Field | Why |
|---|---|
| `staging_root`, `warden_socket`, `artifacts_root` | derived from `state_dir`; `artifacts_root` is `<state_dir>/artifacts` |
| `workspace_root` | the warden keeps workspaces on the VM's disk, out of the runner's reach |
| `proxy_listen` | the proxy runs in the VM |
| `jobs_cgroup`, `warden_cgroup` | the cgroups are in the VM, where the runner can't read them |
| `pads_root`, `pads_free_floor_bytes` | a Mac runner has no scratch pads yet |
| `vm_bin_dir` | the runner binary carries the VM's binaries |

`state_dir` and `limactl` must be absolute. The Mac adds:

| Field | Default | Meaning |
|---|---|---|
| `limactl` | required | absolute path of limactl |
| `vm_cpus` | 4 | the VM's CPUs |
| `vm_memory` | `8GiB` | the VM's memory, a Lima size |
| `vm_idle_stop` | `5m` | how long the VM stays up once no run has a sandbox |

## Logs

```sh
tail -f ~/Library/Logs/allmyram/runner.log
```

New `sendto: no route to host` lines during a run are a reason to check
macOS's Local Network privacy, which can stop the runner's sends to your
network. See [The runner is slow to
reach from the same network](../how-to/add-a-mac-runner.md#the-runner-is-slow-to-reach-from-the-same-network).

## Native macOS jobs

A runner installed with `--macos-only` accepts only `--target macos` jobs.
It requires no Lima installation, Linux images or Linux warm-up. A Linux
submission is refused, even when there is no native job running.

With both job types enabled, the following admission rules apply.

One runner process and name handle both Linux and macOS.
Linux remains the default. To select a native guest from the laptop, use
a client and runner with native job support.

```sh
allmyram run --runner macbook --target macos -- /usr/bin/xcodebuild -version
```

A native job runs its argument vector at the root of the submitted snapshot
in a fresh offline macOS VM. The VM has four virtual CPUs and 6 GiB of RAM,
which is all the memory a native job can have, whatever `HOARDABLE` says.
A native job takes no memory limit: `run` refuses `--memory` with
`--target macos`.

A native run's memory figure (`MEMORY` in `allmyram runs`,
`memory_peak_bytes` in its usage) is the largest of samples the runner
takes once a second while the job runs. Each sample sums the resident
memory of every guest process that was not running just before the job
started, leaving out the sampling call's own processes, so macOS itself is
left out and what launchd starts for the job is counted. A spike between
samples can be missed, a page shared between processes counts once for
each, and a system service that starts during the run is counted. A very
short job may have no figure. The samples also give the run's used
GiB-minutes. A native run measures no CPU: its `cpu_seconds` and core-minutes
are 0, and `run`'s usage line and Hoard leave CPU time out.

The runner stops idle Lima first. Active Linux jobs prevent a native start.
While the native VM is reserved, the runner refuses other starts. After
teardown, the next Linux job can start Lima again. There is no wait queue.

The command finds `ALLMYRAM_ARTIFACTS` in its environment, naming an
empty directory beside the workspace in the guest. What the job writes
there is archived when the run ends, before the guest is deleted: the
guest's `tar` streams the directory to the Mac, which keeps directories
and regular files, leaves out links and special files, and encrypts the
stream as it arrives, so only ciphertext reaches the Mac's disk, in
`macos-staging/<run>.artifacts.age`, which the runner then moves into
`artifacts/`. A file the guest's `tar` cannot
read, such as one the job made mode 000, is left out and the rest kept;
however many there are, the run counts one entry skipped for them. If
the directory has been replaced by a link, nothing is archived. Over
1 GiB of file content, or a `tar` stream over 2 GiB and 1 MiB, nothing
is kept.

The command runs in a process group of its own in the guest. When the
run ends, the runner first stops that group: `TERM`, then `KILL` to what
is left 5 seconds later. A cancelled job, one stopped at its time limit
or at the [free-space floor](linux-runner.md#the-free-space-floor), and
any processes a finished job left behind, end there, so nothing writes
to the directory while it is archived. A process that left the group (by
`setsid`, say) runs on until the guest is deleted. If the group can't be
stopped, nothing is archived and the run records "the job could not be
stopped, so its artifacts were not archived".

Only the command and optional `--time-limit` describe the native workload.
The time limit starts after VM preparation. The base must contain all
tools and dependencies. There is no network proxy, host mount, clipboard,
shared cache, service container, custom environment or signing identity
provided by the runner. The guest agent receives the workspace over a
virtual socket. The host discards guest Ethernet frames.

The runner stores the executable path in `tart-path`, VMs under `tart/`,
staged snapshots under `macos-staging/` and output under `macos-logs/`
inside its state directory. Native snapshots stay outside Lima's share.
The runner deletes each disposable VM during teardown. At startup it
stops and removes remaining local clones named like run IDs in its
private Tart home. Reserve this directory exclusively for allmyram.

Use a trusted host and base. A host owner can read the snapshot and alter
results. The guest's logged-in account can read anything baked into the
base. Do not include personal data or credentials. The fixed VM size
does not guarantee spare memory for the owner. The experiment does not
establish isolation against a malicious guest.
