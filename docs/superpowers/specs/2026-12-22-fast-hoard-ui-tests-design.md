---
search:
  exclude: true
---

# Fast Hoard UI tests, previews, and screenshots

Date: 2026-12-22

## Problem

Iterating on Hoard (`app/macos`) is slow in four separate places:

1. **Local previews (`just app-previews`) take 1m 44s.** `HoardPreviews` renders 156 PNGs (78 scenes × light/dark), and each render runs `for _ in 0..<5 { RunLoop.current.run(until: Date().addingTimeInterval(0.1)) }` — 78 seconds of unconditional sleeping at 32% CPU. There is no CLI filter to render only the scenes under development.
2. **Cold Xcode compilation inside the Tart VM on every `app-e2e` and `app-screenshots` run.** Every submission clones `app/macos` into an ephemeral Tart VM with empty DerivedData and compiles `HoardKit`, `HoardUI`, `HoardApp`, and `HoardE2ETests` from scratch (~60–90s in CI and on the Mac runner). Meanwhile `run-ui` also compiles `./cmd/allmyram` twice locally (`allmyram-setup`/`helper` and client).
3. **Eight cold launches and menu-bar settle dances across `HoardE2ETests`.** All 6 tests in `HoardE2ETests.swift` catch real AppKit/SwiftUI/bundle regressions, so none should be deleted. However, each of the 4 pure `fakeserve` layout/filter tests launches `Hoard.app` cold and polls the menu bar status item in a `Thread.sleep(0.25)` loop before clicking `Open hoard…`, and `testReplacingTheOwnerKeyAsksFirst` repeats the same menu-bar dance across two relaunches. There is also no quick recipe to run only the 4 fast `fakeserve` UI tests without the 2 multi-relaunch owner-key setup tests.
4. **All-or-nothing docs screenshots (`just app-screenshots`).** Git history shows screenshot refreshes almost always touch 1–2 views (`runs`, `hoard`, `menu`, or `setup`/`settings`), yet `just app-screenshots` always runs both light and dark passes, runs real `Set Up` (`allmyram init`) twice, launches `Hoard.app` 4 times, captures unused `run-window` PNGs, polls full-screen captures every `0.3s` encoding uncompressed TIFF on every tick, and fails unless all 14 PNGs come back.

## Goals and constraints

- **Zero lost test coverage:** Keep all 6 `HoardE2ETests` and preserve real menu-bar click coverage, real `allmyram init` / `renew-day-key` coverage, and real modal confirmation + relaunch persistence coverage.
- **Release isolation preserved:** Every Debug-only test hook (`HOARD_E2E_OPEN_WINDOW` alongside `HOARD_E2E_ROOT` and `HOARD_E2E_SETUP_CLI`) stays behind `#if DEBUG` and uses the `HOARD_E2E_` prefix already enforced by `app/macos/bundle.sh` and `BundleScriptTests`.
- **Safe fallback across Xcode versions:** Local pre-building (`xcodebuild build-for-testing` → remote `test-without-building -xctestrun`) only activates when local Xcode exists, `ALLMYRAM_UI_BUILD_IN_VM` is unset, and the VM's `xcodebuild -version` major.minor matches the locally recorded version; otherwise the VM builds from source as before.
- **No private hostnames or personal paths** in tracked files.
- **CI (`just app-e2e-local`) stays fast and green** running the full E2E suite (fast layout tests + owner-key setup tests) with no workflow changes required.

## Design

### 1. Fast and filterable `just app-previews`

**Files:** `app/macos/Sources/HoardPreviews/Previews.swift`, `justfile`

- **Replace unconditional 500ms per-image sleeps with tight run-loop pumping and explicit async settle barriers:**
  - Replace `for _ in 0..<5 { ... RunLoop.current.run(until: Date().addingTimeInterval(0.1)) }` with a short layout pump (e.g., `0.01s` per turn, 3 passes, calling `layoutSubtreeIfNeeded()` each pass).
  - Add explicit `settle` barriers for the two scenes that spawn background `Task`s (`runs-detail-actions` waiting for `d.jsonNotice != nil`, and `runs-save-in-progress` waiting until `saving.gate` has entered `wait()`), so filtered runs never race against those tasks.
  - Verify visual/pixel parity on representative scenes (`runs-failed-run`, `runs-detail-actions`, `runs-save-in-progress`, `hoard-all-well`, `menu-all-well`, `settings-cli-none`, `settings-skill-none`, `owner-key-sheet-working`) against the baseline captures — paying close attention to `SettingsView`'s `.task` refresh so buttons settle enabled before capture.
- **Add CLI filtering and scene listing to `HoardPreviews`:**
  - Usage:
    - `HoardPreviews OUTPUT-DIRECTORY [--only SUBSTR ...] [--light | --dark]`
    - `HoardPreviews --list`
    - `HoardPreviews --scenario FILE`
    - `HoardPreviews --help`
  - Multiple `--only` values match any scene whose name contains any substring (case-insensitive). Unknown flags or zero matched scenes exit non-zero with a clear message naming `--list`.
  - Update `just app-previews *ARGS` with `[positional-arguments]`:
    - When called with `--list`, `--scenario`, or `--help`, invoke `HoardPreviews "$@"` directly without touching `build/app-previews`.
    - When called with no args, `rm -rf build/app-previews` and run `HoardPreviews build/app-previews`.
    - When called with filter args (`--only ...`, `--light`, `--dark`), keep existing PNGs in `build/app-previews` and run `HoardPreviews build/app-previews "$@"`.

### 2. Faster `HoardE2ETests` and fast/setup class split

**Files:** `app/macos/Sources/Hoard/HoardApp.swift`, `app/macos/UITests/HoardE2ETests.swift`, `justfile`

- **Debug-only direct window open (`HOARD_E2E_OPEN_WINDOW=1`):**
  - In `HoardApp.swift`, read `ProcessInfo.processInfo.environment["HOARD_E2E_OPEN_WINDOW"] == "1"` strictly inside `#if DEBUG` (automatically guarded from Release builds by `bundle.sh`'s existing `HOARD_E2E_` binary string check).
  - Trigger `openWindow(id: HoardApp.windowID)` and `NSApplication.shared.activate()` once on launch via a once-only guard (`@State private var openedWindow = false`) inside `BadgeLabel`'s `.task` (mounted immediately as the `MenuBarExtra` label). Verify on the real macOS 15 Tart VM that `@Environment(\.openWindow)` inside `BadgeLabel` opens the Hoard window reliably (falling back to dispatching onto `MainActor` if needed).
- **Keep menu-bar click coverage, drop redundant menu-bar dances:**
  - Keep `launchViaMenuBar` (tightening the status-item settle poll from `0..<20` × `0.25s` to `0..<50` × `0.1s` so the 5s ceiling is preserved while settling faster) in `testTabSwitcherStaysPutAcrossTabs` so clicking the real status item and `Open hoard…` stays tested on every run.
  - All other test launches (the other 3 `fakeserve` layout/filter tests, both setup tests, and the 2 relaunches in `testReplacingTheOwnerKeyAsksFirst`, preserving `HOARD_E2E_ROOT`/`HOARD_E2E_SETUP_CLI`) pass `HOARD_E2E_OPEN_WINDOW=1` and wait directly for `app.windows["Hoard"]`.
- **Split into two XCTest classes sharing a common base class inside the `HoardE2ETests` target:**
  - `HoardUITestCase` (non-final base class holding shared `setUpWithError`, `launchAndOpenWindow`, `launchViaMenuBar`, `scratch`, `relaunch`, `openSettings`, `shows`, `fingerprints`, `setUp`, `said`, `runsTable`).
  - `HoardE2ETests: HoardUITestCase` — the 4 fast `fakeserve`-only UI/layout tests (`testTabSwitcherStaysPutAcrossTabs`, `testSelectingRunKeepsSplitViewAndTableInsideWindow`, `testNotFullTableAndInspectorToggleStayInsideWindow`, `testALongerRangeListsTheOlderRun`).
  - `HoardSetupE2ETests: HoardUITestCase` — the 2 owner-key/setup CLI tests (`testSetUpShowsTheKeysThenTheRuns`, `testReplacingTheOwnerKeyAsksFirst`).
  - `just app-e2e` and `just app-e2e-local` (CI, which runs `-skip-testing:HoardE2ETests/HoardScreenshots`) automatically run both classes.
  - Add `just app-e2e-fast *ARGS` running `run-ui submit -only-testing:HoardE2ETests/HoardE2ETests "$@"` (handling `--help` cleanly even when `-only-testing:...` precedes it).

### 3. Warm local `xcodebuild build-for-testing` → VM `test-without-building`

**Files:** `app/macos/UITests/run-ui`

- **Avoid compiling `./cmd/allmyram` twice locally:**
  - In `run-ui submit`, compile `./cmd/allmyram` once for `darwin/arm64` into `$stage/allmyram-setup` and reuse that binary as `$client` when `ALLMYRAM_CLIENT` is unset and the host is `darwin/arm64`.
  - In `run-ui screenshots`, keep the tagged `v0.9.0` clone for `$stage/helper` (so Settings displays `v0.9.0`), and build `$client` once when `ALLMYRAM_CLIENT` is unset.
- **Pre-build test products locally with persistent, isolated staging & DerivedData:**
  - When `xcodebuild` is available locally and `ALLMYRAM_UI_BUILD_IN_VM` is not `1`:
    - Sync tracked/unignored `app/macos` files into an isolated depth-4 directory:
      - `build/e2e-stage-submit/app/macos/` (with `build/e2e-stage-submit/build/` for `../../build/` outputs — never touching `<repo>/build/e2e/Helpers/allmyram`)
      - `build/e2e-stage-screenshots/app/macos/` (with `build/e2e-stage-screenshots/build/e2e/Helpers/allmyram` for the `v0.9.0` bundled helper)
    - Keeping depth 4 ensures `app/macos/project.yml`'s `../../build/` paths stay completely isolated between `submit` and `screenshots` (preventing the `v0.9.0` helper from ever leaking into `submit` builds), while preserving file timestamps on unchanged Swift files so Xcode performs true incremental builds.
    - Run `xcodegen` (only regenerating when `project.yml` or source file list changed, or quietly in place) and `xcodebuild build-for-testing` into persistent local DerivedData (`build/e2e-derived-local` for `submit`, `build/e2e-derived-screenshots` for `screenshots`).
    - Copy `Build/Products` (~17 MiB: `Debug/Hoard.app`, `Debug/HoardE2ETests-Runner.app`, and `Hoard_macosx<SDK>-arm64.xctestrun`) into the staged git snapshot at `build/e2e-products/`, along with `build/e2e/xcode-version` (recording local `xcodebuild -version | awk 'NR==1{split($2,a,"."); print a[1]"."a[2]}'`). Never copy `Intermediates.noindex` or `ModuleCache.noindex`.
    - Still run `prepare` in `$stage/work` (`fakeserve`, `scenario.json`, `Hoard.xcodeproj`) so the VM-build fallback always has everything it needs.
- **VM execution (`guest` and `guest-screenshots`) with automatic fallback:**
  - In `test_ui`, clean/create `build/e2e-derived/Logs/Test` (`rm -rf build/e2e-derived/Logs/Test && mkdir -p build/e2e-derived/Logs/Test`) before running `xcodebuild`.
  - When `build/e2e-products/*.xctestrun` exists and the guest's `xcodebuild -version` major.minor matches `build/e2e/xcode-version`:
    - For `guest-screenshots`, `rm -rf /Applications/Hoard.app && cp -R build/e2e-products/Debug/Hoard.app /Applications/` (keeping `build/e2e-products/Debug/Hoard.app` intact because `.xctestrun` references `__TESTROOT__/Debug/Hoard.app`).
    - Run `xcodebuild test-without-building -quiet -xctestrun "$xctestrun" -destination 'platform=macOS,arch=arm64' -resultBundlePath build/e2e-derived/Logs/Test/Hoard.xcresult "$@"`.
    - If `xcodebuild test-without-building -xctestrun` does not automatically forward `TEST_RUNNER_*` env vars on the VM's Xcode, inject them into a temporary copy of the `.xctestrun` plist (handling both formatVersion 1 and formatVersion 2 via Python 3 stdlib `plistlib`) before running `xcodebuild`.
  - When `build/e2e-products/*.xctestrun` is absent or Xcode major.minor differs: log one line (`run-ui: using VM build (...)`) and run the existing `-project`/`-scheme`/`-derivedDataPath` build+test path (also doing `rm -rf /Applications/Hoard.app` before copying in `take_screenshots`).

### 4. Filterable and faster `just app-screenshots`

**Files:** `app/macos/UITests/HoardScreenshots.swift`, `app/macos/UITests/run-ui`, `justfile`

- **Shot and appearance filtering:**
  - Update `just app-screenshots *ARGS` with `[positional-arguments]`:
    - Usage: `just app-screenshots [SHOTS...] [--light | --dark]`
  - Valid shot names: `menu`, `setup`, `setup-done`, `runs`, `hoard`, `settings`, `run-window`. Validate shot names locally in `run-ui` before cloning/building/submitting so typos fail immediately.
  - Default (no shot names given): the **12 docs shots** (`menu`, `setup`, `setup-done`, `runs`, `hoard`, `settings` in light and dark). `run-window` remains available when explicitly named (`just app-screenshots run-window`).
  - `--light` runs only `-only-testing:HoardE2ETests/HoardScreenshots/testLight`; `--dark` runs only `testDark`; omitting both runs both.
  - Forward parsed shot list and look filter through `screenshots` → `guest-screenshots` → `take_screenshots` (`TEST_RUNNER_HOARD_SCREENSHOT_SHOTS=runs,hoard`, etc.), and verify only the requested `<shot>-<look>.png` files came back.
- **Skip unrequested launches and `Set Up` runs inside `HoardScreenshots.swift`:**
  - Parse `HOARD_SCREENSHOT_SHOTS` into a `Set<String>` (treating unset or empty as the 6 default docs shots).
  - Add `shots-seeded` to `run-ui`'s scratch subdirectories (verified `< 104` bytes for `agent.sock`).
  - **Only run interactive `Set Up` on fresh `shots-light`/`shots-dark`** when `setup` or `setup-done` is requested.
  - **When `menu` is the only shot requested:** launch Hoard against `fakeserve` (without `HOARD_E2E_OPEN_WINDOW=1`), open the menu, capture `menu`, and terminate — never opening the window or running `Set Up`.
  - **When `runs`, `run-window`, `hoard`, or `settings` are requested without `setup`/`setup-done`:** use the shared `shots-seeded` scratch root. On its first use (if `shots-seeded/client.json` does not exist yet), launch Hoard with `HOARD_E2E_OPEN_WINDOW=1` and run `Set Up` once (taking <2s via `SoftwareKeyMaker`), then reuse `shots-seeded` across all remaining shots and across light/dark without running `Set Up` again. (If `menu` is also requested alongside `runs`/`hoard`, do not pass `HOARD_E2E_OPEN_WINDOW=1` on the launch that captures `menu` first.)
  - **Only launch the second un-overridden Hoard instance for `settings`** when `settings` is requested, and wait for both `"Install Command-Line Tool"` (`isEnabled == true`) AND `"The owner key is in Hoard"` (or `"Make a New Owner Key…"`) before capturing so `ownerKey.refresh()` has always settled.
- **Faster `screen()` settle check without full-screen `dataProvider` bugs:**
  - In `HoardScreenshots.swift`, render the cropped `CGImage` into a tightly sized RGBA `CGContext` (avoiding both TIFF serialization and CoreGraphics's shared-backing-buffer trap where `cropped.dataProvider?.data` reflects the uncropped screen including the menu-bar clock) and compare raw RGBA bytes every `0.15s` (up to 40 tries = 6s cap).

### 5. Documentation updates

**Files:** `app/macos/CLAUDE.md`, `CONTRIBUTING.md`, `docs/how-to/add-a-mac-runner.md`

- Document `just app-previews [--only SUBSTR ...] [--light | --dark]` and `--list`.
- Document `just app-e2e-fast` vs `just app-e2e` and warm local pre-building (`ALLMYRAM_UI_BUILD_IN_VM=1` escape hatch).
- Document `just app-screenshots [SHOTS...] [--light | --dark]` and the 6 default docs shots.

## Verification plan

1. **Local previews:** Measure `just app-previews` (all 156 PNGs) and `just app-previews --only runs --light`; visually inspect representative PNGs (`runs-failed-run`, `runs-detail-actions`, `runs-save-in-progress`, `hoard-all-well`, `menu-all-well`, `settings-cli-none`, `settings-skill-none`, `owner-key-sheet-working`) to confirm zero rendering regressions.
2. **Release binary guard & Swift tests:** Run `just app-test` and `just app` (confirming `bundle.sh`'s `HOARD_E2E_` Release check passes).
3. **Real macOS VM end-to-end verification (on a macOS Tart runner):**
   - Run `just app-e2e-fast` (verifying local warm pre-build → VM `test-without-building`, `HOARD_E2E_OPEN_WINDOW=1`, and menu-bar launch).
   - Run full `just app-e2e` (all 6 tests across `HoardE2ETests` + `HoardSetupE2ETests`) and measure total wall time.
   - Run filtered `just app-screenshots runs --light`, `just app-screenshots settings --dark`, and full `just app-screenshots` (verifying PNGs come back cleanly and measuring wall time).
   - Run `ALLMYRAM_UI_BUILD_IN_VM=1 just app-e2e-fast` once to verify the VM-build fallback path works cleanly.
4. **Full repo check:** Run `just check` cleanly before handoff.
