# The enclave key from a signed binary

A spike for the [owner key in Hoard](../../docs/superpowers/specs/2026-12-21-hoard-owner-key-design.md),
run on 2026-12-21 on an Apple-silicon laptop at a desk, with no Touch ID
sensor in reach.

## What was run

```sh
swiftc -O -o enclave-signed spike/enclave-signed/main.swift &&
codesign --force --options runtime --timestamp=none \
  --sign "Developer ID Application: Transpire LLC (NKU75CHVY2)" enclave-signed &&
./enclave-signed silent &&
./enclave-signed
```

The binary had the hardened runtime (`flags=0x10000(runtime)`), the team
identifier, and no entitlements. It was not notarized.

## What happened

- **No entitlement is needed.** Both modes made a key, reloaded it from
  its handle and made a signature that verified.
- **`silent`** (no access control) printed `ok 64 handle 284 valid true`
  with no dialog.
- **The prompted mode** (`kSecAttrAccessibleWhenUnlockedThisDeviceOnly`
  with `[.privateKeyUsage, .userPresence]`) showed one dialog and, once
  answered, printed `ok 64 handle 427 valid true`. The dialog read:

  > **enclave-signed is trying to renew allmyram's day key, good until
  > 14:02 tomorrow.**
  >
  > Enter the password for the user "…" to continue with enclave-signed.
  >
  > [ Password ] [ OK ] [ Cancel ]

  So macOS puts the program's name and "is trying to" before
  `LAContext.localizedReason`, and a full stop after it: the reason is a
  verb phrase with no capital and no full stop. The password alone was
  enough.
- The reason was set on the `LAContext` the key was reloaded with
  (`init(dataRepresentation:authenticationContext:)`), not on the one it
  was made with.

The run above was of an earlier `main.swift` that checked the signature
against the reloaded key's public half and printed `valid true`. It now
checks against the key as made and exits 1 otherwise; the silent mode was
run again that way and printed `ok 64 handle 284`. The prompted mode was
not run again.

## Not checked

- What the dialog offers when Touch ID or an Apple Watch is available.
- A notarized app bundle, though nothing here depends on the bundle.
