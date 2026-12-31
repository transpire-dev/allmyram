// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import Testing
@testable import HoardKit

/// `allmyram link-skill --json`, as docs/reference/link-skill.md describes
/// it, read by `SkillLink`.
@Suite struct SkillLinkTests {
    @Test func theReferenceExampleDecodes() throws {
        let examples = try ReferenceExampleTests.blocks("link-skill.md")
        #expect(examples.count == 1)
        let s = try HoardJSON.decode(SkillLinkState.self, from: Data(try #require(examples.first).utf8))
        #expect(s.skill == "using-allmyram")
        #expect(s.version == "v0.1.3")
        #expect(s.targets == [
            SkillLinkState.Target(path: "/Users/someone/.claude/skills/using-allmyram", kind: "installed", changed: true),
            SkillLinkState.Target(path: "/Users/someone/.agents/skills/using-allmyram", kind: "link",
                                  pointsTo: "/Users/someone/src/allmyram/skills/using-allmyram"),
        ])
        #expect(!s.failed)
    }

    /// A temporary home, removed afterwards.
    final class Home {
        let url = FileManager.default.temporaryDirectory.appendingPathComponent("hoard-skilllink-\(UUID().uuidString)")
        deinit { try? FileManager.default.removeItem(at: url) }
    }

    static func run(_ home: Home, check: Bool) async throws -> SkillLinkState {
        try await SkillLink.run(try GoBuild.allmyram, check: check,
                                environment: ["HOME": home.url.path, "PATH": "/usr/bin:/bin"])
    }

    @Test func checkThenInstallWithTheRealCommand() async throws {
        let home = Home()
        try FileManager.default.createDirectory(at: home.url.appendingPathComponent(".claude"), withIntermediateDirectories: true)
        let dir = home.url.appendingPathComponent(".claude/skills/using-allmyram").path

        let before = try await Self.run(home, check: true)
        #expect(before.targets == [SkillLinkState.Target(path: dir, kind: "none")])
        #expect(!FileManager.default.fileExists(atPath: dir))

        let after = try await Self.run(home, check: false)
        #expect(after.targets == [SkillLinkState.Target(path: dir, kind: "installed", changed: true)])
        #expect(FileManager.default.fileExists(atPath: dir + "/SKILL.md"))

        let again = try await Self.run(home, check: false)
        #expect(again.targets == [SkillLinkState.Target(path: dir, kind: "installed")])
    }

    @Test func aRefusalIsAStateWithItsError() async throws {
        let home = Home()
        let dir = home.url.appendingPathComponent(".agents/skills/using-allmyram")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        try Data("mine".utf8).write(to: dir.appendingPathComponent("SKILL.md"))

        let s = try await Self.run(home, check: false)
        #expect(s.targets.count == 1)
        #expect(s.targets.first?.kind == "other")
        #expect(s.targets.first?.error.contains("mv ") == true)
        #expect(s.targets.first?.moveTo == dir.path + ".old")
        #expect(s.failed)
        #expect(try String(contentsOf: dir.appendingPathComponent("SKILL.md"), encoding: .utf8) == "mine")
    }

    @Test func theFlagsAreAsAsked() async throws {
        let dir = CLILinkTests.Dir()
        // Echoes its arguments as the error of a valid body.
        let cli = try CLILinkTests.script(dir, #"""
            printf '{"skill":"s","version":"v","targets":[{"path":"p","kind":"other","changed":false,"error":"%s"}]}\n' "$*"
            exit 1
            """#)
        #expect(try await SkillLink.run(cli, check: true).targets.first?.error == "link-skill --json --check")
        #expect(try await SkillLink.run(cli, check: false).targets.first?.error == "link-skill --json")
    }

    @Test func exitOneWithoutAnErrorThrows() async throws {
        let dir = CLILinkTests.Dir()
        let cli = try CLILinkTests.script(dir, #"""
            echo '{"skill":"s","version":"v","targets":[]}'
            echo 'allmyram link-skill: it broke' >&2
            exit 1
            """#)
        await #expect(throws: CLILinkError("allmyram link-skill: it broke")) {
            try await SkillLink.run(cli, check: true)
        }
    }

    @Test func silentFailureSaysItsStatus() async throws {
        let dir = CLILinkTests.Dir()
        let cli = try CLILinkTests.script(dir, "exit 3")
        await #expect(throws: CLILinkError("allmyram link-skill exited with status 3")) {
            try await SkillLink.run(cli, check: true)
        }
    }

    /// Settings closing cancels the check; the hung command is still killed
    /// at its deadline, so the call returns rather than waiting on its pipes.
    @Test func aHungCommandIsStoppedWhenTheCallIsCancelled() async throws {
        let dir = CLILinkTests.Dir()
        let cli = try CLILinkTests.script(dir, "exec sleep 30")
        let began = ContinuousClock.now
        let call = Task { try await SkillLink.run(cli, check: true, environment: nil, timeout: .milliseconds(500)) }
        try await Task.sleep(for: .milliseconds(100))
        call.cancel()
        _ = try? await call.value
        // Far under the 30 seconds the command would sleep, with room for a
        // machine busy building: the suite's other tests run `go build`.
        #expect(ContinuousClock.now - began < .seconds(15))
    }

    /// A cancelled call whose command then exits returns when it exits, not
    /// at the deadline.
    @Test func aCancelledCallReturnsWhenTheCommandExits() async throws {
        let dir = CLILinkTests.Dir()
        let cli = try CLILinkTests.script(dir, "sleep 0.3; echo '{\"skill\":\"s\",\"version\":\"v\",\"targets\":[]}'")
        let began = ContinuousClock.now
        let call = Task { try await SkillLink.run(cli, check: true, environment: nil, timeout: .seconds(20)) }
        try await Task.sleep(for: .milliseconds(100))
        call.cancel()
        let s = try await call.value
        #expect(s == SkillLinkState(skill: "s", version: "v", targets: []))
        // Under the 20 second deadline, with the same room.
        #expect(ContinuousClock.now - began < .seconds(10))
    }

    @Test func aHungCommandIsStopped() async throws {
        let dir = CLILinkTests.Dir()
        let cli = try CLILinkTests.script(dir, "exec sleep 30")
        await #expect(throws: CLILinkError("allmyram link-skill did not finish within 0.3 seconds")) {
            try await SkillLink.run(cli, check: true, environment: nil, timeout: .milliseconds(300))
        }
    }
}
