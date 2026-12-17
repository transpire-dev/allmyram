// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import HoardKit
import Synchronization
import Testing
@testable import HoardUI

/// The command-line tool section of Settings, fed states as
/// `allmyram link-cli --json` gives them.
@MainActor
@Suite struct CommandLineToolTests {
    nonisolated static let home = "/Users/someone"
    nonisolated static let link = "/Users/someone/.local/bin/allmyram"
    nonisolated static let inHoard = "/Applications/Hoard.app/Contents/Helpers/allmyram"

    /// Installed here, on the PATH, nothing shadowing: all well.
    nonisolated static func state(_ installed: CLILinkState.Installed = .init(kind: "link", pointsTo: inHoard, version: "v0.1.3"),
                      linksHere: Bool = true, onPath: Bool? = true, reason: String = "",
                      shadows: [CLILinkState.Shadow] = [], error: String = "") -> CLILinkState {
        CLILinkState(path: link, selfPath: inHoard, selfVersion: "v0.1.3", installed: installed, linksHere: linksHere,
                     onPath: onPath, pathUnknownReason: reason, shadowedBy: shadows, changed: false, error: error)
    }

    /// The calls the model made, as (check, replace).
    final class Calls: Sendable {
        let list = Mutex<[[Bool]]>([])
        var all: [[Bool]] { list.withLock { $0 } }
    }

    static func model(_ s: CLILinkState, calls: Calls = Calls()) async -> CommandLineToolModel {
        let m = CommandLineToolModel(available: true, home: home) { check, replace in
            calls.list.withLock { $0.append([check, replace]) }
            return s
        }
        await m.refresh()
        return m
    }

    @Test func notAvailableHidden() async {
        let m = CommandLineToolModel(available: false, home: Self.home) { _, _ in Self.state() }
        await m.refresh()
        #expect(!m.isShown)
        #expect(!m.canInstall)
    }

    @Test func availableShown() async {
        #expect(await Self.model(Self.state()).isShown)
    }

    @Test func installedHere() async {
        let m = await Self.model(Self.state())
        #expect(m.lines == [NoticeLine(Mark(Symbols.allWell, .ok), "allmyram v0.1.3 is installed at ~/.local/bin/allmyram",
                                       detail: "from this app")])
        #expect(!m.canInstall)
        #expect(m.replaceQuestion == nil)
    }

    @Test func noneOffersInstall() async {
        let m = await Self.model(Self.state(.init(kind: "none"), linksHere: false))
        #expect(m.lines.count == 1)
        #expect(m.lines.first?.mark.symbol == Symbols.notFound)
        #expect(m.lines.first?.text == "The allmyram command is not installed")
        #expect(m.buttonTitle == "Install Command-Line Tool")
        #expect(m.canInstall)
        #expect(m.replaceQuestion == nil)
    }

    @Test func brokenLinkOffersInstall() async {
        let m = await Self.model(Self.state(.init(kind: "broken", pointsTo: "/Users/someone/Downloads/Hoard.app/Contents/Helpers/allmyram"),
                                            linksHere: false))
        #expect(m.lines.first?.mark == Mark(Symbols.attention, .attention))
        #expect(m.lines.first?.text == "~/.local/bin/allmyram points to an app that has moved")
        #expect(m.lines.first?.detail == "It points to ~/Downloads/Hoard.app/Contents/Helpers/allmyram")
        #expect(m.canInstall)
        #expect(m.replaceQuestion == nil)
    }

    @Test func otherLinkOffersReplace() async {
        let m = await Self.model(Self.state(.init(kind: "link", pointsTo: "/Users/someone/src/allmyram/allmyram", version: "v0.1.2"),
                                            linksHere: false))
        #expect(m.lines.first?.mark == Mark(Symbols.attention, .attention))
        #expect(m.lines.first?.text == "~/.local/bin/allmyram is allmyram v0.1.2 from elsewhere")
        #expect(m.lines.first?.detail == "It links to ~/src/allmyram/allmyram")
        #expect(m.canInstall)
        #expect(m.replaceQuestion == nil)
    }

    @Test func regularFileAsks() async {
        let m = await Self.model(Self.state(.init(kind: "file", version: "v0.1.2"), linksHere: false))
        #expect(m.lines.first?.mark == Mark(Symbols.attention, .attention))
        #expect(m.lines.first?.text == "~/.local/bin/allmyram is allmyram v0.1.2, a file rather than a link to Hoard")
        #expect(m.canInstall)
        #expect(m.replaceQuestion == "Replace the allmyram v0.1.2 at ~/.local/bin/allmyram with a link to the one inside Hoard?")
    }

    @Test func anUnknownVersionIsSaidSo() async {
        let file = await Self.model(Self.state(.init(kind: "file", version: "unknown"), linksHere: false))
        #expect(file.lines.first?.text == "~/.local/bin/allmyram is allmyram of unknown version, a file rather than a link to Hoard")
        #expect(file.replaceQuestion == "Replace the allmyram of unknown version at ~/.local/bin/allmyram with a link to the one inside Hoard?")
        let shadow = await Self.model(Self.state(shadows: [.init(path: "/usr/local/bin/allmyram", version: "unknown")]))
        #expect(shadow.lines.last?.text == "/usr/local/bin/allmyram (version unknown) comes first on your PATH")
    }

    @Test func shadowed() async {
        let m = await Self.model(Self.state(shadows: [.init(path: "/usr/local/bin/allmyram", version: "v0.1.2")]))
        #expect(m.lines.count == 2)
        #expect(m.lines.last == NoticeLine(Mark(Symbols.attention, .attention), "/usr/local/bin/allmyram (v0.1.2) comes first on your PATH",
                                           detail: "Remove it with: sudo rm /usr/local/bin/allmyram"))
    }

    @Test func aShadowInHomeNeedsNoSudo() async {
        let m = await Self.model(Self.state(shadows: [.init(path: "/Users/someone/bin/allmyram", version: "v0.1.2")]))
        #expect(m.lines.last == NoticeLine(Mark(Symbols.attention, .attention), "~/bin/allmyram (v0.1.2) comes first on your PATH",
                                           detail: "Remove it with: rm ~/bin/allmyram"))
    }

    @Test func notOnPath() async {
        let m = await Self.model(Self.state(onPath: false))
        #expect(m.lines.count == 2)
        #expect(m.lines.last == NoticeLine(Mark(Symbols.attention, .attention), "~/.local/bin is not on your PATH",
                                           detail: "Add it to your PATH in ~/.zprofile (zsh) or with fish_add_path (fish), then reopen Settings."))
    }

    @Test func pathUnknown() async {
        let reason = "the login shell /bin/zsh did not answer within 5s"
        let m = await Self.model(Self.state(onPath: nil, reason: reason))
        #expect(m.lines.count == 2)
        #expect(m.lines.last == NoticeLine(Mark(Symbols.unknown, .neutral), "Hoard could not read your shell's PATH", detail: reason))
    }

    @Test func refusalShown() async {
        let error = "move Hoard to Applications first"
        let m = await Self.model(Self.state(.init(kind: "none"), linksHere: false, error: error))
        #expect(m.lines.first == NoticeLine(Mark(Symbols.wrong, .wrong), error))
        // The rest of the state is still shown.
        #expect(m.lines.contains { $0.text == "The allmyram command is not installed" })
    }

    @Test func runThrows() async {
        let m = CommandLineToolModel(available: true, home: Self.home) { _, _ in
            throw CLILinkError("allmyram link-cli exited with status 3")
        }
        await m.refresh()
        #expect(m.lines == [NoticeLine(Mark(Symbols.wrong, .wrong), "Could not run allmyram link-cli",
                                       detail: "allmyram link-cli exited with status 3")])
        // link-cli refuses to replace a file without --replace, so trying
        // again is safe.
        #expect(m.canInstall)
    }

    @Test func installCanBeRetriedAfterItFails() async {
        let calls = Calls()
        let fails = Mutex(true)
        let m = CommandLineToolModel(available: true, home: Self.home) { check, replace in
            calls.list.withLock { $0.append([check, replace]) }
            if fails.withLock({ $0 }) { throw CLILinkError("allmyram link-cli did not finish within 30 seconds") }
            return Self.state()
        }
        await m.install(replace: false)
        #expect(m.canInstall)
        fails.withLock { $0 = false }
        await m.installPressed()
        #expect(calls.all == [[false, false], [false, false]])
        #expect(m.lines.first?.mark.symbol == Symbols.allWell)
        #expect(!m.canInstall)
    }

    @Test func aShadowPathWithASpaceIsQuoted() async {
        let m = await Self.model(Self.state(shadows: [.init(path: "/Users/someone/My Tools/allmyram", version: "v0.1.2"),
                                                      .init(path: "/opt/it's here/allmyram", version: "v0.1.1")]))
        // The ~ stays outside the quotes, where the shell expands it.
        #expect(m.lines[1].detail == "Remove it with: rm ~/'My Tools/allmyram'")
        #expect(m.lines[2].detail == #"Remove it with: sudo rm '/opt/it'\''s here/allmyram'"#)
    }

    @Test func homeItselfIsATilde() async {
        let m = CommandLineToolModel(available: true, home: "/Users/someone/") { _, _ in
            Self.state(.init(kind: "none"), linksHere: false, onPath: false)
        }
        await m.refresh()
        // A home given with a trailing slash still shortens, and a path
        // that only begins with the home's name does not.
        #expect(m.lines.last?.text == "~/.local/bin is not on your PATH")
        #expect(CommandLineToolModel.tilde("/Users/someoneelse/bin", home: "/Users/someone") == "/Users/someoneelse/bin")
        #expect(CommandLineToolModel.tilde("/Users/someone", home: "/Users/someone") == "~")
    }

    @Test func refreshChecksAndInstallLinks() async {
        let calls = Calls()
        let m = await Self.model(Self.state(.init(kind: "none"), linksHere: false), calls: calls)
        await m.install(replace: false)
        await m.install(replace: true)
        #expect(calls.all == [[true, false], [false, false], [false, true]])
    }

    @Test func pressingInstallLinksWithoutAsking() async {
        let calls = Calls()
        let m = await Self.model(Self.state(.init(kind: "none"), linksHere: false), calls: calls)
        await m.installPressed()
        #expect(!m.isAskingToReplace)
        #expect(calls.all == [[true, false], [false, false]])
    }

    @Test func pressingInstallOverAFileAsksFirst() async {
        let calls = Calls()
        let m = await Self.model(Self.state(.init(kind: "file", version: "v0.1.2"), linksHere: false), calls: calls)
        await m.installPressed()
        #expect(m.isAskingToReplace)
        #expect(m.replaceButtonTitle == "Replace")
        #expect(calls.all == [[true, false]], "it installed before the owner answered")
    }

    @Test func installShowsTheNewState() async {
        let answers = Mutex([Self.state(.init(kind: "none"), linksHere: false), Self.state()])
        let m = CommandLineToolModel(available: true, home: Self.home) { _, _ in
            answers.withLock { $0.count > 1 ? $0.removeFirst() : $0[0] }
        }
        await m.refresh()
        #expect(m.canInstall)
        await m.install(replace: false)
        #expect(m.lines.first?.mark.symbol == Symbols.allWell)
        #expect(!m.canInstall)
    }

    @Test func nothingIsOfferedWhileWorking() async {
        let gate = AsyncStream<Void>.makeStream()
        let m = CommandLineToolModel(available: true, home: Self.home) { _, _ in
            for await _ in gate.stream { break }
            return Self.state(.init(kind: "none"), linksHere: false)
        }
        let first = Task { await m.refresh() }
        while !m.isWorking { await Task.yield() }
        #expect(m.lines == [NoticeLine(Mark(Symbols.waiting, .neutral), "Checking the allmyram command…")])
        #expect(!m.canInstall)
        gate.continuation.yield()
        await first.value
        #expect(!m.isWorking)
        #expect(m.canInstall)
    }
}
