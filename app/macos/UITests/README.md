# Hoard UI tests (`app/macos/UITests`)

XCUITest suites for `Hoard.app`, built via XcodeGen (`../project.yml`) and run
in an isolated macOS VM through `run-ui` (`just app-e2e`, `just app-e2e-fast`,
`just app-screenshots`, or CI's `just app-e2e-local`).

## Do not use sleep to wait for UI or async state

Never add `Thread.sleep`, `Task.sleep`, or fixed `RunLoop.run` delays to wait
for windows, controls, animations, or background tasks in `UITests/`, `Tests/`,
or `HoardPreviews/`:

- In XCUITest, wait on `element.waitForExistence(timeout:)` or
  `wait(for: [expectation(for: NSPredicate(...), evaluatedWith: ...)], timeout:)`.
- In `HoardPreviews` and Swift unit tests, wait on explicit model/state
  predicates (such as `Gate.waiting` or a published notice/status property),
  never a fixed wall-clock sleep.
- The only remaining short polls here are for AppKit/Quartz geometry that
  exposes no completion callback (the menu bar status item's initial layout
  frame in `launchViaMenuBar`, and cropped pixel stability in
  `HoardScreenshots.screen`). Do not add new ones.

## Bounded runs that say where they are

A run takes 1 to 4 minutes and holds the runner's Mac while it lasts, so
`run-ui` bounds it: `xcodebuild` fails a test after 5 minutes
and still hands back the result bundle, and `allmyram run --time-limit 30m`
stops the job, which `run-ui` then says. While the tests run, each test's
start and end stream to the terminal (and so to Hoard and the sink);
`xcodebuild`'s whole output is written among the job's artifacts as it
comes (`xcode.log`), so it comes back with the result bundle when the
tests fail and with whatever the runner keeps of a job stopped at its
30 minutes; a run that passes removes it. `just app-e2e-local` sets no job limit of its own, only the per-test
ones (CI's job has its own timeout), and a failure there prints the whole
log, since nothing hands it back.

A `fakeserve` route the app waits on must answer: give it a `delay_ms` (at
most 5000), never a hold file nothing creates. An answer that never comes
leaves a spinner turning, and XCUITest waits for the app to be idle before
each look, so the test crawls; a failure message that lists every text in a
long table makes that hours.

## Suites and recipes

- **`HoardE2ETests`** (`just app-e2e-fast`): 5 fast `fakeserve` layout and
  filter tests. `testTabSwitcherStaysPutAcrossTabs` exercises the real menu bar
  status item; the remaining tests pass `HOARD_E2E_OPEN_WINDOW=1` (a
  `#if DEBUG`-only hook guarded from Release builds by `../bundle.sh`) to open
  the Hoard window directly.
- **`HoardSetupE2ETests`** (`just app-e2e`): 2 owner-key setup, day-key
  renewal, and key-replacement tests running the real `allmyram` CLI against
  per-test scratch directories (`HOARD_E2E_ROOT`). `just app-e2e` and CI's
  `just app-e2e-local` run both `HoardE2ETests` and `HoardSetupE2ETests`.
- **`HoardScreenshots`** (`just app-screenshots [SHOTS...] [--light|--dark]`):
  captures Retina PNGs for `docs/images/hoard/`. Defaults to the 6 docs views
  (`menu`, `setup`, `setup-done`, `runs`, `hoard`, `settings`); pass shot names
  or `--light`/`--dark` to recapture only what changed (`run-window` is also
  available explicitly).

## Local pre-build and VM fallback

When Xcode is installed on the developer Mac, `run-ui` compiles
`Hoard.xcodeproj` locally with warm DerivedData (`build/e2e-derived-{submit,screenshots}`)
and ships `Build/Products` (~17 MiB) plus the recorded local Xcode major.minor
version to the macOS guest for `xcodebuild test-without-building -xctestrun`.
If the guest's Xcode major.minor differs, or `ALLMYRAM_UI_BUILD_IN_VM=1` is set,
the guest automatically falls back to building from source. See
[docs/how-to/add-a-mac-runner.md](../../../docs/how-to/add-a-mac-runner.md) for
runner setup.
