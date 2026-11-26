# Installing a Linux runner

`install.sh` turns a Debian 13 host into an allmyram runner. It is the only
step that runs as root. Afterwards nothing allmyram ships runs as root:

- `allmyram-runner.service` runs `allmyram runner` as user `allmyram-runner`.
  It serves clients over tailcat, keeps run records and repos, and runs the
  egress proxy on `10.78.0.1:3128`.
- `allmyram-warden.service` runs `allmyram-warden` as user `allmyram-warden`.
  It is the only process that can reach containerd's socket, and it accepts
  requests only from the runner's uid.
- `allmyram-egress.service` is a oneshot that creates the jobs' bridge
  `allmyram-e0` (`10.78.0.1/24`) and loads `egress.nft`, so a job's only way
  out is the proxy. It runs `ip` and `nft` as root at boot (and on each
  install) and exits; nothing of it stays running. Debian's
  `nftables.service` is never enabled: it flushes every ruleset at boot.

containerd itself runs as root, as Debian ships it; every job runs under
gVisor (`runsc`).

## What it sets up

| Path | Owner | Purpose |
|---|---|---|
| `/usr/local/bin/allmyram`, `allmyram-warden` | root, 0755 | from `just build-linux` |
| `/usr/local/bin/runsc`, `containerd-shim-runsc-v1`, `gvisor-bin/` | root | gVisor release-20261116.0, checked against a pinned sha512 |
| `/etc/containerd/config.toml` | root | from `containerd-cri-1.7.toml`: CRI handlers `runc` and `runsc`, socket group `allmyram-warden` (root-equivalent: only the warden's user is in it) |
| `/etc/cni/net.d/05-allmyram-egress.conflist` | root | network `allmyram-egress`: pods get `10.78.0.10`+, no route out, no masquerade |
| `/etc/allmyram/` | root, 0755 | configs and keys; nothing in it is writable by allmyram's users |
| `/etc/allmyram/trust.json` | root:allmyram-runner, 0640 | the owner's public key, the client node keys allowed to connect and the tailnet peer for the egress self-check; written only by `allmyram install-step`, from a join the owner approved |
| `/etc/allmyram/warden.json` | root, 0644 | warden config, including the owner's registry allowlist |
| `/etc/allmyram/runner.json`, `runner-host-key` | root:allmyram-runner, 0640 | runner config and SSH host key |
| `/var/lib/allmyram/runner/{state,repos,pads}` | allmyram-runner, 0700 | run records, markers for egress probes in flight, tailcat identity, pushed repos, and the two things only the owner key can sign: `host-cert.pub` and `revocations`; `pads` holds the scratch pads, the versions of each named cache a job asked for |
| `/var/lib/allmyram/staging` | allmyram-runner:allmyram-stage, 2770 | the runner prepares each run's workspace here |
| `/var/lib/allmyram/warden/workspaces` | allmyram-warden, 0711 | a running job's workspace (moved here by rename from staging) |
| `/var/lib/allmyram/warden/logs` | allmyram-warden, 0711 (ACL: runner x, default runner and warden rX) | CRI logs; containerd writes them as root, the default ACL keeps them readable by the warden and the runner, who reach them by path |

`staging` and `warden/workspaces` must stay on one mount, both on the host
and inside the warden's mount namespace: the warden moves a workspace
between them with rename(2), which fails across mounts. That is why the
warden unit's `ReadWritePaths=` names `/var/lib/allmyram` whole (each entry
becomes its own bind mount); file modes keep the warden out of `runner/`.

The runner unit names `/var/lib/allmyram` whole too, for the same reason:
publishing a pad renames a clone from `staging` into `runner/pads`. File
modes still keep the runner out of everything it doesn't own.

Scratch pads are copy-on-write clones only where `/var/lib/allmyram` is on
ZFS, btrfs or XFS (with reflinks). On any other filesystem, ext4 included,
the runner copies pads byte for byte and logs a warning; jobs still run, more
slowly and with each pad's full size on disk. To put the directory on ZFS, run
`move-to-zfs.sh` (see its header; it needs the units stopped, and does that
itself).

A job runs as `allmyram-runner`, so it owns its `/workspace` and can chmod or
chgrp it, taking away the group write the warden needs to move it back to
staging. When that makes a Stop fail, the runner, as the directory's owner,
puts its mode and group back and asks again; the warden never changes a
path a job controls. Staging and the workspaces belong to the group
`allmyram-stage`, which only the runner and the warden are in (each unit's
`SupplementaryGroups=`), and the runner unit's `ReadWritePaths=` covers `/var/lib/allmyram`; file
modes still keep it from changing anything there it doesn't own. The runner is never in `allmyram-warden`, containerd's socket
group, and `install.sh` fails if it finds it there.

Stopping the runner stops its jobs and records them `RunnerRestarted`; the
unit's `TimeoutStopSec=150` leaves room for that. A job whose sandbox could
not be stopped is retried at the next start, and the runner logs a reminder
every ten minutes while a teardown keeps failing.

cgroups: `allmyram-warden.service` runs in `allmyram.slice` with
`Delegate=yes`, so it owns
`/sys/fs/cgroup/allmyram.slice/allmyram-warden.service`. systemd starts the
warden in the leaf `warden/` beneath it, and each job gets a cgroup under
`jobs/` carrying its limits, which containerd uses as the pod's
`cgroup_parent`.

## Owner steps

A runner joins the owner's hoard by invite: the laptop and the runner swap
what they need to trust each other over a one-time connection, and the owner
approves it by comparing a fingerprint on both screens. No certificate or key
is copied by hand.

On the laptop, once. The owner key must be a key in an ssh-agent that asks
for the owner on every use, such as a Secretive key with current biometry
(Touch ID). The key never leaves the agent.

```sh
just build-linux        # dist/linux-amd64/{allmyram,allmyram-warden}
SECRETIVE=~/Library/Containers/com.maxgoedjen.Secretive.SecretAgent/Data/socket.ssh
SSH_AUTH_SOCK=$SECRETIVE ssh-add -l   # find the owner key's SHA256:... fingerprint
allmyram init --agent-socket $SECRETIVE --owner-key SHA256:...   # two Touch ID prompts
```

`--agent-socket` names the ssh-agent that holds the owner key; `init` saves
it in `client.json`, and every later command asks that agent. Without it,
allmyram uses `$SSH_AUTH_SOCK` each time, which is usually the system agent,
not Secretive's.

A laptop set up before joins existed (with `ca.pub` and `client.pub` in
`~/.config/allmyram`) moves over with the same `init`:

- `allmyram` refuses a laptop directory others can read: run
  `chmod 700 ~/.config/allmyram` if `ls -ld ~/.config/allmyram` shows it
  looser.
- If `client.json` has a `ca_public_key` line, delete it first: `init`
  refuses a config with fields it does not know.
- `init` drops every runner from `client.json` and lists them; each must
  rejoin with `allmyram invite` and `install.sh --join`, as below.
- Nothing reads `ca.pub` or `client.pub` any more: delete them. The old CA
  directory (`~/.config/allmyram-ca`) is unused too once every runner has
  rejoined.

Copy `deploy/linux/`, the two binaries and gVisor's tarball to the host:

```sh
curl -fsSLO https://storage.googleapis.com/gvisor/releases/release/20261116.0/x86_64/gvisor.tar.zstd
ssh smaug mkdir -p allmyram-install
scp deploy/linux/* dist/linux-amd64/allmyram dist/linux-amd64/allmyram-warden gvisor.tar.zstd smaug:allmyram-install/
```

To add a runner, on the laptop:

```sh
allmyram invite
```

It prints an invite, a secret that is good for 15 minutes and one
connection, and waits. On the host, run the script and paste the invite when
it asks (it reads the invite from the terminal, or one line of stdin, never
from an argument, so `ps` and shell history never hold it):

```sh
sudo bash ~/allmyram-install/install.sh --name smaug --join
```

The script checks the invite's form first, so a bad paste fails before
anything is installed. It then installs everything, and the join prints a
fingerprint on the host. Check that the laptop shows the same fingerprint
and the right runner name, then approve on the laptop (with Touch ID only
when the day key needs renewing). The laptop
signs the runner's 30-day host certificate and records the runner in
`client.json`; the host saves its trust settings and starts the runner.
When the laptop has a sink, the invite then waits, up to 2 minutes, for the
runner to answer, and gives it the sink record so the sink can collect from
it at once; a runner that doesn't answer in time gets the record the next
time the laptop connects to it.

`--join` is never remembered: pass it for every join and every rejoin (to
move a runner to a new owner key, or after `allmyram init --new-owner`). A
host installed before joins existed has no `trust.json`, so its runner stays
stopped (its old `runner.json` is refused) until it joins; `install.sh`
no longer takes `--ca-pub`, `--host-cert` or `--allowed`.

`--tailnet-peer ADDR` overrides the machine the egress self-check proves jobs
cannot reach; without it the laptop's own tailnet IP is used. It is written
into `trust.json`: with `--join` for the new one, and without it into the
existing one. `--registries FILE` sets the owner's registry allowlist, one
`host[:port]` per line; it is kept as `/etc/allmyram/registries`. Without
one the warden allows docker.io, ghcr.io, gcr.io, quay.io and
registry.k8s.io; to return to those, `sudo rm /etc/allmyram/registries` and
rerun `install.sh`.

The script ends by printing the three units' state, the allmyram processes
with their users (none may be root), and the runner's egress self-check: a
line `egress self-check passed=true` and one `ok=true` line per check. It
exits 0 only when the self-check passed, 1 on any failure (a failed
self-check, one that could not run, or none within 5 minutes), and 2 when
it ran without `--join` and the runner has not joined.

### Keeping it going

- Day key and client certificate: the laptop renews them itself, once a day
  at most, with one Touch ID prompt. `allmyram renew-day-key` gets a fresh
  day key now, say before leaving agents running overnight.
- Host certificate: it lasts 30 days and renews itself whenever the laptop
  connects with under 10 days left. After a long absence it expires; run
  `allmyram renew smaug` on the laptop to send a new one.
- `allmyram info` shows the keys, certificates, runners and revocations.
- `allmyram revoke KEY` revokes a client key on every runner (Touch ID).
  Runners it cannot reach get it on the next connection.
- `allmyram rotate-client-key` replaces the laptop's client key, after a
  copy of it may have leaked, and revokes the old one. It works at once on
  every runner.
- `allmyram remove smaug` stops the laptop using a runner. Nothing changes on
  the runner; uninstall allmyram there to retire it.
- A lost owner key (or one a fingerprint change invalidated): run
  `allmyram init --new-owner` with a new key and rejoin every runner with
  `allmyram invite` and `install.sh --join`. A join under a new owner key
  replaces the old key and drops the revocations made under it, and the
  sink record and the telemetry kept for the old owner's sink.

The runner's tailcat address is made when it joins, and goes to the laptop in
the join; nothing is copied by hand. It includes the Tailscale relay (DERP)
region the runner chose then. The runner keeps that region for good. If
Tailscale retires the region, clients can no longer reach the runner: delete
`/var/lib/allmyram/runner/state/tailcat-key.json` and rejoin.

Certificates are stamped by the laptop's clock and judged by the runner's,
so the two clocks must agree to within five minutes. When they do not, the
client says by how much instead of reporting a refused certificate, and the
runner logs the refusal with both times. To say which clock is wrong, each
machine checks its own against NTP: the runner when its kernel does not keep
the clock in sync (as chrony or systemd-timesyncd do), every six hours or
so, and whenever a refusal looks like clock trouble; the laptop only when it
disagrees with a runner, at most once an hour (`allmyram info` shows the
last result). They ask `pool.ntp.org`, run by the volunteers of the
[NTP Pool project](https://www.ntppool.org/). Set `"ntp_server"` in
`/etc/allmyram/runner.json` or the laptop's `client.json` to ask another
server, or to `"off"` to never ask. NTP only explains a refusal; the clocks'
gap decides it.

Never set `TS_DEBUG_ADDR` on the runner or the client. tailcat then logs the
full connection info, pre-shared key included, outside allmyram's log
filter. The runner and the client refuse to start while it is set.

The runner and the warden log to the journal (the runner's lines include
every egress proxy decision and each self-check result):

```sh
sudo journalctl -u allmyram-runner        # add -f to follow
sudo journalctl -u allmyram-warden
```

Every flag's value but `--join` is kept under `/etc/allmyram`, so rerunning
`install.sh` without flags (to install new binaries, say) keeps the runner's
identity, its trust settings and its configuration. Upgrade runners before
clients: a runner refuses a request field it doesn't know, so a newer
client's runs fail against an older runner.

The warden used to be called the helper. On a host installed under that
name, `install.sh` stops the runner (and so its jobs), renames the
`allmyram-helper` user, group, unit, binary and `/var/lib/allmyram/helper`,
and carries on as usual. The logs of runs that ended before the rename can
no longer be read.

## Inside the Mac runner's VM

A Mac runner keeps its sandboxes in a Lima VM and runs the runner itself on
the Mac. `install.sh` does not set that VM up. The VM boots a pinned Garden
Linux image (`deploy/vmimage`) that is built with this directory's units,
egress rules and CNI network, and the runner hands it its `linux/arm64`
binaries and `warden.json` through the share at every boot
(`deploy/vmimage/README.md` has the build, the pins and the boot sequence).
`install.sh --vm` refuses to run and says so.

What differs from a Linux runner:

- **The share.** The Mac's `vm-share` directory, mounted by virtiofs at
  `/var/lib/allmyram/share`. The warden's staging and logs are `staging/` and
  `logs/` under it, and the Mac runner writes `pods/<pod ip>` files naming
  each pod's run. The share enforces no permissions in the VM (every entry
  reads `0:0`; experiment 18), so there is no `allmyram-stage` group and no
  setgid staging. `/var/lib/allmyram`, above the mount point, is `0750
  root:allmyram-share`, a group of just the warden and the proxy: that keeps
  other VM processes off the share.
- **The proxy.** `allmyram-proxy.service` runs `allmyram proxy --listen
  10.78.0.1:3128 --pods <share>/pods` as `allmyram-proxy`, which reaches the
  share through `allmyram-share`. It is not in `allmyram-warden`,
  containerd's socket group (root-equivalent), and its unit also hides
  `/run/containerd`.
- **The warden.** Its `allowed_uid` is `0`: in the VM Lima's guest agent, as
  root, forwards the warden's socket to the Mac, so it is the one caller, and
  `warden.json` says `"in_runner_vm": true`, the only setting under which the
  warden accepts `allowed_uid` 0. A drop-in, `allmyram-warden.service.d/vm.conf`,
  replaces the unit's `SupplementaryGroups=` with `allmyram-share` and clears
  `InaccessiblePaths=` (the stage group and the `runner/` directory do not
  exist here). It also gives the warden `CAP_CHOWN`, `CAP_FOWNER` and
  `CAP_DAC_OVERRIDE` (`CapabilityBoundingSet=` and `AmbientCapabilities=`),
  which it needs for the workspaces below. In the VM the warden already
  holds containerd's socket, which is root-equivalent, so they add no power.
- **The workspaces.** gVisor checks mode bits itself, so a job that isn't
  root is refused a workspace on the share, where everything reads `0:0`.
  The warden's `workspace_root` is `/var/lib/allmyram/warden/workspaces` on
  the VM's job data disk (`0711 allmyram-warden`). Create copies a run's
  staged workspace there, never following a symlink, gives every entry to the
  job's uid and gid with its permission bits, and removes the staged copy;
  Stop removes the workspace. When the warden starts, it removes every
  workspace whose run has no pod: a VM stopped under a run leaves workspaces
  only the VM can delete.
- **Jobs run as `allmyram-job`**, an unprivileged system user (the warden's
  `runner_uid` and `runner_gid`), which owns its workspace's copy on the
  VM's disk; gVisor confines it.

## Running a sink

The sink collects the runners' logs and metrics on an always-on machine,
which can be a runner or any other Linux host. It needs no root once it is
set up. These steps assume the `allmyram` binary is already at
`/usr/local/bin/allmyram` on that machine.

1. Create the user and its directory (the unit's `StateDirectory` keeps it
   after this):

   ```sh
   sudo useradd --system --home-dir /var/lib/allmyram-sink --no-create-home \
     --shell /usr/sbin/nologin allmyram-sink
   sudo install -d -o allmyram-sink -g allmyram-sink -m 0750 /var/lib/allmyram-sink
   sudo usermod -aG allmyram-sink "$USER"   # to read the telemetry; log in again
   ```

2. On the laptop, run `allmyram invite --sink`. It prints an invite and
   waits for the sink, which has 15 minutes.

3. On the sink, run `join` as `allmyram-sink` and paste the invite on stdin.
   It makes the `state` directory itself.
   `NAME` is a DNS label and must match `--name` in the unit, which uses the
   hostname (`%H`); edit the unit if the sink joins under another name.

   ```sh
   sudo -u allmyram-sink /usr/local/bin/allmyram join --sink --name NAME \
     --state-dir /var/lib/allmyram-sink/state
   ```

   Compare the fingerprint with the laptop's and approve there. The laptop
   then signs a record naming the sink (one Touch ID prompt) and sends it to
   every runner. `allmyram invite --sink` prints `sink NAME joined`, then
   `reached: ` and the runners that took the record; with no runners it
   stops after `joined`, and a runner it could not reach is reported on
   stderr.

4. Install and start the unit:

   ```sh
   sudo install -m 0644 allmyram-sink.service /etc/systemd/system/
   sudo systemctl daemon-reload
   sudo systemctl enable --now allmyram-sink
   ```

Telemetry lands in `/var/lib/allmyram-sink/data` as hourly
`logs-*.jsonl` and `metrics-*.jsonl` files. The sink deletes the oldest once
the directory passes 10 GiB (`--max-bytes`), and anything older than 30 days
(`--retention`). Its log is `sudo journalctl -u allmyram-sink`.

To read the telemetry, use the DuckDB CLI on the sink with `sink.sql` from
this directory, as a member of the `allmyram-sink` group (step 1). The data
directory and its files are group-readable; `state/` is not. `sink.sql`
defines views over the files and reads them in place:

```sh
duckdb -init sink.sql
```

Then, for example, `from runners;` shows each runner's last heartbeat,
`from jobs(24);` the jobs that ended in the last 24 hours by outcome, and
`from usage(24);` how much of the idle memory and CPU jobs used. The other
views are `run_ends`, `job_output`, `runner_logs` and `metric_points`; the
file's header lists more examples.

The sink's host certificate lasts 30 days, like a runner's, and renews
itself whenever the laptop connects with under 10 days left: on a runner
join or removal, on `allmyram revoke` and `allmyram rotate-client-key`
(which also send it the revocations), and on `allmyram sync-sink`. If none
of those happened for a while, run `allmyram sync-sink` to renew it; after
it has expired, `allmyram renew NAME`.

To retire a sink, or before moving the sink to another machine, run
`allmyram remove NAME` on the laptop, then stop and disable the unit on the
old sink:

```sh
sudo systemctl disable --now allmyram-sink
```

A sink left running after it is removed keeps dialing the runners, which
turn it away; its log warns once per runner that the runner's sink record
does not name it.

## GPU (beta)

`install.sh` sets up no GPU: the only GPU host is Bazzite, which it can't
install on, and the GPU half of the install step belongs to the
single-binary installer (kata 0d5n). A GPU host's `warden.json` gets a
`gpu` section by hand, after the setup it describes has been checked
(experiments 19 and 20, `docs/experiments/19-gpu-jobs-bazzite.md` and
`20-gpu-inference-bazzite.md`):

```json
"gpu": {
  "runtime_handler": "runsc-gpu-pinned",
  "cdi_device": "nvidia.com/gpu=all",
  "driver": "620.70.06"
}
```

- `runtime_handler`: a containerd CRI handler running `runsc` with
  `nvproxy = "true"` and, when the driver is newer than
  `runsc nvproxy list-supported-drivers` ends at,
  `nvproxy-driver-version` set to that last entry. The warden asks
  containerd for the handler's runtime type before each GPU job and refuses
  the job unless it is gVisor's (`io.containerd.runsc.v1`); NVIDIA's own
  `nvidia` handler is runc.
- `cdi_device`: the GPU's name in nvidia-container-toolkit's CDI spec
  (`/etc/cdi/nvidia.yaml`).
- `driver`: the NVIDIA driver the handler was checked against, as
  `/sys/module/nvidia/version` gives it. The warden refuses GPU jobs while
  the loaded driver is another one; after a driver update, check the
  handler again and change `driver`.

Jobs ask for the GPU with `allmyram run --gpu`; only the job's own
container gets it. Rerunning `install.sh` rewrites `warden.json` without
the section.

## Undo

The header of `install.sh` lists every command. In short: disable and remove
the four units, delete the nft tables and the bridge, remove the CNI config,
restore `/etc/containerd/config.toml.before-allmyram-install`, remove
`/etc/allmyram`, `/var/lib/allmyram` and the binaries, and delete the two
users.

## Hosts the spike used

`remove-spike.sh` clears what the spike's scripts left (its sudo rule,
bridges, CNI configs, cgroup, debug wrapper and nerdctl; crictl stays, and
`egress.nft` replaces the spike's nft tables). Run it with sudo before the
first `install.sh`; it refuses to run once allmyram is installed.
