// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import CryptoKit
import Foundation
import LocalAuthentication
import Security
import Synchronization

/// Build-time choices about the owner key.
public enum OwnerKeyBuild {
    /// Whether a new owner key asks the owner to approve each signature.
    /// A key keeps the policy it was made with.
    public static let prompts = true
}

/// A key the agent can sign with. `reason` is shown by macOS when the key prompts.
public protocol OwnerKeySigner: Sendable {
    /// 65 bytes, `0x04 || X || Y`.
    var publicKeyX963: Data { get }
    /// Whether each signature needs the owner's approval.
    var prompts: Bool { get }
    /// The ECDSA signature as raw `r || s`, 64 bytes. `cancel` calls off a
    /// signature still waiting on the owner.
    func signature(for data: Data, reason: String, cancel: SignatureCancel) throws -> Data
}

extension OwnerKeySigner {
    public func signature(for data: Data, reason: String) throws -> Data {
        try signature(for: data, reason: reason, cancel: SignatureCancel())
    }
}

/// Calls off a signature that waits on the owner. The agent cancels one
/// whose client has hung up, so macOS's dialog doesn't stay up to sign for
/// nobody.
public final class SignatureCancel: Sendable {
    private struct State {
        var cancelled = false
        var action: (@Sendable () -> Void)?
    }

    private let state = Mutex(State())

    public init() {}

    /// Runs `action` when cancelled, or now if already cancelled.
    public func onCancel(_ action: @escaping @Sendable () -> Void) {
        let already = state.withLock { s in
            if !s.cancelled { s.action = action }
            return s.cancelled
        }
        if already { action() }
    }

    public func cancel() {
        let action = state.withLock { s -> (@Sendable () -> Void)? in
            guard !s.cancelled else { return nil }
            s.cancelled = true
            defer { s.action = nil }
            return s.action
        }
        action?()
    }

    public var isCancelled: Bool { state.withLock { $0.cancelled } }
}

/// A CryptoKit P-256 key in memory, for tests.
public struct SoftwareOwnerKey: OwnerKeySigner {
    private let key: P256.Signing.PrivateKey
    public let prompts: Bool

    public init(prompts: Bool) {
        self.init(key: P256.Signing.PrivateKey(), prompts: prompts)
    }

    init(key: P256.Signing.PrivateKey, prompts: Bool) {
        self.key = key
        self.prompts = prompts
    }

    public var publicKeyX963: Data { key.publicKey.x963Representation }

    public func signature(for data: Data, reason: String, cancel: SignatureCancel) throws -> Data {
        try key.signature(for: data).rawRepresentation
    }
}

/// A P-256 key in the Secure Enclave, reloaded from its handle.
public struct EnclaveOwnerKey: OwnerKeySigner {
    let handle: Data
    public let prompts: Bool
    public let publicKeyX963: Data

    /// Fails when the handle isn't one this Mac's enclave made.
    public init(handle: Data, prompts: Bool) throws {
        self.handle = handle
        self.prompts = prompts
        publicKeyX963 = try SecureEnclave.P256.Signing.PrivateKey(dataRepresentation: handle)
            .publicKey.x963Representation
    }

    /// A prompting key is loaded afresh for each signature with a context
    /// that carries `reason`, so macOS asks the owner each time and says why.
    /// Cancelling invalidates the context, which takes macOS's dialog down.
    public func signature(for data: Data, reason: String, cancel: SignatureCancel) throws -> Data {
        var context: LAContext?
        if prompts {
            let c = LAContext()
            c.localizedReason = reason
            // LAContext may be invalidated from any thread.
            nonisolated(unsafe) let invalidated = c
            cancel.onCancel { invalidated.invalidate() }
            context = c
        }
        let key = try SecureEnclave.P256.Signing.PrivateKey(dataRepresentation: handle, authenticationContext: context)
        return try key.signature(for: data).rawRepresentation
    }
}

/// Makes and reloads keys; the enclave in the app, software keys in tests.
public protocol OwnerKeyMaker: Sendable {
    func make(prompts: Bool) throws -> (handle: Data, key: any OwnerKeySigner)
    func load(handle: Data, prompts: Bool) throws -> any OwnerKeySigner
}

public struct EnclaveKeyMaker: OwnerKeyMaker {
    public init() {}

    public func make(prompts: Bool) throws -> (handle: Data, key: any OwnerKeySigner) {
        // User presence is Touch ID, Apple Watch or the password; never
        // biometry alone, which would lock the owner out when it fails.
        let flags: SecAccessControlCreateFlags = prompts ? [.privateKeyUsage, .userPresence] : [.privateKeyUsage]
        var error: Unmanaged<CFError>?
        guard let access = SecAccessControlCreateWithFlags(
            nil, kSecAttrAccessibleWhenUnlockedThisDeviceOnly, flags, &error)
        else {
            throw error?.takeRetainedValue() as Error? ?? AccessControlNotMade()
        }
        let made = try SecureEnclave.P256.Signing.PrivateKey(accessControl: access)
        let handle = made.dataRepresentation
        return (handle, try EnclaveOwnerKey(handle: handle, prompts: prompts))
    }

    public func load(handle: Data, prompts: Bool) throws -> any OwnerKeySigner {
        try EnclaveOwnerKey(handle: handle, prompts: prompts)
    }
}

/// macOS made no access control for a new key and said nothing of why.
struct AccessControlNotMade: Error, CustomStringConvertible {
    var description: String { "macOS could not make the access control for a new owner key" }
}

/// A software key whose handle is its raw bytes, for tests.
public struct SoftwareKeyMaker: OwnerKeyMaker {
    public init() {}

    public func make(prompts: Bool) throws -> (handle: Data, key: any OwnerKeySigner) {
        let key = P256.Signing.PrivateKey()
        return (key.rawRepresentation, SoftwareOwnerKey(key: key, prompts: prompts))
    }

    public func load(handle: Data, prompts: Bool) throws -> any OwnerKeySigner {
        SoftwareOwnerKey(key: try P256.Signing.PrivateKey(rawRepresentation: handle), prompts: prompts)
    }
}
