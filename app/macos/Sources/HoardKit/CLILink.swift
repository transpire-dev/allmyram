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

/// Why `allmyram link-cli` gave no state.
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
        var args = ["link-cli", "--json"]
        if check { args.append("--check") }
        if replace { args.append("--replace") }
        let p = Process()
        p.executableURL = cli
        p.arguments = args + extraArguments
        if let environment { p.environment = environment }
        let output = Pipe()
        let errors = Pipe()
        p.standardInput = FileHandle.nullDevice
        p.standardOutput = output
        p.standardError = errors
        let (exits, exited) = AsyncStream<Int32>.makeStream()
        p.terminationHandler = { p in
            exited.yield(p.terminationStatus)
            exited.finish()
        }
        do {
            try p.run()
        } catch {
            throw CLILinkError("\(cli.path) could not be run: \(error.localizedDescription)")
        }
        // Not ours to read: the child's ends.
        try? output.fileHandleForWriting.close()
        try? errors.fileHandleForWriting.close()

        let pid = p.processIdentifier
        let stopper = Task<Bool, Never> {
            do { try await Task.sleep(for: timeout) } catch { return false }
            kill(pid, SIGKILL)
            return true
        }
        async let out = readAll(output.fileHandleForReading)
        async let err = readAll(errors.fileHandleForReading)
        var status: Int32 = -1
        for await s in exits { status = s }
        stopper.cancel()
        let (stdout, stderr) = await (out, err)
        if await stopper.value {
            throw CLILinkError("allmyram link-cli did not finish within \(timeout)")
        }

        let state = try? HoardJSON.decode(CLILinkState.self, from: stdout)
        if let state, status == 0 || (status == 1 && !state.error.isEmpty) {
            return state
        }
        let said = String(decoding: stderr, as: UTF8.self)
            .split(whereSeparator: \.isNewline)
            .map { $0.trimmingCharacters(in: .whitespaces) }
            .last { !$0.isEmpty }
        if let said { throw CLILinkError(said) }
        if status == 0 {
            throw CLILinkError("allmyram link-cli wrote what Hoard cannot read: \(String(decoding: stdout.prefix(200), as: UTF8.self))")
        }
        throw CLILinkError("allmyram link-cli exited with status \(status)")
    }

    /// Everything a pipe gives until it ends, read on a dispatch thread so
    /// no thread of the shared pool blocks in read(2).
    private static func readAll(_ handle: FileHandle) async -> Data {
        await withCheckedContinuation { c in
            DispatchQueue.global().async { c.resume(returning: handle.readDataToEndOfFile()) }
        }
    }
}
