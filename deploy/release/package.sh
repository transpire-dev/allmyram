#!/usr/bin/env bash
# Copyright 2026 Gavin Carothers
# SPDX-License-Identifier: Apache-2.0
#
# Package a release's files as a GitHub Release carries them, with a
# SHA512SUMS beside them. The release workflow's publish job runs it after
# putting the linux binaries in dist/linux-amd64/ and the signed darwin
# allmyram in dist/darwin-arm64/, and passes the notarized Hoard zip with
# --hoard. Run it by hand the same way to check the packaging, after
# `just build-linux` and `just build-darwin`:
#
#   deploy/release/package.sh v0.1.0 dist/release [--hoard Hoard.zip]
#
# It writes into OUTDIR:
#
#   allmyram-VERSION-linux-amd64.tar.gz   allmyram, allmyram-warden
#   allmyram-VERSION-darwin-arm64.tar.gz  allmyram
#   Hoard-VERSION.zip                     the --hoard zip, copied as is (only with --hoard)
#   SHA512SUMS                            shasum -a 512 of every file above
#
# Each tarball holds one directory named after it without .tar.gz, so
# unpacking never scatters files, and tar keeps the binaries' modes. The
# Hoard zip is copied byte for byte, whatever its name, so the release
# names it by VERSION. It prints the paths it wrote. Run it from the
# checkout's top directory.
set -euo pipefail

usage() {
  echo "usage: deploy/release/package.sh VERSION OUTDIR [--hoard ZIP]" >&2
  echo "  packages dist/linux-amd64/{allmyram,allmyram-warden} and dist/darwin-arm64/allmyram," >&2
  echo "  and adds ZIP as Hoard-VERSION.zip" >&2
}

if [[ $# -ne 2 && $# -ne 4 ]]; then
  usage
  exit 2
fi
version=$1
outdir=$2
hoard=""
if [[ $# -eq 4 ]]; then
  if [[ $3 != --hoard ]]; then
    usage
    exit 2
  fi
  hoard=$4
  [[ -f $hoard ]] || { echo "package.sh: missing $hoard" >&2; exit 1; }
fi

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
files=("$linux.tar.gz" "$darwin.tar.gz")
if [[ -n $hoard ]]; then
  # Packaging again from a zip already in OUTDIR keeps it as it is.
  [[ $hoard -ef $outdir/Hoard-$version.zip ]] || cp "$hoard" "$outdir/Hoard-$version.zip"
  files+=("Hoard-$version.zip")
fi

(cd "$outdir" && shasum -a 512 "${files[@]}" > SHA512SUMS)

for f in "${files[@]}" SHA512SUMS; do
  echo "$outdir/$f"
done
