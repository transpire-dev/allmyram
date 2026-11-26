# Installing a Mac runner

`allmyram install` turns an Apple-silicon Mac into an allmyram runner. The
runner binary installs itself: the only other downloads are Lima and the
VM's disk image (below). It
runs as you, with no `sudo` and no root process anywhere. It touches only
files under your `~/Library`, and no other Lima: the runner's VM lives in its
own Lima home, and the runner calls `limactl` by the absolute path you give
it, never through `PATH` or `~/.lima`. Rancher Desktop's (or any other)
`limactl list` is unchanged.

The runner runs as a LaunchAgent (`name.allmyram.runner`). Its jobs run in
gVisor inside a Lima VM (Garden Linux arm64, `vz`) that it creates, starts,
stops after `vm_idle_stop` (5 minutes) with no runs, and recreates when
needed. The VM boots a disk image (`deploy/vmimage`) that the binary pins by
URL and sha512. The runner downloads it the first time, checks it, and keeps
it in `cache/` under its state directory, looking there first. Until the
image's release on the forge is published, the download gets the forge's
sign-in page, and the runner says so; seed the cache from a checkout with
`just vm-image-cache` (after `just vm-image`) instead. The runner's
own `allmyram` and `allmyram-warden` binaries and the warden's config reach
the VM through the share at each boot. The VM
sees one directory of the Mac's, the share. The Linux side of this is in
[`deploy/linux/README.md`](../linux/README.md), "Inside the Mac runner's VM".

## What it installs

| Path | Purpose |
|---|---|
| `~/Library/Application Support/allmyram/bin/allmyram` | the runner: a copy of the binary you ran `install` from |
| `.../allmyram/runner.json` | runner config, mode 0600 |
| `.../allmyram/runner-host-key`, `.pub` | the runner's SSH host key |
| `.../allmyram/host-cert.pub`, `revocations` | what the join saves: the host certificate and the revocations, both signed by the owner key |
| `.../allmyram/trust.json` | what the join saves: the owner key, the allowed client node keys and the egress check's tailnet peer, mode 0600 |
| `.../allmyram/{runner-name,limactl,registries}` | the flags you gave, kept so a rerun can omit them |
| `.../allmyram/repos/` | pushed repos |
| `~/Library/LaunchAgents/name.allmyram.runner.plist` | the agent: `KeepAlive`, and `ExitTimeOut` 150 s so the runner can stop its jobs and the VM (up to 2 minutes) on the way down |
| `~/Library/Logs/allmyram/runner.log` | the runner's stdout and stderr |

The runner adds the rest of the state directory when it runs: run records,
its tailcat identity, the VM (its own `LIMA_HOME` in `lima/`), the share
(`vm-share/`) and what the VM is built from.

## Owner steps

You need Lima 2.3 or later (`brew install lima`) and the darwin/arm64
`allmyram` binary. From a checkout, `just build-darwin` builds it into
`dist/darwin-arm64/allmyram`. A Mac runner joins the owner's hoard by
invite, as a Linux runner does: the laptop is set up once with
`allmyram init` (see the Linux README's owner steps). If this Mac is also
the laptop, it already is.

To add the runner, on the laptop:

```sh
allmyram invite
```

It prints an invite, a secret good for 15 minutes and one connection, and
waits. On the Mac, run the install with `--join` and paste the invite when it
asks (it reads the invite from the terminal, or one line of stdin, never from
an argument, so `ps` and shell history never hold it):

```sh
./allmyram install --limactl /opt/homebrew/bin/limactl --name macbook --join
```

It checks the invite's form and every other input before it changes
anything. It then installs everything, and the join prints a fingerprint.
Check that the laptop shows the same fingerprint and the right runner name,
then approve on the laptop. The laptop signs the runner's host certificate
and records the runner in `client.json`; the Mac saves its trust settings
and loads the agent. The runner creates and starts its VM at once and
checks its egress; `install` waits up to 5 minutes for the verdict and
prints the check lines. A first `passed=false` report is not final: the
runner recreates the VM and checks again. The verdict is `egress self-check
passed=true` or `start-up egress self-check failed`. Exit status: 0 when it
passed; 1 on the failure line, a failed join, a stopped agent, no verdict in
5 minutes or any other failure; 2 when it ran without `--join` and the
runner has not joined.

The agent needs your logged-in graphical session: `launchctl bootstrap gui/<uid>`
fails over plain ssh.

`--join` is never remembered: pass it for every join and every rejoin (to
move the runner to a new owner key, say). A failed rejoin that changed
nothing starts the runner again with its previous trust. A Mac installed
before joins existed keeps its old `runner.json`, which the runner refuses,
and no agent, until it joins; the join removes the old `ca.pub`,
`runner-host-key-cert.pub`, `allowed-clients` and `tailnet-peer`. `install`
no longer takes `--ca-pub`, `--host-cert` or `--allowed`.

`--tailnet-peer ADDR` overrides the machine the egress self-check proves jobs
cannot reach; without it the laptop's own tailnet IP is used. It is written
into `trust.json`: with `--join` for the new one, and without it into the
existing one. `--registries FILE` sets the owner's registry allowlist, as
for Linux; to go back to the warden's default registries, delete
`registries` from the state directory and rerun.

`--host-key FILE` installs a host key you made (with `FILE.pub` beside it)
instead of the one `install` generates. A different key drops the stored
host certificate and the agent: rerun with `--join` to join again. The host
certificate renews itself as on Linux (`allmyram renew macbook` on the
laptop after a long absence).

On a Mac the runner runs as you, so `trust.json` belongs to you, as the rest
of the state directory does. On Linux it is root's, out of the runner's
reach; a Mac has no other user to keep it from.

## Upgrading

Get the new binary and run `./allmyram install` with no flags: they are kept.
It stops the agent, which stops the VM, copies the new binary into place and
starts the agent again. A new binary changes what the runner hands the VM, so the runner
recreates the VM from the cached image, which downloads nothing. Nothing in
the VM is kept that a recreate can't bring back, except the job data disk,
which Lima keeps apart from the VM.

## A data disk that won't mount

The job data disk (`allmyram-data`, XFS) outlives every recreate of the VM,
so a disk whose filesystem is damaged stays damaged: the VM's warden needs
it mounted, every start fails its service check, and `runner.log` says the
VM's allmyram services are not active. The disk holds only running
workspaces and caches, so the fix is to delete it and let the runner make a
blank one. Stop the runner first, and delete the VM with the disk, since the
VM's config names it:

```sh
launchctl bootout gui/$(id -u)/name.allmyram.runner
# Wait until the runner has stopped the VM, as under Undo below: the first
# fails and the second prints nothing.
launchctl print gui/$(id -u)/name.allmyram.runner
pgrep -f "Application Support/allmyram/lima"
export LIMA_HOME=~/Library/Application\ Support/allmyram/lima
limactl delete --force allmyram
limactl disk delete allmyram-data
unset LIMA_HOME
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/name.allmyram.runner.plist
```

Use the `limactl` you gave `--limactl`. The runner creates the VM and a new
blank disk at its next start, and the VM formats the disk at its first boot.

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
