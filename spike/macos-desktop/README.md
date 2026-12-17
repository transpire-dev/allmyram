# Can a headless macOS guest drive its own menu bar?

Hoard's UI tests click a status item. Before changing the Mac runner, check
whether a job started over SSH can make that click in an unattended guest.
The probe launches a small SwiftUI app, opens its menu bar popover, clicks
a button and checks the resulting text. It needs no hoard credentials.

## Run the experiment

1. On the Mac mini, prepare a disposable Apple silicon macOS VM with Xcode
   and XcodeGen. A candidate for Tart is
   `ghcr.io/cirruslabs/macos-golden-gate-xcode:27.3`. Check XcodeGen
   separately. Use a dedicated guest account with no personal data.
2. Boot without a viewer. The guest must have an unlocked graphical login
   as the SSH user and Remote Login enabled. Verify the guest SSH host key
   independently and configure key authentication. Use a trusted guest
   reachable from the machine running the launcher, e.g. the mini itself.
3. From this directory run `./run-in-guest guest-alias`. Keep typing in a
   host editor during the run. Record the VM manager, guest OS, Xcode
   version, any prompts, exit code and whether focus or input moved.
4. Inspect the guest's printed workspace under `build/Logs/Test` before
   discarding the clone. Repeat from a clean clone to check that a prior
   approval or attached viewer did not mask a first-run prompt.

Success requires one passing UI test with no manual interaction or host
focus change. If SSH fails to reach the desktop, run `./probe test` in
Terminal inside the same guest workspace to distinguish a session problem
from an app or test failure. A manual pass alone leaves the question open.

The launcher sends only the two Swift files, project spec and probe. It
streams output and returns the pipeline status. The guest keeps the build
and results until disposal. VM provisioning, cleanup, job timeouts and
allmyram scheduling are outside this experiment. The VirtualMac model
check guards against mistakes. It cannot authenticate a guest.

For a compile-only check on a physical Mac, use `./probe build`.

## Offline Tart experiment on the Mac mini

The offline path uses Tart's guest agent over a virtual socket. It needs
no SSH server or XcodeGen inside the guest. The host gives Tart a connected
Unix datagram socket for its NIC. The other end counts and discards frames.
The launcher disables graphics, clipboard, audio and USB sharing and passes
no host directories. It provisions four virtual CPUs and 6144 MiB of RAM.

1. On a Mac with XcodeGen run `./pack`. Check the five archive members
   with `tar tzf build/desktop.tar.gz`.
2. Put that archive, `offline.py`, `run-offline`, `cancel-case` and
   `focus.swift` together on the test host. From that directory, with
   Tart 2.43.0 on PATH and Apple developer tools installed, run the commands
   below. Clone the base only once. The image download was 70.2 GB.
   Allow room for the unpacked image and each clone's writes.
3. Use `tart list` after each run. The probe stops its VM. Once finished
   inspecting results, use `tart delete NAME` with the exact disposable
   clone name it printed. Keep the stopped base for the next experiment.

```sh
export TART_NO_AUTO_PRUNE=1
tart clone ghcr.io/cirruslabs/macos-golden-gate-xcode@sha256:94b7a957fc748b3e0a8c70a13f51bd81500cd7114b08669525b50446275fc896 amr-desktop-base
caffeinate -i swift focus.swift amr-desktop-base
caffeinate -i bash run-offline amr-desktop-base cancel
```

The focus sampler compares the frontmost process with the initial one every
100 ms. Leave the mini's desktop idle. A manual app switch also counts as
a change. Missing samples or a host without a visible desktop fail the
measurement. To check only the guest run, use `bash run-offline amr-desktop-base`.
Run `python3 -m unittest -v test_offline` beside the Python sources to check
the datagram sink independently.

### Observations on 2026-12-16

The mini ran macOS 27.2.1 with 16 GiB. The guest reported VirtualMac2,1,
macOS 27.3 (26C62), Xcode 27.3 (27C47) and the same admin user at the
console and in the agent. The measured UI run reached the agent in 30 s
and finished in 63 s including guest boot and shutdown. The result bundle
recorded exactly one passing test. No app switch or missing observation
occurred in 599 focus samples. The host discarded 89 Ethernet frames.

The guest had no virtiofs mount and no route for 192.0.2.1, 192.168.1.1,
100.64.0.1 or 2001:db8::1. Scoped IPv6 defaults on utun interfaces
made counting default routes misleading. Darwin route also returned zero
when it printed "not in table". Fresh clones did not see a marker written
to the previous guest's temporary directory.

A deliberate exit 37 reached the host with separate stdout and stderr.
For cancellation, the host observed the job's start line before stopping
the VM. The client exited 1 with a transport-unavailable error. That is
insufficient to assign a job exit code. A runner needs to record its own
cancellation decision and treat unexplained disconnection as unknown.

### Limits

A sampling interval can miss brief focus changes. This tested a SwiftUI
menu bar app, not Hoard's complete workload. The offline NIC has no proxy
or public egress. Route lookups do not establish resistance to a hostile
guest. Owner resource admission, preemption, crash recovery, automatic
clone disposal and the allmyram job protocol remain untested. The base
image, host and guest agent are trusted for this experiment.

### Host sleep and loss of the observer

The mini slept during another repeat and the remote terminal connection
dropped. On reconnection the clone was still running. The guest reached
the build step before we explicitly stopped it. The transport error and
494 unchanged host focus samples came with no completed test result.
Count this attempt as interrupted. The exit trap also tried to stop the
already stopped VM. A runner must reconcile the actual VM state after
losing contact and tolerate a repeated stop. We verified that all seven
disposable clones were gone and the base was stopped after cleanup.

## Repeat through the Go runner

Use a disposable runner state directory with a stopped
`tart/vms/base` prepared as in the [Mac setup guide](../../docs/how-to/add-a-mac-runner.md#enable-offline-macos-jobs-on-an-existing-runner).
Never use the installed runner's state. The startup test reaps guest clones
in this directory. The tests also need Git and limactl on PATH.

From the repository root, after setting `ALLMYRAM_TEST_STATE` to the
absolute path of that directory, run the following on the test Mac.

```sh
spike/macos-desktop/pack
export ALLMYRAM_TEST_TART="$(command -v tart)"
export ALLMYRAM_TEST_DESKTOP="$PWD/spike/macos-desktop/build/desktop.tar.gz"
go test -tags integration -count=1 -v ./internal/runner -run '^Test(SubmitTart.*|TartStartup)$'
```

The tests submit through the Go runner in process. They cover the
snapshot, literal arguments, both output streams, a deliberate exit 1,
the guest-only menu bar test, cancellation after the first log line,
Lima exclusion, staged workspace removal and startup cleanup of a stopped
orphan. They do not install a LaunchAgent or contact a deployed runner.

## Prepare the smaller offline Xcode base

This is a provisioning boot. Use an empty, private Tart home and keep
the runner stopped until provisioning is complete. Start with a Mac that
already has Xcode 27.3 in Applications and XcodeGen on PATH. Run from
this directory, with Tart 2.43.0 on PATH. Use the same TART_HOME for
both terminals. The base download is about 34 GB. The 85 GB disk limit
leaves room for temporary guest builds and allocates space on demand.

```sh
export TART_NO_AUTO_PRUNE=1
tart clone ghcr.io/cirruslabs/macos-golden-gate-base@sha256:c0d35e8553bbf76548ee27eaf7399b87520ce9774c21d1872cfac3c41dee79f6 base
tart set base --cpu 4 --memory 6144 --disk-size 85
codesign --verify --strict /Applications/Xcode.app
mkdir -p build
mkdir -m 700 build/lean-tools
COPYFILE_DISABLE=1 tar -cf build/lean-tools/Xcode.tar --no-xattrs \
  --exclude='Xcode.app/Contents/_MASReceipt' -C /Applications Xcode.app
cp -L "$(command -v xcodegen)" build/lean-tools/xcodegen
python3 offline.py base --tools build/lean-tools
```

In the second terminal wait for `tart exec base sw_vers` to respond, then
check that the guest has space with `tart exec base df -h /System/Volumes/Data`.
The guest expanded its filesystem on boot during the experiment. Pass
only these two files through the read-only share. Never mount the host's
Applications directory, developer home or keychain.

```sh
tart exec base /bin/bash -ec '
  cd "/Volumes/My Shared Files/tools"
  sudo -n /usr/bin/tar -xf Xcode.tar -C /Applications
  test ! -e /Applications/Xcode.app/Contents/_MASReceipt
  codesign --verify --strict /Applications/Xcode.app
  sudo -n xcode-select --switch /Applications/Xcode.app/Contents/Developer
  sudo -n mkdir -p /usr/local/bin
  sudo -n install -m 755 xcodegen /usr/local/bin/xcodegen
  /usr/local/bin/xcodegen version
  xcodebuild -version
'
```

Review the Xcode and Apple SDKs license in the guest with
`tart exec -i -t base sudo xcodebuild -license`. If you agree, complete
first launch with `tart exec base sudo xcodebuild -runFirstLaunch`.
Stop the VM with `tart stop base` before running jobs. New job clones
must boot without the provisioning share. Remove the temporary tool
archive and its XcodeGen copy after verifying the image.

### Lean base verification on a MacBook Pro

Tart reported 48 GB for the stopped image after Xcode first launch.
The private Tart directory occupied 45 GiB after removing the OCI
download cache. No simulator runtimes were downloaded.

On the first boot the agent's control socket existed before the agent
could answer. The harness retries that connection error during its
bounded startup window. Xcode's first version check also exceeded the
original 20-second limit, so guest checks now have 120 seconds.

The fresh clone on the active laptop recorded one passing XCUITest.
Tart was frontmost in zero of 1,533 samples. In 602 samples a different
app was frontmost than at the start, so the stricter focus check failed.
The sampler cannot attribute those changes to the test or user activity.
Run on an idle desktop for an unchanged-focus measurement.
