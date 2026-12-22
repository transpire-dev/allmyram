#!/usr/bin/env bash
# Copyright 2026 Gavin Carothers
# SPDX-License-Identifier: Apache-2.0
#
# Check a release run's inputs before a job uses them. The inputs are text
# typed at dispatch, so every job of the release workflow that reads them
# runs this first, with the inputs passed through the environment, never
# written into a script:
#
#   VERSION=vX.Y.Z COMMIT=<full SHA> GITHUB_SHA=<run's commit> deploy/release/check-inputs.sh
#
# VERSION must be vX.Y.Z with no leading zeros in the numbers, as Go
# requires of a semver tag. COMMIT must be a full 40-digit lowercase hex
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

version=${VERSION-}
commit=${COMMIT-}
sha=${GITHUB_SHA-}

num='(0|[1-9][0-9]*)'
[[ $version =~ ^v$num\.$num\.$num$ ]] || fail "version '$version' is not vX.Y.Z (numbers without leading zeros)"
[[ $commit =~ ^[0-9a-f]{40}$ ]] || fail "commit '$commit' is not a full 40-digit lowercase hex SHA"
[[ $commit == "$sha" ]] ||
  fail "this run checked out ${sha:-nothing}, but its commit input is $commit. If just release started it, main moved after its checks: run just release again. If you started it by hand, start it again with commit set to the full SHA you mean to build and your other inputs as before"
echo "inputs: version $version, commit $commit"
