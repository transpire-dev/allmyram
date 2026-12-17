# Signed Mac app release, with the CLI inside Hoard — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Each `vX.Y.Z` release carries a signed, notarized, stapled `Hoard-vX.Y.Z.zip` whose app holds the signed `allmyram`, runs it for `serve`, and can install it as the owner's command; the darwin tarball carries the same signed binary.

**Architecture:** A new `allmyram link-cli` command (Go, `internal/clilink`) inspects and makes `~/.local/bin/allmyram` a link to the running binary and reports state as JSON. Hoard prefers its bundled `Contents/Helpers/allmyram`, and its Settings show and drive `link-cli`. The release workflow builds without secrets, then two jobs in the `release` environment sign (CLI, then the app around it), submit once to Apple, wait, staple and hand the files to `publish`.

**Tech Stack:** Go 1.27 (module `allmyram.org`), Swift 6 / SwiftUI package in `app/macos`, `just`, bash, GitHub Actions (ubuntu and macOS arm64 Xcode 27 runners), `codesign`, `notarytool`, `stapler`, `ditto`.

**Spec:** `docs/superpowers/specs/2026-12-17-mac-app-release-design.md`

## Global Constraints

- Released app bundle ID `org.allmyram.hoard`; development build (`just app`, `app/macos/project.yml`) `org.allmyram.hoard.dev`, E2E tests `org.allmyram.hoard.dev.e2etests`.
- Signed CLI identifier `org.allmyram.allmyram`. Signing identity `Developer ID Application: Transpire LLC (NKU75CHVY2)`; always `--options runtime --timestamp`; no entitlements; never `--deep`.
- Bundled CLI path `Hoard.app/Contents/Helpers/allmyram`, byte for byte the tarball's binary.
- Release app version = tag without `v` for both `CFBundleShortVersionString` and `CFBundleVersion`; development and rehearsal builds use `0.0.0`.
- Release zip `Hoard-vX.Y.Z.zip`; rehearsal zip `Hoard-rehearsal-<short sha>.zip`; both made with `ditto -c -k --keepParent`.
- Environment `release` (exists): secrets `DEVELOPER_ID_P12` (base64), `DEVELOPER_ID_P12_PASSWORD`, `NOTARY_KEY` (.p8 text); variables `NOTARY_KEY_ID`, `NOTARY_ISSUER_ID`. Only the `sign` and `notarize` jobs name it.
- Jobs that name `release` use only GitHub-owned actions (`actions/checkout`, `actions/upload-artifact`, `actions/download-artifact`), pinned to full commit SHAs.
- No administrator prompt anywhere in Hoard or `link-cli`.
- Every Go and Swift file carries the SPDX header (`just license-check`). Commit subjects `subsystem: imperative summary`, ending with the `Co-Authored-By` line.
- No real host names, addresses, tailnet names or Gavin's home path in tests, fixtures or docs.
- Every time written to JSON is UTC with nine fractional digits (none are expected here; don't add any).

## Review Focus

1. **Hoard run from Downloads under App Translocation** — the running binary's path is under `/AppTranslocation/`; linking to it would break on the next launch. Expect `link-cli` to refuse with "move Hoard to Applications first" (Task 1 test `TestLinkRefusesTranslocatedApp`).
2. **The login shell prints noise or hangs** (fish greeting, a slow rc file) — expect the PATH read from `env`'s `PATH=` line only, a 5 s limit, and `on_path` reported unknown with the reason rather than a failure (Task 1 test `TestLoginPATHNoisyAndSlowShell`).
3. **Hoard moved or deleted after installing** — expect the link reported as `broken`, Settings saying so with the Install button offered again (Task 1 `TestInspectBrokenLink`, Task 3 `brokenLinkOffersInstall`).
4. **`~/.local/bin` missing, or a file where the directory should be** — expect it created in the first case and a clear error naming the path in the second (Task 1 `TestLinkCreatesDir`, `TestLinkDirIsAFile`).
5. **A shadowing `allmyram` that won't answer `version`** (old, broken, or hangs) — expect it listed with version `unknown`, within the 5 s limit (Task 1 `TestInspectShadowWithoutVersion`).

---

### Task 1: `allmyram link-cli`

**Files:**
- Create: `internal/clilink/clilink.go`, `internal/clilink/clilink_test.go`
- Create: `cmd/allmyram/linkcli.go`, `cmd/allmyram/linkcli_test.go`
- Modify: `cmd/allmyram/main.go` (usage line after `version`'s; `case "link-cli"`)
- Create: `docs/reference/link-cli.md` (flags, exit statuses, the JSON with one full example in a ```json block, as `docs/reference/hoard-json.md` does)
- Modify: `CHANGELOG.md` (Unreleased › The client)

**Interfaces:**
- Produces (Go):
  ```go
  package clilink
  type Options struct {
      Dir     string                             // where the link goes; ~/.local/bin by default
      Self    string                             // the running binary, symlinks resolved
      PATH    string                             // the login shell's PATH; "" when unknown
      PATHErr string                             // why PATH is unknown, when it is
      Version func(path string) string           // "v0.1.3", or "unknown"; 5 s limit in the real one
  }
  func Inspect(o Options) (State, error)
  func Link(o Options, replace bool) (State, error)
  var ErrTranslocated, ErrRegularFile error
  ```
- Produces (JSON, `--json`, one object, snake_case — Task 3 decodes it):
  ```json
  {"path":"/Users/someone/.local/bin/allmyram","self":"/Applications/Hoard.app/Contents/Helpers/allmyram",
   "self_version":"v0.1.3",
   "installed":{"kind":"link","points_to":"/Applications/Hoard.app/Contents/Helpers/allmyram","version":"v0.1.3"},
   "links_here":true,"on_path":true,"path_unknown_reason":"",
   "shadowed_by":[{"path":"/usr/local/bin/allmyram","version":"v0.1.2"}],
   "changed":false,"error":""}
  ```
  `installed.kind` is one of `none`, `link`, `broken`, `file`. `on_path` is omitted (null) when unknown. `error` is set, and the exit status is 1, when `link-cli` refused or failed; the rest still describes the state.
- CLI: `allmyram link-cli [--dir DIR] [--check] [--replace] [--json]`. Exit 0 done or checked, 1 refused or failed, 2 usage.

- [ ] **Step 1: Write the failing package tests** in `internal/clilink/clilink_test.go`, each on `t.TempDir()` with a fake `Version` func:
  - `TestInspectNone`: empty dir → `Installed.Kind == "none"`, `LinksHere == false`.
  - `TestLinkFresh`: `Link` → `Changed`, `os.Readlink(Path) == Self`, `Kind == "link"`, `LinksHere`.
  - `TestLinkReplacesOtherLink`: existing link to another file → replaced without `replace`.
  - `TestLinkRefusesRegularFile`: regular file present → `errors.Is(err, ErrRegularFile)`, file unchanged; with `replace` → link.
  - `TestLinkCreatesDir`: `Dir` doesn't exist → created (0755), link made.
  - `TestLinkDirIsAFile`: `Dir` is a regular file → error whose text contains the dir's path.
  - `TestInspectBrokenLink`: link to a removed file → `Kind == "broken"`, `PointsTo` set.
  - `TestLinkRefusesTranslocatedApp`: `Self` = `/private/var/folders/x/AppTranslocation/ABC/d/Hoard.app/Contents/Helpers/allmyram` → `errors.Is(err, ErrTranslocated)`, nothing written; message says to move Hoard to Applications first.
  - `TestInspectShadowing`: PATH = `dirA:Dir:dirB`, executables named `allmyram` in `dirA` and `dirB` → `ShadowedBy` lists only `dirA`'s, with its fake version; `OnPath == true`.
  - `TestInspectShadowWithoutVersion`: shadow whose `Version` returns `"unknown"` → listed with `"unknown"`.
  - `TestInspectPATHUnknown`: `PATH == ""`, `PATHErr` set → `OnPath == nil`, `PATHUnknownReason == PATHErr`, `ShadowedBy` empty.
  - `TestCheckChangesNothing`: `Inspect` on each state above leaves the directory's listing and link targets unchanged.

- [ ] **Step 2: Run** `go test ./internal/clilink/` — expect compile failure (package empty).

- [ ] **Step 3: Implement `Inspect` and `Link`** in `internal/clilink/clilink.go`. Write the link as a temp name in `Dir` then `os.Rename` over `Path`, so a reader never sees it missing. Translocation check: `strings.Contains(Self, "/AppTranslocation/")`. A `PATH` entry equal to `Dir` (after `filepath.Clean`, `~` not expanded — the shell has already expanded it) marks `OnPath`; executables named `allmyram` in entries before it are the shadows, skipping any that resolve to `Self`.

- [ ] **Step 4: Run** `go test ./internal/clilink/` — PASS.

- [ ] **Step 5: Write the failing command tests** in `cmd/allmyram/linkcli_test.go` using `runCmd`, with `HOME` set to a temp dir and `SHELL` set to a temp script:
  - `TestLinkCLIJSONInstalls`: `link-cli --json` → exit 0; decoded `changed == true`, `installed.kind == "link"`; the link exists at `$HOME/.local/bin/allmyram`.
  - `TestLinkCLICheckJSON`: `--check --json` on an empty home → exit 0, `kind == "none"`, nothing created.
  - `TestLinkCLIRefusalJSON`: regular file present, `--json` → exit 1, `error` non-empty, `installed.kind == "file"`.
  - `TestLoginPATHNoisyAndSlowShell`: `SHELL` script that prints a greeting line then runs `env` → `on_path` decided from the `PATH=` line; a second script that sleeps 10 s → returns within ~6 s with `on_path` absent and `path_unknown_reason` mentioning the 5 s limit.
  - `TestLinkCLIUsage`: an extra argument → exit 2.

- [ ] **Step 6: Run** `go test ./cmd/allmyram/ -run 'LinkCLI|LoginPATH'` — FAIL (unknown command).

- [ ] **Step 7: Implement `runLinkCLI(args []string, stdout, stderr io.Writer) int`** in `cmd/allmyram/linkcli.go`, using `newFlagSet` and `parseFlags` as `runVersion` does. `Self` = `os.Executable()` then `filepath.EvalSymlinks`. Login PATH: run `$SHELL -l -c env` (fallback `/bin/zsh` when `SHELL` is empty) with a 5 s context, take the `PATH=` line. `Version`: run `<path> version` with a 5 s context and take the second field of its first line, else `"unknown"`; `self_version` is `version.Version()`. Without `--json`, print one line per fact in plain words (the reference doc shows them). Add the usage line `link-cli           make ~/.local/bin/allmyram a link to this binary` and the `case`.

- [ ] **Step 8: Run** `go test ./internal/clilink/ ./cmd/allmyram/` and `go vet ./...` — PASS, no output beyond `ok` lines.

- [ ] **Step 9: Write the reference doc and changelog entry.** The doc's JSON example is the one in this task's Interfaces block, so Task 3's fixture test can read it.

- [ ] **Step 10: Commit** — `cli: add link-cli, which installs this binary as ~/.local/bin/allmyram`.

### Task 2: One bundle recipe, `.dev` identity, and Hoard prefers its bundled CLI

**Files:**
- Create: `app/macos/bundle.sh` (writes a bundle from a built binary)
- Modify: `justfile` (`app` recipe calls `bundle.sh`; delete its inline plist)
- Modify: `app/macos/project.yml` (IDs → `.dev`, `bundleIdPrefix: org.allmyram`)
- Modify: `app/macos/Sources/HoardUI/Settings.swift`, `app/macos/Sources/Hoard/HoardApp.swift`, `app/macos/Sources/HoardPreviews/Previews.swift`
- Test: `app/macos/Tests/HoardUITests/SettingsTests.swift`

**Interfaces:**
- Produces: `app/macos/bundle.sh --binary PATH --id ID --version X.Y.Z --out DIR/Hoard.app` — creates `Contents/MacOS/Hoard`, writes `Contents/Info.plist` with exactly the keys `just app` writes today (identifier, executable `Hoard`, name `Hoard`, `APPL`, 6.0, both version keys = `--version`, `LSMinimumSystemVersion` 15.0, `LSUIElement` true), `plutil -lint`s it, and does **not** sign. Usage error exits 2 with usage text.
- Produces (Swift): `AllmyramLocator.configuration(setting:bundled:environmentPATH:home:extra:)` where `bundled: URL?`; and `AllmyramLocator.bundledCLI(in bundle: Bundle) -> URL?` (the Helpers path if executable). `SettingsModel.init(path:bundled:environmentPATH:home:extraDirectories:)`, `bundled` defaulting to `nil`.

- [ ] **Step 1: Write failing tests** in `SettingsTests.swift`:
  - `settingWinsOverBundled`: setting `/opt/x/allmyram`, bundled `/B/allmyram` → `executable == /opt/x/allmyram`.
  - `bundledWinsOverSearch`: empty setting, bundled set → `executable == bundled`, `searchPath == nil`.
  - `searchWhenNoBundled`: empty setting, no bundled → today's search path (existing expectations unchanged).
  - `statusSaysBundled`: empty setting, bundled executable exists (temp file, mode 0755) → `status.text == "Using the allmyram inside Hoard"`, `detail ==` its path.
  - `footerWithBundled`: footer reads `"With no path set, Hoard uses the allmyram inside it.\nSet a path here to use another one."`; without bundled, today's footer.
- [ ] **Step 2: Run** `just app-test --filter SettingsTests` — FAIL.
- [ ] **Step 3: Implement** the `bundled` parameter through `AllmyramLocator` and `SettingsModel`; `useSearch()` keeps its name and now means "use the default" (bundled, else search). `AppDelegate.init` passes `AllmyramLocator.bundledCLI(in: .main)`. Previews add one scene, `settings-bundled`.
- [ ] **Step 4: Run** `just app-test` — PASS.
- [ ] **Step 5: Write `bundle.sh`; change `just app`** to: `swift build` as today, `app/macos/bundle.sh --binary "$bin" --id org.allmyram.hoard.dev --version 0.0.0 --out build/Hoard.app`, then today's ad-hoc `codesign` and verify. Change `project.yml` IDs.
- [ ] **Step 6: Verify** `just app` prints `app: built build/Hoard.app, signed ad hoc`; `plutil -extract CFBundleIdentifier raw build/Hoard.app/Contents/Info.plist` → `org.allmyram.hoard.dev`; `bash app/macos/bundle.sh` with no args exits 2; `just app-e2e` passes.
- [ ] **Step 7: Commit** — `app: build bundles from one script, as org.allmyram.hoard.dev, and prefer the bundled allmyram`.

### Task 3: The command-line tool section in Settings

**Files:**
- Create: `app/macos/Sources/HoardKit/CLILink.swift`
- Create: `app/macos/Sources/HoardUI/CommandLineTool.swift`
- Modify: `app/macos/Sources/HoardUI/Views/SettingsView.swift`, `app/macos/Sources/Hoard/HoardApp.swift`, `app/macos/Sources/HoardUI/AppModel.swift` (holds the model), `app/macos/Sources/HoardPreviews/Previews.swift`
- Test: `app/macos/Tests/HoardKitTests/CLILinkTests.swift`, `app/macos/Tests/HoardUITests/CommandLineToolTests.swift`

**Interfaces:**
- Consumes: Task 1's JSON; Task 2's `AllmyramLocator.bundledCLI(in:)`.
- Produces (HoardKit):
  ```swift
  public struct CLILinkState: Decodable, Sendable, Equatable { /* fields of Task 1's JSON, camelCase via .convertFromSnakeCase */ }
  public enum CLILink {
      /// Runs `<cli> link-cli --json` with --check, or with --replace when asked.
      public static func run(_ cli: URL, check: Bool, replace: Bool) async throws -> CLILinkState
  }
  ```
  Exit 1 with a decodable body returns the state (its `error` set); anything else throws with stderr's last line.
- Produces (HoardUI): `@MainActor @Observable public final class CommandLineToolModel` with `init(available: Bool, run: @escaping @Sendable (_ check: Bool, _ replace: Bool) async throws -> CLILinkState)`, `var isShown: Bool` (false when `!available`), `var lines: [NoticeLine]`, `var buttonTitle: String`, `var canInstall: Bool`, `var replaceQuestion: String?` (non-nil when installing would replace a regular file), `func refresh() async`, `func install(replace: Bool) async`.

- [ ] **Step 1: Write failing HoardKit tests** in `CLILinkTests.swift`: decode the JSON example from `docs/reference/link-cli.md` (read the file as `ReferenceExampleTests` does) and check every field; a body with `"on_path"` absent decodes `onPath == nil`.
- [ ] **Step 2: Write failing HoardUI tests** in `CommandLineToolTests.swift`, each feeding a `CLILinkState` through the injected `run`:
  - `notAvailableHidden`: `available: false` → `isShown == false`.
  - `installedHere`: link here, on PATH, no shadows → one line, `Symbols.allWell`, `"allmyram v0.1.3 is installed at ~/.local/bin/allmyram"`, detail `"from this app"`; `canInstall == false`.
  - `noneOffersInstall`: `kind == "none"` → line with `Symbols.notFound`, `"The allmyram command is not installed"`; `buttonTitle == "Install Command-Line Tool"`, `canInstall`.
  - `brokenLinkOffersInstall`: `kind == "broken"` → `Symbols.attention`, `"~/.local/bin/allmyram points to an app that has moved"`; `canInstall`.
  - `otherLinkOffersReplace`: link to another binary → `"~/.local/bin/allmyram is allmyram v0.1.2 from elsewhere"`; `canInstall`, `replaceQuestion == nil`.
  - `regularFileAsks`: `kind == "file"` → `replaceQuestion == "Replace the allmyram v0.1.2 at ~/.local/bin/allmyram with a link to the one inside Hoard?"`.
  - `shadowed`: one shadow → extra line, `Symbols.attention`, `"/usr/local/bin/allmyram (v0.1.2) comes first on your PATH"`, detail `"Remove it with: sudo rm /usr/local/bin/allmyram"`.
  - `notOnPath`: `onPath == false` → `Symbols.attention`, `"~/.local/bin is not on your PATH"`, detail `"Add it in your shell's configuration to run allmyram in Terminal."`.
  - `pathUnknown`: `onPath == nil` → `Symbols.unknown`, `"Hoard could not read your shell's PATH"`, detail = the reason.
  - `refusalShown`: state with `error` → line `Symbols.wrong` with the error as text.
  - `runThrows`: `run` throws → line `Symbols.wrong`, `"Could not run allmyram link-cli"`, detail = the error.
  The home directory is shown as `~` in every path (the model is given `home:` for this).
- [ ] **Step 3: Run** `just app-test --filter 'CLILink|CommandLineTool'` — FAIL.
- [ ] **Step 4: Implement** `CLILink.run` with `Process` (5 s is `link-cli`'s own limit; give the process 15 s) and `CommandLineToolModel` (add `home: String` to its init). In `SettingsView`, a second `Section("Command-Line Tool")` shown when `isShown`: `NoticeRow` per line, the button (confirmation dialog from `replaceQuestion`), refresh on appear. `AppDelegate` builds the model with `available: bundled != nil` and `run` calling `CLILink.run(bundled, …)`. Previews: one scene per state above.
- [ ] **Step 5: Run** `just app-test` and `just app-previews` — PASS; look at `build/app-previews/settings-*` light and dark.
- [ ] **Step 6: Commit** — `app: show and install the command-line tool from Settings`.

### Task 4: The signing script

**Files:**
- Create: `deploy/release/macsign.sh`

**Interfaces:**
- Produces, each subcommand failing loudly with what to do, `--help` documenting all:
  - `macsign.sh keychain-import --p12 FILE --password-env VAR --keychain PATH` — new keychain with a random password, imports, allows `codesign`, puts it first in the search list; prints the identity line.
  - `macsign.sh keychain-delete --keychain PATH` — removes it; succeeds if already gone.
  - `macsign.sh sign --identity ID [--keychain PATH] --cli FILE --app Hoard.app` — signs the CLI (`-i org.allmyram.allmyram`), copies it to `Contents/Helpers/allmyram`, signs the app, `codesign --verify --strict` both, checks `go version -m` still reads the CLI.
  - `macsign.sh submit --app Hoard.app (--keychain-profile NAME | --key P8 --key-id ID --issuer ID)` — zips with `ditto`, `notarytool submit` without waiting, prints only the submission ID on stdout.
  - `macsign.sh finish --id ID --app Hoard.app --zip OUT.zip (auth as submit) [--timeout DURATION]` — `notarytool wait`; on anything but Accepted prints `notarytool log` and exits 1; staples; `spctl -a -vv` must say `Notarized Developer ID`; zips to `OUT.zip`.

- [ ] **Step 1: Run** `bash deploy/release/macsign.sh --help` — fails (no file).
- [ ] **Step 2: Write the script.** `set -euo pipefail`; each subcommand a function; no secret ever echoed (`set +x` around the password).
- [ ] **Step 3: Verify by hand on Gavin's Mac** (submits to Apple; Gavin approved test submissions on 2026-12-16): `just app`, `just build-darwin`, copy both to a scratch dir, `sign --identity "Developer ID Application: Transpire LLC (NKU75CHVY2)"`, `submit --keychain-profile allmyram-notary`, `finish` → `spctl` accepted; `Contents/Helpers/allmyram version` runs; `xcrun stapler validate` passes. Also `codesign --verify --check-notarization` (or the equivalent `spctl` check) on the bare CLI after the app's ticket is accepted: record whether the one submission covers it. If not, `submit`/`finish` grow a `--cli` to submit it too, and Task 6 uses it.
- [ ] **Step 4: Verify the keychain pair** with the `.p12`: `keychain-import` then `security find-identity -v -p codesigning PATH` shows one identity; `keychain-delete`; `security list-keychains` no longer lists it.
- [ ] **Step 5: Commit** — `release: add macsign.sh to sign, notarize and staple the Mac app and CLI`.

### Task 5: App job in CI

**Files:**
- Modify: `.github/workflows/ci.yml`

- [ ] **Step 1: Add job `app`** on the Xcode 27 arm64 runner (check `actions/runner-images`' README for the label; `xcode-27` when written): checkout, `extractions/setup-just`, `actions/setup-go` (fakeserve needs Go), `brew install xcodegen` only if E2E runs, then `just app-test` and `just app`. Try `just app-e2e`; if the runner can't run XCUITest, leave it out with a comment saying why.
- [ ] **Step 2: Check it locally:** `actionlint .github/workflows/ci.yml` if `actionlint` is installed (else say so), and the job's commands in order from a clean checkout: `just app-test && just app`. CI runs only on pushes to `main` and on pull requests, so the job's first real run is when the branch reaches `main` (Task 8); `just release` refuses until it is green.
- [ ] **Step 3: Commit** — `ci: build and test the Mac app on a Mac`.

### Task 6: The release workflow

**Files:**
- Modify: `.github/workflows/release.yml`
- Modify: `deploy/release/package.sh` (takes the signed darwin binary and an optional Hoard zip; `SHA512SUMS` covers all files)

**Interfaces:**
- Consumes: `macsign.sh` (Task 4), `bundle.sh` (Task 2).
- Produces: jobs `build`, `build-app`, `sign`, `notarize`, `publish`, as the spec's "The workflows" section lists them; triggers `push: tags: v*` and `workflow_dispatch` with one boolean input `bad_notary_key` (default false; on dispatch only, `sign` passes the key ID `INVALID` instead of `NOTARY_KEY_ID`, for the negative rehearsal); artifacts `linux`, `darwin-unsigned`, `app-unsigned`, `signed` (CLI, app, `submission-id`), `final` (zip, CLI). `publish` has `if: startsWith(github.ref, 'refs/tags/v')`.

- [ ] **Step 1: Extend `package.sh`** to `package.sh VERSION OUTDIR [--hoard ZIP]`; check by hand: `deploy/release/package.sh v0.0.0 /tmp/x --hoard some.zip` lists four files and `shasum -a 512 -c SHA512SUMS` passes in `/tmp/x`. Update its header comment.
- [ ] **Step 2: Restructure `release.yml`.** The version check's expected value: the tag on a tag; on dispatch, `go list -m -json` 's version for the checked-out clean commit — any `+dirty` still fails. `build-app` runs `just app-test` and `bundle.sh --id org.allmyram.hoard --version <tag without v, or 0.0.0>`. `sign` and `notarize` name `environment: release`, pin the three GitHub actions by SHA (look each up with `gh api repos/actions/<name>/git/ref/tags/<tag>`), write the `.p8` and `.p12` under `$RUNNER_TEMP`, and run `keychain-delete` and `rm` in an `if: always()` step. `notarize`'s `finish --timeout` is 3h; job `timeout-minutes: 200`. `publish` downloads `linux` and `final`, runs `package.sh` with `--hoard`, attests all three files, and publishes as today.
- [ ] **Step 3: Check it locally:** `actionlint .github/workflows/release.yml` if installed; `bash -n` on every `run:` block that is more than one line is not practical, so read each against `macsign.sh --help`. GitHub offers `workflow_dispatch` only once the file on `main` has it, so the first real run is Task 8's rehearsal.
- [ ] **Step 4: Commit** — `release: sign and notarize the Mac app and CLI, and publish Hoard's zip`.

### Task 7: Docs

**Files:**
- Modify: `docs/how-to/cut-a-release.md` (rehearse first; approving `sign` and `notarize`; `gh run rerun RUN_ID --failed` after a slow notarization; checking the zip with `spctl` and `gh attestation verify`; the certificate ends 2028-01-16)
- Create: `docs/how-to/install-hoard.md` (download, Applications, open, Settings › Install Command-Line Tool, removing a shadowing copy; link it from the how-to index and `set-up-the-laptop.md`)
- Modify: `docs/how-to/set-up-the-laptop.md`, `docs/how-to/add-a-mac-runner.md` (the binary is signed; Local Network may need granting again once after the first signed upgrade)
- Modify: `CHANGELOG.md` (Hoard is released, signed and notarized; the darwin `allmyram` is signed as `org.allmyram.allmyram`; Local Network note under "Before you upgrade")
- Modify: `docs/superpowers/specs/2026-12-04-release-design.md` (its signing non-goal points to the new design), `docs/superpowers/index.md` (list the new spec and plan)

- [ ] **Step 1: Write the docs.** Use generic paths (`/Users/you`), no host names.
- [ ] **Step 2: Run** `just docs-build` — no warnings.
- [ ] **Step 3: Commit** — `docs: say how to install Hoard and release it signed`.

### Task 8: Rehearsal and acceptance

**Files:**
- Create: `docs/acceptance/mac-app-release.md` (what was run, on which commit, what was seen — no host names)

- [ ] **Step 1: With Gavin:** merge to `main` and push `main` to GitHub (his call and his push, per the release design), add the tag ruleset if he agrees (`gh api repos/transpire-dev/allmyram/rulesets` — creation of `refs/tags/v*` restricted, bypass for repository admins).
- [ ] **Step 2: Rehearse:** `gh workflow run release.yml -R transpire-dev/allmyram --ref main`; Gavin approves `sign` and `notarize`; the run ends green with `publish` skipped.
- [ ] **Step 3: Check the artifact** on a Mac other than the build's if one is available, else a new macOS user account on this one: download `Hoard-rehearsal-<sha>.zip` in Safari, unzip, move to Applications; before opening it, run `/Applications/Hoard.app/Contents/Helpers/allmyram version` in Terminal and record whether Gatekeeper prompts; then open Hoard — no warning; Hoard starts its bundled `serve` with no setting; Install Command-Line Tool; a new Terminal window's `allmyram version` prints the rehearsal's version; `allmyram link-cli --check` agrees.
- [ ] **Step 4: Check the signed CLI** on the Mac runner and the Mac sink: `allmyram install` upgrade from it works; `allmyram renew-day-key` prompts Touch ID and succeeds; write down whether the Local Network allowance had to be granted again.
- [ ] **Step 5: Negative rehearsal:** `gh workflow run release.yml -R transpire-dev/allmyram --ref main -f bad_notary_key=true`; Gavin approves `sign`; expect it to fail at `submit` with Apple's authentication error, and the `if: always()` cleanup step to have run (its log shows the keychain deleted).
- [ ] **Step 6: Write the acceptance record; commit** — `docs: record the first signed Mac app rehearsal`.
