# Hoard (`app/macos`)

macOS 15+ menu bar app for allmyram. See root `CLAUDE.md`, `CONTRIBUTING.md`,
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
- `UITests/` — `HoardE2ETests` and `HoardScreenshots`, built via XcodeGen
  (`project.yml`) and **not** compiled by SwiftPM (`Package.swift`).

## Preview-first visual workflow

- While iterating on views or copy, run `just app-test` (~5s warm) and
  `just app-previews` (renders all scenes light/dark to `build/app-previews/`
  locally in seconds with no VM). Inspect the PNGs in `build/app-previews/`
  instead of taking VM screenshots on every tweak.
- Run `just app-screenshots` **once at the end of a branch**, only when a view
  pictured in `docs/images/hoard/` actually changed, and **after** code review
  settles.
- Run `just app-e2e` on a macOS runner for end-to-end XCUITest coverage. Never
  run `just app-e2e-local` on a developer Mac (it takes over the real screen
  and refuses outside a VM).

## Test isolation

- Never touch a running Hoard app, `~/.config/allmyram`, or
  `UserDefaults.standard` in unit or UI tests. Inject dedicated `UserDefaults`
  suites and scratch directories (`HOARD_E2E_ROOT`) so tests never mutate real
  user config or trigger Touch ID prompts.
