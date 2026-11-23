# Installing a Linux runner

`install.sh` turns a Debian 13 host into an allmyram runner. It is the only
step that runs as root. Afterwards nothing allmyram ships runs as root:

- `allmyram-runner.service` runs `allmyram runner` as user `allmyram-runner`.
  It serves clients over tailcat, keeps run records and repos, and runs the
  egress proxy on `10.78.0.1:3128`.
- `allmyram-helper.service` runs `allmyram-helper` as user `allmyram-helper`.
  It is the only process that can reach containerd's socket, and it accepts
  requests only from the runner's uid.
- `allmyram-egress.service` is a oneshot that creates the jobs' bridge
  `allmyram-e0` (`10.78.0.1/24`) and loads `egress.nft`, so a job's only way
  out is the proxy. Debian's `nftables.service` is never enabled: it flushes
  every ruleset at boot.

containerd itself runs as root, as Debian ships it; every job runs under
gVisor (`runsc`).

## What it sets up

| Path | Owner | Purpose |
|---|---|---|
| `/usr/local/bin/allmyram`, `allmyram-helper` | root, 0755 | from `just build-linux` |
| `/usr/local/bin/runsc`, `containerd-shim-runsc-v1`, `gvisor-bin/` | root | gVisor release-20261116.0, checked against a pinned sha512 |
| `/etc/containerd/config.toml` | root | from `containerd-cri-1.7.toml`: CRI handlers `runc` and `runsc`, socket group `allmyram-helper` |
| `/etc/cni/net.d/05-allmyram-egress.conflist` | root | network `allmyram-egress`: pods get `10.78.0.10`+, no route out, no masquerade |
| `/etc/allmyram/` | root, 0755 | configs and keys; nothing in it is writable by allmyram's users |
| `/etc/allmyram/helper.json` | root, 0644 | helper config, including the owner's registry allowlist |
| `/etc/allmyram/runner.json`, `runner-host-key` | root:allmyram-runner, 0640 | runner config and SSH host key |
| `/var/lib/allmyram/runner/{state,repos}` | allmyram-runner, 0700 | run records, tailcat identity, pushed repos |
| `/var/lib/allmyram/staging` | allmyram-runner:allmyram-helper, 2770 | the runner prepares each run's workspace here |
| `/var/lib/allmyram/helper/workspaces` | allmyram-helper, 0755 | a running job's workspace (moved here by rename from staging) |
| `/var/lib/allmyram/helper/logs` | allmyram-helper, 0755, default ACL | CRI logs; containerd writes them as root, the ACL keeps them readable by the helper and the runner |

cgroups: `allmyram-helper.service` runs in `allmyram.slice` with
`Delegate=yes`, so it owns
`/sys/fs/cgroup/allmyram.slice/allmyram-helper.service`. systemd starts the
helper in the leaf `helper/` beneath it, and each job gets a cgroup under
`jobs/` carrying its limits, which containerd uses as the pod's
`cgroup_parent`.

## Owner steps

On the laptop, once (skip what you already have; keep the CA directory
private and backed up):

```sh
just build-linux                      # dist/linux-amd64/{allmyram,allmyram-helper}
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
scp deploy/linux/* dist/linux-amd64/allmyram dist/linux-amd64/allmyram-helper gvisor.tar.zstd smaug:allmyram-install/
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
`host[:port]` per line; without it the helper allows docker.io, ghcr.io,
gcr.io, quay.io and registry.k8s.io.

The script ends by printing the three units' state, the allmyram processes
with their users (none may be root), and the runner's egress self-check: a
line `egress self-check passed=true` and one `ok=true` line per check.

The runner's tailcat address is a secret, written once the runner first
starts. Read it on the host and put it in the client's
`~/.config/allmyram/client.json`:

```sh
sudo cat /var/lib/allmyram/runner/state/tailcat-key.json.addr
```

The runner and the helper log to the journal (the runner's lines include
every egress proxy decision and each self-check result):

```sh
sudo journalctl -u allmyram-runner        # add -f to follow
sudo journalctl -u allmyram-helper
```

Every flag's value is kept under `/etc/allmyram`, so rerunning `install.sh`
without flags (to install new binaries, say) keeps the runner's identity and
configuration.

## Undo

The header of `install.sh` lists every command. In short: disable and remove
the four units, delete the nft tables and the bridge, remove the CNI config,
restore `/etc/containerd/config.toml.before-allmyram-install`, remove
`/etc/allmyram`, `/var/lib/allmyram` and the binaries, and delete the two
users.

## Hosts the spike used

`remove-spike.sh` clears what the spike's scripts left (its sudo rule, nft
tables, bridges, CNI configs, cgroup, debug wrapper and nerdctl; crictl
stays).
Run it once, with sudo, before the first `install.sh`.
