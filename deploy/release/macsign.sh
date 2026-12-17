#!/usr/bin/env bash
# Copyright 2026 Gavin Carothers
# SPDX-License-Identifier: Apache-2.0
#
# Sign, notarize and staple the Mac app (Hoard.app) and the allmyram CLI
# inside it. The release workflow calls it on a macOS runner; run it by hand
# on a Mac to debug. See --help for every subcommand.
#
# The steps, in order:
#
#   keychain-import  put the Developer ID .p12 in a throwaway keychain (CI)
#   sign             sign the CLI, bundle it into the app, sign the app
#   submit           zip the app, send it to Apple, print the submission ID
#   finish           wait for Apple, staple the ticket, zip the finished app
#   keychain-delete  remove the throwaway keychain (CI, always)
#
# Secrets are never echoed. Passwords are read from environment variables
# named on the command line, never taken as arguments.
set -euo pipefail

usage() {
  cat <<'EOF'
usage: deploy/release/macsign.sh SUBCOMMAND [OPTIONS]

  keychain-import --p12 FILE --password-env VAR --keychain PATH
      Create a keychain at PATH with a random password, import the .p12
      (its password is in the environment variable VAR), let codesign use
      the key without a prompt, and put the keychain first in the user
      keychain search list, keeping the existing entries. Prints the
      identity line.

  keychain-delete --keychain PATH
      Delete the keychain and take it out of the user search list. Succeeds
      if it is already gone.

  sign --identity ID [--keychain PATH] --cli FILE --app Hoard.app
      Sign the CLI (identifier org.allmyram.allmyram), copy it to
      Hoard.app/Contents/Helpers/allmyram, sign the app, verify both with
      codesign --verify --strict, and check go version -m still reads the
      CLI. ID is the identity's name, e.g.
      "Developer ID Application: Example LLC (ABCDE12345)".

  submit --app Hoard.app AUTH
      Zip the app with ditto and send it to Apple without waiting. Prints
      only the submission ID on stdout.

  finish --id ID --app Hoard.app --zip OUT.zip AUTH [--timeout DURATION]
      Wait for Apple (default timeout 45m, notarytool's duration syntax:
      30s, 10m, 1h). Anything but Accepted prints notarytool's log and
      exits 1. Otherwise staples the app, requires spctl to say Notarized
      Developer ID, and zips the app to OUT.zip with ditto.

  AUTH is either --keychain-profile NAME
  or --key P8FILE --key-id ID --issuer ID
EOF
}

die() {
  echo "macsign.sh: $*" >&2
  exit 1
}

# need_args SUBCOMMAND VAR... fails naming the first option that was not given.
need_args() {
  local sub=$1 v
  shift
  for v in "$@"; do
    [[ -n ${!v:-} ]] || die "$sub: missing --${v//_/-}; see macsign.sh --help"
  done
}

# abs_path PATH prints PATH made absolute with symlinks in its directory
# resolved, the form security prints in the search list. The file itself
# need not exist.
abs_path() {
  local dir
  dir=$(cd "$(dirname "$1")" 2>/dev/null && pwd -P) || die "directory of $1 does not exist"
  echo "$dir/$(basename "$1")"
}

# list_keychains prints the user search list, one path per line.
list_keychains() {
  security list-keychains -d user | sed -e 's/^[[:space:]]*"//' -e 's/"[[:space:]]*$//'
}

# set_keychains PATH... replaces the user search list.
set_keychains() {
  security list-keychains -d user -s "$@"
}

# Authentication for notarytool, filled by parse_auth: either a keychain
# profile or an App Store Connect API key.
auth=()
parse_auth_opt() { # returns 0 and sets shift_n when $1 is an AUTH option
  case $1 in
    --keychain-profile) profile=${2:?"--keychain-profile needs a value"}; shift_n=2 ;;
    --key) key=${2:?"--key needs a value"}; shift_n=2 ;;
    --key-id) key_id=${2:?"--key-id needs a value"}; shift_n=2 ;;
    --issuer) issuer=${2:?"--issuer needs a value"}; shift_n=2 ;;
    *) return 1 ;;
  esac
}

build_auth() { # SUBCOMMAND
  if [[ -n ${profile:-} ]]; then
    [[ -z ${key:-}${key_id:-}${issuer:-} ]] || die "$1: use either --keychain-profile or --key/--key-id/--issuer, not both"
    auth=(--keychain-profile "$profile")
  else
    [[ -n ${key:-}${key_id:-}${issuer:-} ]] || die "$1: give --keychain-profile NAME, or --key, --key-id and --issuer"
    need_args "$1" key key_id issuer
    [[ -f $key ]] || die "$1: $key does not exist"
    auth=(--key "$key" --key-id "$key_id" --issuer "$issuer")
  fi
}

# json_field NAME reads a top-level string field from JSON on stdin.
json_field() {
  plutil -extract "$1" raw -o - -
}

cmd_keychain_import() {
  local p12= password_env= keychain=
  while [[ $# -gt 0 ]]; do
    case $1 in
      --p12) p12=${2:?"--p12 needs a value"}; shift 2 ;;
      --password-env) password_env=${2:?"--password-env needs a value"}; shift 2 ;;
      --keychain) keychain=${2:?"--keychain needs a value"}; shift 2 ;;
      *) die "keychain-import: unknown option $1" ;;
    esac
  done
  need_args keychain-import p12 password_env keychain
  [[ -f $p12 ]] || die "keychain-import: $p12 does not exist"
  [[ -n ${!password_env:-} ]] || die "keychain-import: environment variable $password_env is empty or unset"
  keychain=$(abs_path "$keychain")
  [[ ! -e $keychain ]] || die "keychain-import: $keychain already exists; run keychain-delete first"

  # security takes both passwords as command-line arguments (-p, -P, -k), so
  # ps shows them for the moments each runs. The keychain password is random
  # and dies with the keychain; the .p12 password is exposed only on a
  # runner nobody else uses. security offers no other way in.
  local kc_pass
  kc_pass=$(openssl rand -hex 24)

  # A failure after the keychain exists must not leave it behind.
  if ! (
    set +x
    security create-keychain -p "$kc_pass" "$keychain"
    # No auto-lock: signing may start long after import.
    security set-keychain-settings "$keychain"
    security unlock-keychain -p "$kc_pass" "$keychain"
    security import "$p12" -k "$keychain" -P "${!password_env}" -T /usr/bin/codesign -T /usr/bin/security
    # Without this, codesign stops on a GUI prompt asking to use the key.
    security set-key-partition-list -S apple-tool:,apple:,codesign: -s -k "$kc_pass" "$keychain" >/dev/null
  ); then
    security delete-keychain "$keychain" 2>/dev/null || true
    die "keychain-import: could not import $p12 (is the password in \$$password_env right, and is the file a .p12?)"
  fi

  local identities
  identities=$(security find-identity -v -p codesigning "$keychain" | grep -E '^[[:space:]]*[0-9]+\)' || true)
  if [[ -z $identities ]]; then
    security delete-keychain "$keychain" 2>/dev/null || true
    die "keychain-import: $p12 holds no valid code signing identity (a certificate with its private key, chaining to a trusted root)"
  fi

  # Put the new keychain first and keep every existing entry.
  local existing=() line
  while IFS= read -r line; do
    [[ -n $line ]] && existing+=("$line")
  done < <(list_keychains)
  set_keychains "$keychain" "${existing[@]}"

  echo "$identities"
}

cmd_keychain_delete() {
  local keychain=
  while [[ $# -gt 0 ]]; do
    case $1 in
      --keychain) keychain=${2:?"--keychain needs a value"}; shift 2 ;;
      *) die "keychain-delete: unknown option $1" ;;
    esac
  done
  need_args keychain-delete keychain
  keychain=$(abs_path "$keychain")

  # Take it out of the search list first, keeping the others in order.
  local keep=() line found=0
  while IFS= read -r line; do
    [[ -n $line ]] || continue
    if [[ $line == "$keychain" ]]; then
      found=1
    else
      keep+=("$line")
    fi
  done < <(list_keychains)
  if ((found)); then
    set_keychains "${keep[@]}"
  fi
  if [[ -e $keychain ]]; then
    security delete-keychain "$keychain"
  fi
}

cmd_sign() {
  local identity= keychain= cli= app=
  while [[ $# -gt 0 ]]; do
    case $1 in
      --identity) identity=${2:?"--identity needs a value"}; shift 2 ;;
      --keychain) keychain=${2:?"--keychain needs a value"}; shift 2 ;;
      --cli) cli=${2:?"--cli needs a value"}; shift 2 ;;
      --app) app=${2:?"--app needs a value"}; shift 2 ;;
      *) die "sign: unknown option $1" ;;
    esac
  done
  need_args sign identity cli app
  [[ -f $cli ]] || die "sign: CLI $cli does not exist; run just build-darwin"
  [[ -d $app ]] || die "sign: app $app does not exist; build the app bundle first"
  local kc=()
  [[ -z $keychain ]] || kc=(--keychain "$keychain")

  # Hardened runtime and a secure timestamp are what notarization requires.
  # No --deep: each piece is signed on its own, inside out. No entitlements.
  codesign --force --options runtime --timestamp --sign "$identity" ${kc[@]+"${kc[@]}"} \
    -i org.allmyram.allmyram "$cli"

  mkdir -p "$app/Contents/Helpers"
  cp -p "$cli" "$app/Contents/Helpers/allmyram"

  codesign --force --options runtime --timestamp --sign "$identity" ${kc[@]+"${kc[@]}"} "$app"

  codesign --verify --strict --verbose=2 "$cli"
  codesign --verify --strict --verbose=2 "$app"
  codesign --verify --strict --verbose=2 "$app/Contents/Helpers/allmyram"
  cmp "$cli" "$app/Contents/Helpers/allmyram" || die "sign: the bundled CLI differs from $cli"

  # Signing must not damage the build info Go embeds (the CLI reads it for
  # its version).
  go version -m "$cli" >/dev/null || die "sign: go version -m cannot read $cli after signing"
  echo "signed $cli and $app"
}

cmd_submit() {
  local app= profile= key= key_id= issuer= shift_n
  while [[ $# -gt 0 ]]; do
    case $1 in
      --app) app=${2:?"--app needs a value"}; shift 2 ;;
      *) parse_auth_opt "$@" || die "submit: unknown option $1"; shift "$shift_n" ;;
    esac
  done
  need_args submit app
  [[ -d $app ]] || die "submit: app $app does not exist"
  build_auth submit

  # Global, not local: the EXIT trap runs after this function has returned.
  tmp=$(mktemp -d "${TMPDIR:-/tmp}/amr-submit.XXXXXX")
  trap 'rm -rf "$tmp"' EXIT
  ditto -c -k --keepParent "$app" "$tmp/app.zip"

  local out
  out=$(xcrun notarytool submit "$tmp/app.zip" "${auth[@]}" --no-wait --output-format json) \
    || die "submit: notarytool submit failed (with --keychain-profile on a Mac, is the screen unlocked?)"
  local id
  id=$(json_field id <<<"$out") || die "submit: no submission id in notarytool output"
  echo "$id"
}

cmd_finish() {
  local id= app= zip= timeout=45m profile= key= key_id= issuer= shift_n
  while [[ $# -gt 0 ]]; do
    case $1 in
      --id) id=${2:?"--id needs a value"}; shift 2 ;;
      --app) app=${2:?"--app needs a value"}; shift 2 ;;
      --zip) zip=${2:?"--zip needs a value"}; shift 2 ;;
      --timeout) timeout=${2:?"--timeout needs a value"}; shift 2 ;;
      *) parse_auth_opt "$@" || die "finish: unknown option $1"; shift "$shift_n" ;;
    esac
  done
  need_args finish id app zip
  [[ -d $app ]] || die "finish: app $app does not exist"
  build_auth finish

  # wait exits non-zero when Apple rejects the submission or the timeout
  # passes; the status below says which.
  local out status
  out=$(xcrun notarytool wait "$id" "${auth[@]}" --timeout "$timeout" --output-format json) || true
  status=$(json_field status <<<"$out" 2>/dev/null) || status=unknown
  if [[ $status != Accepted ]]; then
    echo "macsign.sh: finish: submission $id status is $status, not Accepted; notarytool log follows" >&2
    xcrun notarytool log "$id" "${auth[@]}" >&2 || true
    exit 1
  fi

  xcrun stapler staple "$app"
  local assessment
  assessment=$(spctl -a -vv "$app" 2>&1) || die "finish: spctl rejected $app: $assessment"
  grep -q 'Notarized Developer ID' <<<"$assessment" || die "finish: spctl does not say Notarized Developer ID: $assessment"
  echo "$assessment" >&2

  rm -f "$zip"
  ditto -c -k --keepParent "$app" "$zip"
  echo "$zip"
}

if [[ $# -eq 0 ]]; then
  usage >&2
  exit 2
fi
sub=$1
shift
case $sub in
  -h | --help | help) usage ;;
  keychain-import) cmd_keychain_import "$@" ;;
  keychain-delete) cmd_keychain_delete "$@" ;;
  sign) cmd_sign "$@" ;;
  submit) cmd_submit "$@" ;;
  finish) cmd_finish "$@" ;;
  *) echo "macsign.sh: unknown subcommand $sub" >&2; usage >&2; exit 2 ;;
esac
