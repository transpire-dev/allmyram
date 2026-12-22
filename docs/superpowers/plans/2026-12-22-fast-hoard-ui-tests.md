# Fast Hoard UI tests, previews, and screenshots Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:executing-plans or superpowers:subagent-driven-development to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Cut local `just app-previews` from 1m 44s to ~10–15s (and <2s filtered), eliminate cold Xcode compilation inside ephemeral Tart VMs via warm local `build-for-testing` → VM `test-without-building` (with automatic fallback), eliminate redundant menu-bar dances across `HoardE2ETests` while splitting fast layout tests from owner-key setup tests, and add shot/appearance filtering and faster capture to `just app-screenshots` — plus document no-sleep testing rules in `app/macos/UITests/` and `app/macos/CLAUDE.md`.

**Architecture:** Replace fixed `RunLoop.run` sleeps in `HoardPreviews` with tight layout pumping and explicit async settle barriers, and add `--only`/`--light`/`--dark`/`--list` CLI filtering. Add a `#if DEBUG`-only `HOARD_E2E_OPEN_WINDOW=1` hook in `HoardApp.swift` (protected by `bundle.sh`'s `HOARD_E2E_` Release check) so non-menu tests skip the status-item settle dance while `testTabSwitcherStaysPutAcrossTabs` keeps real menu-bar click coverage. Split `HoardE2ETests` (4 fast `fakeserve` UI tests) and `HoardSetupE2ETests` (2 owner-key/setup CLI tests) under a shared `HoardUITestCase` base class and expose `just app-e2e-fast`. In `run-ui`, pre-build `Hoard.xcodeproj` locally inside isolated depth-4 staging directories with warm DerivedData, ship the ~17 MiB `__TESTROOT__`-relative `Build/Products` + recorded Xcode major.minor to the Tart VM for `test-without-building -xctestrun`, and fall back automatically to VM compilation on version mismatch or `ALLMYRAM_UI_BUILD_IN_VM=1`. In `HoardScreenshots`, add `HOARD_SCREENSHOT_SHOTS` filtering (defaulting to the 6 docs shots), reuse a `shots-seeded` scratch root when `setup`/`setup-done` are not requested, wait for `"The owner key is in Hoard"` on `settings`, and compare cropped RGBA `CGContext` bytes every `0.15s`.

**Tech Stack:** Swift 6 / SwiftUI / AppKit / XCTest / XCUITest, Bash (`app/macos/UITests/run-ui`), XcodeGen, `xcodebuild`, Python 3 stdlib (`plistlib` if needed for `.xctestrun` env injection), `just`.

**Spec:** `docs/superpowers/specs/2026-12-22-fast-hoard-ui-tests-design.md`

## Global Constraints

- **Release binary isolation:** Every Debug-only UI test hook (`HOARD_E2E_OPEN_WINDOW`, `HOARD_E2E_ROOT`, `HOARD_E2E_SETUP_CLI`) MUST stay strictly inside `#if DEBUG` and carry the `HOARD_E2E_` prefix verified by `app/macos/bundle.sh` and `just app`.
- **Zero lost test coverage:** Keep all 6 E2E tests (4 in `HoardE2ETests`, 2 in `HoardSetupE2ETests`), keep real menu-bar click coverage in `testTabSwitcherStaysPutAcrossTabs`, and keep `just app-e2e` and CI `just app-e2e-local` running both classes.
- **No `project.yml` path leakage between `submit` and `screenshots`:** Local pre-build staging MUST live at depth 4 (`build/e2e-stage-submit/app/macos/` and `build/e2e-stage-screenshots/app/macos/`) so `../../build/e2e/Helpers/allmyram` in `project.yml` stays isolated per mode.
- **Real VM verification:** Verify `just app-e2e-fast`, `just app-e2e`, filtered + full `just app-screenshots`, and `ALLMYRAM_UI_BUILD_IN_VM=1 just app-e2e-fast` against the real macOS Tart runner (`gavins-mac-mini`).
- **No new external dependencies** and no private hostnames/paths in tracked files.

## Review Focus

- **`HOARD_E2E_OPEN_WINDOW` Release exclusion & once-only open:** `HOARD_E2E_OPEN_WINDOW` must be strictly `#if DEBUG`, verified by `just app` (`bundle.sh`'s `strings` check), and guarded by a once-only flag so badge/appearance updates never re-open a closed window. (Pinned in Task 2.)
- **`HoardPreviews` async scenes & Settings button state:** `runs-detail-actions` and `runs-save-in-progress` must settle via explicit state predicates rather than sleeps, and `settings-cli-none`/`settings-skill-none` must render with their Install buttons settled enabled. (Pinned in Task 1.)
- **Depth-4 staging isolation in `run-ui`:** `submit` and `screenshots` must never share `../../build/` or DerivedData; `Helpers/allmyram` (`v0.9.0`) must never leak into `submit` builds. (Pinned in Task 4.)
- **Cropped RGBA settle comparison in `HoardScreenshots.swift`:** `screen()` must draw the cropped `CGImage` into a tightly sized RGBA `CGContext` (never calling `cropped.dataProvider?.data` which exposes uncropped screen bytes including the menu bar clock). (Pinned in Task 3.)
- **`.xctestrun` env forwarding & Xcode mismatch fallback:** `TEST_RUNNER_*` env vars must reach `HoardE2ETests-Runner.app` under `xcodebuild test-without-building -xctestrun`, `Logs/Test` must be cleaned/created before running, `/Applications/Hoard.app` must be removed before copying, and mismatched Xcode versions or `ALLMYRAM_UI_BUILD_IN_VM=1` must fall back cleanly to building in the VM. (Pinned in Task 4.)

---

## File Structure

- Modify `app/macos/Sources/HoardPreviews/Previews.swift` — tight layout pump, explicit async settle barriers, `--only`/`--light`/`--dark`/`--list`/`--help` CLI.
- Modify `app/macos/Sources/Hoard/HoardApp.swift` — `#if DEBUG` `HOARD_E2E_OPEN_WINDOW=1` once-only open in `BadgeLabel`.
- Modify `app/macos/UITests/HoardE2ETests.swift` — extract `HoardUITestCase`, keep 4 fast tests in `HoardE2ETests` (1 via menu bar, 3 direct-open), move 2 owner-key/setup tests into `HoardSetupE2ETests`.
- Modify `app/macos/UITests/HoardScreenshots.swift` — `HOARD_SCREENSHOT_SHOTS` filtering (default 6 docs shots), `shots-seeded` reuse, wait for `"The owner key is in Hoard"` on `settings`, cropped RGBA `CGContext` settle check every `0.15s`.
- Modify `app/macos/UITests/run-ui` — single local `allmyram` build for `submit`, isolated depth-4 local pre-build → VM `test-without-building -xctestrun` with automatic fallback, shot/appearance parsing and local validation.
- Modify `justfile` — `[positional-arguments]` `app-previews *ARGS`, `app-e2e-fast *ARGS`, `[positional-arguments]` `app-screenshots *ARGS`.
- Create `app/macos/UITests/README.md` — UI test layout, screenshot filtering, warm pre-build notes, and explicit no-sleep testing guidance.
- Modify `app/macos/CLAUDE.md`, `CONTRIBUTING.md`, `docs/how-to/add-a-mac-runner.md` — document no-sleep testing rule and new preview/E2E/screenshot commands.

---

### Task 1: Fast & filterable `HoardPreviews` and `just app-previews`

**Files:**
- Modify: `app/macos/Sources/HoardPreviews/Previews.swift`
- Modify: `justfile`

**Interfaces:**
- Consumes: none.
- Produces: fast `HoardPreviews` CLI (`OUTPUT-DIRECTORY [--only SUBSTR ...] [--light | --dark]`, `--list`, `--scenario FILE`, `--help`) and `just app-previews *ARGS`.

- [ ] **Step 1: Add explicit async settle barriers, tight render pump, and CLI filtering to `Previews.swift`**

1. Inspect `Gate` / `FixedActions` in `app/macos/Sources/HoardPreviews/` (or `HoardFixtures/`) to see how `runs-save-in-progress` and `runs-detail-actions` track async progress.
2. Add explicit settle barriers right after spawning the background `Task` in `runs-detail-actions` (wait until `d.jsonNotice != nil`) and `runs-save-in-progress` (wait until `saving.gate` has an active waiter, adding a tiny thread-safe counter/flag on `Gate` if needed).
3. Replace `for _ in 0..<5 { ... RunLoop.current.run(until: Date().addingTimeInterval(0.1)) }` with a short layout pump (`0.01s` per turn, 3 passes, flushing `layoutSubtreeIfNeeded()` each pass). Check `SettingsView` scenes (`settings-cli-none`, `settings-skill-none`) to confirm their Install buttons settle enabled; if `.task` briefly flips `isWorking`, wait cleanly for `.task` to settle.
4. Implement CLI parsing:
   - `--list`: print all scene names (one per line) and exit 0.
   - `--scenario FILE`: write `Fixtures.scenario()` to `FILE` and exit 0.
   - `--help` / `-h`: print usage and exit 0.
   - `OUTPUT-DIRECTORY [--only SUBSTR ...] [--light | --dark]`: filter scenes (case-insensitive substring match against any `--only` arg) and appearances (`--light` / `--dark`, rejecting both together or unknown flags or zero matches with a clear stderr error and exit 2).
   - Defer constructing/settling heavy scenes if filtered? Even simpler: keep `scenes()` readable, filter before rendering, and check wall time — if `scenes()` itself is >0.5s, make scene builders lazy closures `() -> Scene`.

- [ ] **Step 2: Update `just app-previews` in `justfile`**

Add `[positional-arguments]` and `*ARGS` to `app-previews`:
- Build `HoardPreviews` (printing warnings only, as today).
- If `$# == 0`: `rm -rf build/app-previews` and run `"$bin" build/app-previews`.
- If `$1` is `--list`, `--scenario`, `--help`, or `-h`: run `"$bin" "$@"`.
- Otherwise: run `"$bin" build/app-previews "$@"` (preserving existing PNGs in `build/app-previews/`).

- [ ] **Step 3: Verify timing, visual parity, and CLI edge cases, then commit**

Run:
- `time just app-previews` (expect dramatic drop from 1m 44s, writing all 156 PNGs)
- `time just app-previews --only runs-failed-run --light` (expect <2s)
- `just app-previews --list | head -n 10`
- Visually inspect rendered PNGs (`runs-failed-run-light.png`, `runs-detail-actions-light.png`, `runs-save-in-progress-light.png`, `hoard-all-well-dark.png`, `menu-all-well-light.png`, `settings-cli-none-light.png`, `owner-key-sheet-working-light.png`) with `read_file` to confirm zero rendering/layout/button-state regressions.
- `just app-test`

```bash
git add app/macos/Sources/HoardPreviews/ justfile
git commit -m "app: speed up HoardPreviews layout pump and add scene filtering"
```

---

### Task 2: Debug-only `HOARD_E2E_OPEN_WINDOW=1` hook and `HoardE2ETests` / `HoardSetupE2ETests` split

**Files:**
- Modify: `app/macos/Sources/Hoard/HoardApp.swift`
- Modify: `app/macos/UITests/HoardE2ETests.swift`

**Interfaces:**
- Consumes: none.
- Produces: `#if DEBUG` `HOARD_E2E_OPEN_WINDOW=1` hook in `HoardApp.swift`, `HoardUITestCase` base class, `HoardE2ETests` (4 fast layout/filter tests), `HoardSetupE2ETests` (2 owner-key/setup CLI tests).

- [ ] **Step 1: Add `#if DEBUG` `HOARD_E2E_OPEN_WINDOW=1` direct-open hook in `HoardApp.swift`**

In `BadgeLabel`:
- Add `#if DEBUG` `@Environment(\.openWindow) private var openWindow` and `@State private var openedForE2E = false`.
- Attach `.task` inside `#if DEBUG`: when `!openedForE2E && ProcessInfo.processInfo.environment["HOARD_E2E_OPEN_WINDOW"] == "1"`, set `openedForE2E = true`, call `openWindow(id: HoardApp.windowID)`, and call `NSApplication.shared.activate()`.
- Verify Release builds exclude the string completely via `just app` (which runs `bundle.sh`'s `grep -q HOARD_E2E_` check).

- [ ] **Step 2: Refactor `HoardE2ETests.swift` into `HoardUITestCase`, `HoardE2ETests`, and `HoardSetupE2ETests`**

1. Create non-final `class HoardUITestCase: XCTestCase` with shared `setUpWithError`, `launchAndOpenWindow(environment:viaMenuBar:)`, `launchViaMenuBar`, `scratch`, `relaunch`, `openSettings`, `shows`, `fingerprints`, `setUp`, `said`, `runsTable`.
2. In `launchViaMenuBar`, tighten status-item settle polling from `0..<20` × `0.25s` to `0..<50` × `0.1s` (preserving the 5.0s ceiling).
3. In `launchAndOpenWindow(environment:viaMenuBar: Bool = false)`:
   - When `viaMenuBar == true`: launch and click the status item + `Open hoard…`.
   - When `viaMenuBar == false`: merge `"HOARD_E2E_OPEN_WINDOW": "1"` into `app.launchEnvironment`, launch, and wait directly for `app.windows["Hoard"]`.
4. `final class HoardE2ETests: HoardUITestCase`:
   - `testTabSwitcherStaysPutAcrossTabs` calls `launchAndOpenWindow(viaMenuBar: true)` (preserving real menu-bar click coverage!).
   - `testSelectingRunKeepsSplitViewAndTableInsideWindow`, `testNotFullTableAndInspectorToggleStayInsideWindow`, `testALongerRangeListsTheOlderRun` use `launchAndOpenWindow()`.
5. `final class HoardSetupE2ETests: HoardUITestCase`:
   - `testSetUpShowsTheKeysThenTheRuns` and `testReplacingTheOwnerKeyAsksFirst` (including its `relaunch` calls, preserving `HOARD_E2E_ROOT` + `HOARD_E2E_SETUP_CLI`) use `launchAndOpenWindow()`.

- [ ] **Step 3: Verify Swift tests and Release bundle check, then commit**

Run:
- `just app-test`
- `just app` (verifies Release build compiles cleanly and `bundle.sh` confirms zero `HOARD_E2E_` strings in Release binary!)

```bash
git add app/macos/Sources/Hoard/HoardApp.swift app/macos/UITests/HoardE2ETests.swift
git commit -m "app: add Debug-only direct window launch and split fast vs setup UI test classes"
```

---

### Task 3: Filterable and faster `HoardScreenshots`

**Files:**
- Modify: `app/macos/UITests/HoardScreenshots.swift`

**Interfaces:**
- Consumes: `HOARD_E2E_OPEN_WINDOW=1` from Task 2; `HOARD_SCREENSHOT_SHOTS` and `shots-seeded` scratch dir from Task 4.
- Produces: shot-filterable `HoardScreenshots` (default 6 docs shots: `menu`, `setup`, `setup-done`, `runs`, `hoard`, `settings`; explicit `run-window` still supported) with RGBA cropped pixel settle check.

- [ ] **Step 1: Update `HoardScreenshots.swift` for shot filtering, `shots-seeded` reuse, and cropped RGBA settle check**

1. Define `defaultShots: Set<String> = ["menu", "setup", "setup-done", "runs", "hoard", "settings"]` and parse `HOARD_SCREENSHOT_SHOTS` (comma-separated; unset or empty defaults to `defaultShots`).
2. Decide which scratch dir to use:
   - If `shots.contains("setup") || shots.contains("setup-done")`: use `root/shots-light` or `root/shots-dark` (uninitialized so `Set Up` runs fresh).
   - Otherwise (only `menu`, `runs`, `run-window`, `hoard`, `settings`): use shared `root/shots-seeded`. If `runs`/`run-window`/`hoard`/`settings` is requested and `shots-seeded/client.json` does not exist yet, initialize `shots-seeded` once via the real `Set Up` button (launching with `HOARD_E2E_OPEN_WINDOW=1` unless `menu` is also being captured on that launch), then reuse `shots-seeded` for the remaining shots and the other appearance!
3. Skip unrequested launches:
   - If `shots == ["menu"]`: launch Hoard against `fakeserve`, capture `menu`, terminate (no window open, no `Set Up`).
   - If only `settings` is requested (and `shots-seeded/client.json` already exists): skip the `fakeserve` launch altogether and go straight to the un-overridden `settings` launch!
   - When launching for `settings`, wait for BOTH `Install Command-Line Tool` (`isEnabled == true`) AND `"The owner key is in Hoard"` (or `"Make a New Owner Key…"`) so `ownerKey.refresh()` has settled before capture.
   - Do not pass `HOARD_E2E_OPEN_WINDOW=1` on a launch that needs to capture `menu` first.
4. Fix `screen(_ frame: CGRect)` settle check:
   - Draw the cropped `CGImage` into a tightly sized RGBA `CGContext` (exact `cropped.width × cropped.height × 4` bytes) and compare that `Data` buffer directly (never reading `cropped.dataProvider?.data` which shares the uncropped screen backing store).
   - Poll every `0.15s` up to 40 iterations (preserving the 6s cap).

- [ ] **Step 2: Commit `HoardScreenshots.swift` (will be compiled & tested live in Task 4)**

```bash
git add app/macos/UITests/HoardScreenshots.swift
git commit -m "app: add shot filtering, seeded reuse, and cropped RGBA settle check to HoardScreenshots"
```

---

### Task 4: Warm local pre-build → VM `test-without-building` and shot/test CLI in `run-ui` & `justfile`

**Files:**
- Modify: `app/macos/UITests/run-ui`
- Modify: `justfile`

**Interfaces:**
- Consumes: `HoardE2ETests`, `HoardSetupE2ETests` (Task 2), `HoardScreenshots` `HOARD_SCREENSHOT_SHOTS` & `shots-seeded` (Task 3).
- Produces: fast `just app-e2e`, `just app-e2e-fast`, `just app-screenshots [SHOTS...] [--light|--dark]`, warm local pre-build with automatic VM-build fallback.

- [ ] **Step 1: Update `app/macos/UITests/run-ui`**

1. **Usage & `--help` handling:** Check for `--help` anywhere in user args (or in `submit`/`screenshots`/`local` before forwarding) and document `app-e2e-fast`, `app-screenshots [SHOTS...] [--light|--dark]`, and `ALLMYRAM_UI_BUILD_IN_VM=1`.
2. **Shot & appearance arg parsing for `screenshots` mode:**
   - Parse `[SHOTS...] [--light | --dark]` locally before cloning/building/submitting.
   - Validate every shot name against `menu setup setup-done runs hoard settings run-window` (fail fast with exit 2 on unknown names or conflicting `--light` + `--dark`).
   - Default shots: `menu setup setup-done runs hoard settings`; default looks: `light dark`.
   - Pass parsed shots (`--shots a,b`) and looks (`--looks light` / `--looks dark` / `--looks light,dark`) to `guest-screenshots` → `take_screenshots`, which sets `TEST_RUNNER_HOARD_SCREENSHOT_SHOTS` and `-only-testing:HoardE2ETests/HoardScreenshots/testLight` (or `testDark`, or `HoardScreenshots` for both).
   - Verify only the requested `<shot>-<look>.png` files came back.
3. **Avoid compiling `./cmd/allmyram` twice locally:**
   - In `submit`, build `./cmd/allmyram` once (`darwin/arm64`) into `$stage/allmyram-setup` and reuse it as `$client` when `ALLMYRAM_CLIENT` is unset and `$(uname -s)-$(uname -m) == Darwin-arm64`.
4. **Isolated depth-4 local pre-build (`build_products_locally`):**
   - When `command -v xcodebuild >/dev/null` and `${ALLMYRAM_UI_BUILD_IN_VM:-0} != 1`:
     - Sync tracked/unignored `app/macos` files into `build/e2e-stage-submit/app/macos/` (or `build/e2e-stage-screenshots/app/macos/`) preserving timestamps of unchanged files and deleting removed files cleanly (without using GNU-only `rsync` flags that fail on macOS `openrsync`; e.g., copy/sync with a tiny inline Python stdlib sync or clean `rsync` verified on macOS).
     - Place `build/e2e/Helpers/allmyram` inside `build/e2e-stage-screenshots/build/e2e/Helpers/allmyram` for `screenshots` ONLY (never in `e2e-stage-submit`).
     - Run `xcodegen generate --spec app/macos/project.yml --project app/macos` inside the stage dir and `xcodebuild build-for-testing` into `build/e2e-derived-local` (for `submit`) or `build/e2e-derived-screenshots` (for `screenshots`).
     - Copy `Build/Products` into `$stage/work/build/e2e-products` and write local Xcode major.minor (`xcodebuild -version | awk 'NR==1{split($2,a,"."); print a[1]"."a[2]}'`) into `$stage/work/build/e2e/xcode-version`.
     - Still run `prepare` in `$stage/work` so VM fallback always works.
5. **Guest `test_ui` with `-xctestrun` + fallback:**
   - Add `shots-seeded` to `for sub in setup replace shots-light shots-dark shots-seeded;` (checked `< 104` bytes for `agent.sock`).
   - Clean and create `build/e2e-derived/Logs/Test` before running `xcodebuild`.
   - If `build/e2e-products/*.xctestrun` exists and guest Xcode major.minor matches `build/e2e/xcode-version`:
     - Prepare a temporary `.xctestrun` copy with `TEST_RUNNER_*` env vars injected into `EnvironmentVariables` (supporting formatVersion 1 and 2 via `python3` `plistlib`) so env forwarding is guaranteed regardless of Xcode quirks.
     - Run `xcodebuild test-without-building -quiet -xctestrun "$tmp_xctestrun" -destination 'platform=macOS,arch=arm64' -resultBundlePath build/e2e-derived/Logs/Test/Hoard.xcresult "$@"`.
     - In `take_screenshots`, `rm -rf /Applications/Hoard.app && cp -R build/e2e-products/Debug/Hoard.app /Applications/` (skipping `xcodebuild build-for-testing` in the VM!).
   - Otherwise log one line noting the VM build fallback and run the existing `-project`/`-scheme`/`-derivedDataPath` flow (with `rm -rf /Applications/Hoard.app` before copying in `take_screenshots`).

- [ ] **Step 2: Update `justfile`**

- Add `[group('app')] [positional-arguments]` recipe `app-e2e-fast *ARGS`: runs `exec bash app/macos/UITests/run-ui submit -only-testing:HoardE2ETests/HoardE2ETests "$@"`.
- Update `app-screenshots` with `[positional-arguments]` and `*ARGS`: runs `exec bash app/macos/UITests/run-ui screenshots "$@"`.

- [ ] **Step 3: Syntax check and REAL end-to-end macOS VM verification on `gavins-mac-mini`, then commit**

Run:
- `bash -n app/macos/UITests/run-ui`
- `time just app-e2e-fast` (verify warm local pre-build → VM `test-without-building`, `HOARD_E2E_OPEN_WINDOW=1`, and menu-bar launch!)
- `time just app-e2e` (verify all 6 tests pass across `HoardE2ETests` + `HoardSetupE2ETests`!)
- `time just app-screenshots runs --light` (verify fast filtered screenshot!)
- `time just app-screenshots settings --dark` (verify seeded `settings` screenshot!)
- `time just app-screenshots` (verify all 12 default docs PNGs come back cleanly!)
- `time ALLMYRAM_UI_BUILD_IN_VM=1 just app-e2e-fast` (verify VM-build fallback path works cleanly!)
- Visually inspect a couple of fetched screenshots from `build/app-screenshots/` with `read_file` to confirm crisp Retina rendering.

```bash
git add app/macos/UITests/run-ui justfile
git commit -m "app: pre-build UI tests locally for VM test-without-building and filter screenshots"
```

---

### Task 5: No-sleep testing guidelines, docs updates, and full `just check`

**Files:**
- Create: `app/macos/UITests/README.md`
- Modify: `app/macos/CLAUDE.md`
- Modify: `CONTRIBUTING.md`
- Modify: `docs/how-to/add-a-mac-runner.md`

**Interfaces:**
- Consumes: all CLI flags and recipes from Tasks 1–4.
- Produces: clear no-sleep guidance for humans and agents in `app/macos/UITests/README.md` and `app/macos/CLAUDE.md`, up-to-date docs, and verified `just check`.

- [ ] **Step 1: Add `app/macos/UITests/README.md` and update `app/macos/CLAUDE.md`, `CONTRIBUTING.md`, `docs/how-to/add-a-mac-runner.md`**

1. Create `app/macos/UITests/README.md`:
   - Explain `HoardE2ETests` (fast `fakeserve` layout/filter tests, `just app-e2e-fast`) vs `HoardSetupE2ETests` (owner-key/setup CLI tests, `just app-e2e`) vs `HoardScreenshots` (`just app-screenshots [SHOTS...] [--light|--dark]`).
   - Explain `HOARD_E2E_OPEN_WINDOW=1` (Debug-only direct window launch; keep real menu-bar launch coverage in `testTabSwitcherStaysPutAcrossTabs`) and warm local pre-build (`ALLMYRAM_UI_BUILD_IN_VM=1`).
   - **Explicit no-sleep rule:** Do not add `Thread.sleep`, `Task.sleep`, or fixed `RunLoop.run` delays to wait for UI elements, animations, or async state in `UITests/`, `Tests/`, or `HoardPreviews/`. Wait on `waitForExistence(timeout:)`, `XCTNSPredicateExpectation`, or explicit model/state predicates instead.
2. Update `app/macos/CLAUDE.md`:
   - Add the no-sleep rule under `## Test isolation` (or a `## Writing fast tests` bullet).
   - Document `just app-previews --only <substr> [--light|--dark]` / `--list`, `just app-e2e-fast`, and `just app-screenshots [SHOTS...] [--light|--dark]`.
3. Update `CONTRIBUTING.md` and `docs/how-to/add-a-mac-runner.md` (following `writing-docs` skill: Diátaxis boundaries, exact command names, no stale references).

- [ ] **Step 2: Run full `just check` and verify `git status`, then commit**

Run:
- `just check`
- `just app` (confirm Release build + `bundle.sh` still pass cleanly)
Expected: exit 0 with zero warnings, zero broken doc links.

```bash
git add app/macos/UITests/README.md app/macos/CLAUDE.md CONTRIBUTING.md docs/how-to/add-a-mac-runner.md
git commit -m "docs: document fast UI test workflow, screenshot filters, and no-sleep test rule"
```
