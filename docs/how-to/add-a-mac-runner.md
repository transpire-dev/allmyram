# How to add a Mac runner

This turns an Apple-silicon Mac into a runner in your hoard. It runs as you:
no `sudo`, and no root process anywhere. You need a
[set-up laptop](set-up-the-laptop.md); if this Mac is the laptop, it already
is. [Mac runner](../reference/mac-runner.md) lists everything the install
puts in place.

## Before you start

- Lima 2.3 or later: `brew install lima`.
- git 2.40 or later at `/usr/bin/git`. If `/usr/bin/git --version` is older,
  point it at Xcode's: `sudo xcode-select -s /Applications/Xcode.app/Contents/Developer`.
- A logged-in graphical session on the Mac. The runner is a LaunchAgent,
  which can't be started over plain ssh.

## Steps

If this Mac is the laptop and you [installed it from a
release](set-up-the-laptop.md#install-allmyram), you already have the
unpacked `allmyram-vX.Y.Z-darwin-arm64/` directory; skip to step 3.

1. On the Mac, download the darwin/arm64 tarball and `SHA512SUMS` from the
   newest `vX.Y.Z` release on the [releases
   page](https://github.com/transpire-dev/allmyram/releases), with its
   version in place of `vX.Y.Z`. Use `gh` or `curl`, not a browser: macOS
   quarantines a file a browser downloads, and the release's binary is
   unsigned, so macOS then refuses to run it.

    ```sh
    gh release download vX.Y.Z --repo transpire-dev/allmyram --pattern '*darwin-arm64*' --pattern SHA512SUMS
    ```

    Or, without `gh`:

    ```sh
    curl -fL -O https://github.com/transpire-dev/allmyram/releases/download/vX.Y.Z/allmyram-vX.Y.Z-darwin-arm64.tar.gz \
      -O https://github.com/transpire-dev/allmyram/releases/download/vX.Y.Z/SHA512SUMS
    ```

2. Check the download and unpack it:

    ```sh
    shasum -a 512 -c SHA512SUMS --ignore-missing
    gh attestation verify allmyram-vX.Y.Z-darwin-arm64.tar.gz --repo transpire-dev/allmyram
    tar -xzf allmyram-vX.Y.Z-darwin-arm64.tar.gz
    ```

    `shasum` prints `allmyram-vX.Y.Z-darwin-arm64.tar.gz: OK`.
    `gh attestation verify` checks that the repository's release workflow
    built the tarball; it needs `gh` signed in (`gh auth login`). If either
    check fails, stop and download again.

    The binary carries the VM's Linux binaries inside it. A binary from
    `go install` lacks them and can't be a runner. To build one from a
    checkout instead, run `just build-darwin`, which writes
    `dist/darwin-arm64/allmyram`, and in step 4 run
    `dist/darwin-arm64/allmyram install` from the checkout in place of
    `./allmyram install`.

3. On the laptop, start the invite, just before you run the install on the
   Mac. If the Mac is the laptop, use two terminal windows.

    ```sh
    allmyram invite
    ```

    It prints an invite: one line starting `allmyram-invite-v1:`. The
    invite is a secret, good for 15 minutes and one connection. Leave
    `invite` running; it says `waiting for the runner to connect...`.

4. On the Mac, from the directory you unpacked, run the install with
   `--join`, giving limactl's absolute path:

    ```sh
    cd allmyram-vX.Y.Z-darwin-arm64
    ./allmyram install --limactl /opt/homebrew/bin/limactl --name macbook --join
    ```

    It asks `Invite: `. Paste the invite line. It reads the invite from the
    terminal, never from an argument, so `ps` and shell history never hold
    it. It checks the invite's form and every other input before it changes
    anything.

5. After `== join`, the Mac prints a fingerprint:

    ```
    fingerprint: ABCD-EFGH
    check that the laptop shows the same fingerprint, and approve there
    ```

    The laptop asks:

    ```
    Approve macbook (new runner), fingerprint ABCD-EFGH? [y/N]
    ```

    If the name and the fingerprint match, type `y` or `yes`. Anything else
    refuses the join. Touch ID asks only when the day key needs renewing. The
    laptop signs the runner's host certificate, records the runner in
    `client.json` and prints `macbook joined`; the Mac prints `joined`.

6. Wait for the install to finish. On its first start the runner downloads
   the VM image from the image's GitHub release, checks it and keeps it in
   its cache. Then it creates and starts its VM and checks its egress; the
   install prints the check lines and either
   `egress self-check passed=true` or `start-up egress self-check failed`,
   and ends with the allmyram version it installed (`allmyram vX.Y.Z`).
   It exits 0 only when the check passed. A first `passed=false` isn't
   final: the runner recreates the VM and checks again.

A failed join tells you to run `allmyram invite` for a new invite and
rerun with `--join`. [If the join
fails](add-a-linux-runner.md#if-the-join-fails) on the Linux page lists the
messages you may see and what each means; they are the same on a Mac.

## Options

- If you want to limit which registries jobs pull from, add
  `--registries FILE`, one `host[:port]` per line (`#` comments allowed). To return to the
  defaults, delete `registries` from the state directory and rerun.
- If you want to use a host key you made, add `--host-key FILE`, with
  `FILE.pub` beside it. A different key needs a new join.

## Upgrade a Mac runner

Upgrade runners before clients: a runner refuses request fields it doesn't
know, so a newer client's runs fail against an older runner.

Download, check and unpack the new release on the Mac, as in steps 1 and 2,
with the new version in place of `vX.Y.Z`. Then run the new binary's
install with no flags; the ones you gave before are kept:

```sh
cd allmyram-vX.Y.Z-darwin-arm64
./allmyram install
```

It stops the agent, which stops the VM, copies the new binary into place
and starts the agent again. The runner then recreates the VM from the
cached image, which downloads nothing unless the new release pins a new
image. The job data disk is kept.

Then check that the runner's copy is the new version. The first line is
`allmyram vX.Y.Z`:

```sh
~/Library/Application\ Support/allmyram/bin/allmyram version
```

The host certificate renews itself as on Linux; after a long absence, run
`allmyram renew macbook` on the laptop.

## Rejoin a Mac runner

Pass `--join` again, with a fresh `allmyram invite`. `--join` is never
remembered. A failed rejoin that changed nothing starts the runner again
with its previous trust.

## Remove a Mac runner

1. On the laptop: `allmyram remove macbook`.
2. On the Mac, stop the agent:

    ```sh
    launchctl bootout gui/$(id -u)/name.allmyram.runner
    ```

3. Wait until the runner has stopped its VM, which can take 2 minutes after
   `bootout` returns. Both must hold: the first command fails, and the
   second prints nothing.

    ```sh
    launchctl print gui/$(id -u)/name.allmyram.runner
    pgrep -f "Application Support/allmyram/lima"
    ```

4. Remove the files:

    ```sh
    rm ~/Library/LaunchAgents/name.allmyram.runner.plist
    rm -r ~/Library/Logs/allmyram ~/Library/Application\ Support/allmyram
    ```

Removing the state directory while the VM still runs leaves a VM process
with nothing to stop it. Nothing else on the Mac was changed.

## The job data disk won't mount

Every VM start fails its service check, and `runner.log` says the VM's
allmyram services are not active. The data disk outlives every recreate of
the VM, so a damaged filesystem on it stays damaged. It holds only running
workspaces and caches, so delete it and let the runner make a blank one.

1. Stop the runner and wait until it has stopped the VM, as in
   [Remove a Mac runner](#remove-a-mac-runner): `launchctl print` fails and
   `pgrep` prints nothing.

    ```sh
    launchctl bootout gui/$(id -u)/name.allmyram.runner
    launchctl print gui/$(id -u)/name.allmyram.runner
    pgrep -f "Application Support/allmyram/lima"
    ```

2. Delete the VM and the disk. The VM's config names the disk, so both go.
   Use the `limactl` you gave `--limactl`.

    ```sh
    export LIMA_HOME=~/Library/Application\ Support/allmyram/lima
    limactl delete --force allmyram
    limactl disk delete allmyram-data
    unset LIMA_HOME
    ```

3. Start the runner again. It creates the VM and a blank disk, which the VM
   formats at its first boot.

    ```sh
    launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/name.allmyram.runner.plist
    ```
