---
search:
  exclude: true
---

# Releasing the Mac app, signed and notarized

Status: design, 2026-12-17. Not built. Follows the [release
design](2026-12-04-release-design.md), which left signing for later, and the
[Hoard app design](2026-12-14-hoard-app-design.md), which left distribution
for later.

## Why

Hoard, the Mac app in `app/macos`, works, and Gavin wants to ship it in a
release. Today it is built only by `just app`, signed ad hoc, so a copy
downloaded to another Mac would be blocked by Gatekeeper. The darwin
`allmyram` in each release is also unsigned (Go's linker signs it ad hoc).

The Apple side is ready (2026-12-16/17):

- Transpire LLC (team `NKU75CHVY2`) is enrolled as an organization, with
  Gavin as Account Holder.
- A **Developer ID Application: Transpire LLC (NKU75CHVY2)** certificate
  exists, ending 2028-01-16. Its key is in Gavin's login keychain and in a
  `.p12`, checked by importing it into a scratch keychain.
- A team App Store Connect API key (`G6SAYS7J8D`, Developer role) is set up
  for notarization, and saved locally as the `notarytool` profile
  `allmyram-notary`.
- A trial run worked by hand: `build/Hoard.app` signed with the hardened
  runtime and a secure timestamp, notarized (accepted in under about 20
  minutes, a new team's first submission), stapled, accepted by
  `spctl` as "Notarized Developer ID", launched, and it started
  `allmyram serve` and connected to it.

What is missing is making that reproducible inside the release.

Gavin also wants Hoard to carry the CLI and install it (2026-12-17), so a
new owner gets a matching `allmyram` from the app, and Hoard never talks to
an `allmyram` too old to `serve` it. Managing the other installs (runners,
the sink, their dependencies) from the CLI is a later design.

## Goals

- Each `vX.Y.Z` release carries `Hoard-vX.Y.Z.zip`: Hoard.app, signed with
  the Developer ID, notarized and stapled. Someone downloads it in a
  browser, unzips it, moves it to Applications and opens it with no
  Gatekeeper warning.
- The release's darwin `allmyram` is signed with the same Developer ID and
  notarized.
- Hoard.app carries that same `allmyram`, runs its own copy for `serve`,
  and can install it as the owner's command-line `allmyram` from its
  settings.
- `just release vX.Y.Z` stays the only command Gavin runs to release, plus
  approving the signing in GitHub.
- The app's tests run in CI, so `just release`'s "CI passed" check covers
  the app.
- The signing can be rehearsed from `main` without spending a tag.

## Non-goals

- Installing or upgrading runners, the sink, Lima or DuckDB from Hoard or
  from new CLI commands. `allmyram install` keeps doing what it does.
- Asking for an administrator password: Hoard installs into the owner's
  own directory only.
- A DMG, automatic updates (Sparkle), a Homebrew cask, the App Store.
- Intel or universal builds: arm64 only, as the CLI.
- An app icon. Wanted, not required to ship.
- Signing anything for Linux.

## Anti-goals

- A release built or signed anywhere but GitHub Actions: the provenance
  attestation would then claim nothing about what users run.
- Signing secrets reachable from an unapproved run, a pull request, or a
  ref other than `main` and `v*` tags.
- A published release whose app Gatekeeper warns about.

## Constraints

- The certificate ends 2028-01-16. Timestamped signatures stay valid after
  that; releases after it need a new certificate.
- A tag is never moved or reused (release design): anything that can fail
  should fail in the rehearsal, before a tag.
- Notarization time is Apple's, and can be slow; a release that waits on
  it must be able to resume rather than start over.
- `main` now also carries native macOS runners and Tart (merged from
  `wip/macos-vm`, 2026-12-16/17, two commits titled `spike:`). They will be
  in the next release whether or not they are ready; Gavin decides that
  separately.

## Approaches

Where signing happens:

1. **In GitHub Actions, behind Gavin's approval (Gavin's pick,
   2026-12-17).** The key lives in a `release` environment whose secrets
   only `main` and `v*` tags can reach, and every run that uses it waits
   for Gavin to approve it. Keeps the rule that releases are built only in
   Actions. Costs: GitHub holds the key, and anything that can push to
   `main` can change the workflow before Gavin approves a run.
2. **On Gavin's laptop.** The key stays home; but the release would no
   longer be built only in Actions, and needs the Mac awake and unlocked.
3. **Built in Actions, signed on the laptop and uploaded.** The key stays
   home; but every release has a manual step, and the attested files are
   not what users download.

## Design

### The app's identity and version

- The released app's bundle identifier is **`org.allmyram.hoard`**
  (allmyram.org is the project's domain). It never changes after the first
  release: macOS keeps notification permission and the app's settings
  under it.
- `just app` builds a development copy as **`org.allmyram.hoard.dev`**, so
  a developer's settings (such as a path to a checkout's `allmyram`) never
  hide what a fresh install does. The XCUITest project
  (`app/macos/project.yml`) uses the `.dev` identifiers too.
- `CFBundleShortVersionString` and `CFBundleVersion` are the release's
  version without the `v` (`0.1.3`). Development and rehearsal builds use a
  version that cannot be mistaken for a release (builder's choice).
- One place writes Info.plist from a version and an identifier; `just app`
  and the release both use it, so the two cannot drift. Today the plist is
  written in the justfile and again in `project.yml`.
- The old `local.allmyram.hoard` was only ever a local build: nothing
  migrates from it.

### The CLI's identity

The darwin `allmyram` is signed with the Developer ID, the hardened runtime
and a timestamp, with the identifier **`org.allmyram.allmyram`** in place
of the linker's `a.out`. It needs no entitlements: it starts `limactl`,
talks to the ssh agent (Secretive does the Touch ID prompt, not
`allmyram`), and uses no Apple framework that needs one. The acceptance
run checks that.

A bare Mach-O cannot be stapled; Gatekeeper finds its ticket online. The
how-tos download it with `curl` or `gh`, which do not quarantine it, so
nothing changes for installing it.

**Consequence to record in the changelog:** experiment 39 found the Local
Network allowance follows a program's signing identity. A Mac runner or
sink upgraded from an ad-hoc binary to the signed one is likely to need its
Local Network allowance granted again, once. Whether later signed upgrades
keep it is to be seen in the acceptance run; if they do, this ends the
re-granting that experiment 39 worried about.

### The CLI inside Hoard

**Where.** The release puts the signed `allmyram` at
`Hoard.app/Contents/Helpers/allmyram`, byte for byte the binary in the
darwin tarball. It makes the zip about 30 MB instead of about 1 MB (an
estimate), since the CLI carries the Mac runner's Linux payload.

**Which `allmyram` Hoard runs.** In order: the path in Settings, if the
owner set one; else the bundled copy; else the search Hoard does today
(PATH, then `~/.local/bin`, `/usr/local/bin`, `/opt/homebrew/bin`). A
development build from `just app` has no bundled copy and so searches, as
now. The app and the `serve` it talks to therefore come from the same
release unless the owner chose otherwise.

**Installing it.** A new command, **`allmyram link-cli`** (my name for it),
does the work, so the logic is in Go and a terminal user has it too:

- It makes `~/.local/bin/allmyram` (or `--dir DIR`) a symbolic link to the
  binary that runs it, creating the directory if needed. A link, not a
  copy, so upgrading Hoard upgrades the command and the two never drift;
  if Hoard is moved or deleted the link breaks, and the command says so
  the next time Hoard or `link-cli` looks.
- It replaces an existing link without asking, and refuses to replace a
  regular file unless given `--replace`.
- `--check` changes nothing and reports the state; `--json` prints the
  state as JSON for Hoard: where the link is and what it points to, the
  version of whatever is there now, whether that directory is on the PATH
  of a login shell, and every other `allmyram` the PATH finds before it
  (with versions). The laptop how-to installs to `/usr/local/bin` with
  `sudo`, so an older copy there is likely to shadow the link; the state
  says so, and names the file to remove.
- Paths in the state are the real ones, never Gavin's in tests or docs.

**In Hoard's Settings**, under the existing path setting, a "Command-line
tool" section shows what `link-cli --check --json` reports and one button:

```
Command-line tool
  ✓ allmyram v0.1.3 is installed at ~/.local/bin/allmyram (from this app)
  ⚠ /usr/local/bin/allmyram (v0.1.2) comes first on your PATH.
    Remove it with: sudo rm /usr/local/bin/allmyram
                                         [ Install Command-Line Tool ]
```

The button runs the bundled `allmyram link-cli --json`, and asks first when
the state says a regular file would be replaced. The words and marks come
from the view model, as everywhere in Hoard, with a symbol for each state.
A development build without a bundled copy hides the section.

**Gatekeeper.** The link points into a notarized, stapled app, so the
command runs without a prompt once the app has been opened. The acceptance
run checks running it from Terminal before and after Hoard's first launch.

### Secrets

In the GitHub environment **`release`** of `transpire-dev/allmyram`
(created 2026-12-17): required reviewer Gavin, self-review allowed (he is
the only maintainer), deployments only from branch `main` and tags `v*`.

| Name | Kind | What |
|---|---|---|
| `DEVELOPER_ID_P12` | secret | the `.p12`, base64 |
| `DEVELOPER_ID_P12_PASSWORD` | secret | its password |
| `NOTARY_KEY` | secret | the `.p8` |
| `NOTARY_KEY_ID` | variable | `G6SAYS7J8D` |
| `NOTARY_ISSUER_ID` | variable | the team's issuer ID |

Gavin adds the secrets from his own terminal with `gh secret set --env
release`, piping the files in and typing the password at `gh`'s prompt, so
none of them passes through a chat, a log or shell history. The copies
Gavin keeps are in his password manager; the key also stays in his login
keychain.

Also: a repository ruleset that lets only admins create `v*` tags, so a
leaked push token cannot start a signed release on its own.

### The workflows

**CI** (`.github/workflows/ci.yml`) gains a job `app` on GitHub's macOS
arm64 runner with Xcode 27 (the runner-images label `xcode-27` at the time
of writing; the builder confirms it): `just app-test`, and `just app` so
the bundle builds. Whether `just app-e2e` (XCUITest) runs there is the
builder's to find out; if it cannot, say so in the workflow.

**Release** (`.github/workflows/release.yml`) becomes five jobs. Only two
of them use the `release` environment, and neither builds code:

1. **`build`** (ubuntu, as today): vet, test, `just build-linux`,
   `just build-darwin`, the version checks. Uploads the linux binaries and
   the unsigned darwin `allmyram` as workflow artifacts.
2. **`build-app`** (macOS): `just app-test`, then the release bundle of
   Hoard with `org.allmyram.hoard` and the version, unsigned. Uploads it.
3. **`sign`** (macOS, environment `release`, needs 1 and 2): downloads the
   two artifacts; imports the `.p12` into a keychain made for the job with
   a random password; signs the CLI (hardened runtime, timestamp,
   `org.allmyram.allmyram`); copies it into the app at
   `Contents/Helpers/allmyram`; then signs the app around it (inside out,
   no `--deep`); verifies both with `codesign --verify --strict`; submits
   the app, zipped with `ditto`, to `notarytool submit` without waiting,
   and records the submission ID; uploads the signed app, the signed CLI
   and the ID. One submission covers both, since the tarball's CLI is the
   same binary as the app's helper; the builder confirms Apple's ticket
   covers the bare binary too, and submits it on its own if not. It
   deletes the keychain and key files whether it succeeds or fails.
4. **`notarize`** (macOS, environment `release`, needs 3): waits for the
   submission (`notarytool wait`, bounded well inside a job's six hours);
   on rejection, prints `notarytool log` and fails. On acceptance, staples
   the app, checks `spctl -a -vv` says "Notarized Developer ID", zips it as
   `Hoard-vX.Y.Z.zip` with `ditto -c -k --keepParent`, and uploads it with
   the signed CLI. When Apple is slow and this job times out, "re-run
   failed jobs" re-runs only this job and `publish`, against the same
   submission: nothing is signed or submitted twice.
5. **`publish`** (ubuntu, needs 1 and 4; tags only): packages the tarballs
   with the signed darwin `allmyram`, adds `Hoard-vX.Y.Z.zip` beside them
   and to `SHA512SUMS`, attests all three, and publishes as today (draft,
   then latest).

`sign` and `notarize` use only GitHub's own actions (checkout, upload and
download artifact), pinned to full commit SHAs; nothing else from outside
runs where the secrets are. Each approval Gavin gives covers one job;
`sign` and `notarize` may need one each, which is acceptable.

**Rehearsal:** the release workflow also runs by hand
(`workflow_dispatch`) on `main`. It runs every job but `publish`, and
leaves the notarized zip and signed CLI as workflow artifacts, which Gavin
downloads in a browser to test. A rehearsal submits to Apple like a release;
it publishes nothing. Its version checks still run: on a tag the expected
version is the tag, as today; on `main` it is the pseudo-version Go stamps
for that clean commit, so `+dirty` or a wrong commit still fails. Its zip is
`Hoard-rehearsal-<short sha>.zip`, so it cannot be taken for a release.
(My calls, from the builder check.)

Signing changes the darwin `allmyram`'s bytes, and nothing depends on the
unsigned bytes: `SHA512SUMS` and the attestation are made after signing, and
`allmyram install` copies the running binary (checked 2026-12-17). `sign`
re-runs the `go version -m` check on the signed binary, so a signature that
broke Go's build information would fail before Apple sees it.

### Cutting a release, after this

1. Rehearse on `main` (`gh workflow run release.yml --ref main`), approve,
   download the zip in a browser, open Hoard from Applications, and check
   it runs its bundled `serve` and installs the command.
2. `just release vX.Y.Z`, as today.
3. Approve `sign`, then `notarize`, on the run's page or with `gh`.
4. Check the release as today, now also: `spctl -a -vv` on the unzipped
   app, `gh attestation verify` on the zip.

`docs/how-to/cut-a-release.md` says all this, including re-running only
the failed jobs when notarization was slow.

### Documentation

- `cut-a-release.md` as above.
- A how-to for installing Hoard: download, move to Applications, open,
  install the command-line tool from Settings, and remove an older
  `/usr/local/bin/allmyram` if Hoard says one shadows it.
- `set-up-the-laptop.md` offers Hoard's button as the way to install the
  CLI on a Mac, beside the tarball.
- The `link-cli` reference, with its JSON.
- `CHANGELOG.md`: the app is distributed; the darwin `allmyram` is signed;
  the Local Network allowance may need granting again once on Mac runners
  and the sink.
- The release design's non-goal on signing points here.

## Testing

- `just app-test` in CI, and the existing Go tests.
- `link-cli` in Go tests against temporary directories: a fresh install, an
  existing link replaced, a regular file refused and then replaced with
  `--replace`, a missing directory created, a broken link reported, a
  shadowing copy earlier on the PATH reported, `--check` changing nothing.
- Hoard's view model for the section, from recorded `link-cli --json`
  output for each of those states; the order of which `allmyram` Hoard
  runs (setting, bundled, search).
- The rehearsal itself is the test of the workflow: on a Mac other than the
  build's, the browser-downloaded zip opens with no warning, Hoard starts
  its bundled `serve` with no setting and shows the hoard, the button
  installs the command, and `allmyram version` in a new Terminal window
  prints the release's version.
- The signed CLI on the Mac runner and the Mac sink: `allmyram install`
  upgrade works, Touch ID commands (`renew-day-key`) work, and what happens
  to the Local Network allowance is written down.
- A rehearsal with `NOTARY_KEY` deliberately wrong fails in `sign` with
  Apple's error, and the keychain cleanup still runs.

## Left to the builder

- The runner label, after checking runner-images.
- Whether XCUITest runs on the CI runner.
- The version string of development and rehearsal builds.
- Script names and where the signing steps live (a script under
  `deploy/release/` is the obvious place, runnable by hand on a Mac with
  the identity for debugging).
- The `notarytool wait` bound.
- How `link-cli` learns a login shell's PATH (asking the owner's login
  shell is the obvious way; Gavin's is fish).
