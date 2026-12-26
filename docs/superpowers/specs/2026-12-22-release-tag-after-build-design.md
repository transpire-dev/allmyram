---
search:
  exclude: true
---

# Tag a release after its build is accepted

Date: 2026-12-22. Short design; approved in conversation by Gavin.

## Why

Today `just release vX.Y.Z` pushes the tag, and the tag push starts the
release workflow. A run that fails at build, sign or notarize leaves a public
tag with no release behind it, and a pushed tag is never moved or deleted, so
the version is used up. To avoid that, a rehearsal run comes first, which
costs two approvals of its own and checks files that are not the ones that
ship (Hoard is built as 0.0.0).

Gavin asked on 2026-12-18 for tagging to happen after we're happy with the
build, and on 2026-12-22 agreed to fold the rehearsal into the release.

## Goals

- No tag reaches a remote until the finished, notarized files have been
  looked at and accepted.
- A run that fails, or that Gavin cancels after looking, leaves no tag and no
  release; the same version can be tried again.
- The files checked by hand are the files that ship, with the real version.
- One path. No separate rehearsal mode.

## Non-goals

- Signing the tag. The workflow makes it, so GitHub's bot is the tagger.
- Reaching `origin` (Forgejo) from GitHub's runners; they can't.

## Approaches considered

1. **Tag first, as today, with a rehearsal before it.** Nothing to build.
   Keeps the burned-version failure and four approvals per release.
2. **Start the workflow by hand; the tag is made in the runner for the build
   and pushed by `publish` after notarize** (the 2026-12-18 sketch). Fixes
   the burned version. The first chance to try the signed app is after it is
   public, so a rehearsal is still wanted.
3. **As 2, with an approval before `publish`.** Chosen. Every release stops
   with its final files attached to the run; accepting them is the third
   approval. The rehearsal mode goes.

## Design

**Starting a release.** `just release vX.Y.Z` runs the checks it runs today
(version form, on main and clean, `github/main` is HEAD, the tag exists
nowhere, CI passed on HEAD, the pinned VM image is published), then starts
`release.yml` by hand on main with `version` as an input. It makes and pushes
no tag. It prints how to find the run.

**The workflow.** `workflow_dispatch` only; the tag-push trigger is removed,
so pushing a `v` tag starts nothing. `version` is a required input, checked
in the workflow too (form, and that the tag doesn't exist on GitHub), and the
run must be on main.

- `build` makes the tag locally in the runner before building, because Go
  stamps the binaries' version from the tag on the commit and that can't
  change after signing. The version check requires exactly `version`. The tag
  never leaves the runner.
- `build-app` builds Hoard with `version`.
- `sign` and `notarize` are as today, each behind the `release`
  environment's approval. The `final` artifact holds `Hoard-vX.Y.Z.zip` and
  the signed `allmyram`.
- `publish` waits for a third approval, in an environment of its own that
  holds no secrets (the signing and notary keys stay out of its reach). Once
  approved it checks that the tag still exists nowhere on GitHub, makes an
  annotated tag on the run's commit, pushes it, and publishes the release as
  today (draft first, then published as latest).

**Checking before accepting.** While the run waits at `publish`, download the
`final` artifact with a browser on another Mac and check it as the release
guide's rehearsal section says today. To reject, cancel the run.

**The tag on origin.** After the run publishes, `just release-tag vX.Y.Z`
fetches the tag from `github` and pushes it to `origin`. It is safe to run
again. `just release` prints it.

**The failure switch.** `bad_notary_key` stays, to test the notarize failure
path. A run with it set never reaches `publish`.

## What changes

- `.github/workflows/release.yml`
- `justfile`: `release`, new `release-tag`
- `docs/how-to/cut-a-release.md`: the rehearsal section becomes "check before
  you accept"; three approvals; the recovery section (a failed run no longer
  costs a version)
- `CHANGELOG.md` if it records release-process changes
- GitHub: a new environment for `publish` with Gavin as required reviewer,
  limited to main. Made by Gavin or with his go-ahead; it is a repository
  setting, outside the checkout.

## Left to the builder

- The new environment's name.
- Whether `publish` re-run after a failure needs care now that it pushes a
  tag (the tag may exist from the failed attempt, pointing at this run's
  commit: accept that case, refuse any other).
- Whether anything else reads the `push: tags` trigger or the rehearsal's
  0.0.0 (tests, docs, `release-notes`).

## How it is proved

The workflow can only be proved by running it. The first release cut with it
is that proof: it stops three times, and nothing is public until the third
approval. A run with `bad_notary_key` set shows the failure path leaves no
tag.
