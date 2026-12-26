# Hoard (`app/macos`)

macOS 15+ menu bar app for allmyram. See root `CLAUDE.md`, `docs/development/`,
and `just --list` (`[app]` group) for general build and check commands.

## Package layout

- `Sources/HoardKit/` — wire models (`docs/reference/hoard-json.md`),
  `allmyram serve` child-process lifecycle, HTTP/WebSocket client,
  `HoardStore`, and owner-key Secure Enclave / ssh-agent integration.
- `Sources/HoardUI/` — view models and SwiftUI views. **View models own all
  user-facing wording, formatting, and state; SwiftUI views stay thin.**
- `Sources/HoardFixtures/` — deterministic made-up hoard fixtures shared by
  unit tests, previews, and screenshots.
- `Sources/Hoard/` — app entrypoint and notifications.
- `Sources/HoardPreviews/` — off-screen `NSHostingView` PNG renderer
  (`just app-previews`) and `--scenario` generator for `fakeserve`.
- `fakeserve/` — standalone Go module standing in for `allmyram serve` in
  HoardKit and XCUITest runs (`just app-test` vets and tests it).
- `UITests/` — `HoardE2ETests`, `HoardSetupE2ETests`, and `HoardScreenshots`,
  built via XcodeGen (`project.yml`) and **not** compiled by SwiftPM (`Package.swift`).

## Preview-first visual workflow

- While iterating on views or copy, run `just app-test` (~4s warm) and
  `just app-previews` (~15s full, ~2s filtered via `--only SUBSTR [--light|--dark]`,
  or `--list` to see scene names). Inspect the PNGs in `build/app-previews/`
  instead of taking VM screenshots on every tweak.
- Run `just app-screenshots [SHOTS...] [--light|--dark]` **once at the end of a
  branch**, only for the views pictured in `docs/images/hoard/` that actually
  changed, and **after** code review settles.
- Run `just app-e2e-fast` for the 5 fast `fakeserve` layout/filter XCUITests,
  or `just app-e2e` for all 7 E2E tests (including `HoardSetupE2ETests`) on a
  macOS runner. Remote runs pre-build locally with warm DerivedData and run
  `test-without-building` in the VM (`ALLMYRAM_UI_BUILD_IN_VM=1` forces a VM
  build). Never run `just app-e2e-local` on a developer Mac (it takes over the
  real screen and refuses outside a VM).

## Test isolation and no sleeps

- Never touch a running Hoard app, `~/.config/allmyram`, or
  `UserDefaults.standard` in unit or UI tests. Inject dedicated `UserDefaults`
  suites and scratch directories (`HOARD_E2E_ROOT`) so tests never mutate real
  user config or trigger Touch ID prompts.
- Keep Debug-only UI test hooks (`HOARD_E2E_ROOT`, `HOARD_E2E_SETUP_CLI`,
  `HOARD_E2E_OPEN_WINDOW`) strictly inside `#if DEBUG`; `bundle.sh` rejects any
  Release binary containing `HOARD_E2E_`.
- **Never use `Thread.sleep`, `Task.sleep`, or fixed `RunLoop.run` delays** to
  wait for UI elements, animations, or async state in `Tests/`, `UITests/`, or
  `HoardPreviews/`. Wait on `waitForExistence(timeout:)`,
  `XCTNSPredicateExpectation`, or explicit model/state predicates instead (see
  `UITests/README.md`).
