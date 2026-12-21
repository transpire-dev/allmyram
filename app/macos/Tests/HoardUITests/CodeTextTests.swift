// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import HoardKit
import Testing
@testable import HoardUI

/// Sentences with commands: shown as code, never read as Markdown.
@Suite struct CodeTextTests {
    @Test func aFixedSentenceTakesItsCommandsFromBackticks() {
        let t = CodeText(fixed: "Run `allmyram invite` here, then `allmyram join`.")
        #expect(t.parts == [.words("Run "), .command("allmyram invite"), .words(" here, then "),
                            .command("allmyram join"), .words(".")])
        #expect(t.plain == "Run `allmyram invite` here, then `allmyram join`.")
        #expect(String(t.attributed.characters) == "Run allmyram invite here, then allmyram join.")
    }

    @Test func commandsAreMarkedAsCodeAndWordsAreNot() {
        let t = CodeText([.words("Run "), .command("allmyram invite"), .words(" now.")])
        let runs = t.attributed.runs.map { (String(t.attributed[$0.range].characters), $0.inlinePresentationIntent) }
        #expect(runs.map(\.0) == ["Run ", "allmyram invite", " now."])
        #expect(runs.map(\.1) == [nil, .code, nil])
    }

    /// A name from the laptop's setup is shown exactly: no Markdown, and
    /// its backticks and stars stay as they are.
    @Test func aSplicedNameIsLeftAlone() {
        let name = "a`b*c*_d_"
        let t = CodeText([.words("Rejoin \(name): run "), .command("install --name \(name)"), .words(".")])
        #expect(String(t.attributed.characters) == "Rejoin \(name): run install --name \(name).")
        let runs = t.attributed.runs.map { (String(t.attributed[$0.range].characters), $0.inlinePresentationIntent) }
        #expect(runs.map(\.0) == ["Rejoin \(name): run ", "install --name \(name)", "."])
        #expect(runs.map(\.1) == [nil, .code, nil])
    }

    @MainActor @Test func rejoinStepsKeepANameWithABacktickWhole() {
        let steps = OwnerKeyModel.rejoinSteps(InitOutcome(ownerFingerprint: "SHA256:o", clientKeyFingerprint: "SHA256:c",
                                                          droppedRunners: ["x`y"], droppedSinks: []))
        let code = steps[0].parts.compactMap { if case .command(let c) = $0 { c } else { nil } }
        #expect(code == ["allmyram invite", "sudo allmyram-warden install --name x`y --join", "allmyram install --name x`y --join"])
    }
}
