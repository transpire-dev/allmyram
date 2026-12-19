---
search:
  exclude: true
---

# Releases and versions

Status: draft for Gavin, 2026-12-04. Related: kata vqjz (report the
installed version).

## Why

allmyram is getting its first test user besides Gavin. They should install
it from published builds they can verify, without building from a checkout,
and everyone should be able to tell which version runs where. Today nothing
has a version: binaries carry only Go's VCS revision, the how-tos start from
`just build-linux` and `scp`, and when a laptop and a runner disagree on a
message the runner's error is a bare "unknown field".

## Goals

- Tagged releases `vX.Y.Z` on github.com/transpire-dev/allmyram, built and
  published by GitHub Actions with build provenance a user can check.
- Every binary knows its version and says it: a `version` command, install's
  summary, the runner's start-up log, the heartbeat.
- When a receiver doesn't understand a message, its error names its version,
  and the sender adds its own, so the failure says what to upgrade.
- The how-tos install from a release.

Non-goals, for now:

- Signing and notarizing the darwin binary. Gavin's Apple Developer account
  waits on a DUNS number; until then the binary is unsigned (Go's linker
  ad-hoc signs it), and the how-tos download it with `curl` or `gh`, which
  don't quarantine it. Later done: see the [Mac app release
  design](2026-12-17-mac-app-release-design.md).
- Compatibility rules beyond "the receiver understands it or fails loudly".
  A new field may be optional or required; an old receiver that gets one it
  doesn't know fails (Gavin: "a new field can be required in which case
  KABOOM"). No refusing by version number, no negotiation.
- Upgrading runners automatically, and the laptop listing every node's
  version (kata vqjz's second half).
- linux/arm64 release binaries: no arm64 Linux host has been tested.
- Homebrew, packages, an installer script.

Anti-goal: a release built anywhere but GitHub Actions, since then its
provenance would claim nothing.

Before v0.1.0: kata rpth removes the tailnet peer, so joining a runner
needs no Tailscale (Gavin, 2026-12-04: "yank before release"). The first
test user may not run Tailscale.

## Approaches

1. **A small workflow over our own `just` recipes (Gavin's pick).** On a
   `v*` tag, Actions runs `just build-linux` and `just build-darwin`, attests
   the files, and creates the release with `gh`. Release builds are exactly
   what the how-tos and tests build; the embedded payloads (the VM's
   linux/arm64 binaries in the darwin `allmyram`, containerd, runc and the
   CNI plugins in `allmyram-warden`) stay described in one place.
2. **GoReleaser.** The standard tool: checksums, notes, attestations, and
   notarization from Linux when signing comes. But the payloads would have
   to run as its pre-build hooks, describing the build twice (justfile and
   `.goreleaser.yaml`).
3. **Build on the laptop**, like `just vm-image-publish`. Simplest, but
   provenance needs the build to run in Actions.

## Design

### Version numbers

Semver tags on main, `v0.1.0` first (Gavin, 2026-12-04), staying 0.x for
now. While 0.x, the minor number goes up when a message changes in a way an
older node won't understand, so a new minor means upgrade everything; the
patch number goes up for anything else. Since Go 1.24,
`go build` at a clean tagged commit records the tag as
`debug.ReadBuildInfo().Main.Version`; elsewhere it records a pseudo-version
naming the commit, with `+dirty` when the tree was modified (Go 1.27.1 is
the module's version). No `-ldflags`. The VM payload binaries built inside
`just build-darwin` get the same version, so a Mac runner's VM reports it
too.

`buildVersion` (cmd/allmyram/telemetry.go) returns `Main.Version` instead
of the revision, so heartbeats carry `v0.1.0` or the pseudo-version. One
function in a small package serves both commands and the telemetry.

`go install allmyram.org/cmd/allmyram@vX.Y.Z` also works for the laptop
(allmyram.org's `go-import` points at the GitHub repo) and reports the tag.
It has no payloads, so that binary is a client only: it refuses to start a
Mac runner, as `deploy/payload/README` says. The how-tos offer it for the
laptop alone.

A tag, once the Go module proxy has fetched it, is kept for good: never move
or reuse one, as with the image tags.

### Reporting

- `allmyram version` and `allmyram-warden version` print the version, the
  commit and dirty flag when the build recorded them, and Go's version.
- `allmyram-warden install` (Linux) and `allmyram install` (Mac) print the
  installed version in their summaries, beside containerd's and gVisor's.
- The runner, the warden and the sink log their version at start.
- Heartbeats carry it (above).

### Errors that name versions

Every receiver that decodes a message from another machine with
`DisallowUnknownFields` puts its own version in the error it returns, for
example `runner smaug (v0.1.0) can't read the request: json: unknown field
"pads"`. The sender, on printing that error, adds its own: `this laptop runs
v0.2.0; upgrade smaug`. No version exchange in the protocol: the receiver
says what it is when it fails. Today's receivers of cross-machine messages
are the runner's submit and commands (internal/runner), the join wire
(internal/join), and the sink's runner list (internal/sink); local files
(warden.json, trust files, laptopdir) are left as they are.

### Cutting a release

`just release VERSION`, on Gavin's laptop:

1. Refuses unless `VERSION` is `vX.Y.Z`, the checkout is main, clean, and
   pushed to the `github` remote (its main equals HEAD), the tag exists on
   neither remote, and CI has passed on that commit on GitHub (`gh run
   list --commit`). A green CI run first makes a failing release workflow,
   and so a spent tag, unlikely. (My call.)
2. Checks the pinned Mac image (`internal/vmimage` `URL` + `File`) is
   published: it answers on HTTPS.
3. Creates an annotated tag and pushes it to `github` and `origin`.

The first release also needs main pushed to GitHub, which publishes 173
commits that are there only on the private forge now. The repository is
public already, as `gh release download`, `curl`, `go install` and
attestations on a free plan need. Before that push the new commits are
checked for secrets, as the history was when the repository went public on
2026-12-02; Gavin does the push.

If a release fails after its tag is pushed, the tag stays: fix main and cut
the next patch version. Never move or delete a pushed tag. (My call.)

### The workflow

`.github/workflows/release.yml`, on a pushed `v*` tag, on ubuntu-latest,
with `contents: write`, `id-token: write` and `attestations: write`:

1. Checkout at the tag, Go from `go.mod`, `just`.
2. `go vet ./...` and `go test ./...`: the unit tests, as CI runs them; the
   integration tests need installed hosts and stay with `just test-linux`.
3. `just build-linux` and `just build-darwin`. `build-linux` downloads
   containerd, runc and the CNI plugins from their public GitHub releases
   and checks them against `deploy/components.toml`; every build output is
   gitignored, so the tree stays clean and the version exact.
4. Check each binary's version is the tag: run the linux one's
   `version`, and `go version -m` on the darwin one; a `+dirty` or
   pseudo-version fails the release.
5. Package `allmyram-vX.Y.Z-linux-amd64.tar.gz` (`allmyram`,
   `allmyram-warden`) and `allmyram-vX.Y.Z-darwin-arm64.tar.gz`
   (`allmyram`), so names and modes survive; write `SHA512SUMS`.
6. `actions/attest-build-provenance` over the tarballs.
7. `gh release create vX.Y.Z --draft` with the tarballs and `SHA512SUMS`,
   notes from `--generate-notes`; then `gh release edit --draft=false
   --latest` once every upload is in (the image releases are not latest).
   A run that fails part way leaves at most a draft, which nobody sees: a
   re-run deletes that draft first and starts over. (My call.)

A user checks a download with `gh attestation verify FILE --repo
transpire-dev/allmyram`, or against `SHA512SUMS`.

### The how-tos

`add-a-linux-runner.md`, `add-a-mac-runner.md` and `set-up-the-laptop.md`
start from downloading a release (`gh release download` or `curl -L`), with
verifying it, and keep building from a checkout as the alternative. Upgrades
name the release to download. A new `docs/how-to/cut-a-release.md` says how
Gavin releases.

## Testing

- Unit: `buildVersion` with a tag, a pseudo-version and `+dirty`; the
  receivers' errors carry the version; the sender's message adds its own.
- The workflow: a first tag `v0.1.0`, its release downloaded on smaug, onyx
  and the Mac mini, installed with no other files from a checkout, each
  reporting `v0.1.0`; `gh attestation verify` passing; and a deliberately
  unknown field sent to a runner showing both versions.

## Left to the builder

- The exact wording of `version`'s output and the errors.
- Where the shared version function lives.
- How `just release` checks that the image URL answers.
