---
search:
  exclude: true
---

# Mac app release acceptance: the first signed rehearsal

The release workflow ran twice by hand on 2026-12-19 UTC, both times on
main at bc7f8f1: once to sign and notarize, and once with a wrong
notary key ID. A run by hand publishes nothing. The result of the first
was then installed on the owner's laptop (macOS 27.3, arm64), as someone
who downloads Hoard would. The steps are in
[Cut a release](../development/how-to/cut-a-release.md).

## The rehearsal

[Run 50418064348](https://github.com/transpire-dev/allmyram/actions/runs/50418064348).
The owner approved `sign` and `notarize`.

- `build`, `build-app`, `sign` and `notarize` succeeded, and `publish`
  was skipped.
- On the downloaded `final` artifact, `spctl` said `accepted`, source
  `Notarized Developer ID`, and `stapler validate` passed.
- `codesign --verify` passed for the app, the `allmyram` inside it and the
  `allmyram` beside it. Those two `allmyram` files were identical, at
  `v0.1.3-0.20261218232430-bc7f8f1cf88a`.

## The wrong notary key ID

[Run 50421263442](https://github.com/transpire-dev/allmyram/actions/runs/50421263442),
with `bad_notary_key` ticked.

- `sign` failed at `Submit to Apple`: `HTTP status code: 401.
  Unauthenticated.`
- `Delete the keychain` and `Delete the keys` still ran, and succeeded.
- `notarize` and `publish` were skipped. The run holds only the unsigned
  artifacts: `app-unsigned`, `darwin-unsigned` and `linux`.

## Installing it

The owner downloaded the artifact with Safari, moved Hoard to Applications
and opened it.

- The installed app carried Safari's quarantine mark, and `spctl` accepted
  it as notarized. macOS gave no malware warning.
- Hoard ran its own `allmyram serve`.
- **Install Command-Line Tool**, then **Replace**, put a link to Hoard's
  `allmyram` at `~/.local/bin/allmyram`, where the v0.1.2 release had
  been. `allmyram link-cli --check` said `it already links to this
  binary`, and a new login shell ran it.
- Through that link, `allmyram hoard` got answers from two Mac runners, a
  Linux runner and the sink, and `just test-hoard` ran on the Linux
  runner and passed. That is the Go unit tests in a job's sandbox: no
  integration tests, and tests the sandbox cannot run skip themselves.
  The other Linux runner was asleep.

## After the rehearsal

`allmyram version` became `allmyram --version` after bc7f8f1. The release
workflow's version check changed with it, and has not run in GitHub
Actions since.

## Not checked yet

- `allmyram renew-day-key` with the signed `allmyram`: that it asks for
  Touch ID.
- Upgrading a Mac runner to the signed `allmyram`, and whether macOS asks
  for Local Network access again.
- The signed `allmyram` as a sink on a Mac.
