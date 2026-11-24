# Installing a Mac runner

`install.sh` turns an Apple-silicon Mac into an allmyram runner. It runs as
you, with no `sudo` and no root process anywhere. It touches only files under
your `~/Library`, and no other Lima: the runner's VM lives in its own Lima
home, and the runner calls `limactl` by the absolute path you give it, never
through `PATH` or `~/.lima`. Rancher Desktop's (or any other) `limactl list`
is unchanged.

The runner runs as a LaunchAgent (`name.allmyram.runner`). Its jobs run in
gVisor inside a Lima VM (Debian 13 arm64, `vz`) that it builds, starts, stops
after `vm_idle_stop` (5 minutes) with no runs, and rebuilds when needed. The
VM sees one directory of the Mac's, the share. The Linux side of this is in
[`deploy/linux/README.md`](../linux/README.md), "Inside the Mac runner's VM".

## What it installs

| Path | Purpose |
|---|---|
| `~/Library/Application Support/allmyram/bin/allmyram` | the runner (`just build-darwin`) |
| `.../allmyram/runner.json` | runner config, mode 0600 |
| `.../allmyram/runner-host-key`, `.pub`, `-cert.pub`, `ca.pub` | the runner's SSH identity and the owner's CA key |
| `.../allmyram/{runner-name,tailnet-peer,allowed-clients,limactl,registries}` | the flags you gave, kept so a rerun can omit them |
| `.../allmyram/vm-bin/` | what the VM is built from: the linux/arm64 `allmyram` and `allmyram-warden`, gVisor's aarch64 `gvisor.tar.zstd` (checked against the sha512 pinned in `deploy/linux/install.sh`), `deploy/linux/`'s files and, with `--registries`, the allowlist |
| `.../allmyram/repos/`, `runs/`, `tailcat-key.json` | pushed repos, run records and the tailcat identity |
| `.../allmyram/lima/`, `vm-share/` | the VM (its own `LIMA_HOME`) and the one directory it shares |
| `~/Library/LaunchAgents/name.allmyram.runner.plist` | the agent: `KeepAlive`, and `ExitTimeOut` 150 s so the runner can stop its jobs and the VM (up to 2 minutes) on the way down |
| `~/Library/Logs/allmyram/runner.log` | the runner's stdout and stderr |

## Owner steps

Build and fetch what the install needs, from a checkout:

```sh
brew install lima                                   # Lima 2.0 or later
just build-darwin build-linux-arm64
curl -fsSLo dist/linux-arm64/gvisor.tar.zstd \
  https://storage.googleapis.com/gvisor/releases/release/20261116.0/aarch64/gvisor.tar.zstd
```

The laptop's CA, client key and `allmyram client-key` are as for a Linux
runner (see its README). If this Mac is also the laptop, they are already
there.

First run (installs everything but the agent and prints the runner's SSH host
public key):

```sh
bash deploy/macos/install.sh --limactl /opt/homebrew/bin/limactl --name macbook
```

Save the printed line as `macbook-host.pub`, sign it, and rerun with the
certificate and the rest of the identity (`--ca-pub`, `--host-cert`,
`--allowed` once per client, `--tailnet-peer` a tailnet machine that is up,
optionally `--registries FILE`, as for Linux):

```sh
allmyram ca sign-host --ca ~/.config/allmyram-ca --key macbook-host.pub --name macbook
bash deploy/macos/install.sh --ca-pub ~/.config/allmyram/ca.pub \
  --host-cert macbook-host-cert.pub --allowed <allmyram client-key output> \
  --tailnet-peer <tailnet IP of a machine that is up>
```

The script then loads the agent and waits up to 5 minutes for the runner's
first `egress self-check passed`, printing the check lines. Exit status: 0
when it passed, 1 on any failure, 2 when the runner still awaits its
identity inputs (as on Linux). It ends with where the runner's tailcat
address is, which goes into the client's `client.json` as on Linux:

```sh
cat ~/Library/Application\ Support/allmyram/tailcat-key.json.addr
```

The agent needs your logged-in graphical session: `launchctl bootstrap gui/<uid>`
fails over plain ssh.

## Upgrading

Rebuild and rerun `install.sh` (flags are kept). It stops the agent, which
stops the VM, replaces the binaries and the VM's files and starts the agent.
The runner rebuilds the VM whenever its template or any file in `vm-bin/`
changed, so every runner upgrade rebuilds the VM (the first start afterwards
takes a minute or more). Nothing in the VM is kept that a rebuild can't
recreate.

## Undo

```sh
launchctl bootout gui/$(id -u)/name.allmyram.runner
rm ~/Library/LaunchAgents/name.allmyram.runner.plist
rm -r ~/Library/Logs/allmyram ~/Library/Application\ Support/allmyram
```

Removing the state directory removes the VM too. Wait for `bootout` to return
first: the runner is stopping the VM. Nothing else on the Mac was changed.

## Logs

```sh
tail -f ~/Library/Logs/allmyram/runner.log
```
