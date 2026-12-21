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

    /// What `launch` did.
    public struct Launch: Sendable {
        public let started: Started
        /// The store for the model: only when this Hoard serves the key.
        /// Another Hoard serving it, or no agent at all, leaves the key
        /// files to the Hoard that serves them.
        public let store: OwnerKeyStore?
        /// Settling a candidate left by a Hoard that quit mid-replacement;
        /// already done when this Hoard doesn't serve the key. Await it
        /// before reading the laptop for the model, so no action works on
        /// the leftover first.
        public let settled: Task<Void, Never>
    }

    /// The launch: makes the directory private and starts the agent, and
    /// only when this Hoard serves the key, settles a leftover candidate
    /// after reading the laptop with `state`.
    public func launch(state: @escaping @Sendable () async throws -> SetupState) -> Launch {
        let started = startAgent()
        guard started == .serving else {
            return Launch(started: started, store: nil, settled: Task {})
        }
        return Launch(started: started, store: store, settled: Task { await self.settleLeftover(state: state) })
    }

    func startAgent() -> Started {
        do {
            try Self.makePrivate(directory)
            return try agent.start() ? .serving : .anotherHoard
        } catch let error as OwnerKeyAgent.SocketPathTooLong {
            return .failed(error.description)
        } catch let error as OwnerKeyAgent.SocketPathTaken {
            return .failed(error.description)
        } catch {
            // POSIX and Cocoa errors describe themselves as NSError dumps.
            return .failed(error.localizedDescription)
        }
    }

    /// A leftover candidate is promoted when the laptop trusts it and
    /// discarded when it doesn't. When `state` fails it is left for the
    /// next launch.
    func settleLeftover(state: @Sendable () async throws -> SetupState) async {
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

/// Where Hoard keeps the owner key, which `allmyram` reads and sets up the
/// laptop, and with which config and environment it runs.
public struct OwnerKeyPlace: Sendable {
    /// Hoard's directory: the key files, the agent's socket and lock.
    public var directory: URL
    public var maker: any OwnerKeyMaker
    /// The real `allmyram` that runs `setup-state` and `init`; nil when
    /// Hoard has none it may use.
    public var setupCLI: URL?
    /// Given as `--config` to `setup-state`, `init` and `serve`; nil for
    /// the default.
    public var config: String?
    /// The environment of `setup-state` and `init`; nil for Hoard's own.
    public var environment: [String: String]?

    /// The agent's socket, as given to `allmyram init --agent-socket`.
    public var socket: URL { directory.appendingPathComponent("agent.sock") }

    /// Hoard as shipped: its directory under `home`, keys in the Secure
    /// Enclave, and the `allmyram` inside it unless the app runs from a
    /// translocated copy.
    public static func standard(home: String, bundledCLI: URL?) -> OwnerKeyPlace {
        let usable: URL? = switch bundledCLI.map({ ServeProcess.find(ServeConfiguration(executable: $0)) }) {
        case .success(let url)?: url
        default: nil
        }
        return OwnerKeyPlace(directory: OwnerKeyHost.directory(home: home), maker: EnclaveKeyMaker(),
                             setupCLI: usable, config: nil, environment: nil)
    }

    /// The place for the app: `standard`, except in a Debug build whose
    /// environment names a UI test's scratch root.
    public static func forApp(environment: [String: String], home: String, bundledCLI: URL?) -> OwnerKeyPlace {
        // Debug only, so a shipped Hoard can't be pointed at software keys or
        // another config by its environment: `just app` and the release build
        // with -c release, and bundle.sh refuses a binary that holds
        // `scratchRootMarker` or HOARD_E2E_ (the variables' names are too
        // short to be sure `strings` finds them in an optimised build).
        #if DEBUG
        if let root = environment["HOARD_E2E_ROOT"] {
            do {
                return try scratch(root: root, setupCLI: environment["HOARD_E2E_SETUP_CLI"], bundledCLI: bundledCLI)
            } catch {
                // Never fall back to the real home from a UI test.
                fatalError("\(scratchRootMarker): \(error)")
            }
        }
        #endif
        return standard(home: home, bundledCLI: bundledCLI)
    }

    #if DEBUG
    /// Named in the scratch root's failure, so a build that holds the
    /// scratch root holds this, which bundle.sh looks for.
    static let scratchRootMarker = "HOARD_E2E_SCRATCH_ROOT_IS_DEBUG_ONLY"

    struct ScratchRootError: Error, CustomStringConvertible {
        let description: String
    }

    /// The UI tests' place: Hoard's directory is `root/Hoard`, keys are
    /// software keys, the config is `root/client.json`, and the setup CLI
    /// (the bundled one, else `setupCLI`) runs with HOME in `root`, so it
    /// can reach neither the real home nor a real Hoard.
    static func scratch(root: String, setupCLI: String?, bundledCLI: URL?) throws -> OwnerKeyPlace {
        var isDirectory: ObjCBool = false
        guard root.hasPrefix("/"), FileManager.default.fileExists(atPath: root, isDirectory: &isDirectory),
              isDirectory.boolValue else {
            throw ScratchRootError(description: "HOARD_E2E_ROOT must be an absolute path to an existing directory: \(root)")
        }
        let cli = bundledCLI ?? setupCLI.map { URL(fileURLWithPath: $0) }
        if let cli, !FileManager.default.isExecutableFile(atPath: cli.path) {
            throw ScratchRootError(description: "HOARD_E2E_SETUP_CLI is not an executable file: \(cli.path)")
        }
        let base = URL(fileURLWithPath: root, isDirectory: true)
        return OwnerKeyPlace(directory: base.appendingPathComponent("Hoard", isDirectory: true), maker: SoftwareKeyMaker(),
                             setupCLI: cli, config: base.appendingPathComponent("client.json").path,
                             environment: ["HOME": root, "PATH": "/usr/bin:/bin", "TMPDIR": root])
    }
    #endif
}
