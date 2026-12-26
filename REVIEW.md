# Review guidelines

allmyram runs sandboxed development jobs on machines you already own over
tailcat, with a Go CLI/runner/warden/sink and a macOS menu bar app (`app/macos`,
Hoard). Read `CLAUDE.md` and `app/macos/CLAUDE.md` (when touching Swift) for
repo layout, and `docs/explanation/principles.md` for the design invariants
behind the priorities below.

## What matters most

Look hardest for defects in these five areas:

- **Warden and root trust boundary.** On Linux, `allmyram-warden` talks to
  containerd and is effectively root; `allmyram` (network-facing runner) must
  never gain control over privileged pod fields, host mounts, capabilities, or
  the registry allowlist (which the warden reads from root-owned config). Keep
  the warden small and auditable.
- **Network and egress isolation.** A job's only way out is the runner's egress
  proxy, which must decide on resolved IP addresses (never hostnames) and block
  private, link-local, tailnet, and host networks (including the Mac's own
  networks inside the Mac runner's Linux VM). Never log full tailcat addresses
  (they carry a secret).
- **Truthful run states and partial data.** A confident wrong "passed" or a
  misleading empty state is worse than a visible "unknown". Flag swallowed
  errors, scripts or handlers that exit 0 after a failure, UI views claiming
  "no runs" before a list was read, or store updates pruning runs from a
  partial/erroring ledger read.
- **Owner key and filesystem safety.** Never delete or overwrite an owner key
  handle or candidate that the laptop may still trust (including unreadable key
  files or failed promotions). Before unlinking an agent socket, `lstat` and
  confirm it is a socket; clean paths before comparing socket paths. Never
  delete user-edited skill copies or files outside the verified managed target.
- **Mac app and test isolation.** Release `Hoard.app` bundles must never honor
  Debug-only test hooks (`HOARD_E2E_ROOT`, `HOARD_E2E_SETUP_CLI`). Tests must
  never touch a running Hoard app, `~/.config/allmyram`, or
  `UserDefaults.standard`, and must not trigger interactive Touch ID prompts.

## Conventions a diff does not show

- **Single-owner v1.** One owner upgrades runners before clients. Do not ask
  for backward-compatibility shims between old clients and new runners unless
  the feature explicitly documents mixed-version reporting (for example,
  reporting `HOARDABLE` as unknown when a runner or sink is older).
- **Match `nerdctl` for Compose and entrypoints.** Where container tools
  disagree, allmyram follows `nerdctl` (except waiting for service healthchecks,
  which is a deliberate difference).
- **Cross-OS build tags.** `internal/warden` and parts of `internal/hostinstall`
  build only on Linux; `internal/limavm`, `internal/tartvm`, and parts of
  `cmd/allmyram` build only on Darwin; `nohostpayload` omits the embedded host
  payload for the Mac VM's Linux warden. Check platform-gated files and their
  `_other.go` stubs together.
- **HoardUI architecture.** View models under `app/macos/Sources/HoardUI/` own
  all user-facing wording, formatting, and state; SwiftUI views stay thin.
  `app/macos/fakeserve` is a standalone Go module. `app/macos/UITests/` is
  built by XcodeGen (`project.yml`), not SwiftPM (`Package.swift`).
- **Dated archives.** Files under `docs/superpowers/specs/`,
  `docs/acceptance/`, `docs/experiments/`, and `spike/` are historical records
  of the system on their date. Never ask to update an old record to match later
  code; living pages under `docs/how-to/`, `docs/reference/`, and
  `docs/explanation/` should match the code. Robustness nits in `spike/` are
  Low at most.

## Known non-issues

- **No defenses against stacked failures.** By design ("Anything can be
  interrupted" in `docs/explanation/principles.md`), allmyram does not harden
  against stacked failures (for example, a log rotation rename failing after an
  open failure, or a failed fsync followed by a power cut). Flag single-failure
  bugs, not stacked-failure chains.
- **Ignored Compose symlinks to tracked files.** Skipping git-ignored Compose
  and env files keeps untracked secrets out of the snapshot; when an ignored
  symlink resolves to a tracked file already in the snapshot, reading it is
  intentional.
- **`--pids` limits host cgroup tasks (`pids.max`).** Under gVisor those are
  sandbox threads rather than 1:1 container processes, and the 4,194,304 cap is
  intentional.
- **`cpu.idle` applies only to Linux job slices.** Linux hosts and the Mac
  runner's Lima VM use job slices; `--target macos` Tart VMs have no job slice.
- **Secure Enclave tests skipping on a locked Mac.** Key creation returns
  `errSecInteractionNotAllowed` while the screen is locked; skipping on that
  specific error in local unit tests is deliberate.
- **`HoardPreviews` scenes show one visual state.** Previews exist to render
  specific UI layouts and warning banners; state transitions and pruning belong
  in `HoardKitTests` / `HoardUITests`.
- **No artificial slow-down tests for trivial call order.** Do not ask for
  tests that sleep or artificially slow down `git` solely to prove a one-line
  ordering fix when the ordering is structurally obvious.

## Already enforced by machines

Do not spend findings on what these catch:

- **CI (`.github/workflows/ci.yml`, and `mac.yml` for what needs a Mac) and `just check`:** SPDX Apache-2.0 headers
  on tracked `.go` and `.swift` files (`just license-check`), `gofmt`
  formatting (`just fmt-check`), host and cross-OS `go vet ./...` (`linux/amd64`
  and `darwin/arm64`), Go unit tests on Linux and Darwin (`go test ./...`) and
  under the race detector (`go test -race -count=1 ./...`), Python script unit
  tests (`just test-ansible`, `just test-scripts`), Swift and `fakeserve` tests
  (`just app-test`), Mac app build and XCUITest (`just app`,
  `just app-e2e-local`), and strict docs build (`just docs-build`, which fails
  on broken links, missing diagrams, or merged implementation plans still in
  the tree).
- **Managed git hooks (`just install-hooks`):** staged SPDX headers and `gofmt`
  (`pre-commit`), and commit-message format (`commit-msg`).

## Reporting

- For every Medium or High finding, state the concrete trigger sequence: which
  input, state, or interleaving causes the failure and what the user or runner
  sees.
- When a finding depends on OS, containerd, gVisor, or Secure Enclave behavior
  you could not confirm from the repository, mark it as unconfirmed and state
  what would confirm it.
- Flag a missing test only when new behavior is untested and you can name the
  specific defect a test would catch.
