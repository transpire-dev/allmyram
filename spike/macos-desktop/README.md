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
