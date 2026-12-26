// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import HoardFixtures
@testable import HoardKit
import Synchronization
import Testing
@testable import HoardUI

/// The owner key's setup and replacement, with software keys in a temporary
/// directory and a stand-in for the `allmyram` commands.
@MainActor
@Suite struct OwnerKeyTests {
    nonisolated static let socket = "/Users/someone/Library/Application Support/Hoard/agent.sock"
    nonisolated static let otherSocket = "/Users/someone/Library/Containers/agent.sock"

    final class Dir {
        let url = FileManager.default.temporaryDirectory.appendingPathComponent("hoard-ownerkey-ui-\(UUID().uuidString)")
        var owner: URL { url.appendingPathComponent("owner-key") }
        var store: OwnerKeyStore { OwnerKeyStore(directory: url, maker: SoftwareKeyMaker()) }
        deinit { try? FileManager.default.removeItem(at: url) }
    }

    /// Stands in for `allmyram setup-state` and `allmyram init`: it records
    /// each `init` and answers as the commands would, from a laptop state it
    /// keeps.
    final class FakeCLI: Sendable {
        struct Call: Equatable {
            var fingerprint: String
            var newOwner: Bool
        }

        struct Laptop {
            var state: SetupState
            /// `setup-state` fails with this.
            var stateError: String?
            /// `init` fails with this.
            var initError: String?
            /// A failing `init` got far enough to record the new owner.
            var recordsOwnerBeforeFailing = false
            /// After a failing `init`, `setup-state` fails with this.
            var stateErrorAfterFailedInit: String?
            /// Run during a successful `init`, as something else on the Mac might.
            var duringInit: (@Sendable () -> Void)?
            var calls: [Call] = []
        }

        let laptop: Mutex<Laptop>

        init(_ state: SetupState) { laptop = Mutex(Laptop(state: state)) }

        var calls: [Call] { laptop.withLock { $0.calls } }

        func change(_ f: (inout Laptop) -> Void) { laptop.withLock { f(&$0) } }

        func state() throws -> SetupState {
            try laptop.withLock {
                if let e = $0.stateError { throw CLILinkError(e) }
                return $0.state
            }
        }

        func initLaptop(_ fingerprint: String, _ newOwner: Bool) throws -> InitOutcome {
            let (outcome, during): (InitOutcome, (@Sendable () -> Void)?) = try laptop.withLock {
                $0.calls.append(Call(fingerprint: fingerprint, newOwner: newOwner))
                if let e = $0.initError {
                    if $0.recordsOwnerBeforeFailing { $0.state.ownerFingerprint = fingerprint }
                    if let after = $0.stateErrorAfterFailedInit { $0.stateError = after }
                    throw CLILinkError(e)
                }
                let old = $0.state
                $0.state = SetupState(setUp: true, ownerFingerprint: fingerprint, ownerAgentSocket: OwnerKeyTests.socket,
                                      runners: [], sinks: [])
                return (InitOutcome(ownerFingerprint: fingerprint, clientKeyFingerprint: "SHA256:client",
                                    droppedRunners: newOwner ? old.runners : [], droppedSinks: newOwner ? old.sinks : []),
                        $0.duringInit)
            }
            during?()
            return outcome
        }
    }

    nonisolated static func state(setUp: Bool = true, owner: String = "SHA256:old", socket: String = socket,
                                  runners: [String] = ["smaug", "onyx"], sinks: [String] = ["smaug-sink"]) -> SetupState {
        SetupState(setUp: setUp, ownerFingerprint: owner, ownerAgentSocket: socket, runners: runners, sinks: sinks)
    }

    nonisolated static let notSetUp = state(setUp: false, owner: "", socket: "", runners: [], sinks: [])

    func model(_ dir: Dir?, _ cli: FakeCLI, buildPrompts: Bool = true) -> OwnerKeyModel {
        OwnerKeyModel(store: dir?.store, agentSocket: Self.socket, buildPrompts: buildPrompts,
                      state: { try cli.state() }, initLaptop: { try cli.initLaptop($0, $1) })
    }

    func fingerprint(_ key: any OwnerKeySigner) -> String { SSHWire.fingerprint(key.publicKeyX963) }

    /// The owner opens the question and confirms it.
    func confirm(_ m: OwnerKeyModel) async {
        await m.askToReplace()
        await m.confirmReplace()?.value
    }

    /// A laptop set up with an owner key in Hoard that prompts as asked.
    func inHoard(_ dir: Dir, prompts: Bool = true) throws -> (FakeCLI, String) {
        let fp = fingerprint(try dir.store.makeOwner(prompts: prompts))
        return (FakeCLI(Self.state(owner: fp)), fp)
    }

    // MARK: where the key is

    @Test func unknownBeforeTheFirstRefresh() {
        let m = model(Dir(), FakeCLI(Self.notSetUp))
        #expect(m.place == .unknown)
        #expect(!m.needsSetup)
        #expect(m.lines.isEmpty)
        #expect(m.replaceButtonTitle == nil)
    }

    @Test func notSetUp() async {
        let m = model(Dir(), FakeCLI(Self.notSetUp))
        await m.refresh()
        #expect(m.place == .notSetUp)
        #expect(m.needsSetup)
        #expect(m.canSetUp)
        #expect(m.replaceButtonTitle == nil)
        #expect(m.lines == [NoticeLine(Mark(Symbols.attention, .attention), "This laptop is not set up",
                                       detail: "Set it up from Hoard's window.")])
    }

    @Test(arguments: [true, false]) func inHoardWithTheKeysOwnPolicy(prompts: Bool) async throws {
        let dir = Dir()
        let (cli, _) = try inHoard(dir, prompts: prompts)
        // The build's policy is the other one: the key's own is what counts.
        let m = model(dir, cli, buildPrompts: !prompts)
        await m.refresh()
        #expect(m.place == .inHoard(prompts: prompts))
        #expect(!m.needsSetup)
        #expect(!m.canSetUp)
        #expect(m.replaceButtonTitle == "Make a New Owner Key…")
    }

    @Test func lostWhenTheFileIsGarbage() async throws {
        let dir = Dir()
        try FileManager.default.createDirectory(at: dir.url, withIntermediateDirectories: true)
        try Data("not a key".utf8).write(to: dir.owner)
        let m = model(dir, FakeCLI(Self.state()))
        await m.refresh()
        #expect(m.place == .lost)
        #expect(m.replaceButtonTitle == "Make a New Owner Key…")
    }

    @Test func lostWhenTheFileIsMissing() async {
        let m = model(Dir(), FakeCLI(Self.state()))
        await m.refresh()
        #expect(m.place == .lost)
    }

    @Test func lostWhenHoardHoldsADifferentKey() async throws {
        let dir = Dir()
        _ = try dir.store.makeOwner(prompts: true)
        let m = model(dir, FakeCLI(Self.state(owner: "SHA256:someone-else")))
        await m.refresh()
        #expect(m.place == .lost)
    }

    @Test func otherAgent() async throws {
        let dir = Dir()
        // A key in Hoard does not matter while the laptop trusts another agent's.
        _ = try dir.store.makeOwner(prompts: true)
        let m = model(dir, FakeCLI(Self.state(socket: Self.otherSocket)))
        await m.refresh()
        #expect(m.place == .otherAgent(socket: Self.otherSocket))
        #expect(m.replaceButtonTitle == "Move to Hoard…")
    }

    @Test func theFixturesLaptop() async throws {
        let dir = Dir()
        let fp = fingerprint(try dir.store.makeOwner(prompts: true))
        let m = Fixtures.ownerKey(store: dir.store, state: Fixtures.setupState(owner: fp))
        await m.refresh()
        #expect(m.place == .inHoard(prompts: true))
        #expect(m.replaceQuestion.contains("the runners alpha, bravo and charlie, and the sink collector;"))
        await confirm(m)
        #expect(m.outcome == .failed("no allmyram inside Hoard"))
        #expect(m.canCancelReplace)

        let fresh = Fixtures.ownerKey(store: Dir().store, state: Fixtures.setupState(setUp: false))
        await fresh.refresh()
        #expect(fresh.needsSetup)
    }

    @Test func theAppModelHasAnOwnerKeyThatCannotBeMade() async {
        let app = AppModel(store: Fixtures.store(health: Fixtures.healthAllWell, runs: Fixtures.runsAllWell),
                           settings: SettingsModel(path: "", environmentPATH: nil, home: "/nonexistent"))
        await app.ownerKey.refresh()
        #expect(app.ownerKey.place == .unknown)
        #expect(!app.ownerKey.needsSetup)
        #expect(!app.ownerKey.canSetUp)
        #expect(app.ownerKey.replaceButtonTitle == nil)
    }

    @Test func emptySocketIsTheAgentAtSSHAuthSock() async {
        let m = model(Dir(), FakeCLI(Self.state(socket: "")))
        await m.refresh()
        #expect(m.place == .otherAgent(socket: ""))
        #expect(m.lines == [NoticeLine(Mark(Symbols.allWell, .ok), "The owner key is in another ssh-agent",
                                       detail: "The agent at $SSH_AUTH_SOCK")])
    }

    @Test func aFailedRefreshIsUnknownAndNeverTheSetupScreen() async {
        let cli = FakeCLI(Self.notSetUp)
        cli.change { $0.stateError = "allmyram setup-state: client.json: permission denied" }
        let m = model(Dir(), cli)
        await m.refresh()
        #expect(m.place == .unknown)
        #expect(!m.needsSetup)
        #expect(!m.canSetUp)
        #expect(m.lines == [NoticeLine(Mark(Symbols.wrong, .wrong), "Could not read this laptop's setup",
                                       detail: "allmyram setup-state: client.json: permission denied")])
    }

    @Test func aFailedRefreshAfterAGoodOneIsUnknown() async throws {
        let dir = Dir()
        let (cli, _) = try inHoard(dir)
        let m = model(dir, cli)
        await m.refresh()
        cli.change { $0.stateError = "allmyram setup-state: boom" }
        await m.refresh()
        #expect(m.place == .unknown)
        #expect(m.replaceButtonTitle == nil)
    }

    // MARK: a key Hoard can't use just now

    /// A store over `dir` whose keys don't load, as the Secure Enclave's
    /// while the Mac is locked.
    func lockedModel(_ dir: Dir, _ cli: FakeCLI) -> OwnerKeyModel {
        OwnerKeyModel(store: OwnerKeyStore(directory: dir.url, maker: Refusing()), agentSocket: Self.socket,
                      state: { try cli.state() }, initLaptop: { try cli.initLaptop($0, $1) })
    }

    struct Refusing: OwnerKeyMaker {
        static let locked = NSError(domain: NSOSStatusErrorDomain, code: -25308)
        func make(prompts: Bool) throws -> (handle: Data, key: any OwnerKeySigner) {
            try SoftwareKeyMaker().make(prompts: prompts)
        }
        func load(handle: Data, prompts: Bool) throws -> any OwnerKeySigner { throw Self.locked }
    }

    @Test func aKeyThatWontLoadIsThereButUnusableNow() async throws {
        let dir = Dir()
        let (cli, fp) = try inHoard(dir)
        let before = try Data(contentsOf: dir.owner)
        let m = lockedModel(dir, cli)
        await m.refresh()
        let reason = Refusing.locked.localizedDescription
        #expect(m.place == .unusableNow(reason: reason))
        #expect(m.replaceButtonTitle == nil)
        #expect(m.lines == [NoticeLine(Mark(Symbols.attention, .attention), "Hoard can't use the owner key just now",
                                       detail: "Hoard has a key file for \(fp), but could not use it: \(reason). "
                                           + "macOS refuses while the Mac is locked. Hoard keeps the file; close Settings and open it again to look again. "
                                           + "If it stays so with the Mac unlocked, the file may be from another Mac, where it never works: "
                                           + "move owner-key out of Hoard's folder, keeping a copy, and Settings offers a new key.")])
        await m.replace()
        #expect(cli.calls.isEmpty)
        #expect(m.outcome == .failed("Hoard can't use the owner key just now, so it did not replace it: \(reason)."))
        #expect(try Data(contentsOf: dir.owner) == before)

        // Once the key loads again, it is in Hoard.
        let unlocked = model(dir, cli)
        await unlocked.refresh()
        #expect(unlocked.place == .inHoard(prompts: true))
    }

    @Test func setUpLeavesAKeyThatWontLoadAlone() async throws {
        let dir = Dir()
        _ = try dir.store.makeOwner(prompts: true)
        let before = try Data(contentsOf: dir.owner)
        let cli = FakeCLI(Self.notSetUp)
        let m = lockedModel(dir, cli)
        await m.refresh()
        let reason = Refusing.locked.localizedDescription
        #expect(m.lines == [NoticeLine(Mark(Symbols.attention, .attention), "This laptop is not set up",
                                       detail: "Set it up from Hoard's window. Hoard could not use the key it keeps for that: \(reason).")])
        await m.setUp()
        #expect(cli.calls.isEmpty)
        #expect(m.outcome?.isDone == false)
        #expect(try Data(contentsOf: dir.owner) == before)
    }

    // MARK: changes made outside Hoard

    @Test func aSetupFromATerminalRestartsServe() async throws {
        let cli = FakeCLI(Self.notSetUp)
        let m = model(Dir(), cli)
        var changed = 0
        m.onChanged = { changed += 1 }
        await m.refresh()
        #expect(changed == 0)
        #expect(m.showsSetupScreen)
        cli.change { $0.state = Self.state(socket: Self.otherSocket) }
        await m.refresh()
        #expect(changed == 1)
        #expect(!m.showsSetupScreen)
        await m.refresh()
        #expect(changed == 1)
    }

    @Test func anOwnerKeyReplacedFromATerminalRestartsServe() async throws {
        let dir = Dir()
        let (cli, _) = try inHoard(dir)
        let m = model(dir, cli)
        var changed = 0
        m.onChanged = { changed += 1 }
        await m.refresh()
        cli.change { $0.state = Self.state(owner: "SHA256:elsewhere", socket: Self.otherSocket) }
        await m.refresh()
        #expect(changed == 1)
    }

    @Test func readsThatFindNothingNewRestartNothing() async throws {
        let dir = Dir()
        let (cli, _) = try inHoard(dir)
        let m = model(dir, cli)
        var changed = 0
        m.onChanged = { changed += 1 }
        for _ in 0..<3 { await m.refresh() }
        // A failed read in between is no change either.
        cli.change { $0.stateError = "allmyram setup-state: boom" }
        await m.refresh()
        cli.change { $0.stateError = nil }
        await m.refresh()
        #expect(changed == 0)
    }

    @Test func aLaptopResetAndSetUpAgainRestartsServeOnce() async throws {
        let dir = Dir()
        let (cli, fp) = try inHoard(dir)
        let m = model(dir, cli)
        var changed = 0
        m.onChanged = { changed += 1 }
        await m.refresh()
        cli.change { $0.state = Self.notSetUp }
        await m.refresh()
        #expect(changed == 0)
        cli.change { $0.state = Self.state(owner: fp) }
        await m.refresh()
        #expect(changed == 1)
    }

    // MARK: the Settings lines

    @Test func inHoardLinesSayWhetherItPrompts() async throws {
        let dir = Dir()
        let (cli, fp) = try inHoard(dir, prompts: true)
        let m = model(dir, cli, buildPrompts: true)
        await m.refresh()
        #expect(m.lines == [
            NoticeLine(Mark(Symbols.allWell, .ok), "The owner key is in Hoard", detail: "\(fp), in this Mac's Secure Enclave"),
            NoticeLine(Mark(Symbols.certificate, .neutral), "macOS asks you to approve each signature"),
            NoticeLine(Mark(Symbols.certificate, .neutral), "A new owner key would ask too"),
        ])
    }

    @Test func linesSayWhetherANewKeyWouldPrompt() async throws {
        let dir = Dir()
        let (cli, _) = try inHoard(dir, prompts: true)
        let m = model(dir, cli, buildPrompts: false)
        await m.refresh()
        #expect(m.lines.dropFirst().map(\.text) == [
            "macOS asks you to approve each signature",
            "A new owner key would not ask you to approve its signatures",
        ])

        let quiet = Dir()
        let (quietCLI, _) = try inHoard(quiet, prompts: false)
        let q = model(quiet, quietCLI, buildPrompts: true)
        await q.refresh()
        #expect(q.lines.dropFirst().map(\.text) == [
            "Nothing asks you to approve its signatures",
            "A new owner key would ask you to approve each signature",
        ])

        let same = model(quiet, quietCLI, buildPrompts: false)
        await same.refresh()
        #expect(same.lines.last?.text == "A new owner key would not ask either")
    }

    @Test func lostLinesSayWhatANewKeyWouldDo() async {
        let m = model(Dir(), FakeCLI(Self.state()), buildPrompts: false)
        await m.refresh()
        #expect(m.lines == [
            NoticeLine(Mark(Symbols.wrong, .wrong), "The owner key is lost",
                       detail: "Hoard has no key for SHA256:old. Make a new owner key, then rejoin each runner and the sink."),
            NoticeLine(Mark(Symbols.certificate, .neutral), "A new owner key would not ask you to approve its signatures"),
        ])
    }

    @Test func otherAgentLinesSayNothingOfPrompting() async {
        let m = model(Dir(), FakeCLI(Self.state(socket: Self.otherSocket)))
        await m.refresh()
        #expect(m.lines == [NoticeLine(Mark(Symbols.allWell, .ok), "The owner key is in another ssh-agent",
                                       detail: "Its socket is \(Self.otherSocket)")])
        for line in m.lines {
            #expect(!line.text.contains("ask") && !(line.detail ?? "").contains("ask"))
        }
    }

    // MARK: first setup

    @Test func setUpMakesKeyAndRunsInit() async throws {
        let dir = Dir()
        let cli = FakeCLI(Self.notSetUp)
        let m = model(dir, cli)
        var changed = 0
        m.onChanged = { changed += 1 }
        await m.refresh()
        await m.setUp()
        let owner = try #require(dir.store.owner)
        let fp = fingerprint(owner)
        #expect(owner.prompts)
        #expect(cli.calls == [.init(fingerprint: fp, newOwner: false)])
        #expect(m.outcome == .done(InitOutcome(ownerFingerprint: fp, clientKeyFingerprint: "SHA256:client",
                                                droppedRunners: [], droppedSinks: [])))
        #expect(changed == 1)
        #expect(m.place == .inHoard(prompts: true))
        #expect(!m.needsSetup)
        #expect(!m.isWorking)
        #expect(m.outcomeLines == [
            NoticeLine(Mark(Symbols.allWell, .ok), "This laptop is set up"),
            NoticeLine(Mark(Symbols.certificate, .neutral), "Owner key", detail: fp),
            NoticeLine(Mark(Symbols.certificate, .neutral), "Client key", detail: "SHA256:client"),
            NoticeLine(Mark(Symbols.runnerUp, .neutral), "Next, add a runner", commands: CodeText([
                .words("Run "), .command("allmyram invite"), .words(" in a terminal, then paste the invite into "),
                .command("sudo allmyram-warden install --name NAME --join"), .words(" on the runner ("),
                .command("allmyram install --name NAME --join"), .words(" on a Mac)."),
            ])),
        ])
        #expect(m.outcomeLines.last?.detail == "Run `allmyram invite` in a terminal, then paste the invite into `sudo allmyram-warden install --name NAME --join` on the runner (`allmyram install --name NAME --join` on a Mac).")
    }

    /// The setup screen stays up to show its result until Done.
    @Test func theSetupScreenShowsItsResultUntilDone() async throws {
        let m = model(Dir(), FakeCLI(Self.notSetUp))
        #expect(!m.showsSetupScreen)
        await m.refresh()
        #expect(m.showsSetupScreen)
        await m.setUp()
        #expect(!m.needsSetup)
        #expect(m.showsSetupScreen)
        #expect(m.outcome?.isDone == true)
        m.finishSetup()
        #expect(!m.showsSetupScreen)
        #expect(m.outcome == nil)
        #expect(m.outcomeLines.isEmpty)
    }

    @Test func aFailedSetUpKeepsTheSetupScreenAndDoneIsNotNeeded() async throws {
        let cli = FakeCLI(Self.notSetUp)
        cli.change { $0.initError = "allmyram init: no" }
        let m = model(Dir(), cli)
        await m.refresh()
        await m.setUp()
        #expect(m.showsSetupScreen)
        cli.change { $0.initError = nil }
        await m.setUp()
        m.finishSetup()
        #expect(!m.showsSetupScreen)
    }

    @Test func setUpUsesTheBuildsPolicyForANewKey() async throws {
        let dir = Dir()
        let m = model(dir, FakeCLI(Self.notSetUp), buildPrompts: false)
        await m.refresh()
        await m.setUp()
        #expect(try #require(dir.store.owner).prompts == false)
        #expect(m.place == .inHoard(prompts: false))
    }

    @Test func setUpFailureKeepsKey() async throws {
        let dir = Dir()
        let cli = FakeCLI(Self.notSetUp)
        cli.change { $0.initError = "allmyram init: the owner key refused to sign" }
        let m = model(dir, cli)
        var changed = 0
        m.onChanged = { changed += 1 }
        await m.refresh()
        await m.setUp()
        #expect(m.outcome == .failed("allmyram init: the owner key refused to sign"))
        #expect(m.outcomeLines == [NoticeLine(Mark(Symbols.wrong, .wrong), "Setup did not finish",
                                              detail: "allmyram init: the owner key refused to sign")])
        #expect(m.setupButtonTitle == "Try Again")
        #expect(m.needsSetup)
        #expect(changed == 0)
        let fp = fingerprint(try #require(dir.store.owner))

        cli.change { $0.initError = nil }
        await m.setUp()
        #expect(cli.calls == [.init(fingerprint: fp, newOwner: false), .init(fingerprint: fp, newOwner: false)])
        #expect(m.outcome?.isDone == true)
        #expect(changed == 1)
    }

    @Test func setUpReusesAKeyThatLoadsWhateverItsPolicy() async throws {
        let dir = Dir()
        let fp = fingerprint(try dir.store.makeOwner(prompts: false))
        let cli = FakeCLI(Self.notSetUp)
        let m = model(dir, cli, buildPrompts: true)
        await m.refresh()
        await m.setUp()
        #expect(cli.calls == [.init(fingerprint: fp, newOwner: false)])
        #expect(m.place == .inHoard(prompts: false))
    }

    @Test func setUpFailsWhenTheKeyFileCannotBeRead() async throws {
        let dir = Dir()
        _ = try dir.store.makeOwner(prompts: true)
        try FileManager.default.setAttributes([.posixPermissions: 0o000], ofItemAtPath: dir.owner.path)
        defer { try? FileManager.default.setAttributes([.posixPermissions: 0o600], ofItemAtPath: dir.owner.path) }
        let cli = FakeCLI(Self.notSetUp)
        let m = model(dir, cli)
        await m.refresh()
        await m.setUp()
        #expect(cli.calls.isEmpty)
        guard case .failed(let text)? = m.outcome else {
            Issue.record("setUp with an unreadable key file should fail, got \(String(describing: m.outcome))")
            return
        }
        #expect(text.hasPrefix("Hoard could not make the owner key: "))
    }

    @Test func setupParagraphDescribesTheKeyItWillUse() async throws {
        let asks = "Hoard keeps allmyram's owner key in this Mac's Secure Enclave. The key never leaves this Mac. macOS asks for your password, Touch ID or Apple Watch each time it signs."
        let quiet = "Hoard keeps allmyram's owner key in this Mac's Secure Enclave. The key never leaves this Mac, and nothing asks you to approve its use."

        let fresh = model(Dir(), FakeCLI(Self.notSetUp), buildPrompts: true)
        await fresh.refresh()
        #expect(fresh.setupParagraph == asks)

        let freshQuiet = model(Dir(), FakeCLI(Self.notSetUp), buildPrompts: false)
        await freshQuiet.refresh()
        #expect(freshQuiet.setupParagraph == quiet)

        // A key left by an earlier attempt is the one Set Up will use.
        let dir = Dir()
        _ = try dir.store.makeOwner(prompts: false)
        let kept = model(dir, FakeCLI(Self.notSetUp), buildPrompts: true)
        await kept.refresh()
        #expect(kept.setupParagraph == quiet)

        #expect(fresh.setupTitle == "Set up this laptop")
        #expect(fresh.setupButtonTitle == "Set Up")
        #expect(fresh.setupAlternative.plain == "Already keep an owner key in an ssh-agent?\nRun `allmyram init --owner-key …` in a terminal instead.")
        #expect(fresh.setupLines.isEmpty)
    }

    // MARK: no key store

    @Test func noStoreOffersNothing() async {
        let cli = FakeCLI(Self.notSetUp)
        let m = model(nil, cli)
        await m.refresh()
        #expect(m.needsSetup)
        #expect(!m.canSetUp)
        let why = NoticeLine(Mark(Symbols.attention, .attention), "This copy of Hoard can't hold the owner key",
                             detail: "Only Hoard.app keeps the owner key, so it can't set up this laptop or replace the key.")
        #expect(m.setupLines == [why])
        await m.setUp()
        #expect(cli.calls.isEmpty)
        #expect(m.outcome == nil)

        let other = model(nil, FakeCLI(Self.state(socket: Self.otherSocket)))
        await other.refresh()
        #expect(other.replaceButtonTitle == nil)
        #expect(other.lines.last == why)
        await other.confirmReplace()?.value
        #expect(other.outcome == nil)
    }

    /// A second Hoard, whose agent found the first serving the key, says
    /// so in place of "can't hold the owner key", and offers nothing.
    @Test func aSecondHoardSaysAnotherServesTheKey() async {
        let why = NoticeLine(Mark(Symbols.attention, .attention), "Another copy of Hoard was running Hoard's agent when this one opened",
                             detail: "Only that copy can set up this laptop or replace the owner key. If it has quit, open this one again.")
        let fresh = OwnerKeyModel(store: nil, agent: .anotherHoard, agentSocket: Self.socket,
                                  state: { Self.notSetUp }, initLaptop: { _, _ in throw CLILinkError("unused") })
        await fresh.refresh()
        #expect(!fresh.canSetUp)
        #expect(fresh.setupLines == [why])

        let held = OwnerKeyModel(store: nil, agent: .anotherHoard, agentSocket: Self.socket,
                                 state: { Self.state(owner: "SHA256:owner") }, initLaptop: { _, _ in throw CLILinkError("unused") })
        await held.refresh()
        #expect(held.replaceButtonTitle == nil)
        #expect(held.lines == [why])

        // With the key in another agent, that row stays and this one follows.
        let elsewhere = OwnerKeyModel(store: nil, agent: .anotherHoard, agentSocket: Self.socket,
                                      state: { Self.state(socket: Self.otherSocket) }, initLaptop: { _, _ in throw CLILinkError("unused") })
        await elsewhere.refresh()
        #expect(elsewhere.lines.map(\.text) == ["The owner key is in another ssh-agent", why.text])
    }

    /// An agent that could not start gives its reason, as a sentence.
    @Test func aFailedAgentSaysWhy() async {
        let why = NoticeLine(Mark(Symbols.wrong, .wrong), "Hoard could not serve the owner key",
                             detail: "The agent socket's path is 130 bytes, over macOS's limit of 103: /x. "
                                 + "Hoard can't set up this laptop or replace the key until it is opened again.")
        let m = OwnerKeyModel(store: nil, agent: .failed("the agent socket's path is 130 bytes, over macOS's limit of 103: /x"),
                              agentSocket: Self.socket, state: { Self.state(owner: "SHA256:owner") },
                              initLaptop: { _, _ in throw CLILinkError("unused") })
        await m.refresh()
        #expect(m.replaceButtonTitle == nil)
        #expect(m.lines == [why])
        #expect(m.setupLines == [why])

        // A reason that is already a sentence keeps its one full stop.
        let denied = OwnerKeyModel(store: nil, agent: .failed("Permission denied."), agentSocket: Self.socket,
                                   state: { Self.notSetUp }, initLaptop: { _, _ in throw CLILinkError("unused") })
        #expect(denied.setupLines.first?.detail
            == "Permission denied. Hoard can't set up this laptop or replace the key until it is opened again.")
    }

    // MARK: replacement

    @Test func replaceQuestionNamesRunnersAndSinks() async throws {
        let dir = Dir()
        let (cli, fp) = try inHoard(dir)
        let m = model(dir, cli)
        await m.refresh()
        #expect(m.replaceQuestion == "Hoard will make a new owner key and set this laptop up with it, in place of the owner key \(fp). This laptop will drop the runners smaug and onyx, and the sink smaug-sink; rejoin each one afterwards.")
        #expect(m.replaceConfirmTitle == "Make New Key")

        cli.change { $0.state.runners = ["smaug", "onyx", "alpha"]; $0.state.sinks = [] }
        await m.refresh()
        #expect(m.replaceQuestion.contains("the runners smaug, onyx and alpha; rejoin"))

        cli.change { $0.state.runners = []; $0.state.sinks = [] }
        await m.refresh()
        #expect(m.replaceQuestion == "Hoard will make a new owner key and set this laptop up with it, in place of the owner key \(fp). No runners or sinks have joined, so nothing will be dropped.")
    }

    @Test func moveToHoardQuestion() async {
        let m = model(Dir(), FakeCLI(Self.state(socket: Self.otherSocket, runners: ["smaug"], sinks: [])))
        await m.refresh()
        #expect(m.replaceQuestion == "Hoard will make a new owner key in this Mac's Secure Enclave and set this laptop up with it, in place of the key SHA256:old in the other ssh-agent. This laptop will drop the runner smaug; rejoin each one afterwards.")
        #expect(m.replaceConfirmTitle == "Move to Hoard")
    }

    /// The question names the owner key it covers from the same snapshot as
    /// its lists, so a later read changes none of them.
    @Test func theQuestionNamesTheOwnerKeyItWasAskedFor() async throws {
        let dir = Dir()
        let (cli, fp) = try inHoard(dir)
        let m = model(dir, cli)
        await m.askToReplace()
        cli.change { $0.state.ownerFingerprint = "SHA256:someone-else" }
        await m.refresh()
        #expect(m.replaceQuestion.contains("in place of the owner key \(fp)."))
    }

    @Test func dismissingTheQuestionThenConfirmingRunsNothing() async throws {
        let dir = Dir()
        let (cli, _) = try inHoard(dir)
        let m = model(dir, cli)
        await m.askToReplace()
        m.isAskingToReplace = false
        // The dismissal takes effect once this turn is over.
        await m.pendingDismissal?.value
        await m.confirmReplace()?.value
        #expect(cli.calls.isEmpty)
        #expect(m.outcome == nil)
        // Nothing was agreed: Try Again only asks.
        await m.replace()
        #expect(cli.calls.isEmpty)
        #expect(m.isAskingToReplace)
    }

    /// The owner key became a leftover candidate behind Hoard's back, and
    /// the question named it: that is what the owner agreed to.
    @Test func aCandidateTheQuestionNamedAsOwnerIsAgreedTo() async throws {
        let dir = Dir()
        let (cli, _) = try inHoard(dir)
        let candidateFP = fingerprint(try dir.store.makeCandidate(prompts: true))
        cli.change { $0.state.ownerFingerprint = candidateFP }
        let m = model(dir, cli)
        await m.askToReplace()
        // Hoard reuses that key, so the question says it finishes with it.
        #expect(m.replaceQuestion == "Hoard will finish setting this laptop up with the new owner key \(candidateFP). This laptop will drop the runners smaug and onyx, and the sink smaug-sink; rejoin each one afterwards.")
        // Its button makes no new key either.
        #expect(m.replaceConfirmTitle == "Finish Setup")
        await m.confirmReplace()?.value
        #expect(cli.calls == [.init(fingerprint: candidateFP, newOwner: true)])
    }

    /// Confirming with no question open starts nothing, and says so, so the
    /// view opens no sheet.
    @Test func confirmingWithNoQuestionStartsNothing() async throws {
        let dir = Dir()
        let (cli, _) = try inHoard(dir)
        let m = model(dir, cli)
        await m.refresh()
        #expect(m.confirmReplace() == nil)
        #expect(!m.isWorking)
        await m.askToReplace()
        let started = try #require(m.confirmReplace())
        await started.value
        #expect(cli.calls.count == 1)
    }

    /// The question named the original owner and the laptop moved to the
    /// candidate before the first init: nothing runs, and it asks again.
    @Test func theFirstInitNeedsTheOwnerTheQuestionNamed() async throws {
        let dir = Dir()
        let (cli, _) = try inHoard(dir)
        let candidateFP = fingerprint(try dir.store.makeCandidate(prompts: true))
        let m = model(dir, cli)
        await m.askToReplace()
        cli.change { $0.state.ownerFingerprint = candidateFP }
        await m.confirmReplace()?.value
        #expect(cli.calls.isEmpty)
        #expect(m.outcome == .failed("This laptop's runners, sinks or owner key have changed since you confirmed. Try Again to see what it would drop now."))
        await m.replace()
        #expect(cli.calls.isEmpty)
        #expect(m.isAskingToReplace)
    }

    @Test func replacePromotesOnSuccess() async throws {
        let dir = Dir()
        let (cli, oldFP) = try inHoard(dir)
        let m = model(dir, cli, buildPrompts: false)
        var changed = 0
        m.onChanged = { changed += 1 }
        await m.refresh()
        await confirm(m)
        let owner = try #require(dir.store.owner)
        let newFP = fingerprint(owner)
        #expect(newFP != oldFP)
        #expect(owner.prompts == false)
        #expect(cli.calls == [.init(fingerprint: newFP, newOwner: true)])
        #expect(dir.store.candidate == nil)
        #expect(m.place == .inHoard(prompts: false))
        #expect(changed == 1)
        #expect(m.outcome == .done(InitOutcome(ownerFingerprint: newFP, clientKeyFingerprint: "SHA256:client",
                                                droppedRunners: ["smaug", "onyx"], droppedSinks: ["smaug-sink"])))
        #expect(m.rejoinSteps.map(\.plain) == [
            "Rejoin smaug: run `allmyram invite` here, then paste the invite into `sudo allmyram-warden install --name smaug --join` on smaug (`allmyram install --name smaug --join` on a Mac).",
            "Rejoin onyx: run `allmyram invite` here, then paste the invite into `sudo allmyram-warden install --name onyx --join` on onyx (`allmyram install --name onyx --join` on a Mac).",
            "Rejoin the sink smaug-sink: run `allmyram invite --sink` here, then paste the invite into `sudo allmyram-warden install --role sink --name smaug-sink --join` on smaug-sink (`allmyram install --role sink --name smaug-sink --join` on a Mac).",
        ])
        #expect(m.outcomeLines.first == NoticeLine(Mark(Symbols.allWell, .ok), "Hoard holds the new owner key"))
    }

    // MARK: what the owner confirmed

    /// Try Again with nothing confirmed only puts the question.
    @Test func replaceWithoutAConfirmationOnlyAsks() async throws {
        let dir = Dir()
        let (cli, _) = try inHoard(dir)
        let m = model(dir, cli)
        await m.refresh()
        await m.replace()
        #expect(cli.calls.isEmpty)
        #expect(dir.store.candidate == nil)
        #expect(m.isAskingToReplace)
    }

    /// Showing the question and dismissing it never lets `init` run.
    @Test func dismissingTheQuestionThenTryAgainRunsNothing() async throws {
        let dir = Dir()
        let (cli, _) = try inHoard(dir)
        let m = model(dir, cli)
        await m.refresh()
        await m.askToReplace()
        #expect(m.isAskingToReplace)
        m.isAskingToReplace = false
        await m.replace()
        #expect(cli.calls.isEmpty)
    }

    /// A runner joins between a failed `init` and Try Again: nothing runs
    /// until the owner confirms a question that names it.
    @Test func aRunnerJoiningAfterAFailureNeedsConfirmingAgain() async throws {
        let dir = Dir()
        let (cli, _) = try inHoard(dir)
        cli.change { $0.initError = "allmyram init: no" }
        let m = model(dir, cli)
        await m.refresh()
        await confirm(m)
        #expect(cli.calls.count == 1)

        cli.change {
            $0.initError = nil
            $0.state.runners.append("alpha")
        }
        await m.replace()
        #expect(cli.calls.count == 1)
        #expect(m.outcome == .failed("This laptop's runners, sinks or owner key have changed since you confirmed. Try Again to see what it would drop now."))
        await m.replace()
        #expect(cli.calls.count == 1)
        #expect(m.isAskingToReplace)
        #expect(m.replaceQuestion.contains("the runners smaug, onyx and alpha,"))

        await confirm(m)
        #expect(cli.calls.count == 2)
        #expect(m.outcome?.isDone == true)
    }

    /// A runner leaving drops nothing unconfirmed: Try Again goes ahead.
    @Test func fewerRunnersThanConfirmedNeedNoNewQuestion() async throws {
        let dir = Dir()
        let (cli, _) = try inHoard(dir)
        cli.change { $0.initError = "allmyram init: no" }
        let m = model(dir, cli)
        await m.refresh()
        await confirm(m)
        cli.change {
            $0.initError = nil
            $0.state.runners = ["smaug"]
        }
        await m.replace()
        #expect(cli.calls.count == 2)
        #expect(m.outcome?.isDone == true)
    }

    @Test func tryAgainWhenTheLaptopCannotBeReadRunsNothing() async throws {
        let dir = Dir()
        let (cli, _) = try inHoard(dir)
        cli.change { $0.initError = "allmyram init: no" }
        let m = model(dir, cli)
        await m.refresh()
        await confirm(m)
        cli.change {
            $0.initError = nil
            $0.stateError = "allmyram setup-state: boom"
        }
        await m.replace()
        #expect(cli.calls.count == 1)
        #expect(m.outcome == .failed("allmyram setup-state: boom"))
    }

    @Test func confirmingWhenTheLaptopCannotBeReadRunsNothing() async throws {
        let dir = Dir()
        let (cli, _) = try inHoard(dir)
        let m = model(dir, cli)
        await m.askToReplace()
        cli.change { $0.stateError = "allmyram setup-state: boom" }
        await m.confirmReplace()?.value
        #expect(cli.calls.isEmpty)
        #expect(m.outcome == .failed("allmyram setup-state: boom"))
    }

    @Test func theHappyPathRunsInitOnce() async throws {
        let dir = Dir()
        let (cli, _) = try inHoard(dir)
        let m = model(dir, cli)
        await m.askToReplace()
        await m.confirmReplace()?.value
        #expect(cli.calls.count == 1)
        #expect(m.outcome?.isDone == true)
        #expect(!m.isAskingToReplace)
    }

    /// Reopening the question clears the last result, so the sheet starts clean.
    @Test func askingClearsAnOldOutcome() async throws {
        let dir = Dir()
        let (cli, _) = try inHoard(dir)
        let m = model(dir, cli)
        await m.refresh()
        await confirm(m)
        #expect(m.outcome != nil)
        await m.askToReplace()
        #expect(m.outcome == nil)
        #expect(m.outcomeLines.isEmpty)
        #expect(m.rejoinSteps.isEmpty)
    }

    /// The question shows what it showed when opened, and confirming agrees
    /// to that, not to what a later read found.
    @Test func confirmingAgreesToWhatTheQuestionShowed() async throws {
        let dir = Dir()
        let (cli, _) = try inHoard(dir)
        let m = model(dir, cli)
        await m.askToReplace()
        let asked = m.replaceQuestion
        cli.change { $0.state.runners.append("alpha") }
        await m.refresh()
        #expect(m.replaceQuestion == asked)
        await m.confirmReplace()?.value
        #expect(cli.calls.isEmpty)
        #expect(m.outcome == .failed("This laptop's runners, sinks or owner key have changed since you confirmed. Try Again to see what it would drop now."))
    }

    @Test func confirmingWithoutTheQuestionDoesNothing() async throws {
        let dir = Dir()
        let (cli, _) = try inHoard(dir)
        let m = model(dir, cli)
        await m.refresh()
        await m.confirmReplace()?.value
        #expect(cli.calls.isEmpty)
        #expect(m.outcome == nil)
        // A confirmation is used once.
        await confirm(m)
        await m.confirmReplace()?.value
        #expect(cli.calls.count == 1)
    }

    /// Asking to replace while the setup screen still shows its result
    /// finishes that result, so the replacement's outcome never lands there.
    @Test func askingToReplaceFinishesTheSetupResult() async throws {
        let cli = FakeCLI(Self.notSetUp)
        let m = model(Dir(), cli)
        await m.refresh()
        await m.setUp()
        #expect(m.showsSetupScreen)
        await m.askToReplace()
        #expect(m.isAskingToReplace)
        #expect(!m.showsSetupScreen)
        #expect(m.outcome == nil)
        await m.confirmReplace()?.value
        #expect(!m.showsSetupScreen)
        #expect(m.outcomeLines.first?.text == "Hoard holds the new owner key")
    }

    // MARK: the dialog's hand-off

    /// The confirm button's action runs before SwiftUI puts the binding down.
    @Test func confirmThenBindingDownRunsInitOnce() async throws {
        let dir = Dir()
        let (cli, _) = try inHoard(dir)
        let m = model(dir, cli)
        await m.askToReplace()
        let work = m.confirmReplace()
        m.isAskingToReplace = false
        await work?.value
        await m.pendingDismissal?.value
        #expect(cli.calls.count == 1)
        #expect(m.outcome?.isDone == true)
    }

    /// SwiftUI puts the binding down, then runs the button's action, in the
    /// same turn.
    @Test func bindingDownThenConfirmRunsInitOnce() async throws {
        let dir = Dir()
        let (cli, _) = try inHoard(dir)
        let m = model(dir, cli)
        await m.askToReplace()
        m.isAskingToReplace = false
        let work = m.confirmReplace()
        await work?.value
        await m.pendingDismissal?.value
        #expect(cli.calls.count == 1)
        #expect(m.outcome?.isDone == true)
    }

    /// Try Again while a question is open, and the laptop can't be read:
    /// the stale question closes and the error shows.
    @Test func askingAgainThatFailsClosesTheOpenQuestion() async throws {
        let dir = Dir()
        let (cli, _) = try inHoard(dir)
        let m = model(dir, cli)
        await m.askToReplace()
        #expect(m.isAskingToReplace)
        cli.change { $0.stateError = "allmyram setup-state: boom" }
        await m.replace()
        #expect(!m.isAskingToReplace)
        #expect(m.outcome == .failed("allmyram setup-state: boom"))
        await m.confirmReplace()?.value
        #expect(cli.calls.isEmpty)
    }

    /// Confirming takes the model at once: a Try Again in the same turn does
    /// nothing, and the returned task ends with the replacement's outcome.
    @Test func confirmingReservesTheReplacement() async throws {
        let dir = Dir()
        let (cli, _) = try inHoard(dir)
        let m = model(dir, cli)
        await m.askToReplace()
        let work = m.confirmReplace()
        #expect(m.isWorking)
        await m.replace()
        await work?.value
        #expect(cli.calls.count == 1)
        #expect(m.outcome?.isDone == true)
    }

    /// A dismissal's deferred drop never touches a question opened after it.
    @Test func aDismissalDoesNotDropALaterQuestion() async throws {
        let dir = Dir()
        let (cli, _) = try inHoard(dir)
        let m = model(dir, cli)
        await m.askToReplace()
        m.isAskingToReplace = false
        let dismissal = m.pendingDismissal
        await m.askToReplace()
        await dismissal?.value
        await m.confirmReplace()?.value
        #expect(cli.calls.count == 1)
    }

    /// Opening a new question withdraws the agreement to the old one.
    @Test func askingAgainWithdrawsAnOlderConfirmation() async throws {
        let dir = Dir()
        let (cli, _) = try inHoard(dir)
        cli.change { $0.initError = "allmyram init: no" }
        let m = model(dir, cli)
        await confirm(m)
        #expect(cli.calls.count == 1)
        cli.change { $0.initError = nil }
        await m.askToReplace()
        m.isAskingToReplace = false
        await m.pendingDismissal?.value
        await m.replace()
        #expect(cli.calls.count == 1)
        #expect(m.isAskingToReplace)
    }

    /// Try Again that can only ask, but can't, says why nothing happened.
    @Test func tryAgainThatCannotAskSaysWhy() async throws {
        let dir = Dir()
        let (cli, _) = try inHoard(dir)
        cli.change { $0.initError = "allmyram init: no" }
        let m = model(dir, cli)
        await confirm(m)
        cli.change {
            $0.initError = nil
            $0.state.runners.append("alpha")
        }
        await m.replace()
        #expect(cli.calls.count == 1)
        cli.change { $0.stateError = "allmyram setup-state: boom" }
        await m.replace()
        #expect(cli.calls.count == 1)
        #expect(!m.isAskingToReplace)
        #expect(m.outcome == .failed("allmyram setup-state: boom"))

        cli.change {
            $0.stateError = nil
            $0.state = Self.notSetUp
        }
        await m.replace()
        #expect(cli.calls.count == 1)
        #expect(!m.isAskingToReplace)
        #expect(m.outcome == .failed("This laptop is not set up any more, so there is no owner key to replace."))
    }

    @Test func noCancelOutsideAReplacement() async throws {
        let dir = Dir()
        let (cli, _) = try inHoard(dir)
        _ = try dir.store.makeCandidate(prompts: true)
        let m = model(dir, cli)
        await m.refresh()
        #expect(!m.canCancelReplace)
        await m.cancelReplace()
        #expect(dir.store.candidate != nil)
    }

    @Test func replaceFromAnotherAgentAndFromALostKey() async throws {
        let other = Dir()
        let otherCLI = FakeCLI(Self.state(socket: Self.otherSocket))
        let m = model(other, otherCLI)
        await m.refresh()
        await confirm(m)
        let fp = fingerprint(try #require(other.store.owner))
        #expect(otherCLI.calls == [.init(fingerprint: fp, newOwner: true)])
        #expect(m.place == .inHoard(prompts: true))

        let lost = Dir()
        let lostCLI = FakeCLI(Self.state())
        let l = model(lost, lostCLI)
        await l.refresh()
        await confirm(l)
        let lostFP = fingerprint(try #require(lost.store.owner))
        #expect(lostCLI.calls == [.init(fingerprint: lostFP, newOwner: true)])
        #expect(l.place == .inHoard(prompts: true))
    }

    @Test func replaceFailureKeepsOldOwner() async throws {
        let dir = Dir()
        let (cli, oldFP) = try inHoard(dir)
        cli.change { $0.initError = "allmyram init: the owner key refused to sign" }
        let m = model(dir, cli)
        var changed = 0
        m.onChanged = { changed += 1 }
        await m.refresh()
        await confirm(m)
        #expect(m.outcome == .failed("allmyram init: the owner key refused to sign"))
        #expect(m.outcomeLines == [NoticeLine(Mark(Symbols.wrong, .wrong), "The owner key was not replaced",
                                              detail: "allmyram init: the owner key refused to sign")])
        #expect(fingerprint(try #require(dir.store.owner)) == oldFP)
        let candidateFP = fingerprint(try #require(dir.store.candidate))
        #expect(m.canCancelReplace)
        #expect(changed == 0)
        #expect(m.rejoinSteps.isEmpty)

        // Try Again offers the same new key.
        await m.replace()
        #expect(cli.calls == [.init(fingerprint: candidateFP, newOwner: true), .init(fingerprint: candidateFP, newOwner: true)])

        await m.cancelReplace()
        #expect(dir.store.candidate == nil)
        #expect(fingerprint(try #require(dir.store.owner)) == oldFP)
        #expect(m.outcome == nil)
        #expect(!m.canCancelReplace)
    }

    @Test func noCancelOnceOwnerPubNamesCandidate() async throws {
        let dir = Dir()
        let (cli, oldFP) = try inHoard(dir)
        cli.change {
            $0.initError = "allmyram init: the owner key refused to sign"
            $0.recordsOwnerBeforeFailing = true
        }
        let m = model(dir, cli)
        await m.refresh()
        await confirm(m)
        let candidateFP = fingerprint(try #require(dir.store.candidate))
        #expect(!m.canCancelReplace)
        // The laptop names the candidate, which Hoard still holds.
        #expect(m.place == .inHoard(prompts: true))
        #expect(m.outcomeLines.last == NoticeLine(Mark(Symbols.attention, .attention), "This laptop already trusts the new key",
                                                  detail: "Try Again to finish. Cancelling now would lose the key it trusts."))

        await m.cancelReplace()
        #expect(dir.store.candidate != nil)
        #expect(fingerprint(try #require(dir.store.owner)) == oldFP)

        cli.change { $0.initError = nil }
        await m.replace()
        #expect(cli.calls.last == .init(fingerprint: candidateFP, newOwner: true))
        #expect(fingerprint(try #require(dir.store.owner)) == candidateFP)
        #expect(dir.store.candidate == nil)
        #expect(m.outcome?.isDone == true)
    }

    @Test func noCancelWhenTheStateCannotBeReadAfterAFailure() async throws {
        let dir = Dir()
        let (cli, _) = try inHoard(dir)
        cli.change {
            $0.initError = "allmyram init: no"
            $0.stateErrorAfterFailedInit = "allmyram setup-state: boom"
        }
        let m = model(dir, cli)
        await m.refresh()
        await confirm(m)
        #expect(cli.calls.count == 1)
        #expect(!m.canCancelReplace)
        await m.cancelReplace()
        #expect(dir.store.candidate != nil)
    }

    @Test func cancelReadsTheStateAgainBeforeDiscarding() async throws {
        let dir = Dir()
        let (cli, _) = try inHoard(dir)
        cli.change { $0.initError = "allmyram init: no" }
        let m = model(dir, cli)
        await m.refresh()
        await confirm(m)
        #expect(m.canCancelReplace)
        // Something else finished the replacement since.
        let candidateFP = fingerprint(try #require(dir.store.candidate))
        cli.change { $0.state.ownerFingerprint = candidateFP }
        await m.cancelReplace()
        #expect(dir.store.candidate != nil)
        #expect(!m.canCancelReplace)
        #expect(m.outcome == .failed("Hoard kept the new key, because this laptop now trusts it."))
    }

    /// A candidate that can no longer be read is left alone, and Cancel
    /// says so rather than that the laptop trusts it.
    @Test func aCancelThatCannotReadTheNewKeyLeavesIt() async throws {
        let dir = Dir()
        let (cli, _) = try inHoard(dir)
        cli.change { $0.initError = "allmyram init: no" }
        let m = model(dir, cli)
        await m.refresh()
        await confirm(m)
        #expect(m.canCancelReplace)
        let file = dir.url.appendingPathComponent("owner-key.new")
        try FileManager.default.setAttributes([.posixPermissions: 0o000], ofItemAtPath: file.path)
        defer { try? FileManager.default.setAttributes([.posixPermissions: 0o600], ofItemAtPath: file.path) }
        await m.cancelReplace()
        #expect(FileManager.default.fileExists(atPath: file.path))
        #expect(m.outcome == .failed("Hoard could not load the new key, so it did not cancel."))
    }

    /// A Cancel whose read fails keeps the candidate and says why, so the
    /// sheet doesn't close as though it had been removed.
    @Test func aCancelThatCannotReadTheLaptopSaysWhy() async throws {
        let dir = Dir()
        let (cli, _) = try inHoard(dir)
        cli.change { $0.initError = "allmyram init: no" }
        let m = model(dir, cli)
        await m.refresh()
        await confirm(m)
        #expect(m.canCancelReplace)
        cli.change { $0.stateError = "allmyram setup-state: boom" }
        await m.cancelReplace()
        #expect(dir.store.candidate != nil)
        #expect(m.outcome == .failed("allmyram setup-state: boom"))
    }

    @Test func aCandidateThatDoesNotLoadIsReplaced() async throws {
        let dir = Dir()
        let (cli, _) = try inHoard(dir)
        try Data("not a key".utf8).write(to: dir.url.appendingPathComponent("owner-key.new"))
        let m = model(dir, cli)
        await m.refresh()
        await confirm(m)
        let fp = fingerprint(try #require(dir.store.owner))
        #expect(cli.calls == [.init(fingerprint: fp, newOwner: true)])
        #expect(dir.store.candidate == nil)
    }

    /// `init` took the new key but Hoard could not save it as the owner key:
    /// Try Again finishes by saving it, without running `init` again.
    @Test func replaceFinishesWhenOnlyThePromotionFailed() async throws {
        let dir = Dir()
        let (cli, oldFP) = try inHoard(dir)
        let owner = dir.owner
        // A non-empty directory where owner-key was: the rename onto it fails.
        cli.change {
            $0.duringInit = {
                try? FileManager.default.removeItem(at: owner)
                try? FileManager.default.createDirectory(at: owner.appendingPathComponent("in-the-way"),
                                                         withIntermediateDirectories: true)
            }
        }
        let m = model(dir, cli)
        var changed = 0
        m.onChanged = { changed += 1 }
        await m.refresh()
        await confirm(m)
        let candidateFP = fingerprint(try #require(dir.store.candidate))
        #expect(candidateFP != oldFP)
        guard case .failed(let text)? = m.outcome else {
            Issue.record("a failed promotion should be a failure, got \(String(describing: m.outcome))")
            return
        }
        #expect(text.hasPrefix("allmyram now trusts the new key, but Hoard could not save it as the owner key: "))
        #expect(!m.canCancelReplace)
        // client.json is already rewritten, so serve restarts now; once.
        #expect(changed == 1)

        try FileManager.default.removeItem(at: owner)
        cli.change { $0.duringInit = nil }
        await m.replace()
        #expect(cli.calls.count == 1)
        #expect(fingerprint(try #require(dir.store.owner)) == candidateFP)
        #expect(dir.store.candidate == nil)
        #expect(m.outcome == .done(InitOutcome(ownerFingerprint: candidateFP, clientKeyFingerprint: "SHA256:client",
                                                droppedRunners: ["smaug", "onyx"], droppedSinks: ["smaug-sink"])))
        #expect(m.rejoinSteps.count == 3)
        #expect(changed == 1)
    }

    /// A replacement whose `init` succeeded and whose promotion failed.
    func promotionFailed() async throws -> (Dir, FakeCLI, OwnerKeyModel, candidateFP: String) {
        let dir = Dir()
        let (cli, _) = try inHoard(dir)
        let owner = dir.owner
        cli.change {
            $0.duringInit = {
                try? FileManager.default.removeItem(at: owner)
                try? FileManager.default.createDirectory(at: owner.appendingPathComponent("in-the-way"),
                                                         withIntermediateDirectories: true)
            }
        }
        let m = model(dir, cli)
        await m.refresh()
        await confirm(m)
        let candidateFP = fingerprint(try #require(dir.store.candidate))
        try FileManager.default.removeItem(at: owner)
        cli.change { $0.duringInit = nil }
        return (dir, cli, m, candidateFP)
    }

    /// The laptop went back to another key after `init` took the new one:
    /// Try Again neither promotes a key nothing trusts nor runs `init`
    /// without asking again, since runners may have joined since.
    @Test func promotionOnlyRetryChecksTheLaptopStillTrustsTheCandidate() async throws {
        let (dir, cli, m, candidateFP) = try await promotionFailed()
        cli.change {
            $0.state.ownerFingerprint = "SHA256:another"
            $0.state.runners = ["smaug"]
        }
        await m.replace()
        #expect(cli.calls.count == 1)
        #expect(m.outcome == .failed("This laptop's runners, sinks or owner key have changed since you confirmed. Try Again to see what it would drop now."))
        #expect(dir.store.candidate != nil)
        #expect(m.canCancelReplace)
        // Try Again now only asks again.
        await m.replace()
        #expect(cli.calls.count == 1)
        #expect(m.isAskingToReplace)

        await m.askToReplace()
        #expect(m.replaceQuestion.contains("the runner smaug;"))
        await confirm(m)
        #expect(cli.calls.last == .init(fingerprint: candidateFP, newOwner: true))
        #expect(fingerprint(try #require(dir.store.owner)) == candidateFP)
        #expect(m.outcome?.isDone == true)
    }

    /// The laptop went back to the original key and a runner rejoined after
    /// `init` took the new key: the confirmation was used by that `init`, so
    /// Try Again runs nothing until the owner confirms again.
    @Test func aConfirmationIsUsedByTheInitThatTookIt() async throws {
        let dir = Dir()
        let (cli, oldFP) = try inHoard(dir)
        let owner = dir.owner
        cli.change {
            $0.duringInit = {
                try? FileManager.default.removeItem(at: owner)
                try? FileManager.default.createDirectory(at: owner.appendingPathComponent("in-the-way"),
                                                         withIntermediateDirectories: true)
            }
        }
        let m = model(dir, cli)
        await confirm(m)
        try FileManager.default.removeItem(at: owner)
        cli.change {
            $0.duringInit = nil
            $0.state.ownerFingerprint = oldFP
            $0.state.runners = ["smaug"]
        }
        await m.replace()
        #expect(cli.calls.count == 1)
        await m.replace()
        #expect(cli.calls.count == 1)
        #expect(m.isAskingToReplace)
    }

    /// Try Again after a failed promotion, when the laptop can't be read:
    /// it does nothing to either key and says why.
    @Test func promotionOnlyRetryWaitsForTheLaptopToBeRead() async throws {
        let (dir, cli, m, candidateFP) = try await promotionFailed()
        cli.change { $0.stateError = "allmyram setup-state: boom" }
        await m.replace()
        #expect(cli.calls.count == 1)
        #expect(m.outcome == .failed("allmyram setup-state: boom"))
        #expect(dir.store.candidate != nil)
        #expect(!m.canCancelReplace)

        cli.change { $0.stateError = nil }
        await m.replace()
        #expect(cli.calls.count == 1)
        #expect(fingerprint(try #require(dir.store.owner)) == candidateFP)
        #expect(m.outcome?.isDone == true)
    }

    @Test func replaceLeavesAnUnreadableCandidateAlone() async throws {
        let dir = Dir()
        let (cli, _) = try inHoard(dir)
        cli.change {
            $0.initError = "allmyram init: the owner key refused to sign"
            $0.recordsOwnerBeforeFailing = true
        }
        let m = model(dir, cli)
        await m.refresh()
        await confirm(m)
        let candidate = dir.url.appendingPathComponent("owner-key.new")
        let before = try Data(contentsOf: candidate)
        try FileManager.default.setAttributes([.posixPermissions: 0], ofItemAtPath: candidate.path)
        defer { try? FileManager.default.setAttributes([.posixPermissions: 0o600], ofItemAtPath: candidate.path) }

        cli.change { $0.initError = nil }
        await m.replace()
        #expect(cli.calls.count == 1)
        guard case .failed(let text)? = m.outcome else {
            Issue.record("replace with an unreadable candidate should fail, got \(String(describing: m.outcome))")
            return
        }
        #expect(text.hasPrefix("Hoard could not read or make the new owner key: "))
        try FileManager.default.setAttributes([.posixPermissions: 0o600], ofItemAtPath: candidate.path)
        #expect(try Data(contentsOf: candidate) == before)
    }

    @Test func askingToReplaceReadsTheLaptopFirst() async throws {
        let dir = Dir()
        let (cli, _) = try inHoard(dir)
        let m = model(dir, cli)
        await m.refresh()
        cli.change { $0.state.runners.append("alpha") }
        await m.askToReplace()
        #expect(m.isAskingToReplace)
        #expect(m.replaceQuestion.contains("the runners smaug, onyx and alpha,"))
    }

    @Test func askingToReplaceWhenTheLaptopCannotBeReadAsksNothing() async throws {
        let dir = Dir()
        let (cli, _) = try inHoard(dir)
        let m = model(dir, cli)
        await m.refresh()
        cli.change { $0.stateError = "allmyram setup-state: boom" }
        await m.askToReplace()
        #expect(!m.isAskingToReplace)
        #expect(m.place == .unknown)
    }

    @Test func anEquivalentPathToHoardsSocketIsHoards() async throws {
        let dir = Dir()
        let fp = fingerprint(try dir.store.makeOwner(prompts: true))
        let m = model(dir, FakeCLI(Self.state(owner: fp, socket: "/Users/someone/Library/Application Support/Hoard/./agent.sock")))
        await m.refresh()
        #expect(m.place == .inHoard(prompts: true))
        #expect(m.replaceConfirmTitle == "Make New Key")
    }

    @Test func callsWhileWorkingDoNothing() async throws {
        let dir = Dir()
        let gate = AsyncStream<Void>.makeStream()
        let calls = Mutex(0)
        let m = OwnerKeyModel(store: dir.store, agentSocket: Self.socket, state: { Self.notSetUp }, initLaptop: { fp, _ in
            calls.withLock { $0 += 1 }
            for await _ in gate.stream { break }
            return InitOutcome(ownerFingerprint: fp, clientKeyFingerprint: "SHA256:client", droppedRunners: [], droppedSinks: [])
        })
        await m.refresh()
        let first = Task { await m.setUp() }
        // init runs off the main actor: wait until it has started, not only
        // until the model is working.
        while calls.withLock({ $0 }) == 0 { await Task.yield() }
        #expect(!m.canSetUp)
        await m.setUp()
        await m.replace()
        await m.cancelReplace()
        #expect(calls.withLock { $0 } == 1)
        #expect(m.isWorking)
        gate.continuation.yield()
        await first.value
        #expect(!m.isWorking)
    }

    @Test func callsWhileReplacingDoNothing() async throws {
        let dir = Dir()
        let fp = fingerprint(try dir.store.makeOwner(prompts: true))
        let gate = AsyncStream<Void>.makeStream()
        let calls = Mutex(0)
        let reads = Mutex(0)
        let m = OwnerKeyModel(store: dir.store, agentSocket: Self.socket, state: {
            reads.withLock { $0 += 1 }
            return Self.state(owner: fp)
        }, initLaptop: { fp, _ in
            calls.withLock { $0 += 1 }
            for await _ in gate.stream { break }
            throw CLILinkError("allmyram init: no")
        })
        await m.askToReplace()
        let first = m.confirmReplace()
        while calls.withLock({ $0 }) == 0 { await Task.yield() }
        let readsBefore = reads.withLock { $0 }
        await m.refresh()
        #expect(reads.withLock { $0 } == readsBefore)
        await m.replace()
        await m.cancelReplace()
        await m.askToReplace()
        #expect(calls.withLock { $0 } == 1)
        #expect(m.isWorking)
        #expect(!m.isAskingToReplace)
        #expect(dir.store.candidate != nil)
        gate.continuation.yield()
        await first?.value
        #expect(!m.isWorking)
        #expect(m.outcome == .failed("allmyram init: no"))
    }

    /// The progress line names what the model is doing, and is gone when
    /// it is done.
    @Test func theProgressLineSaysWhatIsUnderWay() async throws {
        let dir = Dir()
        let readGate = AsyncStream<Void>.makeStream()
        let initGate = AsyncStream<Void>.makeStream()
        let holdReads = Mutex(false)
        let reads = Mutex(0)
        let inits = Mutex(0)
        let failInit = Mutex(false)
        let laptop = Mutex(Self.notSetUp)
        let m = OwnerKeyModel(store: dir.store, agentSocket: Self.socket, state: {
            reads.withLock { $0 += 1 }
            if holdReads.withLock({ $0 }) { for await _ in readGate.stream { break } }
            return laptop.withLock { $0 }
        }, initLaptop: { fp, _ in
            inits.withLock { $0 += 1 }
            for await _ in initGate.stream { break }
            if failInit.withLock({ $0 }) { throw CLILinkError("allmyram init: no") }
            laptop.withLock { $0 = Self.state(owner: fp) }
            return InitOutcome(ownerFingerprint: fp, clientKeyFingerprint: "SHA256:client", droppedRunners: [], droppedSinks: [])
        })
        await m.refresh()
        #expect(m.workingText == nil)

        let setUp = Task { await m.setUp() }
        while inits.withLock({ $0 }) < 1 { await Task.yield() }
        #expect(m.workingText == "Setting this laptop up with the owner key…")
        initGate.continuation.yield()
        await setUp.value
        #expect(m.workingText == nil)
        m.finishSetup()

        holdReads.withLock { $0 = true }
        let readsBefore = reads.withLock { $0 }
        let ask = Task { await m.askToReplace() }
        while reads.withLock({ $0 }) == readsBefore { await Task.yield() }
        #expect(m.workingText == "Reading this laptop's setup…")
        holdReads.withLock { $0 = false }
        readGate.continuation.yield()
        await ask.value
        #expect(m.isAskingToReplace)

        let replace = m.confirmReplace()
        while inits.withLock({ $0 }) < 2 { await Task.yield() }
        #expect(m.workingText == "Setting this laptop up with the new owner key…")
        initGate.continuation.yield()
        await replace?.value
        #expect(m.workingText == nil)
        #expect(m.outcome?.isDone == true)

        // A replacement whose init fails leaves a candidate to cancel.
        failInit.withLock { $0 = true }
        await m.askToReplace()
        let failing = m.confirmReplace()
        initGate.continuation.yield()
        await failing?.value
        try #require(m.canCancelReplace)
        holdReads.withLock { $0 = true }
        let readsBeforeCancel = reads.withLock { $0 }
        let cancel = Task { await m.cancelReplace() }
        while reads.withLock({ $0 }) == readsBeforeCancel { await Task.yield() }
        #expect(m.workingText == "Removing the new key…")
        holdReads.withLock { $0 = false }
        readGate.continuation.yield()
        await cancel.value
        #expect(m.workingText == nil)
        #expect(dir.store.candidate == nil)
    }

    /// Two reads that answer out of order: only the later one counts.
    @Test func anOlderReadNeverOverwritesANewerOne() async throws {
        let first = AsyncStream<Void>.makeStream()
        let second = AsyncStream<Void>.makeStream()
        let reads = Mutex(0)
        let m = OwnerKeyModel(store: Dir().store, agentSocket: Self.socket, state: {
            let n = reads.withLock { $0 += 1; return $0 }
            if n == 1 {
                for await _ in first.stream { break }
                return Self.notSetUp
            }
            for await _ in second.stream { break }
            return Self.state(socket: Self.otherSocket)
        }, initLaptop: { _, _ in throw CLILinkError("unused") })
        let older = Task { await m.refresh() }
        while reads.withLock({ $0 }) < 1 { await Task.yield() }
        let newer = Task { await m.refresh() }
        while reads.withLock({ $0 }) < 2 { await Task.yield() }
        second.continuation.yield()
        await newer.value
        #expect(m.place == .otherAgent(socket: Self.otherSocket))
        first.continuation.yield()
        await older.value
        #expect(m.place == .otherAgent(socket: Self.otherSocket))
    }
}

extension OwnerKeyModel.Outcome {
    var isDone: Bool {
        if case .done = self { return true }
        return false
    }
}
