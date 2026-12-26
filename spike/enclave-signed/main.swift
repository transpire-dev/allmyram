// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// A spike for docs/superpowers/specs/2026-12-21-hoard-owner-key-design.md:
// does a Secure Enclave signing key work from a binary signed with the
// Developer ID and the hardened runtime, with no entitlement, and what does
// macOS show when the key asks for the owner? README.md has the answers.
//
//   enclave-signed silent   a key with no access control: signs with no dialog
//   enclave-signed          a key that needs user presence: macOS asks first

import CryptoKit
import Foundation
import LocalAuthentication
import Security

let silent = CommandLine.arguments.dropFirst().first == "silent"
let reason = "renew allmyram's day key, good until 14:02 tomorrow"

do {
    let made: SecureEnclave.P256.Signing.PrivateKey
    if silent {
        made = try SecureEnclave.P256.Signing.PrivateKey()
    } else {
        var error: Unmanaged<CFError>?
        guard let access = SecAccessControlCreateWithFlags(
            nil, kSecAttrAccessibleWhenUnlockedThisDeviceOnly, [.privateKeyUsage, .userPresence], &error)
        else { throw error!.takeRetainedValue() }
        made = try SecureEnclave.P256.Signing.PrivateKey(accessControl: access)
    }
    // Reload from the handle, as Hoard will from its key file, with the
    // reason on the context the key is loaded with.
    let context = LAContext()
    context.localizedReason = reason
    let key = try SecureEnclave.P256.Signing.PrivateKey(
        dataRepresentation: made.dataRepresentation, authenticationContext: context)
    let signature = try key.signature(for: Data("x".utf8))
    // Checked against the key as made: the reloaded handle must be the same key.
    guard made.publicKey.isValidSignature(signature, for: Data("x".utf8)) else {
        print("failed: the reloaded key's signature does not verify under the key as made")
        exit(1)
    }
    print("ok", signature.rawRepresentation.count, "handle", made.dataRepresentation.count)
} catch {
    print("failed:", error)
    exit(1)
}
