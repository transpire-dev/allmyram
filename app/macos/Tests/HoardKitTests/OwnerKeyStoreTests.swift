// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import CoreGraphics
import CryptoKit
import Foundation
import Security
import Testing
@testable import HoardKit

/// The owner key's files, with software keys and a temporary directory.
@Suite struct OwnerKeyStoreTests {
    final class Dir {
        let url = FileManager.default.temporaryDirectory.appendingPathComponent("hoard-ownerkey-\(UUID().uuidString)")
        var owner: URL { url.appendingPathComponent("owner-key") }
        var candidate: URL { url.appendingPathComponent("owner-key.new") }
        deinit { try? FileManager.default.removeItem(at: url) }
    }

    func store(_ dir: Dir) -> OwnerKeyStore {
        OwnerKeyStore(directory: dir.url, maker: SoftwareKeyMaker())
    }

    func mode(_ url: URL) throws -> Int {
        let attrs = try FileManager.default.attributesOfItem(atPath: url.path)
        return (attrs[.posixPermissions] as! NSNumber).intValue
    }

    @Test func makeOwnerWritesPrivateFile() throws {
        let dir = Dir()
        let key = try store(dir).makeOwner(prompts: true)
        #expect(try mode(dir.owner) == 0o600)
        #expect(try mode(dir.url) == 0o700)
        let json = try #require(JSONSerialization.jsonObject(with: Data(contentsOf: dir.owner)) as? [String: Any])
        #expect(json["prompts"] as? Bool == true)
        #expect(json["handle"] is String)
        #expect(key.prompts)
    }

    @Test func makeOwnerReusesWorkingKey() throws {
        let dir = Dir()
        let s = store(dir)
        let first = try s.makeOwner(prompts: true)
        let again = try s.makeOwner(prompts: true)
        #expect(again.publicKeyX963 == first.publicKeyX963)
        // The other policy still reuses the key, which keeps the policy it was made with.
        let other = try s.makeOwner(prompts: false)
        #expect(other.publicKeyX963 == first.publicKeyX963)
        #expect(other.prompts)
        #expect(s.owner?.publicKeyX963 == first.publicKeyX963)
        #expect(s.owner?.prompts == true)
    }

    @Test func reloadedKeyKeepsStoredPolicy() throws {
        let dir = Dir()
        _ = try store(dir).makeOwner(prompts: false)
        #expect(store(dir).owner?.prompts == false)
    }

    /// Stands in for the Secure Enclave while the Mac is locked: it makes
    /// software keys, and refuses to load any.
    struct RefusingToLoad: OwnerKeyMaker {
        static let locked = NSError(domain: NSOSStatusErrorDomain, code: Int(errSecInteractionNotAllowed))
        func make(prompts: Bool) throws -> (handle: Data, key: any OwnerKeySigner) {
            try SoftwareKeyMaker().make(prompts: prompts)
        }
        func load(handle: Data, prompts: Bool) throws -> any OwnerKeySigner { throw Self.locked }
    }

    /// A handle that doesn't load may be the key the laptop trusts, out of
    /// reach for now: nothing overwrites or deletes it, and listing the
    /// keys fails rather than leave it out.
    @Test func aHandleThatWontLoadIsLeftAlone() throws {
        let dir = Dir()
        _ = try store(dir).makeOwner(prompts: true)
        _ = try store(dir).makeCandidate(prompts: true)
        let owner = try Data(contentsOf: dir.owner)
        let candidate = try Data(contentsOf: dir.candidate)
        let locked = OwnerKeyStore(directory: dir.url, maker: RefusingToLoad())

        #expect(locked.owner == nil)
        #expect(locked.candidate == nil)
        #expect((locked.keyFileError as? NSError) == RefusingToLoad.locked)
        #expect(throws: NSError.self) { try locked.keys }
        #expect(throws: NSError.self) { try locked.makeOwner(prompts: true) }
        #expect(throws: NSError.self) { try locked.candidateForReplacement(prompts: true) }
        locked.settleLeftover(ownerFingerprint: nil)
        locked.settleLeftover(ownerFingerprint: "SHA256:another")
        #expect(try Data(contentsOf: dir.owner) == owner)
        #expect(try Data(contentsOf: dir.candidate) == candidate)
        #expect(try store(dir).keys.count == 2)
    }

    @Test func aHandleTheMakerCanNotReadIsLeftAlone() throws {
        let dir = Dir()
        let s = store(dir)
        try FileManager.default.createDirectory(at: dir.url, withIntermediateDirectories: true)
        let file = Data(#"{"prompts": true, "handle": "AAEC"}"#.utf8)
        try file.write(to: dir.owner)
        #expect(s.owner == nil)
        #expect(s.keyFileError != nil)
        #expect(throws: (any Error).self) { try s.makeOwner(prompts: true) }
        #expect(try Data(contentsOf: dir.owner) == file)
    }

    @Test func unparseableFileCountsAsLost() throws {
        let dir = Dir()
        let s = store(dir)
        try FileManager.default.createDirectory(at: dir.url, withIntermediateDirectories: true)
        try Data("not json".utf8).write(to: dir.owner)
        #expect(s.owner == nil)
        #expect(s.keyFileError == nil)
        #expect(try s.keys.isEmpty)
        let made = try s.makeOwner(prompts: true)
        #expect(s.owner?.publicKeyX963 == made.publicKeyX963)
    }

    @Test func noFileMeansNoOwner() throws {
        let s = store(Dir())
        #expect(s.owner == nil)
        #expect(s.keyFileError == nil)
        #expect(s.candidate == nil)
        #expect(try s.keys.isEmpty)
    }

    @Test func candidateBesideOwner() throws {
        let dir = Dir()
        let s = store(dir)
        let old = try s.makeOwner(prompts: true)
        let new = try s.makeCandidate(prompts: true)
        #expect(try mode(dir.candidate) == 0o600)
        #expect(try s.keys.map(\.publicKeyX963) == [old.publicKeyX963, new.publicKeyX963])

        let replaced = try s.makeCandidate(prompts: false)
        #expect(s.candidate?.publicKeyX963 == replaced.publicKeyX963)
        #expect(replaced.publicKeyX963 != new.publicKeyX963)

        try s.discardCandidate()
        #expect(s.candidate == nil)
        #expect(!FileManager.default.fileExists(atPath: dir.candidate.path))
        #expect(try s.keys.map(\.publicKeyX963) == [old.publicKeyX963])

        let again = try s.makeCandidate(prompts: true)
        try s.promoteCandidate()
        #expect(try s.keys.map(\.publicKeyX963) == [again.publicKeyX963])
        #expect(s.owner?.publicKeyX963 == again.publicKeyX963)
        #expect(!FileManager.default.fileExists(atPath: dir.candidate.path))
    }

    @Test func promoteWithoutCandidateFails() throws {
        let s = store(Dir())
        #expect(throws: (any Error).self) { try s.promoteCandidate() }
    }

    @Test func discardWithoutCandidateIsFine() throws {
        try store(Dir()).discardCandidate()
    }

    @Test func settleLeftoverPromotes() throws {
        let dir = Dir()
        let s = store(dir)
        _ = try s.makeOwner(prompts: true)
        let new = try s.makeCandidate(prompts: true)
        s.settleLeftover(ownerFingerprint: SSHWire.fingerprint(new.publicKeyX963))
        #expect(s.owner?.publicKeyX963 == new.publicKeyX963)
        #expect(s.candidate == nil)
    }

    @Test func settleLeftoverDeletes() throws {
        let dir = Dir()
        let s = store(dir)
        let old = try s.makeOwner(prompts: true)
        _ = try s.makeCandidate(prompts: true)
        s.settleLeftover(ownerFingerprint: SSHWire.fingerprint(old.publicKeyX963))
        #expect(s.owner?.publicKeyX963 == old.publicKeyX963)
        #expect(s.candidate == nil)
        #expect(!FileManager.default.fileExists(atPath: dir.candidate.path))

        _ = try s.makeCandidate(prompts: true)
        s.settleLeftover(ownerFingerprint: nil)
        #expect(s.candidate == nil)
        #expect(s.owner?.publicKeyX963 == old.publicKeyX963)
    }

    @Test func settleLeftoverKeepsTrustedCandidateWhenPromotionFails() throws {
        let dir = Dir()
        let s = store(dir)
        let new = try s.makeCandidate(prompts: true)
        try FileManager.default.createDirectory(at: dir.owner, withIntermediateDirectories: false)
        try Data("x".utf8).write(to: dir.owner.appendingPathComponent("blocker"))
        s.settleLeftover(ownerFingerprint: SSHWire.fingerprint(new.publicKeyX963))
        #expect(FileManager.default.fileExists(atPath: dir.candidate.path))
        #expect(s.candidate?.publicKeyX963 == new.publicKeyX963)
        // The directory in owner-key's place can't be read as a key file.
        #expect(throws: (any Error).self) { try s.keys }
        try FileManager.default.removeItem(at: dir.owner)
        #expect(try s.keys.map(\.publicKeyX963) == [new.publicKeyX963])
    }

    /// Makes `url` unreadable; restores its mode when the returned closure runs.
    func lock(_ url: URL) throws -> () -> Void {
        try FileManager.default.setAttributes([.posixPermissions: 0], ofItemAtPath: url.path)
        return { try? FileManager.default.setAttributes([.posixPermissions: 0o600], ofItemAtPath: url.path) }
    }

    @Test func makeOwnerLeavesAnUnreadableFileAlone() throws {
        let dir = Dir()
        let s = store(dir)
        _ = try s.makeOwner(prompts: true)
        let before = try Data(contentsOf: dir.owner)
        let unlock = try lock(dir.owner)
        defer { unlock() }
        #expect(s.owner == nil)
        #expect(s.keyFileError != nil)
        #expect(throws: (any Error).self) { try s.makeOwner(prompts: true) }
        unlock()
        #expect(try Data(contentsOf: dir.owner) == before)
    }

    @Test func makeOwnerLeavesKeyAloneWhenItsDirectoryCannotBeSearched() throws {
        let dir = Dir()
        let s = store(dir)
        _ = try s.makeOwner(prompts: true)
        let before = try Data(contentsOf: dir.owner)
        try FileManager.default.setAttributes([.posixPermissions: 0], ofItemAtPath: dir.url.path)
        let unlock = { try? FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: dir.url.path) }
        defer { unlock() }
        #expect(s.owner == nil)
        #expect(s.keyFileError != nil)
        #expect(throws: (any Error).self) { try s.makeOwner(prompts: true) }
        s.settleLeftover(ownerFingerprint: nil)
        unlock()
        #expect(try Data(contentsOf: dir.owner) == before)
    }

    @Test func settleLeftoverKeepsAnUnreadableCandidate() throws {
        let dir = Dir()
        let s = store(dir)
        let new = try s.makeCandidate(prompts: true)
        let before = try Data(contentsOf: dir.candidate)
        let unlock = try lock(dir.candidate)
        defer { unlock() }
        s.settleLeftover(ownerFingerprint: SSHWire.fingerprint(new.publicKeyX963))
        s.settleLeftover(ownerFingerprint: nil)
        unlock()
        #expect(try Data(contentsOf: dir.candidate) == before)
    }

    @Test func candidateForReplacementReusesOneThatLoads() throws {
        let dir = Dir()
        let s = store(dir)
        let made = try s.candidateForReplacement(prompts: true)
        #expect(try s.candidateForReplacement(prompts: false).publicKeyX963 == made.publicKeyX963)
        #expect(s.candidate?.prompts == true)
    }

    @Test func candidateForReplacementReplacesOneThatDoesNotLoad() throws {
        let dir = Dir()
        let s = store(dir)
        try FileManager.default.createDirectory(at: dir.url, withIntermediateDirectories: true)
        try Data("not a key".utf8).write(to: dir.candidate)
        let made = try s.candidateForReplacement(prompts: false)
        #expect(s.candidate?.publicKeyX963 == made.publicKeyX963)
    }

    @Test func candidateForReplacementLeavesAnUnreadableFileAlone() throws {
        let dir = Dir()
        let s = store(dir)
        _ = try s.makeCandidate(prompts: true)
        let before = try Data(contentsOf: dir.candidate)
        let unlock = try lock(dir.candidate)
        defer { unlock() }
        #expect(throws: (any Error).self) { try s.candidateForReplacement(prompts: true) }
        unlock()
        #expect(try Data(contentsOf: dir.candidate) == before)
    }

    @Test func softwareKeySignsVerifiably() throws {
        let key = SoftwareOwnerKey(prompts: false)
        let sig = try key.signature(for: Data("hello".utf8), reason: "test")
        #expect(sig.count == 64)
        let pub = try P256.Signing.PublicKey(x963Representation: key.publicKeyX963)
        #expect(pub.isValidSignature(try P256.Signing.ECDSASignature(rawRepresentation: sig), for: Data("hello".utf8)))
    }

    /// Only with prompts: false, which raises no system dialog.
    @Test(.enabled(if: SecureEnclave.isAvailable))
    func enclaveRoundTrip() throws {
        let made: (handle: Data, key: any OwnerKeySigner)
        do {
            made = try EnclaveKeyMaker().make(prompts: false)
        } catch let error as NSError where error.domain == NSOSStatusErrorDomain
            && error.code == Int(errSecInteractionNotAllowed) && Self.screenIsLocked {
            // The owner key is kSecAttrAccessibleWhenUnlockedThisDeviceOnly:
            // the Secure Enclave makes and uses it only while the Mac is
            // unlocked, so a run with the screen locked can't test it.
            try Test.cancel("The screen is locked, and the Secure Enclave makes no owner key until it is unlocked: \(error)")
        }
        let loaded = try EnclaveKeyMaker().load(handle: made.handle, prompts: false)
        #expect(loaded.publicKeyX963 == made.key.publicKeyX963)
        let message = Data("enclave".utf8)
        let sig = try loaded.signature(for: message, reason: "test")
        let pub = try P256.Signing.PublicKey(x963Representation: loaded.publicKeyX963)
        #expect(pub.isValidSignature(try P256.Signing.ECDSASignature(rawRepresentation: sig), for: message))
    }

    /// Whether this login session's screen is locked, as loginwindow says.
    static var screenIsLocked: Bool {
        let session = CGSessionCopyCurrentDictionary() as? [String: Any]
        return session?["CGSSessionScreenIsLocked"] as? Bool ?? false
    }
}
