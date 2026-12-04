#!/usr/bin/env bash
# Copyright 2026 Gavin Carothers
# SPDX-License-Identifier: Apache-2.0
#
# Package a release's binaries into the tarballs a GitHub Release carries,
# with a SHA512SUMS beside them. The release workflow runs it after
# `just build-linux` and `just build-darwin`; run it by hand the same way to
# check the packaging:
#
#   deploy/release/package.sh v0.1.0 dist/release
#
# It writes into OUTDIR:
#
#   allmyram-VERSION-linux-amd64.tar.gz   allmyram, allmyram-warden
#   allmyram-VERSION-darwin-arm64.tar.gz  allmyram
#   SHA512SUMS                            shasum -a 512 of both tarballs
#
# Each tarball holds one directory named after it without .tar.gz, so
# unpacking never scatters files, and tar keeps the binaries' modes. It
# prints the three paths. Run it from the checkout's top directory.
set -euo pipefail

usage() {
  echo "usage: deploy/release/package.sh VERSION OUTDIR" >&2
  echo "  packages dist/linux-amd64/{allmyram,allmyram-warden} and dist/darwin-arm64/allmyram" >&2
}

if [[ $# -ne 2 ]]; then
  usage
  exit 2
fi
version=$1
outdir=$2

for f in dist/linux-amd64/allmyram dist/linux-amd64/allmyram-warden dist/darwin-arm64/allmyram; do
  [[ -f $f ]] || { echo "package.sh: missing $f; run just build-linux and just build-darwin" >&2; exit 1; }
done

mkdir -p "$outdir"
stage=$(mktemp -d "${TMPDIR:-/tmp}/amr-package.XXXXXX")
trap 'rm -rf "$stage"' EXIT

# pack NAME FILE... puts the files in NAME/ and tars that into OUTDIR/NAME.tar.gz.
pack() {
  local name=$1
  shift
  mkdir "$stage/$name"
  cp -p "$@" "$stage/$name/"
  # COPYFILE_DISABLE keeps macOS's tar from adding ._ metadata files when run on a Mac.
  COPYFILE_DISABLE=1 tar -czf "$outdir/$name.tar.gz" -C "$stage" "$name"
}

linux=allmyram-$version-linux-amd64
darwin=allmyram-$version-darwin-arm64
pack "$linux" dist/linux-amd64/allmyram dist/linux-amd64/allmyram-warden
pack "$darwin" dist/darwin-arm64/allmyram

(cd "$outdir" && shasum -a 512 "$linux.tar.gz" "$darwin.tar.gz" > SHA512SUMS)

echo "$outdir/$linux.tar.gz"
echo "$outdir/$darwin.tar.gz"
echo "$outdir/SHA512SUMS"
