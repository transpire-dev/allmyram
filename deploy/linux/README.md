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
| `/etc/allmyram/warden.json` | root, 0644 | warden config, including the owner's registry allowlist |
| `/etc/allmyram/runner.json`, `runner-host-key` | root:allmyram-runner, 0640 | runner config and SSH host key |
| `/var/lib/allmyram/runner/{state,repos}` | allmyram-runner, 0700 | run records, markers for egress probes in flight, tailcat identity, pushed repos |
| `/var/lib/allmyram/staging` | allmyram-runner:allmyram-stage, 2770 | the runner prepares each run's workspace here |
| `/var/lib/allmyram/warden/workspaces` | allmyram-warden, 0711 | a running job's workspace (moved here by rename from staging) |
| `/var/lib/allmyram/warden/logs` | allmyram-warden, 0711 (ACL: runner x, default runner and warden rX) | CRI logs; containerd writes them as root, the default ACL keeps them readable by the warden and the runner, who reach them by path |

`staging` and `warden/workspaces` must stay on one mount, both on the host
and inside the warden's mount namespace: the warden moves a workspace
between them with rename(2), which fails across mounts. That is why the
warden unit's `ReadWritePaths=` names `/var/lib/allmyram` whole (each entry
becomes its own bind mount); file modes keep the warden out of `runner/`.

A job runs as `allmyram-runner`, so it owns its `/workspace` and can chmod or
chgrp it, taking away the group write the warden needs to move it back to
staging. When that makes a Stop fail, the runner, as the directory's owner,
puts its mode and group back and asks again; the warden never changes a
path a job controls. Staging and the workspaces belong to the group
`allmyram-stage`, which only the runner and the warden are in (each unit's
`SupplementaryGroups=`), and the runner unit has `warden/workspaces` in its
`ReadWritePaths=`; file modes still keep it from changing anything there it
doesn't own. The runner is never in `allmyram-warden`, containerd's socket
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

On the laptop, once (skip what you already have; keep the CA directory
private and backed up):

```sh
just build-linux                      # dist/linux-amd64/{allmyram,allmyram-warden}
allmyram ca init --dir ~/.config/allmyram-ca
mkdir -p ~/.config/allmyram
cp ~/.config/allmyram-ca/ca.pub ~/.config/allmyram/
allmyram keygen --out ~/.config/allmyram/client
allmyram ca sign-client --ca ~/.config/allmyram-ca --key ~/.config/allmyram/client.pub --id <your name>
allmyram client-key                   # prints the client's nodekey:... for --allowed
```

Copy `deploy/linux/`, the two binaries and gVisor's tarball to the host:

```sh
curl -fsSLO https://storage.googleapis.com/gvisor/releases/release/20261116.0/x86_64/gvisor.tar.zstd
ssh smaug mkdir -p allmyram-install
scp deploy/linux/* dist/linux-amd64/allmyram dist/linux-amd64/allmyram-warden gvisor.tar.zstd smaug:allmyram-install/
```

On the host, first run (installs everything but the runner, and prints the
runner's SSH host public key):

```sh
sudo bash ~/allmyram-install/install.sh --name smaug
```

On the laptop, save the printed line as `smaug-host.pub` and sign it (the
certificate is valid for 30 days; repeat this and the next step to renew):

```sh
allmyram ca sign-host --ca ~/.config/allmyram-ca --key smaug-host.pub --name smaug
scp smaug-host-cert.pub ~/.config/allmyram/ca.pub smaug:allmyram-install/
```

On the host, second run:

```sh
cd ~/allmyram-install
sudo bash install.sh --ca-pub ca.pub --host-cert smaug-host-cert.pub \
  --allowed <output of allmyram client-key> --tailnet-peer <laptop's tailnet IP>
```

Repeat `--allowed` for each client; the list given replaces the stored one.

`--tailnet-peer` should be a machine that is usually up (`tailscale ip -4`
on it). `--registries FILE` sets the owner's registry allowlist, one
`host[:port]` per line; it is kept as `/etc/allmyram/registries`. Without
one the warden allows docker.io, ghcr.io, gcr.io, quay.io and
registry.k8s.io; to return to those, `sudo rm /etc/allmyram/registries` and
rerun `install.sh`.

The script ends by printing the three units' state, the allmyram processes
with their users (none may be root), and the runner's egress self-check: a
line `egress self-check passed=true` and one `ok=true` line per check. It
exits 0 only when the self-check passed, 1 on any failure (a failed
self-check, one that could not run, or none within 5 minutes), and 2 after a
first run that left the runner unconfigured.

The runner's tailcat address is a secret, written once the runner first
starts. Read it on the host:

```sh
sudo cat /var/lib/allmyram/runner/state/tailcat-key.json.addr
```

and put it in the client's `~/.config/allmyram/client.json` (mode 0600),
under the runner's name, which must match its host certificate:

```json
{ "runners": { "smaug": { "address": "<the address>" } } }
```

The address includes the Tailscale relay (DERP) region the runner chose when
it first started (the journal says which: `tailcat DERP region N (name)
chosen`), and the runner keeps that region for good. If Tailscale retires the
region, clients can no longer reach the runner. To get a new address, delete
`/var/lib/allmyram/runner/state/tailcat-key.json` and its `.addr` file,
restart `allmyram-runner`, and give clients the new address.

Never set `TS_DEBUG_ADDR` on the runner or the client. tailcat then logs the
full connection info, pre-shared key included, outside allmyram's log
filter. The runner and the client refuse to start while it is set.

The client's other files default to names beside `client.json`: `ca.pub`,
`client`, `client-cert.pub` and `tailcat.json` (the fields `ca_public_key`,
`client_key`, `client_cert` and `tailcat_key` override them).

The runner and the warden log to the journal (the runner's lines include
every egress proxy decision and each self-check result):

```sh
sudo journalctl -u allmyram-runner        # add -f to follow
sudo journalctl -u allmyram-warden
```

Every flag's value is kept under `/etc/allmyram`, so rerunning `install.sh`
without flags (to install new binaries, say) keeps the runner's identity and
configuration.

The warden used to be called the helper. On a host installed under that
name, `install.sh` stops the runner (and so its jobs), renames the
`allmyram-helper` user, group, unit, binary and `/var/lib/allmyram/helper`,
and carries on as usual. The logs of runs that ended before the rename can
no longer be read.

## Inside the Mac runner's VM (`--vm`)

A Mac runner keeps its sandboxes in a Lima VM and runs the runner itself on
the Mac. The runner no longer provisions that VM with `install.sh --vm`: it
boots a pinned Garden Linux image (`deploy/vmimage`) that is built with this
directory's units, egress rules and CNI network, and it hands the VM its
`linux/arm64` binaries and `warden.json` through the share at every boot
(`deploy/vmimage/README.md`). That `warden.json` is the one `install.sh --vm`
writes. The section below describes `install.sh --vm`, which installs the
same things on a Debian 13 arm64 VM:

```sh
sudo bash install.sh --vm --share /var/lib/allmyram/share --allowed-uid UID
```

run from a directory holding the `linux/arm64` binaries, this directory's
files and gVisor's aarch64 `gvisor.tar.zstd`. It installs
what the Linux install does, minus the runner: packages, gVisor, containerd,
the egress bridge and nft table, and three units: `allmyram-warden`,
`allmyram-egress` and `allmyram-proxy`. It exits 0 when the three are
`active`. It refuses the runner's flags (`--name`, `--ca-pub`, `--host-cert`,
`--host-key`, `--allowed`, `--tailnet-peer`, `--registries`). A file named
`registries` beside `install.sh` is the owner's registry allowlist, as if
given to `--registries`. The Mac runner instead writes the allowlist from
`allmyram install --registries` into the `warden.json` it hands the VM.

What differs from a Linux runner:

- **The share.** `--share` is the Mac's `vm-share` directory, mounted by
  virtiofs. The warden's staging and logs are `staging/` and `logs/` under
  it, and the Mac runner writes `pods/<pod ip>` files naming each pod's
  run. The share enforces no permissions in the VM (every entry reads
  `0:0`; experiment 18), so there is no `allmyram-stage` group and no setgid
  staging. `/var/lib/allmyram`, above the mount point, is `0750
  root:allmyram-share`, a group of just the warden and the proxy: that keeps
  other VM processes off the share.
- **The proxy.** `allmyram-proxy.service` runs `allmyram proxy --listen
  10.78.0.1:3128 --pods <share>/pods` as `allmyram-proxy`, which reaches the
  share through `allmyram-share`. It is not in `allmyram-warden`,
  containerd's socket group (root-equivalent), and its unit also hides
  `/run/containerd`.
- **The warden.** `allowed_uid` is `--allowed-uid`: in the VM Lima's guest
  agent, as root, forwards the warden's socket to the Mac, so it is the one
  caller, and `warden.json` says `"in_runner_vm": true`, the only setting
  under which the warden accepts `allowed_uid` 0. A drop-in,
  `allmyram-warden.service.d/vm.conf`, replaces the unit's
  `SupplementaryGroups=` with `allmyram-share` and clears
  `InaccessiblePaths=` (the stage group and the `runner/` directory do not
  exist here). It also gives the warden `CAP_CHOWN`, `CAP_FOWNER` and
  `CAP_DAC_OVERRIDE` (`CapabilityBoundingSet=` and `AmbientCapabilities=`),
  which it needs for the workspaces below. In the VM the warden already
  holds containerd's socket, which is root-equivalent, so they add no power.
- **The workspaces.** gVisor checks mode bits itself, so a job that isn't
  root is refused a workspace on the share, where everything reads `0:0`.
  The warden's `workspace_root` is `/var/lib/allmyram/warden/workspaces` on
  the VM's own disk (`0711 allmyram-warden`). Create copies a run's staged
  workspace there, never following a symlink, gives every entry to the
  job's uid and gid with its permission bits, and removes the staged copy;
  Stop removes the workspace. When the warden starts, it removes every
  workspace whose run has no pod: a VM stopped under a run leaves workspaces
  only the VM can delete.
- **Jobs run as `allmyram-job`**, an unprivileged system user (the warden's
  `runner_uid` and `runner_gid`), which owns its workspace's copy on the
  VM's disk; gVisor confines it.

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
