// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation

/// Hoard's directory and the owner key's store and agent in it, and the
/// order they start in at launch. The app builds one for the whole of its
/// life; tests build one over a temporary directory with software keys.
public final class OwnerKeyHost: Sendable {
    /// What `startAgent` found.
    public enum Started: Equatable, Sendable {
        /// This Hoard serves the owner key, and alone may change its files.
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

    /// Makes the directory private and starts the agent. Only a Hoard for
    /// which this answers `serving` may change the store: another Hoard
    /// serving the key, or no agent at all, leaves it to be read only.
    public func startAgent() -> Started {
        do {
            try Self.makePrivate(directory)
            return try agent.start() ? .serving : .anotherHoard
        } catch {
            return .failed(String(describing: error))
        }
    }

    /// Settles a candidate left by a Hoard that quit mid-replacement,
    /// after reading the laptop with `state`: promoted when the laptop
    /// trusts it, discarded when it doesn't. When `state` fails the
    /// candidate is left for the next launch. Call it only once
    /// `startAgent()` answered `serving`.
    public func settleLeftover(state: @Sendable () async throws -> SetupState) async {
        if let s = try? await state() {
            store.settleLeftover(ownerFingerprint: s.setUp ? s.ownerFingerprint : nil)
        }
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
