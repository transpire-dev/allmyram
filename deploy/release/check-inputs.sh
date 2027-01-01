#!/usr/bin/env bash
# Copyright 2026 Gavin Carothers
# SPDX-License-Identifier: Apache-2.0
#
# Check a release run's inputs before a job uses them. The inputs are text
# typed at dispatch, so every job of the release workflow that reads them
# runs this first, with the inputs passed through the environment, never
# written into a script:
#
#   VERSION=vX.Y.Z COMMIT=<full SHA> GITHUB_SHA=<run's commit> GITHUB_REF=<run's ref> deploy/release/check-inputs.sh
#
# (GitHub Actions sets GITHUB_SHA and GITHUB_REF; GITHUB_REF only names
# the ref in the mismatch message.)
#
# VERSION accepts vX.Y.Z and vX.Y.Z-beta.N with N starting at 1.
# COMMIT must be a full 40-digit lowercase hex
# SHA and equal GITHUB_SHA: `just release` passes the commit it checked
# (on main, CI passed), and a run that checked out another commit, because
# main moved before GitHub took the dispatch, stops here before anything
# is built or signed. Each failure prints one ::error:: line and exits 1.
# scripts/test_release_check_inputs.py tests it (just test-scripts).
set -euo pipefail

fail() {
  echo "::error::$*"
  exit 1
}

# An input is never printed raw: a newline in it would start a line that
# the runner reads as a workflow command of its own. One with a control
# character is refused without being shown; any other is shown quoted by
# printf %q, which keeps it on one line.
shown() {
  printf '%q' "$1"
}

version=${VERSION-}
commit=${COMMIT-}
sha=${GITHUB_SHA-}
ref=${GITHUB_REF-}

for name in version commit; do
  [[ ${!name} != *[[:cntrl:]]* ]] || fail "$name holds a control character, so it is not shown"
done
num='(0|[1-9][0-9]*)'
[[ $version =~ ^v$num\.$num\.$num(-beta\.[1-9][0-9]*)?$ ]] || fail "version $(shown "$version") is not vX.Y.Z or vX.Y.Z-beta.N (N starts at 1, no leading zeros)"
[[ $commit =~ ^[0-9a-f]{40}$ ]] || fail "commit $(shown "$commit") is not a full 40-digit lowercase hex SHA"
[[ $sha =~ ^[0-9a-f]{40}$ ]] || fail "GITHUB_SHA is unset or not a full SHA; this check runs inside a GitHub Actions job"
# A run always builds the tip of the branch it was dispatched on, whatever
# its commit input says, so the input can only ever match that tip; for a
# release, main's.
[[ $commit == "$sha" ]] ||
  fail "this run checked out $sha, the tip of $(shown "${ref:-its ref}") when GitHub took the dispatch, but its commit input is $commit. The commit must be main's tip at the moment of dispatch, with the run started on main: run just release again, which checks it and passes it, or by hand, git fetch github and pass git rev-parse github/main"
echo "inputs: version $version, commit $commit"
if [[ -n ${GITHUB_OUTPUT:-} ]]; then
  if [[ $version == *-beta.* ]]; then
    printf 'prerelease=true\nlatest=false\n' >> "$GITHUB_OUTPUT"
  else
    printf 'prerelease=false\nlatest=true\n' >> "$GITHUB_OUTPUT"
  fi
fi
