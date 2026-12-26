// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation

/// What `allmyram link-cli --json` reports: docs/reference/link-cli.md.
public struct CLILinkState: Decodable, Sendable, Equatable {
    /// What is where the link goes.
    public struct Installed: Decodable, Sendable, Equatable {
        /// `none`, `link`, `broken` or `file`.
        public var kind: String
        /// Where a `link` or `broken` link points.
        public var pointsTo: String?
        /// What the command there says its version is, or `unknown`; nil
        /// for `none` and `broken`.
        public var version: String?

        public init(kind: String, pointsTo: String? = nil, version: String? = nil) {
            self.kind = kind
            self.pointsTo = pointsTo
            self.version = version
        }
    }

    /// Another `allmyram` that comes first on the PATH.
    public struct Shadow: Decodable, Sendable, Equatable {
        public var path: String
        public var version: String

        public init(path: String, version: String) {
            self.path = path
            self.version = version
        }
    }

    /// Where the link goes.
    public var path: String
    /// The binary that ran, symlinks resolved: JSON's `self`.
    public var selfPath: String
    public var selfVersion: String
    public var installed: Installed
    public var linksHere: Bool
    /// Whether the login shell's PATH has the link's directory; nil when
    /// unknown, and `pathUnknownReason` says why.
    public var onPath: Bool?
    public var pathUnknownReason: String
    public var shadowedBy: [Shadow]
    public var changed: Bool
    /// Why it refused or failed; empty when it did not.
    public var error: String

    // Matched after HoardJSON's snake_case conversion; only `self` needs a
    // name of its own.
    enum CodingKeys: String, CodingKey {
        case path, selfPath = "self", selfVersion, installed, linksHere, onPath, pathUnknownReason, shadowedBy, changed, error
    }

    public init(path: String, selfPath: String, selfVersion: String, installed: Installed, linksHere: Bool,
                onPath: Bool?, pathUnknownReason: String, shadowedBy: [Shadow], changed: Bool, error: String) {
        self.path = path
        self.selfPath = selfPath
        self.selfVersion = selfVersion
        self.installed = installed
        self.linksHere = linksHere
        self.onPath = onPath
        self.pathUnknownReason = pathUnknownReason
        self.shadowedBy = shadowedBy
        self.changed = changed
        self.error = error
    }
}

/// Why `allmyram link-cli` or `link-skill` gave no state.
public struct CLILinkError: Error, Sendable, Equatable, CustomStringConvertible {
    public let description: String
    public init(_ description: String) { self.description = description }
}

/// Runs `allmyram link-cli`.
public enum CLILink {
    /// Runs `<cli> link-cli --json` with --check, or with --replace when
    /// asked. An exit of 1 with a state to read gives that state, its
    /// `error` set; anything else but a state with exit 0 throws, with the
    /// last line the command wrote on stderr.
    public static func run(_ cli: URL, check: Bool, replace: Bool) async throws -> CLILinkState {
        try await run(cli, check: check, replace: replace, extraArguments: [], timeout: .seconds(30))
    }

    /// `run`, with more arguments, the child's environment (nil for this
    /// process's) and how long it may take: link-cli limits each command
    /// it runs to 5 s, and runs a few, one for each shadowing `allmyram`.
    static func run(_ cli: URL, check: Bool, replace: Bool, extraArguments: [String] = [],
                    environment: [String: String]? = nil, timeout: Duration = .seconds(30)) async throws -> CLILinkState {
        var args = ["--json"]
        if check { args.append("--check") }
        if replace { args.append("--replace") }
        return try await LinkCommand.run(cli, command: "link-cli", arguments: args + extraArguments,
                                         environment: environment, timeout: timeout) { (s: CLILinkState) in !s.error.isEmpty }
    }
}
