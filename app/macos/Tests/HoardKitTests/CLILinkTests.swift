// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import Testing
@testable import HoardKit

/// `allmyram link-cli --json`, as docs/reference/link-cli.md describes it,
/// read by `CLILink`.
@Suite struct CLILinkTests {
    @Test func theReferenceExampleDecodes() throws {
        let examples = try ReferenceExampleTests.blocks("link-cli.md")
        #expect(examples.count == 1)
        let s = try HoardJSON.decode(CLILinkState.self, from: Data(try #require(examples.first).utf8))
        #expect(s.path == "/Users/someone/.local/bin/allmyram")
        #expect(s.selfPath == "/Applications/Hoard.app/Contents/Helpers/allmyram")
        #expect(s.selfVersion == "v0.1.3")
        #expect(s.installed == CLILinkState.Installed(kind: "link", pointsTo: "/Applications/Hoard.app/Contents/Helpers/allmyram",
                                                     version: "v0.1.3"))
        #expect(s.linksHere == true)
        #expect(s.onPath == true)
        #expect(s.pathUnknownReason == "")
        #expect(s.shadowedBy == [CLILinkState.Shadow(path: "/usr/local/bin/allmyram", version: "v0.1.2")])
        #expect(s.changed == false)
        #expect(s.error == "")
    }

    @Test func anUnknownPATHLeavesOnPathOut() throws {
        let body = #"""
            {"path":"/home/x/.local/bin/allmyram","self":"/a/allmyram","self_version":"v0.1.3",
             "installed":{"kind":"none"},"links_here":false,"path_unknown_reason":"the login shell /bin/zsh did not answer within 5s",
             "shadowed_by":[],"changed":false,"error":""}
            """#
        let s = try HoardJSON.decode(CLILinkState.self, from: Data(body.utf8))
        #expect(s.onPath == nil)
        #expect(s.pathUnknownReason == "the login shell /bin/zsh did not answer within 5s")
        #expect(s.installed == CLILinkState.Installed(kind: "none"))
        #expect(s.shadowedBy.isEmpty)
    }

    /// A temporary directory for the link, removed afterwards.
    final class Dir {
        let url = FileManager.default.temporaryDirectory.appendingPathComponent("hoard-clilink-\(UUID().uuidString)")
        var link: URL { url.appendingPathComponent("bin/allmyram") }
        deinit { try? FileManager.default.removeItem(at: url) }
    }

    /// The real `allmyram`, with a shell that fails, so the PATH is unknown
    /// whatever this Mac's login shell is.
    static func run(_ dir: Dir, check: Bool, replace: Bool = false, extra: [String] = []) async throws -> CLILinkState {
        try await CLILink.run(try GoBuild.allmyram, check: check, replace: replace,
                              extraArguments: ["--dir", dir.url.appendingPathComponent("bin").path] + extra,
                              environment: ["HOME": dir.url.path, "SHELL": "/usr/bin/false", "PATH": "/usr/bin:/bin"])
    }

    @Test func checkThenInstallWithTheRealCommand() async throws {
        let dir = Dir()
        let before = try await Self.run(dir, check: true)
        #expect(before.installed.kind == "none")
        #expect(!before.linksHere)
        #expect(before.onPath == nil)
        #expect(!before.pathUnknownReason.isEmpty)
        #expect(before.error == "")
        #expect(!FileManager.default.fileExists(atPath: dir.url.appendingPathComponent("bin").path), "--check made the directory")

        let after = try await Self.run(dir, check: false)
        #expect(after.installed.kind == "link")
        #expect(after.linksHere)
        #expect(after.changed)
        #expect(after.error == "")
        #expect(try FileManager.default.destinationOfSymbolicLink(atPath: dir.link.path) == after.selfPath)
    }

    @Test func aRefusalGivesTheStateWithItsError() async throws {
        let dir = Dir()
        try FileManager.default.createDirectory(at: dir.link.deletingLastPathComponent(), withIntermediateDirectories: true)
        FileManager.default.createFile(atPath: dir.link.path, contents: Data("#!/bin/sh\necho v0.0.9\n".utf8),
                                       attributes: [.posixPermissions: 0o755])
        let refused = try await Self.run(dir, check: false)
        #expect(refused.installed.kind == "file")
        #expect(!refused.error.isEmpty)
        #expect(!refused.changed)

        let replaced = try await Self.run(dir, check: false, replace: true)
        #expect(replaced.installed.kind == "link")
        #expect(replaced.linksHere)
        #expect(replaced.error == "")
    }

    @Test func aUsageErrorThrowsWithStderrsLastLine() async throws {
        let dir = Dir()
        do {
            _ = try await Self.run(dir, check: true, extra: ["--no-such-flag"])
            Issue.record("a usage error did not throw")
        } catch let e as CLILinkError {
            // The last line of the usage text that follows Go's complaint.
            #expect(!e.description.isEmpty)
            #expect(!e.description.contains("\n"))
            #expect(e.description == e.description.trimmingCharacters(in: .whitespaces), "\(e.description)")
        }
    }

    /// A stand-in `allmyram` written as a shell script, for what the real
    /// one does not do.
    static func script(_ dir: Dir, _ body: String) throws -> URL {
        try FileManager.default.createDirectory(at: dir.url, withIntermediateDirectories: true)
        let url = dir.url.appendingPathComponent("allmyram")
        FileManager.default.createFile(atPath: url.path, contents: Data("#!/bin/sh\n\(body)\n".utf8),
                                       attributes: [.posixPermissions: 0o755])
        return url
    }

    @Test func exitOneWithoutABodyThrows() async throws {
        let dir = Dir()
        let cli = try Self.script(dir, "echo first >&2; echo 'allmyram link-cli: it broke' >&2; exit 1")
        await #expect(throws: CLILinkError("allmyram link-cli: it broke")) {
            try await CLILink.run(cli, check: true, replace: false)
        }
    }

    @Test func unreadableOutputThrows() async throws {
        let dir = Dir()
        let cli = try Self.script(dir, "echo 'not json'")
        await #expect(throws: CLILinkError.self) {
            try await CLILink.run(cli, check: true, replace: false)
        }
    }

    @Test func silentFailureSaysItsStatus() async throws {
        let dir = Dir()
        let cli = try Self.script(dir, "exit 3")
        await #expect(throws: CLILinkError("allmyram link-cli exited with status 3")) {
            try await CLILink.run(cli, check: true, replace: false)
        }
    }

    @Test func theFlagsAreAsAsked() async throws {
        let dir = Dir()
        // Echoes its arguments as the error of a valid body.
        let cli = try Self.script(dir, #"""
            printf '{"path":"p","self":"s","self_version":"v","installed":{"kind":"none"},"links_here":false,"path_unknown_reason":"","shadowed_by":[],"changed":false,"error":"%s"}\n' "$*"
            exit 1
            """#)
        #expect(try await CLILink.run(cli, check: true, replace: false).error == "link-cli --json --check")
        #expect(try await CLILink.run(cli, check: false, replace: false).error == "link-cli --json")
        #expect(try await CLILink.run(cli, check: false, replace: true).error == "link-cli --json --replace")
    }

    @Test func aHungCommandIsStopped() async throws {
        let dir = Dir()
        let cli = try Self.script(dir, "exec sleep 120")
        let began = ContinuousClock.now
        await #expect(throws: CLILinkError("allmyram link-cli did not finish within 0.3 seconds")) {
            try await CLILink.run(cli, check: true, replace: false, timeout: .milliseconds(300))
        }
        // Under the 120 second sleep, which is over the limit.
        #expect(ContinuousClock.now - began < waitLimit)
    }

    @Test func aMissingCommandThrows() async throws {
        await #expect(throws: CLILinkError.self) {
            try await CLILink.run(URL(fileURLWithPath: "/nonexistent/allmyram"), check: true, replace: false)
        }
    }
}
