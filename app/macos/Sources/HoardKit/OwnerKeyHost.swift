// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation

/// Hoard's directory and the owner key's store and agent in it, and the
/// order they start in at launch. The app builds one for the whole of its
/// life; tests build one over a temporary directory with software keys.
public final class OwnerKeyHost: Sendable {
    /// What `start` found.
    public enum Started: Equatable, Sendable {
        /// This Hoard serves the owner key, and has settled any candidate
        /// an interrupted replacement left.
        case serving
        /// Another Hoard holds the agent's lock and serves the key; nothing
        /// here was touched.
        case anotherHoard
        /// The agent could not start, for this reason.
        case failed(String)
    }

    public let directory: URL
    public let store: OwnerKeyStore
    public let agent: OwnerKeyAgent

    /// Hoard's directory under `home`. The CLI computes the same socket
    /// path (`laptopdir.HoardAgentSocket`), so the two must stay in step.
    public static func directory(home: String) -> URL {
        URL(fileURLWithPath: home).appendingPathComponent("Library/Application Support/Hoard", isDirectory: true)
    }

    public init(directory: URL, maker: any OwnerKeyMaker) {
        self.directory = directory
        let store = OwnerKeyStore(directory: directory, maker: maker)
        self.store = store
        // Read each time, so a promoted or new key is served without a restart.
        agent = OwnerKeyAgent(socket: directory.appendingPathComponent("agent.sock"),
                              lock: directory.appendingPathComponent("agent.lock"),
                              keys: { store.keys })
    }

    /// The agent's socket, as given to `allmyram init --agent-socket`.
    public var socket: URL { directory.appendingPathComponent("agent.sock") }

    /// Makes the directory private, starts the agent, and only when this
    /// Hoard now serves the key reads the laptop with `state` and settles a
    /// candidate left by a Hoard that quit mid-replacement: promoted when
    /// the laptop trusts it, discarded when it doesn't. When `state` fails
    /// the candidate is left for the next launch.
    public func start(state: @Sendable () async throws -> SetupState) async -> Started {
        do {
            try Self.makePrivate(directory)
            guard try agent.start() else { return .anotherHoard }
        } catch {
            return .failed(String(describing: error))
        }
        if let s = try? await state() {
            store.settleLeftover(ownerFingerprint: s.setUp ? s.ownerFingerprint : nil)
        }
        return .serving
    }

    /// Stops the agent: a signature waiting on a prompt fails, and the
    /// socket and lock are released.
    public func stop() {
        agent.stop()
    }

    /// Creates `url` with mode 0700, or sets an existing one to 0700: the
    /// agent's socket and lock go in it before any key file does.
    static func makePrivate(_ url: URL) throws {
        let fm = FileManager.default
        try fm.createDirectory(at: url, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        try fm.setAttributes([.posixPermissions: 0o700], ofItemAtPath: url.path)
    }
}
