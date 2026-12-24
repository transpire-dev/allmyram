# Linux runner

What `allmyram-warden install` sets up on a Debian 13 or Bazzite host, the
constraints between the parts, and the sink's files. To install one, see
[How to add a Linux runner](../how-to/add-a-linux-runner.md).

Install renders every unit and config from the templates in `deploy/linux`,
which the `allmyram-warden` binary carries, so a host needs no other files.
The Mac runner's VM image is built from the same templates.

## Services

| Unit | Runs as | Does |
|---|---|---|
| `allmyram-runner.service` | `allmyram-runner` | `allmyram runner`: serves clients over tailcat, keeps run records, repos and scratch pads, runs the egress proxy on `10.78.0.1:3128`, sends telemetry to the sink that dials it |
| `allmyram-containerd.service` | root | allmyram's own containerd 2.x, run from `/var/lib/allmyram/bin/<id>/` with `/etc/allmyram/containerd/config.toml`; its socket is `/run/allmyram/containerd/containerd.sock`, group `allmyram-warden`. Restarting it leaves running jobs alone (`KillMode=process`). Its drop-in `allmyram-containerd.service.d/50-egress-proxy.conf` sets `HTTP_PROXY` and `HTTPS_PROXY` to the egress proxy and unsets `NO_PROXY` and `no_proxy`, so image fetches, and the redirects registries answer with, go through the proxy's checks; while the runner, and with it the proxy, is down, every fetch that goes through it fails. Go sends `localhost` and loopback addresses to no proxy, so those are fetched directly, proxy or not |
| `allmyram-warden.service` | `allmyram-warden` | `allmyram-warden`: the only process that can reach containerd's socket; accepts requests only from the runner's uid. It requires and follows `allmyram-containerd.service`. It asks systemd to start and stop a slice for each job, so stopping or restarting it leaves running jobs alone |
| `allmyram.slice`, `allmyram-jobs.slice` | n/a | the slices the units above run in: `allmyram.slice` holds the warden and `allmyram-jobs.slice`, which holds one `allmyram-jobs-r_<16 hex>.slice` per running job, carrying that job's limits. The warden `Wants=` and follows `allmyram-jobs.slice`, so it exists from boot, before any job. The drop-in `allmyram.slice.d/50-yield-to-host.conf` sets `CPUWeight=idle` and `IOWeight=1` on `allmyram.slice`, so jobs, the warden and containerd yield to everything else on the host; the runner is in `system.slice` and does not. `IOWeight` has an effect only where a disk uses the BFQ scheduler or `io.cost` is on, and install prints a note when neither is so |
| `allmyram-egress.service` | root, oneshot | creates the jobs' bridge `allmyram-e0` (`10.78.0.1/24`) and loads `egress.nft`, at boot and on each install, then exits |
| `allmyram-sink.service` | `allmyram-sink` | `allmyram sink --name NAME`, on the machine that holds the sink: collects the runners' telemetry and answers the laptop's [queries](sink-queries.md) over it; installed by `allmyram-warden install --role sink`, with the sink's name rendered in |

`deploy/linux/allmyram-proxy.service` is for the
[Mac runner's VM](mac-runner.md#inside-the-vm), where the proxy runs apart
from the runner; install doesn't install it.

containerd runs as root. Every job runs under gVisor (`runsc`). Install
never enables Debian's `nftables.service`: it flushes every ruleset at boot.

allmyram's containerd shares no path with a containerd, Docker or Podman the
host already has. Its root, state, socket, shim sockets, CNI directories and
binaries all sit under `/var/lib/allmyram`, `/run/allmyram` and
`/etc/allmyram`, so both can run side by side. Install doesn't start, stop or
reconfigure the host's own.

## Files

| Path | Owner | Purpose |
|---|---|---|
| `/usr/local/bin/allmyram`, `allmyram-warden` | root, 0755 | copied from beside the `allmyram-warden` that ran install; the only allmyram files in `/usr/local/bin` |
| `/var/lib/allmyram/bin/<id>/` | root | containerd, runc, the CNI plugins (`cni/`) and gVisor (`runsc`, its shim, `gvisor-bin/`) as pinned in `deploy/components.toml`; `<id>` is derived from the pins. Older ones are removed once the units run on the new one, except one a running job's shim still uses |
| `/var/lib/allmyram/containerd` | root, 0711 | allmyram's containerd root: images, snapshots, metadata |
| `/var/lib/allmyram/cni` | root, 0700 | CNI's IP allocations (`networks/`) and result cache |
| `/var/lib/allmyram/fetch` | allmyram-fetch, 0700 | where gVisor's tarball is downloaded |
| `/run/allmyram/containerd` | root | containerd's state and `containerd.sock`; `shim-sockets/` holds gVisor's shim sockets |
| `/etc/allmyram/containerd/config.toml` | root, 0644 | CRI handlers `runc` and `runsc`, socket group `allmyram-warden`, `SystemdCgroup = true` so systemd makes each pod's cgroup, and every default path moved under allmyram's directories |
| `/etc/allmyram/containerd/runsc.toml` | root, 0644 | gVisor's flags for every pod, including `systemd-cgroup = "true"`; a container's writes to its own filesystem go to a file runsc makes in `<data dir>/warden/overlay` and unlinks at once (experiment 30) |
| `/etc/allmyram/cni/05-allmyram-egress.conflist` | root | network `allmyram-egress`: pods get `10.78.0.10` and up, no route out, no masquerade |
| `/etc/allmyram/egress.nft` | root, 0644 | the nft rules `allmyram-egress.service` loads |
| `/etc/systemd/system/allmyram-jobs.slice` | root, 0644 | the parent of every job's slice |
| `/etc/tmpfiles.d/allmyram-cni.conf` | root, 0644 | a boot-only systemd-tmpfiles rule (`r!`) that deletes the egress network's cached CNI results, `/var/lib/allmyram/cni/results/allmyram-egress-*`. A power loss can leave one 0 bytes, which makes containerd unable to remove its pod. Boot only, so a containerd restart keeps the live ones |
| `/etc/polkit-1/rules.d/50-allmyram.rules` | root, 0644 | lets the user `allmyram-warden`, and only it, start and stop units named `allmyram-jobs-r_<16 hex>.slice` through systemd (`org.freedesktop.systemd1.manage-units`, verbs `start` and `stop`); the rule filters on unit name and verb only and does not limit a unit's properties, which widens nothing, because `allmyram-warden` already holds containerd's socket, which is root-equivalent; the warden has no capabilities, so without the rule no job starts |
| `/etc/allmyram/install.json` | root, 0644 | what install was given and decided: the runner's name, GPU mode and free-space floor (when set), the data directory when it is not `/var/lib/allmyram`, the sink's name and owner key, and auto-update; a rerun keeps them |
| `/etc/allmyram/` | root, 0755 | the directory above: configs and keys; nothing in it is writable by allmyram's users |
| `/etc/allmyram/trust.json` | root:allmyram-runner, 0640 | the owner's public key, and the client node keys allowed to connect; written only by install, from a join the owner approved |
| `/etc/allmyram/warden.json` | root, 0644 | warden config, including the registry allowlist |
| `/etc/allmyram/registries` | root | the owner's registry allowlist, when `--registries` gave one |
| `/etc/allmyram/runner.json`, `runner-host-key` | root:allmyram-runner, 0640 | runner config and SSH host key |
| `/etc/sysctl.d/90-allmyram-udp-buffers.conf` | root, 0644 | raises `net.core.rmem_max` and `net.core.wmem_max` to 7340032; see [UDP buffer limits](#udp-buffer-limits) |
| `/var/lib/allmyram/runner/state` | allmyram-runner, 0700 | run records (each run's job without its or its services' environments), markers for egress probes in flight, tailcat identity, what the laptop sends signed (`host-cert.pub`, `revocations`, `sink-record`), and `telemetry/`: spill files and job-output read positions |
| `/var/lib/allmyram/runner/repos` | allmyram-runner, 0700 | one bare repo per client repo |
| `<data dir>/runner/pads` | allmyram-runner, 0700 | scratch pads: the versions of each named cache |
| `<data dir>/runner/artifacts` | allmyram-runner, 0700 | each run's artifacts, `<run>.age`: an archive encrypted to the key of the laptop that submitted the run, moved here from staging when the run ends. Deleted when that laptop confirms its fetch, when it expires (checked each minute), below the [free-space floor](#the-free-space-floor), or when the laptop's key is revoked; an archive no run record keeps is removed when the runner starts. Other files in the directory are left alone |
| `<data dir>/staging` | allmyram-runner:allmyram-stage, 2770 | the runner prepares each run's workspace here, and its artifacts directory, `<run>.artifacts`; the warden leaves a run's encrypted archive here, `<run>.artifacts.age`, for the runner to take |
| `<data dir>/warden/workspaces` | allmyram-warden, 0711 | a running job's workspace, moved here from staging by rename |
| `<data dir>/warden/overlay` | root, 0700 | [where gVisor keeps each container's root overlay](#the-data-directory): one unlinked file per running container, so it never lists anything |
| `<data dir>/warden/workspaces/.allmyram-probe` | allmyram-warden, 0755 | [the probe](#the-probe), written from the warden's own binary each time it starts and mounted in every job's container; install does not write it, and `uninstall --purge` removes it with the rest of `/var/lib/allmyram` |
| `<data dir>/warden/logs` | allmyram-warden, 0711; ACL: runner `x`, default runner and warden `rX` | CRI logs, written by containerd as root, one directory per run: the job's log and each service's. They stay after the run: `attach` serves a finished run's output from the job's log, and telemetry ships it to the sink. The runner has the warden delete a finished run's directory only [below the free-space floor](#the-free-space-floor), and the egress self-check's probe's once a check has passed |

`<data dir>` is `/var/lib/allmyram` unless install was given `--data-dir`; see [The data directory](#the-data-directory). On a data directory elsewhere, install also makes `<data dir>/runner` (allmyram-runner, 0700) and `<data dir>/warden` (allmyram-warden, 0755), and leaves `.allmyram-data-dir` in it.

On the sink:

| Path | Owner | Purpose |
|---|---|---|
| `/var/lib/allmyram-sink/state` | allmyram-sink, 0700 | `trust.json`, host and tailcat keys, host certificate, revocations, `runners.json` |
| `/var/lib/allmyram-sink/data` | allmyram-sink, 0750; files 0640 | hourly `logs-*.jsonl` and `metrics-*.jsonl`, readable by the `allmyram-sink` group |
| `/usr/local/bin/duckdb` | root, 0755; optional | the DuckDB CLI the sink runs to answer the laptop's [queries](sink-queries.md); `allmyram-warden install` does not install it |
| `/etc/sysctl.d/90-allmyram-udp-buffers.conf` | root, 0644 | as on the runner; see [UDP buffer limits](#udp-buffer-limits) |

### The data directory

`allmyram-warden install --data-dir PATH` sets `<data dir>`, which holds
everything a job fills: staging, workspaces, the warden's logs, scratch pads
and gVisor's root overlay files. It defaults to `/var/lib/allmyram`, which
lays out exactly as it always has. The paths below it are fixed (`staging`,
`warden/workspaces`, `warden/logs`, `warden/overlay`, `runner/pads`,
`runner/artifacts`), so they share one filesystem: a run's workspace moves
from staging to its workspace directory, a published pad from staging into
the pads store, and a run's artifacts archive from staging into the
artifacts store, all by rename.

Everything else stays in `/var/lib/allmyram`: run records, the runner's
keys and pushed repos (`runner/state`, `runner/repos`). With the data
directory on a filesystem of its own, a full data disk cannot stop run
records being saved; on the same filesystem (the default, or a directory
elsewhere on the root filesystem) it can. And allmyram's containerd, its image
store and snapshots (`containerd`), which are containerd's own territory.
Install does not move containerd's root, so the images jobs pull, the
files of a `VOLUME` an image declares (containerd makes them under its
root) and the layers of a container's root filesystem all count against
the filesystem holding `/var/lib/allmyram`, which the free-space floor does not watch.

What install checks about `PATH`, before it changes anything:

- It is absolute, clean, has no spaces, control characters, quotes, backslashes, `%` or `$`, and is not
  under `/home`, `/root`, `/run`, `/tmp`, `/var/tmp`, `/proc`, `/sys`,
  `/dev`, `/boot`, `/etc`, `/usr`, `/bin`, `/sbin`, `/lib` or `/lib64`, the
  places the units hide or the system owns. It is not `/`, not inside
  `/var/lib/allmyram` (or the sink's directory) and not a parent of it.
- It is a real directory, not a symlink. If it exists it is empty (a
  filesystem's `lost+found` aside) or holds `.allmyram-data-dir`, which
  install leaves in a data directory it has used; otherwise install refuses,
  because it gives the directories it makes inside (`staging`, `warden`,
  `runner`) their own owners and modes. A missing one is made, root-owned
  0755. An existing one keeps its owner and mode.
- A rerun that names another directory than the one recorded is refused when
  a runner is recorded, with the instruction to uninstall first. Install
  moves nothing and deletes nothing.

With a data directory other than `/var/lib/allmyram`, install adds the
drop-ins `/etc/systemd/system/allmyram-warden.service.d/50-data-dir.conf` and
`allmyram-runner.service.d/50-data-dir.conf`: each gives its unit
`RequiresMountsFor=` and `ReadWritePaths=` for the whole data directory, and
the warden's hides `<data dir>/runner` as it hides `/var/lib/allmyram/runner`.
A host that keeps the default has no drop-ins. On an SELinux host, install
makes the data directory equivalent to `/var/lib/allmyram` and
`<data dir>/warden/overlay` to containerd's `/var/lib/containerd`, and runs
`restorecon -R` on it. Uninstall removes the drop-ins and the rules; it keeps
the data directory and its recorded path. `uninstall --purge` removes what
install made in it (`runner`, `staging`, `warden`, `.allmyram-data-dir`) and
the directory itself only if that leaves it empty, so it never removes a
dataset's mount point.

gVisor's `overlay2 = "root:dir=<data dir>/warden/overlay"` puts each
container's root overlay in a file there, which runsc creates and unlinks at
once: `du` and containerd's writable-layer figure don't see it, `df` does,
and so does the probe's `statfs` of `/`. The file goes when the container
does. A job's `/tmp` is not in it: that is memory
([How allmyram runs](../explanation/how-allmyram-runs.md#where-a-containers-writes-go)).
Runs already going when install changes `runsc.toml` keep the overlay they
started with.

### The free-space floor

The runner keeps free space on the data directory's filesystem (the one
holding `staging_root`) above a floor.

| | |
|---|---|
| Measured | `statfs`: bytes available to unprivileged users |
| Default | the smaller of 10% of the filesystem and 40 GiB |
| Setting | `allmyram-warden install --data-free-floor-bytes N`, which writes `data_free_floor_bytes` to `runner.json`; 0 or none is the default |
| Unfetched artifacts | below the floor, at submit or at a reading while a run goes, the runner first deletes unfetched [artifacts](../explanation/how-allmyram-runs.md#artifacts) archives, nearest expiry first (only when `artifacts_root` is on the measured filesystem), reading again after each, until it is above the floor; each such run records its artifacts gone, `disk`. If that was not enough, it goes on to finished runs' logs |
| Finished runs' logs | next, it has the warden delete finished runs' CRI logs (`warden/logs/<run>`, the job's and its services'), oldest finished first, reading again after each, until it is above the floor; only runs that are over and torn down, and only logs on the measured filesystem. Each such run records `LogsRemoved`; `attach` then sends no output, then the run's end, and the client warns that the output was deleted to free disk space (if that record could not be written, `attach` fails with "output is no longer on this runner"). Telemetry stops shipping the run's output first, so what the sink had not yet received is not sent, even if the delete then fails. The warden's deletions in one pass share a 30 s deadline; what is left waits for the next reading. Only if that was not enough either is a submit refused or a run stopped |
| At submit | below the floor, a new run is refused before any record is made; a repeated idempotency key still returns its run |
| While a run goes | one reading each poll (`poll`, 1 s) while the runner owns runs; below the floor, every run it owns is stopped: state `Stopped`, reason `DiskFull`, exit code -1, a warning in the runner's log with the free and floor bytes, and no pads published. A job that exited between two readings may still be reported `DiskFull` |
| Not covered | the first part of a run: staging a workspace (bounded by `max_workspace_bytes`) and creating the sandbox, before the run is monitored; anything on the filesystem holding `/var/lib/allmyram` when the data directory is elsewhere (containerd's store, `VOLUME` files, run records, pushed repos); and bytes written between two readings. Nothing deletes run records, pushed repos or containerd's images, and nothing caps the size of one run's log |
| A reading that fails | is logged; the run is neither refused nor stopped |

The floor is a threshold sampled once a second, not a reserve: a job can
write past it before the next reading, and while the stop is under way, so a
floor under a few hundred MiB leaves little room. With the data directory
at its default, run records share its filesystem and a disk that fills past
the floor can still stop them being saved; give `--data-dir` its own
filesystem to keep that from happening.

`install` writes `runner.json` from its template and the floor from
`install.json`: `--data-free-floor-bytes N` sets it and a rerun without the
flag keeps it. `--data-free-floor-bytes 0` puts back the default and removes the
key from `runner.json`. A hand edit of `data_free_floor_bytes` in `runner.json`
does not survive the next install, which rewrites the file: set the floor with
the flag. Changing the floor rewrites `runner.json`, so install restarts the
runner and its running jobs end as `RunnerRestarted`; installing again with the
same floor leaves `runner.json` as it is, so the floor alone causes no restart.
An install that changes a file the runner reads at start, such as its binary,
still restarts it. An older build's installer does not know the
floor and rewrites `install.json` without it. Before a rollback to such a build, note the
floor (`grep data_free_floor_bytes /etc/allmyram/install.json`; no line means the default),
and after the upgrade back give that number to `--data-free-floor-bytes` again. The runner logs the floor it keeps when it starts (`free-space
floor`, with `floor_bytes` and `configured`), and install prints the floor it
wrote (on a runner that has not joined yet, it says the floor applies once the runner has joined); both are readable without reading `runner.json`.

The pads' own floor, `pads_free_floor_bytes`, is separate: pads delete old
versions as they publish to stay above it.

What a client sees:

| When | Message | Exit status |
|---|---|---|
| refused at submit | `allmyram: runner "smaug": the runner's disk is nearly full (12.3 GiB free; the runner keeps 40.0 GiB free for its own use); try again when space has been freed`; the client asks twice, a second apart, then gives up | 125 |
| stopped while running | `allmyram: run r-... was stopped because runner "smaug"'s disk was nearly full`; `allmyram status` shows `reason` `DiskFull` | 123 |

The sink's `run_ends` carries `reason` `DiskFull`.

### UDP buffer limits

The runner and the sink talk over tailcat, which asks for 7340032-byte UDP
socket buffers. Forcing that size past the host's limit needs
`CAP_NET_ADMIN`, which allmyram's services never get because it could rewrite
the egress rules, so the kernel caps each buffer at `net.core.rmem_max` and
`net.core.wmem_max`. Install, for either role, raises each limit below
7340032 to 7340032 at once, through `/proc/sys`, and prints one line when it
does. It never lowers a limit: the limits are the host's, shared with
everything on it.
A runner or sink already running gets the larger buffers when its sockets
are next opened, at the latest when it restarts.

The drop-in `/etc/sysctl.d/90-allmyram-udp-buffers.conf` keeps the raised
limits after a reboot and names only the limits install raised. `90` sorts
after the distribution's defaults, so it takes effect, and before
`99-sysctl.conf`, so a limit set in `/etc/sysctl.conf` still wins. A rerun
keeps the drop-in while it is what holds a limit at 7340032, and removes it
once the host sets both limits at or above that itself.

## Constraints

- `staging` and `warden/workspaces` must stay on one mount, on the host and
  in the warden's mount namespace: the warden moves a workspace between them
  with rename(2), which fails across mounts. Each `ReadWritePaths=` entry is
  its own bind mount, so both units name the data directory whole
  (`/var/lib/allmyram`, or the `--data-dir` drop-in's).
- `runner/pads` must be on the same filesystem as `staging`: publishing a
  pad renames a clone from staging into it.
- Two paths have no containerd setting that moves them, so
  `allmyram-containerd.service` binds allmyram's directories over them, in
  its own mount namespace (`BindPaths=`): `/var/lib/allmyram/cni` over
  `/var/lib/cni` (libcni's result cache) and
  `/run/allmyram/containerd/shim-sockets` over `/run/containerd/s` (the
  sockets of gVisor's shim, which is built against an older containerd
  library that ignores containerd's `socket_dir`; experiment 31). The
  host's directories are never written, except that systemd creates the
  empty mount point `/run/containerd/s`, on a tmpfs that goes at reboot.
  Pods' mounts and network namespaces exist only in that namespace.
- On a host with SELinux enabled (Bazzite), install gives allmyram's paths
  the labels the container policy gives containerd's, with equivalence rules
  (`semanage fcontext -a -e`, for example `/var/lib/allmyram/containerd`
  as `/var/lib/containerd` and `/run/allmyram/containerd` as
  `/run/containerd`) and `restorecon`, and checks that allmyram's containerd
  runs as `container_runtime_t`. Uninstall removes the rules. No policy
  module is loaded (experiment 31). Debian 13 has SELinux off, and install
  skips all of this there.
- The warden unit hides `/var/lib/allmyram/runner` (`InaccessiblePaths=`).
  Elsewhere under `/var/lib/allmyram`, file modes keep each unit out of what
  it doesn't own.
- Scratch pads are copy-on-write clones only on ZFS, btrfs or XFS with
  reflinks. Elsewhere, ext4 included, the runner copies each pad in full,
  each copy taking the pad's full size on disk, and logs a warning.
- `allmyram-warden`, containerd's socket group, is root-equivalent; only the
  warden's user is in it. Install fails if it finds the runner's user
  there.
- Staging and the workspaces belong to the group `allmyram-stage`, which
  only the runner and the warden are in.
- A job runs as `allmyram-runner` and owns its `/workspace`. When a job's
  chmod or chgrp makes a Stop fail, the runner restores the directory's mode
  and group and asks again; the warden never changes a path a job controls.
- `allmyram-warden.service` runs in `allmyram.slice`. The warden has no
  capabilities: for each job it asks systemd, over the system bus, to start
  a slice `allmyram-jobs-r_<16 hex>.slice` under `allmyram-jobs.slice`
  carrying the job's limits, and containerd and runsc put the pod in it. The
  polkit rule in `50-allmyram.rules` is what lets it, for those unit names
  only. The slices are outside the warden's cgroup, so a warden restart
  leaves jobs running. `runner.json` names the jobs' cgroup
  (`jobs_cgroup`, `/sys/fs/cgroup/allmyram.slice/allmyram-jobs.slice`) and
  the warden's (`warden_cgroup`,
  `/sys/fs/cgroup/allmyram.slice/allmyram-warden.service`).
- Stopping the runner stops its jobs and records them `RunnerRestarted`;
  `TimeoutStopSec=150` leaves room for that: a run's calls to the
  warden take at most about 65 s, all runs at once, plus the time to delete
  its staged files; the runner then gives the sink up to 5 s to confirm what
  telemetry still holds. A sandbox that couldn't be
  stopped is retried at the next start, with a reminder in the log every
  ten minutes while it keeps failing.
- The runner and the client refuse to start while `TS_DEBUG_ADDR` is set:
  tailcat then logs connection info, pre-shared key included, outside
  allmyram's log filter.

## Host tools

The runner runs git, from its `PATH`, for every snapshot it receives.
`allmyram-warden install` (for a runner) and the runner at each start check
it, so that a host where every job would fail is refused up front.

| Tool | Found | Needs | Why |
|---|---|---|---|
| git | on the runner's `PATH`, which its unit sets to systemd's own `PATH` for services, `/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin` | 2.40 or later | the runner checks each snapshot for Git LFS paths with `git check-attr --source`, which git 2.40 added; every other git command and option the runner uses is in git 2.39 |

- **Install** checks the first git on that `PATH` before it changes
  anything. A git that is missing, fails `git --version` or is too old stops
  it with exit status 1 and a message that says which (the `PATH` searched,
  or the git's path and what `--version` said or the version it reported),
  the version needed and the fix. A version it can't read is printed as a
  `warning:` and install goes on.
- **The runner**, at each start, checks before it serves anything. For a
  refusal it logs `host tools: refusing to start problem="..."`, waits a
  minute and exits, and systemd starts it again, so a fixed host is noticed
  within about a minute. An install waiting for the self-check reports
  `egress self-check: not reached: the runner refused to start over its host
  tools` and prints the line. A warning is logged as `host tools: warning`
  and the runner goes on.

An example refusal:

```
git 2.39.5 at /usr/bin/git is too old. The runner needs git 2.40.0 or later: it receives each snapshot with git receive-pack and checks it for Git LFS paths with `git check-attr --source`, which git 2.40 added. To fix it: install git 2.40 or later with the distribution's package manager.
```

## `allmyram-warden install`

```
sudo allmyram-warden install [--role runner|sink] [--join] [--name NAME] [flags]
```

Run it as root, from a directory holding `allmyram` and `allmyram-warden`
(`just build-linux` makes both for amd64). Containerd, runc and the CNI
plugins come inside `allmyram-warden`; install downloads gVisor as
`allmyram-fetch` and checks it. It installs the role named, a runner by
default; one host can hold both roles. On such a host, installing one role
replaces `/usr/local/bin/allmyram`, and install restarts the other role's unit if it is running and started before the replacement (a runner's jobs then end as `RunnerRestarted`). Install lists that unit under `restarted:` and in its status section.

| Flag | Kept by a rerun | Meaning |
|---|---|---|
| `--role runner\|sink` | n/a | what the host does for the owner; default `runner`. On a host whose only role is a sink, install without `--role` refuses and asks for `--role sink` (update the sink) or `--role runner` (add a runner) |
| `--join` | no | join by invite, read from the terminal or one line of stdin |
| `--name NAME` | yes | host name, the host certificate's principal; default the short hostname. On a joined host a new name needs `--join` too |
| `--host-key FILE` | yes | use this host key (and `FILE.pub`) instead of generating one; a new host key needs a new join, so the stored host certificate is dropped (runner only) |
| `--registries FILE` | yes | registry allowlist, one `host[:port]` per line, `#` comments allowed: a host of ASCII letters, digits, dots and hyphens that starts and ends with a letter or digit (an internationalized name in its `xn--` form), and a port of at most five digits (runner only) |
| `--data-dir PATH` | yes | where job data lives; default what `install.json` records, else `/var/lib/allmyram`. See [the data directory](#the-data-directory); changing it on an installed runner is refused until `uninstall` (runner only) |
| `--data-free-floor-bytes N` | yes | the free space, in bytes, the runner keeps on the data directory's filesystem; `0` puts back the default (the smaller of 10% and 40 GiB); default what `install.json` records, else the default. Must be a whole number, 0 or more; checked before anything changes. See [the free-space floor](#the-free-space-floor) (runner only) |
| `--gpu auto\|off` | yes | GPU use for jobs (default: what `install.json` records, else `auto`); stored, and doesn't set GPUs up yet (runner only) |
| `--auto-update on\|off` | yes | update allmyram automatically; stored, and nothing acts on it yet |

Flags that apply only to a runner are refused with `--role sink`.

A runner needs polkit's `pkcheck` on `PATH` and its rules directory
`/etc/polkit-1/rules.d`, which install does not create; install refuses
without either and says which.
Installing over a host that ran the earlier layout, with jobs under the
warden's own cgroup, stops the runner (which records its active runs as
`RunnerRestarted`), removes every pod, prints `ended the old layout's jobs:
removed N pods`, and starts the runner again.

Without `--registries` the warden allows docker.io, ghcr.io, gcr.io,
quay.io, registry.k8s.io and us-docker.pkg.dev. Install checks every input and fact about the
host before it changes anything, then works in this order: users,
directories, binaries, SELinux labels, config files, services, the egress
self-check. A rerun after any interruption finishes the job, restarting
only the units whose files, or binaries, are newer than their last start.

Exit status, for a runner: 0 when the egress self-check passed; 1 on a
failure, a [host tool](#host-tools) the runner can't use, a failed
self-check, one that couldn't run, or none within 5 minutes; and 2 on a usage error, or when everything but the runner is
installed and the host hasn't joined. For a sink: 0 when it is joined and
running, 1 on a failure, and 2 on a usage error or when it hasn't joined
(its unit stays disabled and stopped).

## `allmyram-warden uninstall`

```
sudo allmyram-warden uninstall [--role runner|sink] [--purge]
```

Removes what install added, for the role named or for every role
`install.json` records. The runner's teardown goes in this order: stop the
runner, remove the jobs' pods through allmyram's containerd, stop the warden,
containerd, egress, `allmyram-jobs.slice` and `allmyram.slice`, remove the
unit files, the polkit rule and the tmpfiles rule, stop any
process still running from `/var/lib/allmyram/bin`, delete the nft tables
and the `allmyram-e0` bridge, remove the binaries directory, containerd's
root and `/run/allmyram` (unmounting what is mounted there), and remove the
SELinux rules. The sink's teardown stops and removes its unit. The
binaries in `/usr/local/bin` and the UDP buffer drop-in in `/etc/sysctl.d`
go once no role is left. The raised buffer limits stay in effect until the
next reboot, when the distribution's own `sysctl.d` settings apply again. Every step checks the
host first, so a rerun finishes an interrupted run, and `install.json`
changes last.

Without `--purge` it keeps `/etc/allmyram`, the rest of `/var/lib/allmyram`
and the users, so a reinstall needs no new join. `--purge` also removes the
role's settings, keys, data and users, and, once no role is left,
`allmyram-fetch`, all of `/var/lib/allmyram` and `/etc/allmyram`. It exits 0
when done or when nothing is installed, 1 on a failure, and 2 on a usage
error.

## `runner.json`

Install writes it. Durations are Go durations such as `"2h"`; sizes are
bytes.

| Field | Default | Meaning |
|---|---|---|
| `name` | required | the runner's name |
| `state_dir`, `repo_dir`, `staging_root`, `workspace_root` | required | the directories above; install writes `staging_root` and `workspace_root` under the data directory and the other two under `/var/lib/allmyram` |
| `warden_socket` | required | the warden's unix socket |
| `trust_file` | required | `trust.json` |
| `host_key` | required | the SSH host private key |
| `pads_root` | | the scratch pads directory; without it the runner refuses jobs that ask for pads |
| `artifacts_root` | `<state_dir>/artifacts` | where the runner keeps runs' encrypted artifacts archives. Install writes `<data dir>/runner/artifacts`, on the staging root's filesystem, so storing an archive is a rename and it counts against the free-space floor; elsewhere the runner copies the archive in. If the runner cannot make it, jobs still run, and each run that kept files records that they could not be stored |
| `default_time_limit` | `2h` | for jobs that set none |
| `proxy_listen` | `10.78.0.1:3128` | the egress proxy's address |
| `max_push_bytes` | 2 GiB | largest single push |
| `max_workspace_bytes` | 8 GiB | largest snapshot: the sum of its files' sizes plus the regular files under its workspace's `.git` |
| `max_workspace_entries` | 500000 | most files, directories and symlinks in a snapshot, plus the entries of its workspace's `.git` |
| `pads_free_floor_bytes` | smaller of 10% and 40 GiB | free space pads leave on their filesystem |
| `data_free_floor_bytes` | smaller of 10% and 40 GiB | the [free-space floor](#the-free-space-floor) on the filesystem holding `staging_root`; 0 is the default. Install writes it from `--data-free-floor-bytes` |
| `owner_reserve` | 4 GiB | memory never counted as hoardable in heartbeats |
| `zfs_cache_share` | 0.5 | share of the ZFS cache above its floor counted as hoardable in heartbeats |
| `jobs_cgroup`, `warden_cgroup` | | cgroups read for jobs' and the warden's use |
| `heartbeat_interval` | `30s` | how often the runner sends a heartbeat |
| `telemetry_spill_cap` | 64 MiB | most telemetry spilled to disk; at least 2 MiB |
| `ntp_server` | `pool.ntp.org` | NTP server for checking the runner's clock; `off` never asks |

## `warden.json` GPU section

Install writes `warden.json` without a `gpu` section, so GPU jobs are
unavailable on runners it installs. GPU support (plan 2) will add the GPU
handler to allmyram's containerd and give the warden these settings in
`/etc/allmyram/gpu.json` in place of this section. A section added by hand
names a handler that containerd's rendered config lacks, and the next
install removes it (see
[How to give a runner a GPU](../how-to/give-a-runner-a-gpu.md)). The warden
reads these fields today:

| Field | Meaning |
|---|---|
| `runtime_handler` | a containerd CRI handler running `runsc` with nvproxy; the warden refuses GPU jobs unless its runtime type is `io.containerd.runsc.v1`, which rules out NVIDIA's runc-based `nvidia` handler |
| `cdi_device` | the GPU's name in nvidia-container-toolkit's CDI spec |
| `driver` | the NVIDIA driver the handler was checked against; GPU jobs are refused while another is loaded |

## The probe

`allmyram-probe` is a static program, built from the same commit as the warden
and carried inside the `allmyram-warden` binary
(`internal/probebin`): there is nothing to download or install for it, and it
can't be another version than the warden's. The warden writes it to
`warden/workspaces/.allmyram-probe` each time it starts, replacing the last
one atomically, and mounts that file read-only at `/.allmyram-probe` in
the job's own container (never in a service's). A warden built without
it, or whose probe came from another commit, mounts nothing and says so in
its journal; runs then report no figures for what a job left behind and the
job's uid gets no passwd or group entry (below), and nothing else changes. `/.allmyram-probe` is not available as a pad path, nor is `/.allmyram-artifacts`, where the job's own container sees its artifacts directory.

What a job can see of it: a read-only file `/.allmyram-probe`, and, while a
measurement runs, a process of that name in its process list for a
fraction of a second (a walk, up to 6 seconds), running as the job's user
with no capabilities. The job's command and first process are as written.
The probe's output goes to the warden, never to the job.

The probe has one more command, `accounts`. When a run is created, before
the job's container starts, the warden starts a short container of the job's
image in the run's pod, running `/.allmyram-probe accounts` with the probe
mounted read-only and nothing else (the job's uid and gid, no capabilities,
no new privileges, no workspace). It prints the image's `/etc/passwd` and
`/etc/group` as JSON, and the warden writes copies with the job's uid and gid
added ([the job's user](compose.md#the-jobs-user-and-group)). The image's
files are read inside the sandbox only, never by the warden. A warden with
no probe starts no such container and logs that the job's uid has no entry.

The runner asks the warden for a measurement of each running job:

| | Totals | Walk |
|---|---|---|
| What it reads | `statfs` of `/` and `/tmp`: bytes used, exact | a walk of `/` and `/tmp` naming the 5 largest directories of each (each directory directly under `/` or `/tmp`, with all below it; a file directly in either is never named) |
| When | every 10 seconds (`probeEvery`) | when `/tmp` or `/` holds over 256 MiB and has grown since the last walk, and at least a minute after the last (`walkEvery`) |
| Cost | about 40 ms to start the process | up to 3 seconds per root, of the job's own CPU, and fewer than 2 million entries |
| Counts | what gVisor holds, in whole pages | only what changed after the job's container started, so the image's own files are left out; allocated bytes, which undercount small files in `/tmp` |

Probes never overlap for one run, and a probe that fails, times out or
finds the container gone is a missing sample: it never fails the run. The
runner logs the first failure of a run. The totals are the source of every
figure; the walk is the source of every directory name. The runner keeps
the largest total seen of each, and the directory names from the walk
nearest each peak. A walk stops at 3 seconds or 2 million entries per root
and says so, and the names it found are then lower bounds.

Totals are of two filesystems: `/` (the root overlay) and `/tmp` when it is
a tmpfs of its own. Both are gVisor's, which makes `/tmp` its own tmpfs only
when the image's `/tmp` is empty and the image declares no `VOLUME` there;
with files in it, `/tmp` is part of the root overlay and counts as disk.
Other mounts, such as a `VOLUME` in the image (at `/tmp` too, whatever the
image has there), are in neither figure.

The intervals and the 256 MiB threshold are constants in the runner, not
settings. The runner sends the two peaks, never directory names, to the sink:
`run_ends` has `tmp_peak` and `overlay_peak`. It sends a run's artifacts as
two counts, `artifact_files` and `artifact_bytes`, never a name.

## Heartbeat metrics

The runner sends the sink these OTLP metrics every `heartbeat_interval`. A
heartbeat taken when the host can't be read leaves out the host and process
memory metrics (those marked "host" below) instead of sending zeros. A
[Mac runner](mac-runner.md) sends the same metrics, less those marked
"Linux", and adds its memory pressure level.

| Metric | Unit | Meaning |
|---|---|---|
| `allmyram.runner.uptime` | `s` | how long the runner has run |
| `allmyram.host.memory.pressure` | `%` | memory pressure stall, 10-second average; `window` is `some` or `full` (host, Linux) |
| `allmyram.host.cpu.pressure` | `%` | CPU pressure stall, `some`, 10-second average (host, Linux) |
| `allmyram.host.memory.pressure_level` | `{level}` | macOS's memory pressure level: 1 normal, 2 warn, 4 critical (host, Mac only) |
| `allmyram.host.memory.hoardable` | `By` | memory the runner lends to jobs in all, counting what running jobs hold; see below (host) |
| `allmyram.host.memory.available_for_jobs` | `By` | memory left for new jobs; see below (host) |
| `allmyram.host.cpu.idle_cores` | `{core}` | average idle cores since the last heartbeat whose host CPU ticks advanced (the one before, unless ticks repeated), counting the cores jobs used as idle, except on a Mac, where the CPU its VM uses, jobs included, counts as busy; left out of the first heartbeat, and of one whose host CPU tick counters did not advance since the last (host) |
| `allmyram.host.memory.hoardable_gib_minutes` | `GiBy.min` | the previous reading's hoardable memory times the minutes since it; a delta sum (host) |
| `allmyram.host.cpu.idle_core_minutes` | `{core}.min` | idle cores times the minutes since that same heartbeat; 0 when `idle_cores` is left out; a delta sum (host) |
| `allmyram.runner.memory` | `By` | the runner's resident memory; on a Mac, its physical footprint (host) |
| `allmyram.warden.memory` | `By` | the warden's memory (host, Linux) |
| `allmyram.shipper.ram` | `By` | telemetry held in the RAM buffer |
| `allmyram.shipper.spill` | `By` | telemetry spilled to disk |
| `allmyram.shipper.oldest_age` | `s` | roughly how long the oldest record the sink hasn't confirmed has waited; it can overstate or understate that |
| `allmyram.shipper.dropped` | `{record}` | records dropped past `telemetry_spill_cap`; a delta sum |
| `allmyram.run.memory` | `By` | memory of each running run, by `run_id`; present while runs exist |
| `allmyram.run.cpu_time` | `s` | CPU time of each running run, by `run_id`; present while runs exist |

Hoardable memory is `MemAvailable`, plus `zfs_cache_share` of the ZFS cache
size above its minimum (`c_min`), plus the memory jobs hold that can't be
reclaimed (their anonymous, shared, kernel and socket memory), less
`owner_reserve`. It is never negative and never more than the host's memory
less `owner_reserve`. Because it counts what jobs hold, it stays level as
they take memory: it is the measure of how much memory the runner offers,
which the sink's `usage` query compares use against, not of what is left.

Memory available for jobs is what is left: `MemAvailable`, plus
`zfs_cache_share` of the ZFS cache above `c_min`, less `owner_reserve`
(again never more than the host's memory less `owner_reserve`), less what
running jobs may still take: the sum of their memory limits less the
memory they hold that can't be reclaimed, read from `jobs_cgroup`. Their
page cache is not credited, since `MemAvailable` already counts it as free
and a job can trade it for memory of its own as it grows. Without
`jobs_cgroup` the whole of every limit is reserved. A job reserves its
limit from the moment the runner records it, before its sandbox exists,
so jobs submitted together don't count the same memory twice; it gives the
reservation up once its sandbox is stopped, however it ends. The figure is
never negative. The runner reports it; it does not refuse jobs by it.

## Telemetry buffering

The runner keeps records the sink hasn't confirmed in RAM, and spills them
to two files in `telemetry/` once they pass 1 MiB or the oldest has waited
30 s (checked as records are added and batches taken, so a quiet buffer can
hold them longer). The files share `telemetry_spill_cap` equally. Past the cap it drops the oldest and
counts them in `allmyram.shipper.dropped`.

- A stopping runner gives the sink 5 s to confirm what it holds, then
  writes the rest to a spill file for its next start.
- The runner doesn't save how far the sink has confirmed a spill file. A
  restart during a backlog sends the leftover file again from its start,
  including the part the sink confirmed: normally up to half of
  `telemetry_spill_cap` (32 MiB by default), and more if the cap was lowered
  since the file was written. The sink's files can then hold the
  same record twice.
- If `telemetry/` can't be opened at start, the runner logs an error once
  and runs without telemetry, retrying every `heartbeat_interval`. A
  run's job output is followed if its log path is first reported while
  the buffer is open and a sink is set, or if the run has a read position
  saved from before that the recovery kept (retiring the sink during the
  outage clears them); a path reported during the outage is skipped.

## Logs

The runner's journal holds any [host tool](#host-tools) problem, every
egress proxy decision and each self-check result (with its detail only for a check that failed); those stay in the journal only. Lines from the runner's handling of
runs, at Info and above, also go to the sink.

```sh
sudo journalctl -u allmyram-runner    # add -f to follow
sudo journalctl -u allmyram-warden
sudo journalctl -u allmyram-sink
```
