// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import HoardFixtures
import HoardKit
import Testing

/// The previews' fixed owner keys load from the store's own file format.
@Suite struct OwnerKeyFixturesTests {
    func fingerprint(_ key: (any OwnerKeySigner)?) -> String? {
        key.map { SSHWire.fingerprint($0.publicKeyX963) }
    }

    @Test func theFixedKeysLoadWithTheirPolicies() {
        let store = Fixtures.ownerKeyStore(owner: true, candidate: false)
        #expect(fingerprint(store.owner) == Fixtures.ownerKeyFingerprint)
        #expect(store.owner?.prompts == true)
        #expect(fingerprint(store.candidate) == Fixtures.candidateKeyFingerprint)
        #expect(store.candidate?.prompts == false)
        #expect(Fixtures.ownerKeyFingerprint != Fixtures.candidateKeyFingerprint)
    }

    @Test func anEmptyStoreHoldsNothing() {
        let store = Fixtures.ownerKeyStore()
        #expect(store.owner == nil)
        #expect(!store.ownerFileExists)
        #expect(store.candidate == nil)
    }
}
