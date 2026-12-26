# How to build and test Hoard

Hoard is the Mac app, in `app/macos`. [How to install
Hoard](../../how-to/install-hoard.md) is the page for someone using it.

## Build it and run its unit tests

`just app` builds the app for yourself, in `build/Hoard.app`, with this
checkout's `allmyram` inside it. `just app-test` runs the unit tests of
`HoardKit`, `HoardUI` and `fakeserve`.

If you changed a view, `just app-previews [--only SUBSTR] [--light|--dark]`
draws the views off-screen, with a made-up hoard, to `build/app-previews/`.
`--list` lists the scene names.

## Run the UI tests in a VM

`just app-e2e` drives the app with XCUITest, which takes over the whole
screen, so it runs the tests in a disposable allmyram macOS guest.

On a Mac with Go, XcodeGen and just installed, choose a Mac runner from
your allmyram client config that takes native macOS jobs: one [installed
for macOS jobs only](../../how-to/add-a-mac-runner.md#install-a-macos-only-runner),
or one with [macOS jobs enabled
later](../../how-to/add-a-mac-runner.md#enable-offline-macos-jobs-on-an-existing-runner). Replace `ui-mac` with its name. The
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

`just app-e2e` runs both `HoardE2ETests` (5 fast `fakeserve` UI and layout
tests) and `HoardSetupE2ETests` (2 owner-key setup and key-replacement
tests). If you only changed views or layout, run `just app-e2e-fast` to run
`HoardE2ETests` alone.

The recipe builds the client from this checkout. Set `ALLMYRAM_CLIENT`
to use another native-capable binary or `ALLMYRAM_CONFIG` to select a
client config. When Xcode is installed locally, the recipe builds the test
bundle first, using warm local DerivedData, and ships the built products to
the guest for `xcodebuild test-without-building`. If the guest's Xcode
major.minor version differs, or `ALLMYRAM_UI_BUILD_IN_VM=1` is set, the
guest builds from source instead. The guest needs Xcode and a logged-in
desktop.

Only the disposable VM runs XCUITest. If the runner is unavailable the
command fails. The result count comes from the guest's XCTest result
bundle. Zero tests or any skipped test fails the run. When a test fails,
the bundle comes back as the job's artifacts, in `build/app-e2e/`; open it
in Xcode.

`just app-screenshots [SHOTS...] [--light|--dark]` uses the same runner to
take pictures of Hoard on the guest's screen and fetches them to
`build/app-screenshots/`, in a directory for each run. With no arguments it
captures the 6 views shown in `docs/images/hoard/` (`menu`, `setup`,
`setup-done`, `runs`, `hoard`, `settings`), light and dark; `run-window`
can be asked for by name. If you only changed one view, pass its name (for
example, `just app-screenshots runs` or `just app-screenshots settings
--dark`) to recapture only those pictures. They show the same made-up hoard
`just app-previews` draws. The docs' pictures, in `docs/images/hoard/`, are
copies of them: after changing a view, look over the new ones and copy them
there. The guest's user must be able to write to `/Applications`, where the
recipe puts Hoard so that Settings shows the usual path.

The Mac workflow runs the same tests with `just app-e2e-local` on GitHub's
macOS runner, which is itself a VM. That recipe builds and tests in the
checkout on the machine it starts on, and refuses unless that machine
is a VM. Never run it on the Mac you develop on.
