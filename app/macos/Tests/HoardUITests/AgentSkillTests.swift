// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import HoardKit
import Synchronization
import Testing
@testable import HoardUI

/// The agent skill section of Settings, fed states as
/// `allmyram link-skill --json` gives them.
@MainActor
@Suite struct AgentSkillTests {
    nonisolated static let home = "/Users/someone"
    nonisolated static let claude = "/Users/someone/.claude/skills/using-allmyram"
    nonisolated static let agents = "/Users/someone/.agents/skills/using-allmyram"

    nonisolated static func state(_ targets: SkillLinkState.Target...) -> SkillLinkState {
        SkillLinkState(skill: "using-allmyram", version: "v0.1.3", targets: targets)
    }

    /// The calls the model made, each whether it was --check.
    final class Calls: Sendable {
        let list = Mutex<[Bool]>([])
        var all: [Bool] { list.withLock { $0 } }
    }

    /// A model whose command answers `answers` in turn, the last one again
    /// once they run out.
    static func model(_ answers: [Result<SkillLinkState, CLILinkError>], calls: Calls = Calls()) async -> AgentSkillModel {
        let m = AgentSkillModel(available: true, home: home) { check in
            let n = calls.list.withLock { $0.append(check); return $0.count }
            return try answers[min(n, answers.count) - 1].get()
        }
        await m.refresh()
        return m
    }

    static func model(_ s: SkillLinkState, calls: Calls = Calls()) async -> AgentSkillModel {
        await model([.success(s)], calls: calls)
    }

    @Test func notAvailableHidden() async {
        let m = AgentSkillModel(available: false, home: Self.home) { _ in Self.state() }
        await m.refresh()
        #expect(!m.isShown)
        #expect(!m.canInstall)
    }

    @Test func noneOffersInstall() async {
        let m = await Self.model(Self.state(.init(path: Self.claude, kind: "none")))
        #expect(m.isShown)
        #expect(m.buttonTitle == "Install Agent Skill")
        #expect(m.lines == [NoticeLine(Mark(Symbols.notFound, .neutral), "The skill is not installed at ~/.claude/skills/using-allmyram")])
        #expect(m.canInstall)
    }

    @Test func installedHereOffersNothing() async {
        let m = await Self.model(Self.state(.init(path: Self.claude, kind: "installed"), .init(path: Self.agents, kind: "installed")))
        #expect(m.lines == [
            NoticeLine(Mark(Symbols.allWell, .ok), "The skill is installed at ~/.claude/skills/using-allmyram", detail: "from allmyram v0.1.3"),
            NoticeLine(Mark(Symbols.allWell, .ok), "The skill is installed at ~/.agents/skills/using-allmyram", detail: "from allmyram v0.1.3"),
        ])
        #expect(!m.canInstall)
    }

    @Test func outdatedOffersInstall() async {
        let m = await Self.model(Self.state(.init(path: Self.claude, kind: "outdated")))
        #expect(m.lines == [NoticeLine(Mark(Symbols.attention, .attention),
                                       "~/.claude/skills/using-allmyram has the skill from another allmyram",
                                       detail: "Install replaces it with v0.1.3.")])
        #expect(m.canInstall)
    }

    @Test func aLinkIsLeftAlone() async {
        let m = await Self.model(Self.state(.init(path: Self.claude, kind: "link", pointsTo: "/Users/someone/src/allmyram/skills/using-allmyram")))
        #expect(m.lines == [NoticeLine(Mark(Symbols.allWell, .ok), "~/.claude/skills/using-allmyram is a link, which Hoard leaves alone",
                                       detail: "It links to ~/src/allmyram/skills/using-allmyram")])
        #expect(!m.canInstall)
    }

    @Test func somethingElseSaysHowToMoveIt() async {
        let m = await Self.model(Self.state(.init(path: Self.claude, kind: "other", moveTo: Self.claude + ".old-2", error: "long Go error")))
        #expect(m.lines == [NoticeLine(Mark(Symbols.wrong, .wrong),
                                       "~/.claude/skills/using-allmyram holds something Hoard will not replace",
                                       detail: "It is not a copy Hoard installed, or it was changed since. To install, move it aside: mv ~/.claude/skills/using-allmyram ~/.claude/skills/using-allmyram.old-2")])
        // Once it is moved aside, Install works without reopening Settings;
        // before, it only refuses again.
        #expect(m.canInstall)
    }

    @Test func aTargetThatCannotBeLookedAtShowsItsError() async {
        let m = await Self.model(Self.state(.init(path: Self.claude, kind: "other",
                                                  error: "stat /Users/someone/.claude: permission denied")))
        #expect(m.lines == [NoticeLine(Mark(Symbols.wrong, .wrong), "stat /Users/someone/.claude: permission denied")])
        #expect(!m.canInstall)
    }

    @Test func aHomeWithASpaceIsQuotedAfterTheTilde() async {
        let m = AgentSkillModel(available: true, home: "/Users/some one") { _ in
            Self.state(.init(path: "/Users/some one/.claude/skills/using-allmyram", kind: "other",
                             moveTo: "/Users/some one/.claude/skills/using-allmyram.old", error: "e"))
        }
        await m.refresh()
        #expect(m.lines.first?.detail ==
                "It is not a copy Hoard installed, or it was changed since. To install, move it aside: mv ~/.claude/skills/using-allmyram ~/.claude/skills/using-allmyram.old")
        #expect(AgentSkillModel.shellWord("/Volumes/My Disk/x") == "'/Volumes/My Disk/x'")
        #expect(AgentSkillModel.shellWord("~/it's") == #"~/'it'\''s'"#)
    }

    @Test func installedWithALeftoverShowsBoth() async {
        let m = await Self.model(Self.state(.init(path: Self.claude, kind: "installed", changed: true,
                                                  error: "install …: installed, but the old copy is left in …/.using-allmyram.old-1")))
        #expect(m.lines == [
            NoticeLine(Mark(Symbols.wrong, .wrong), "install …: installed, but the old copy is left in …/.using-allmyram.old-1"),
            NoticeLine(Mark(Symbols.allWell, .ok), "The skill is installed at ~/.claude/skills/using-allmyram", detail: "from allmyram v0.1.3"),
        ])
    }

    @Test func aLinkWithAnErrorShowsIt() async {
        let m = await Self.model(Self.state(.init(path: Self.claude, kind: "link", pointsTo: "/x",
                                                  error: "install …: the old copy could not be moved back from /h/.old-1/using-allmyram")))
        #expect(m.lines.first == NoticeLine(Mark(Symbols.wrong, .wrong),
                                            "install …: the old copy could not be moved back from /h/.old-1/using-allmyram"))
        #expect(m.lines.count == 2)
    }

    @Test func aFailedWriteShowsItsError() async {
        let m = await Self.model(Self.state(.init(path: Self.agents, kind: "none", error: "install …: permission denied")))
        #expect(m.lines == [
            NoticeLine(Mark(Symbols.wrong, .wrong), "install …: permission denied"),
            NoticeLine(Mark(Symbols.notFound, .neutral), "The skill is not installed at ~/.agents/skills/using-allmyram"),
        ])
        #expect(m.canInstall)
    }

    @Test func aCommandThatFailsSaysSoAndOffersInstall() async {
        let m = await Self.model([.failure(CLILinkError("allmyram link-skill exited with status 3"))])
        #expect(m.lines == [NoticeLine(Mark(Symbols.wrong, .wrong), "Could not run allmyram link-skill",
                                       detail: "allmyram link-skill exited with status 3")])
        #expect(m.canInstall)
    }

    @Test func installRunsWithoutCheckAndShowsTheAnswer() async {
        let calls = Calls()
        let m = await Self.model([.success(Self.state(.init(path: Self.claude, kind: "none"))),
                                  .success(Self.state(.init(path: Self.claude, kind: "installed", changed: true)))], calls: calls)
        await m.install()
        #expect(calls.all == [true, false])
        #expect(m.lines.first?.text == "The skill is installed at ~/.claude/skills/using-allmyram")
        #expect(!m.canInstall)
        #expect(!m.isWorking)
    }
}
