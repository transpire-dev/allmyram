# How to add a Mac runner

This turns an Apple-silicon Mac into a runner in your hoard. It runs as you:
no `sudo`, and no root process anywhere. You need a
[set-up laptop](set-up-the-laptop.md); if this Mac is the laptop, it already
is. [Mac runner](../reference/mac-runner.md) lists everything the install
puts in place.

## Before you start

- Lima 2.3 or later: `brew install lima`.
- git 2.40 or later at `/usr/bin/git`, which is the git the runner runs,
  whatever your shell finds first. `/usr/bin/git` runs the git of the
  developer directory `xcode-select -p` prints, or `DEVELOPER_DIR`'s when
  your shell sets it, which the agent doesn't see; check with
  `env -u DEVELOPER_DIR /usr/bin/git --version`. If that is older, point it
  at Xcode's:
  `sudo xcode-select -s /Applications/Xcode.app/Contents/Developer`.
  Without Xcode, install the Command Line Tools with `xcode-select --install`.

Install checks both before it changes anything, and refuses with the tool,
what it found, the version needed and the fix. See [Host
tools](../reference/mac-runner.md#host-tools).
- A logged-in graphical session on the Mac. The runner is a LaunchAgent,
  which can't be started over plain ssh.

## Steps

If this Mac is the laptop and you [installed it from a
release](set-up-the-laptop.md#install-allmyram), and still have the
download directory, `allmyram-vX.Y.Z`, `cd` into it and skip to step 3.
If you deleted it, or installed `allmyram` with Hoard, start at step 1.

To build the binary from a checkout instead, run `just build-darwin` in the
checkout, which writes `dist/darwin-arm64/allmyram`, and skip steps 1 and
2. Step 4 shows the install command for that binary. A binary from `go
install` can't be a runner: it lacks the VM's Linux binaries, which the
release and `just build-darwin` carry inside it.

1. On the Mac, make a directory for the release and download the
   darwin/arm64 tarball and `SHA512SUMS` from the newest `vX.Y.Z` release
   on the [releases page](https://github.com/transpire-dev/allmyram/releases)
   into it, with the release's version in place of `vX.Y.Z`. Use `gh` or
   `curl`, not a browser: macOS quarantines a file a browser downloads, and
   a quarantined binary can be refused even though it is signed.

    ```sh
    mkdir allmyram-vX.Y.Z && cd allmyram-vX.Y.Z
    gh release download vX.Y.Z --repo transpire-dev/allmyram --pattern '*darwin-arm64*' --pattern SHA512SUMS
    ```

    Or download with `curl` in place of `gh release download`. The
    attestation check in the next step still needs `gh`.

    ```sh
    curl -fL -O https://github.com/transpire-dev/allmyram/releases/download/vX.Y.Z/allmyram-vX.Y.Z-darwin-arm64.tar.gz \
      -O https://github.com/transpire-dev/allmyram/releases/download/vX.Y.Z/SHA512SUMS
    ```

2. Check the download, and unpack it only if the checks pass:

    ```sh
    shasum -a 512 -c SHA512SUMS --ignore-missing \
      && gh attestation verify allmyram-vX.Y.Z-darwin-arm64.tar.gz --repo transpire-dev/allmyram \
      && tar -xzf allmyram-vX.Y.Z-darwin-arm64.tar.gz
    ```

    `shasum` prints `allmyram-vX.Y.Z-darwin-arm64.tar.gz: OK`, which shows
    the files arrived intact. `SHA512SUMS` comes from the same release, so
    it can't show who built them. `gh attestation verify` checks that the
    repository's release workflow built the tarball; it needs `gh`, signed
    in with `gh auth login`. Without `gh`, leave out the `gh attestation
    verify` line, and the checksum is your only check. If the checksum
    fails, the files are damaged or incomplete: `cd ..`, delete the
    `allmyram-vX.Y.Z` directory, and download again. If `gh attestation
    verify` can't run, because `gh` isn't signed in or can't reach GitHub,
    fix that and run the check again. Install nothing until it passes. If it
    runs and says the attestation doesn't verify on a download whose
    checksum passed, stop. The release itself is suspect, and downloading
    again won't fix it. Don't install it; [report it](https://github.com/transpire-dev/allmyram/security/advisories/new),
    as [SECURITY.md](https://github.com/transpire-dev/allmyram/blob/main/SECURITY.md) describes.

3. On the laptop, start the invite, just before you run the install on the
   Mac. If the Mac is the laptop, use two terminal windows.

    ```sh
    allmyram invite
    ```

    It prints an invite: one line starting `allmyram-invite-v1:`. The
    invite is a secret, good for 15 minutes and one connection. Leave
    `invite` running; it says `waiting for the runner to connect...`.

4. On the Mac, in the `allmyram-vX.Y.Z` directory, run the install with
   `--join`, giving limactl's absolute path:

    ```sh
    allmyram-vX.Y.Z-darwin-arm64/allmyram install --limactl /opt/homebrew/bin/limactl --name macbook --join
    ```

    For a binary you built, run this in the checkout instead:

    ```sh
    dist/darwin-arm64/allmyram install --limactl /opt/homebrew/bin/limactl --name macbook --join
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
    refuses the join. The owner key asks you to approve only when the day key needs renewing. The
    laptop signs the runner's host certificate, records the runner in
    `client.json` and prints `macbook joined`; the Mac prints `joined`.

6. Wait for the install to finish. On its first start the runner downloads
   the VM image (about 270 MB) from the image's GitHub release, checks it and
   keeps it in its cache; the install says when it is waiting for that, and
   waits up to 40 minutes for it. Then the runner creates and starts its VM and
   checks its egress; the install waits up to 5 minutes for that. It prints a
   line for each check, `✓` and its name for one that passed, and for one that
   failed `✗`, its name, what was expected and what happened. It then prints
   `egress self-check: passed` or `egress self-check: failed`, and ends with
   the allmyram version it installed (`allmyram vX.Y.Z`). It exits 0 only when
   the check passed. A first failing check isn't final: the runner recreates
   the VM and checks again.

7. Allow the runner under Local Network. On the Mac, open System Settings >
   Privacy & Security > Local Network. If the list has an entry for the
   runner, turn it on. If it has none, macOS 27.2 and later have a + button
   under the list: add `~/Library/Application Support/allmyram/bin/allmyram`
   with it. Then restart the runner, while no job is running on it; a
   restart stops a running job:

    ```sh
    launchctl kickstart -k gui/$(id -u)/name.allmyram.runner
    ```

    Without this the runner still works, more slowly: macOS stops many of
    its sends to other machines on your network, so clients on the same
    network reach it through tailcat's relay more often. If the list has no
    entry and no + button, leave it; the runner keeps working by relay. See
    [The runner is slow to reach from the same
    network](#the-runner-is-slow-to-reach-from-the-same-network).

A failed join tells you to run `allmyram invite` for a new invite and
rerun with `--join`. [If the join
fails](add-a-linux-runner.md#if-the-join-fails) on the Linux page lists the
messages you may see and what each means; they are the same on a Mac.

## Run your first job

From inside any git repository on the laptop that has at least one commit,
with your runner's name in place of `NAME`:

```sh
allmyram run --runner NAME --no-compose --image docker.io/library/alpine:3.20 -- echo hello
```

`--no-compose` keeps the repository's own Compose files out of this first
run.

It prints `hello`, then a line with the memory and CPU time the run used,
and exits 0. The first run on a runner also pulls the image, so it takes a
little longer. Outside a git working tree, `run` stops with git's `not a
git repository`. [Run a job](run-a-job.md) goes on from here.

## Check that the runner answers during a run

If you want to confirm the runner behaves under load, start a run that
lasts, and ask for its state from another terminal while it runs. The
run's ID is the job's hostname:

```sh
allmyram run --runner NAME --image docker.io/library/alpine:3.20 -- sh -c 'hostname; sleep 90'
allmyram status --runner NAME RUN_ID   # from a second terminal, 30 s in
```

`status` should print at once, with `"state":"Running"`. If it waits for the
run to end, two connections are fighting over the laptop's one tailcat key; see
[the tunnel](../reference/cli.md#the-tunnel).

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
with the new version in place of `vX.Y.Z`, so it gets a directory of its
own. Then, in that directory, run the new binary's install with no flags;
the ones you gave before are kept:

```sh
allmyram-vX.Y.Z-darwin-arm64/allmyram install
```

It stops the agent, which stops the VM, copies the new binary into place
and starts the agent again. The darwin `allmyram` is signed as
`org.allmyram.allmyram` from the first release that carries Hoard. macOS
ties the Local Network allowance to the signing identity, so after the first
signed upgrade the runner may have lost it: check the list as in step 7 of
[Steps](#steps), and allow the runner again if it is off or missing. The
runner then recreates the VM from the cached image, which downloads nothing
unless the new release pins a new image. The job data disk is kept. A sink
on this Mac keeps its own copy of `allmyram`, which this leaves alone;
[upgrade it](collect-telemetry-with-a-sink.md#upgrade-the-sink-on-a-mac)
with its own install.

Then check that the runner's copy is the new version. The first line is
`allmyram vX.Y.Z`:

```sh
~/Library/Application\ Support/allmyram/bin/allmyram --version
```

The host certificate renews itself as on Linux; after a long absence, run
`allmyram renew macbook` on the laptop.

To do this with one command, see [Upgrade runners with
Ansible](upgrade-runners-with-ansible.md).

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

## The runner is slow to reach from the same network

macOS's Local Network privacy applies to a LaunchAgent. Until the runner is
allowed, a packet it sends first to an address on your network fails with
`sendto: no route to host` in `runner.log`. A direct path can still form
when the client's packets arrive first, so some connections are direct and
many go through tailcat's relay. Runs work either way. On one Mac mini a
short job took about 3.8 s relayed and 2.0 s direct, and `allmyram status`
for a running job waited until the job ended.

To see whether it is happening now, count the failures one run adds to the
log. On the Mac, note the log's length:

```sh
wc -l < ~/Library/Logs/allmyram/runner.log
```

Run a short job on this runner from a laptop on the same network. Then
count the failures in the lines after that length, with the number in place
of `N`:

```sh
tail -n +$((N + 1)) ~/Library/Logs/allmyram/runner.log | grep -c 'no route to host'
```

Any count above 0 is a reason to check the Local Network list. If the
runner is already allowed there, or the list has no entry for it and no +
button, change nothing: the runner keeps working by relay. Otherwise allow
it as in step 7 of [Steps](#steps), without restarting, and measure again
the same way. Leave out `-c` to print the lines, which name the address
each send went to. If sends to your laptop's address still fail, wait until no
job is running, restart the runner, and measure once more. On one Mac mini
the count after allowing and restarting was 0; whether the restart was
needed wasn't tested. Failures that remain for addresses of another machine
in the hoard, on a network this Mac can't reach, aren't this problem.

On that Mac mini the allowance was still in force after one upgrade of an
unsigned binary. The first upgrade to a signed binary changes the signing
identity, so allow it again then. Whether the allowance then survives later
signed upgrades hasn't been tested. If the failures come back after an
upgrade, check the Local Network list again
([experiment 39](../experiments/39-mac-runner-local-network.md) has the
evidence).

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

## Install a macOS-only runner

To run only native macOS jobs, skip the Lima prerequisite. Install Tart
and prepare the private `base` using step 1 in the next section. Follow
the invite and fingerprint steps above. In place of the Linux install
command use this command on the Mac.

```sh
dist/darwin-arm64/allmyram install --macos-only --tart "$(command -v tart)" --name macbook --join
```

The installer waits for the native listener. No guest boots until the
first native job. Use a client with `--target macos` support. The runner
keeps this setting on reinstall. To enable Linux later, reinstall with
`--macos-only=false` and supply `--limactl` as above. The native-only
mode requires Tart.

## Enable offline macOS jobs on an existing runner

Use an Apple silicon Mac with a working Linux runner. Finish any jobs
before reinstalling. Use Tart 2.42.0. Tart 2.43.0 drops the connection
while the workspace is copied into the guest once a repository holds more
than a few hundred files, and the run ends `Stopped (Error)`
([tart#1492](https://github.com/cirruslabs/tart/issues/1492)). The
following example uses the Golden Gate Xcode 27.3 image tested on the Mac
mini. The compressed
download is about 70 GB. Allow space for the unpacked image and writes
from a disposable clone. Use an image you trust with a logged-in desktop
and Tart guest agent. Never sign in to personal services in the base.

1. Install Tart and prepare a dedicated home as the runner owner. Run
   the clone command once. The subshell keeps your normal Tart home
   separate.

    ```sh
    (
      set -e
      export TART_HOME="$HOME/Library/Application Support/allmyram/tart"
      export TART_NO_AUTO_PRUNE=1
      mkdir -m 700 "$TART_HOME"
      tart clone ghcr.io/cirruslabs/macos-golden-gate-xcode@sha256:94b7a957fc748b3e0a8c70a13f51bd81500cd7114b08669525b50446275fc896 base
      tart list
    )
    ```

2. Check that the local VM named `base` is stopped. Run the installer
   from the build containing native support. Supply the absolute path
   of the Tart executable.

    ```sh
    dist/darwin-arm64/allmyram install --tart "$(command -v tart)"
    ```

3. From the laptop, [submit a native job](../reference/mac-runner.md#native-macos-jobs)
   using this runner's name.

Later installs keep the setting. To disable native jobs, wait for all
guests to finish and run the installer with `--tart=`. The base stays
on disk. If a crash left a job clone, restart with Tart enabled first
so the runner can clean it up.

## Run Hoard UI tests in the VM

On a Mac with Go, XcodeGen and just installed, choose a macOS runner
from your allmyram client config. Replace `ui-mac` with its name. The
Git setting stays in this clone and applies to its linked worktrees.

```sh
git config --local allmyram.uiRunner ui-mac
just app-e2e
```

For a single invocation, `ALLMYRAM_UI_RUNNER` takes precedence. With
neither setting the recipe stops before building or submitting a job.

```sh
ALLMYRAM_UI_RUNNER=other-mac just app-e2e
just app-e2e-fast
just app-e2e -only-testing:HoardE2ETests/HoardE2ETests/testTabSwitcherStaysPutAcrossTabs
```

`just app-e2e` runs both `HoardE2ETests` (5 fast `fakeserve` UI/layout tests)
and `HoardSetupE2ETests` (2 owner-key setup and key-replacement tests). If you
only changed views or layout, run `just app-e2e-fast` to run `HoardE2ETests`
alone.

The recipe builds the client from this checkout. Set `ALLMYRAM_CLIENT`
to use another native-capable binary or `ALLMYRAM_CONFIG` to select a
client config. When Xcode is installed locally, `run-ui` pre-builds the
test bundle using warm local DerivedData and ships the built products to
the guest for `xcodebuild test-without-building`; if the guest's Xcode
major.minor version differs, or `ALLMYRAM_UI_BUILD_IN_VM=1` is set, the
guest falls back to building from source. The guest needs Xcode and a
logged-in desktop.

Only the disposable VM runs XCUITest. If the runner is unavailable the
command fails. The result count comes from the guest's XCTest result
bundle. Zero tests or any skipped test fails the run. When a test fails,
the bundle comes back as the job's artifacts, in `build/app-e2e/`; open it
in Xcode.

`just app-screenshots [SHOTS...] [--light|--dark]` uses the same runner to
take pictures of Hoard on the guest's screen and fetches them to
`build/app-screenshots/`, in a directory for each run. With no arguments it
captures the 6 views shown in `docs/images/hoard/` (`menu`, `setup`,
`setup-done`, `runs`, `hoard`, `settings`) in both light and dark modes
(`run-window` can be requested explicitly). If you only changed one view,
pass its name (for example, `just app-screenshots runs` or
`just app-screenshots settings --dark`) to recapture only those PNGs. They
show the same made-up hoard `just app-previews` draws. The docs' pictures,
in `docs/images/hoard/`, are copies of them: after changing a view, look
over the new PNGs and copy them there. The guest's user must be able to
write to `/Applications`, where the recipe puts Hoard so that Settings
shows the usual path.

CI runs the same tests with `just app-e2e-local` on GitHub's macOS
runner, which is itself a VM. That recipe builds and tests in the
checkout on the machine it starts on, and refuses unless that machine
is a VM.
