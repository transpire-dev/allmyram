#!/usr/bin/env bash
# Copyright 2026 Gavin Carothers
# SPDX-License-Identifier: Apache-2.0
#
# Write Hoard.app from a built Hoard binary: the executable, the icon and
# an Info.plist. It does not sign. `just app` calls it for the development
# build and signs ad hoc; the release workflow calls it with the release
# identifier and version, adds the CLI under Contents/Helpers and signs.
# It refuses a binary that holds the UI tests' scratch root.
#
#   app/macos/bundle.sh --binary PATH --id ID --version X.Y.Z --out DIR/Hoard.app
#
# An existing OUT is replaced, so it must end in .app. Usage errors exit 2.
set -euo pipefail

usage() {
  cat >&2 <<'USAGE'
usage: app/macos/bundle.sh --binary PATH --id ID --version X.Y.Z --out DIR/Hoard.app
  --binary   the built Hoard executable
  --id       CFBundleIdentifier, such as org.allmyram.hoard
  --version  release version, optionally ending in -beta.N
  --out      the bundle to write, ending in .app; replaced if it exists
USAGE
}

binary="" id="" version="" out=""
while [[ $# -gt 0 ]]; do
  case $1 in
    -h|--help) usage; exit 0 ;;
    --binary|--id|--version|--out)
      [[ $# -ge 2 ]] || { echo "bundle.sh: $1 needs a value" >&2; usage; exit 2; }
      case $1 in
        --binary) binary=$2 ;;
        --id) id=$2 ;;
        --version) version=$2 ;;
        --out) out=$2 ;;
      esac
      shift 2 ;;
    *) echo "bundle.sh: unknown argument $1" >&2; usage; exit 2 ;;
  esac
done
if [[ -z $binary || -z $id || -z $version || -z $out ]]; then
  echo "bundle.sh: --binary, --id, --version and --out are all required" >&2
  usage
  exit 2
fi
# OUT is removed before it is written, so a mistyped one must not name a
# directory that holds anything else.
if [[ $out != *.app ]]; then
  echo "bundle.sh: --out must end in .app, as it is replaced: $out" >&2
  usage
  exit 2
fi
[[ -x $binary ]] || { echo "bundle.sh: no executable at $binary" >&2; exit 1; }

# The UI tests' scratch root (OwnerKeyPlace.forApp) is Debug only: a Hoard
# that ships must not be steerable into software keys by its environment.
# Both `just app` and the release workflow bundle through here, so this is
# where it is checked. The variables' names can be too short for `strings`
# to find in an optimised build; the Debug-only scratchRootMarker is long
# enough, and also starts HOARD_E2E_. Scanned into a file first: grep -q on
# a pipe can stop strings early.
scan=$(mktemp)
trap 'rm -f "$scan"' EXIT
strings "$binary" > "$scan" || { echo "bundle.sh: cannot scan $binary for HOARD_E2E_" >&2; exit 1; }
# grep answers 0 found, 1 not found, 2 for an error, which must not pass.
found=0
grep -q HOARD_E2E_ "$scan" || found=$?
case $found in
  0)
    echo "bundle.sh: $binary holds the UI tests' scratch root (HOARD_E2E_), which must be Debug only:" >&2
    grep HOARD_E2E_ "$scan" | head -5 >&2
    exit 1 ;;
  1) ;;
  *) echo "bundle.sh: cannot search the scan of $binary for HOARD_E2E_ (grep exit $found)" >&2; exit 1 ;;
esac

rm -rf "$out"
mkdir -p "$out/Contents/MacOS" "$out/Contents/Resources"
cp "$binary" "$out/Contents/MacOS/Hoard"
here=$(dirname "${BASH_SOURCE[0]}")
cp "$here/Icon/Hoard.icns" "$here/Icon/ram-LICENSE.txt" "$out/Contents/Resources/"
# The ram's notice names the Apache License 2.0, which is also allmyram's.
cp "$here/../../LICENSE" "$out/Contents/Resources/LICENSE.txt"
cat > "$out/Contents/Info.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>CFBundleIdentifier</key><string>$id</string>
    <key>CFBundleExecutable</key><string>Hoard</string>
    <key>CFBundleIconFile</key><string>Hoard</string>
    <key>CFBundleName</key><string>Hoard</string>
    <key>CFBundlePackageType</key><string>APPL</string>
    <key>CFBundleInfoDictionaryVersion</key><string>6.0</string>
    <key>CFBundleShortVersionString</key><string>${version%-beta.*}</string>
    <key>CFBundleVersion</key><string>${version%-beta.*}</string>
    <key>AllmyramVersion</key><string>$version</string>
    <key>LSMinimumSystemVersion</key><string>15.0</string>
    <key>LSUIElement</key><true/>
</dict>
</plist>
PLIST
plutil -lint "$out/Contents/Info.plist" >/dev/null
