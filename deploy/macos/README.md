# Installing a Mac runner

`allmyram install` turns an Apple-silicon Mac into an allmyram runner. The
runner binary installs itself: there is nothing else to download but Lima. It
runs as you, with no `sudo` and no root process anywhere. It touches only
files under your `~/Library`, and no other Lima: the runner's VM lives in its
own Lima home, and the runner calls `limactl` by the absolute path you give
it, never through `PATH` or `~/.lima`. Rancher Desktop's (or any other)
`limactl list` is unchanged.

The runner runs as a LaunchAgent (`name.allmyram.runner`). Its jobs run in
gVisor inside a Lima VM (Debian 13 arm64, `vz`) that it builds, starts, stops
after `vm_idle_stop` (5 minutes) with no runs, and rebuilds when needed. The
binary carries what the VM is built from; the runner downloads gVisor itself
and checks it against the sha512 pinned in `deploy/linux/install.sh`. The VM
sees one directory of the Mac's, the share. The Linux side of this is in
[`deploy/linux/README.md`](../linux/README.md), "Inside the Mac runner's VM".

## What it installs

| Path | Purpose |
|---|---|
| `~/Library/Application Support/allmyram/bin/allmyram` | the runner: a copy of the binary you ran `install` from |
| `.../allmyram/runner.json` | runner config, mode 0600 |
| `.../allmyram/runner-host-key`, `.pub`, `-cert.pub`, `ca.pub` | the runner's SSH identity and the owner's CA key |
| `.../allmyram/{runner-name,tailnet-peer,allowed-clients,limactl,registries}` | the flags you gave, kept so a rerun can omit them |
| `.../allmyram/repos/` | pushed repos |
| `~/Library/LaunchAgents/name.allmyram.runner.plist` | the agent: `KeepAlive`, and `ExitTimeOut` 150 s so the runner can stop its jobs and the VM (up to 2 minutes) on the way down |
| `~/Library/Logs/allmyram/runner.log` | the runner's stdout and stderr |

The runner adds the rest of the state directory when it runs: run records,
its tailcat identity, the VM (its own `LIMA_HOME` in `lima/`), the share
(`vm-share/`) and what the VM is built from.

## Owner steps

You need Lima 2.0 or later (`brew install lima`) and the darwin/arm64
`allmyram` binary. From a checkout, `just build-darwin` builds it into
`dist/darwin-arm64/allmyram`. The laptop's CA, client key and
`allmyram client-key` are as for a Linux runner (see its README). If this Mac
is also the laptop, they are already there.

First run (installs everything but the agent, prints the runner's SSH host
public key and the next command, and exits 2):

```sh
./allmyram install --limactl /opt/homebrew/bin/limactl --name macbook
```

Save the printed key line as `macbook-host.pub` on the laptop and sign it
there:

```sh
allmyram ca sign-host --ca ~/.config/allmyram-ca --key macbook-host.pub --name macbook
```

Bring `macbook-host-cert.pub` and the CA's `ca.pub` back and run it again
with the rest of the identity (`--allowed` once per client, `--tailnet-peer`
a tailnet machine that is up, optionally `--registries FILE`, as for Linux):

```sh
./allmyram install --ca-pub ca.pub --host-cert macbook-host-cert.pub \
  --allowed <allmyram client-key output> \
  --tailnet-peer <tailnet IP of a machine that is up>
```

It checks every input before it changes anything (a host certificate must
name this runner, certify its host key and be signed by `--ca-pub`), then
loads the agent. The runner builds and starts its VM at once and checks its
egress; `install` waits up to 5 minutes for the verdict and prints the check
lines. A first `passed=false` report is not final: the runner rebuilds the VM
and checks again. The verdict is `egress self-check passed=true` or
`start-up egress self-check failed`. Exit status: 0 when it passed; 1 on the
failure line, a stopped agent, no verdict in 5 minutes or any other failure;
2 when the runner still awaits its identity inputs. It ends with where the
runner's tailcat address is, which goes into the client's `client.json` as on
Linux:

```sh
cat ~/Library/Application\ Support/allmyram/tailcat-key.json.addr
```

The agent needs your logged-in graphical session: `launchctl bootstrap gui/<uid>`
fails over plain ssh.

`--host-key FILE` installs a host key you made (with `FILE.pub` beside it)
instead of the one `install` generates. A different key drops the stored
certificate unless `--host-cert` comes with it. To renew the certificate,
sign the same `runner-host-key.pub` again and rerun with `--host-cert`. To go
back to the warden's default registries, delete `registries` from the state
directory and rerun.

## Upgrading

Get the new binary and run `./allmyram install` with no flags: they are kept.
It stops the agent, which stops the VM, copies the new binary into place and
starts the agent again. A new binary carries new VM contents, so the runner
rebuilds the VM (the first start afterwards takes a minute or more). Nothing
in the VM is kept that a rebuild can't recreate.

## Undo

```sh
launchctl bootout gui/$(id -u)/name.allmyram.runner
# bootout can return before the runner has stopped the VM (up to 2 minutes).
# Both of these must hold before the rm: the first fails, the second prints
# nothing. Rerun them until they do.
launchctl print gui/$(id -u)/name.allmyram.runner
pgrep -f "Application Support/allmyram/lima"
rm ~/Library/LaunchAgents/name.allmyram.runner.plist
rm -r ~/Library/Logs/allmyram ~/Library/Application\ Support/allmyram
```

Removing the state directory removes the VM too, so removing it while the
runner or Lima's hostagent still runs leaves a VM process with nothing to
stop it. Nothing else on the Mac was changed.

## Logs

```sh
tail -f ~/Library/Logs/allmyram/runner.log
```
