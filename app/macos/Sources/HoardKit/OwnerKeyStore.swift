// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import os

/// The owner key's files in Hoard's directory: `owner-key`, and beside it
/// `owner-key.new` while a replacement key is waiting to be adopted. Each
/// holds `{"prompts": Bool, "handle": base64}`, mode 0600.
public final class OwnerKeyStore: Sendable {
    private struct KeyFile: Codable {
        var prompts: Bool
        var handle: Data
    }

    private let directory: URL
    private let maker: any OwnerKeyMaker

    private static let log = Logger(subsystem: "org.allmyram.hoard", category: "owner-key")

    public init(directory: URL, maker: any OwnerKeyMaker) {
        self.directory = directory
        self.maker = maker
    }

    private var ownerURL: URL { directory.appendingPathComponent("owner-key") }
    private var candidateURL: URL { directory.appendingPathComponent("owner-key.new") }

    /// What is in a key file. Only `missing` and `unusable` may lead to a
    /// key being made or a file deleted; `unreadable` may pass, so the file
    /// must be left alone.
    private enum Loaded {
        case missing
        /// Read, but not JSON of the right shape: it can't hold a key handle.
        case unusable
        /// The file can't be read (its permissions, say), or it holds a
        /// handle the Secure Enclave would not load. The enclave refuses
        /// while the Mac is locked, so a handle that fails to load may be
        /// the key the laptop trusts.
        case unreadable(any Error)
        case key(any OwnerKeySigner)
    }

    private func read(_ url: URL) -> Loaded {
        let data: Data
        do { data = try Data(contentsOf: url) } catch {
            // Missing only when the filesystem says the entry is absent; a
            // failed lookup (say, a directory that can't be searched) says
            // nothing about whether the key is there.
            return Self.isNoSuchFile(error) ? .missing : .unreadable(error)
        }
        guard let file = try? JSONDecoder().decode(KeyFile.self, from: data) else { return .unusable }
        do {
            return .key(try maker.load(handle: file.handle, prompts: file.prompts))
        } catch {
            return .unreadable(error)
        }
    }

    private static func isNoSuchFile(_ error: any Error) -> Bool {
        let e = error as NSError
        if e.domain == NSCocoaErrorDomain && e.code == CocoaError.fileReadNoSuchFile.rawValue { return true }
        if e.domain == NSPOSIXErrorDomain && e.code == Int(ENOENT) { return true }
        if let underlying = e.userInfo[NSUnderlyingErrorKey] as? NSError {
            return underlying.domain == NSPOSIXErrorDomain && underlying.code == Int(ENOENT)
        }
        return false
    }

    /// The key in `url`, or nil when the file isn't there, can't be read or
    /// isn't a key that loads.
    private func load(_ url: URL) -> (any OwnerKeySigner)? {
        if case .key(let key) = read(url) { return key }
        return nil
    }

    /// Writes a file only the owner can read, by renaming a finished
    /// private temporary file over `url`.
    private func write(handle: Data, prompts: Bool, to url: URL) throws {
        let fm = FileManager.default
        try fm.createDirectory(at: directory, withIntermediateDirectories: true,
                               attributes: [.posixPermissions: 0o700])
        // An existing directory keeps whatever mode it had; Hoard's must be private.
        try fm.setAttributes([.posixPermissions: 0o700], ofItemAtPath: directory.path)
        let data = try JSONEncoder().encode(KeyFile(prompts: prompts, handle: handle))
        let temp = directory.appendingPathComponent(".\(url.lastPathComponent).\(UUID().uuidString)")
        guard fm.createFile(atPath: temp.path, contents: data, attributes: [.posixPermissions: 0o600]) else {
            throw CocoaError(.fileWriteUnknown)
        }
        do { try rename(temp, to: url) } catch {
            try? fm.removeItem(at: temp)
            throw error
        }
    }

    private func rename(_ from: URL, to: URL) throws {
        if Darwin.rename(from.path, to.path) != 0 {
            throw POSIXError(POSIXErrorCode(rawValue: errno) ?? .EIO)
        }
    }

    private func remove(_ url: URL) throws {
        do { try FileManager.default.removeItem(at: url) } catch CocoaError.fileNoSuchFile {}
    }

    /// nil: no file, or it doesn't load.
    public var owner: (any OwnerKeySigner)? { load(ownerURL) }

    public var candidate: (any OwnerKeySigner)? { load(candidateURL) }

    /// First setup. Reuses any owner key that loads, whatever its policy: the
    /// laptop may trust it, so its handle is never overwritten. `prompts`
    /// applies only when the file is missing or can't hold a key, and a new
    /// key is made. A key file that is there but won't read or load is an
    /// error, and stays as it is.
    public func makeOwner(prompts: Bool) throws -> any OwnerKeySigner {
        switch read(ownerURL) {
        case .key(let existing): return existing
        case .unreadable(let error): throw error
        case .missing, .unusable: break
        }
        let made = try maker.make(prompts: prompts)
        try write(handle: made.handle, prompts: prompts, to: ownerURL)
        return made.key
    }

    /// Writes `owner-key.new`, replacing any there.
    func makeCandidate(prompts: Bool) throws -> any OwnerKeySigner {
        let made = try maker.make(prompts: prompts)
        try write(handle: made.handle, prompts: prompts, to: candidateURL)
        return made.key
    }

    /// The candidate for a replacement: one left by an earlier attempt when
    /// it loads, whatever its policy, since `init` may already have made the
    /// laptop trust it; else a new one. Throws, leaving the file alone,
    /// when it is there but can't be read or its handle won't load.
    public func candidateForReplacement(prompts: Bool) throws -> any OwnerKeySigner {
        switch read(candidateURL) {
        case .key(let existing): return existing
        case .unreadable(let error): throw error
        case .missing, .unusable: return try makeCandidate(prompts: prompts)
        }
    }

    /// `owner-key.new` becomes `owner-key`, atomically.
    public func promoteCandidate() throws {
        try rename(candidateURL, to: ownerURL)
    }

    public func discardCandidate() throws {
        try remove(candidateURL)
    }

    /// At launch: a candidate left by an interrupted rotation is promoted
    /// if it is the key allmyram trusts, and deleted if not. A trusted
    /// candidate that can't be promoted stays: its file is the only handle
    /// for that key.
    public func settleLeftover(ownerFingerprint: String?) {
        switch read(candidateURL) {
        case .missing, .unreadable:
            return
        case .key(let key) where SSHWire.fingerprint(key.publicKeyX963) == ownerFingerprint:
            do { try promoteCandidate() } catch {
                Self.log.error("Hoard could not promote the new owner key left by a replacement: \(String(describing: error), privacy: .public)")
            }
        case .key, .unusable:
            do { try discardCandidate() } catch {
                Self.log.error("Hoard could not remove the new owner key left by a replacement: \(String(describing: error), privacy: .public)")
            }
        }
    }

    /// The owner then the candidate, those there. Throws when a key file
    /// is there but can't be read or its handle won't load: a list without
    /// that key would tell allmyram the key is lost when it may only be
    /// out of reach for now.
    public var keys: [any OwnerKeySigner] {
        get throws {
            var held: [any OwnerKeySigner] = []
            for url in [ownerURL, candidateURL] {
                switch read(url) {
                case .key(let key): held.append(key)
                case .unreadable(let error): throw error
                case .missing, .unusable: break
                }
            }
            return held
        }
    }

    /// Why a key file that is there can't be used: the owner's, else the
    /// candidate's; nil when each is missing, unusable or a key that loads.
    public var keyFileError: (any Error)? {
        for url in [ownerURL, candidateURL] {
            if case .unreadable(let error) = read(url) { return error }
        }
        return nil
    }
}
