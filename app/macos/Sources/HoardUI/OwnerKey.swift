// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import HoardKit
import Observation

/// The owner key as the setup screen and Settings show it: where the laptop's
/// owner key is, first setup with a key Hoard makes, and replacing the key
/// with a new one. It reads the laptop with `allmyram setup-state` and sets
/// it up with `allmyram init`, through the closures it is given.
@MainActor
@Observable
public final class OwnerKeyModel {
    public enum Place: Equatable, Sendable {
        /// Not read yet, or `setup-state` failed.
        case unknown
        case notSetUp
        /// The laptop trusts a key Hoard holds; whether that key prompts.
        case inHoard(prompts: Bool)
        /// The laptop trusts Hoard's agent, but Hoard has no key it names.
        case lost
        /// The laptop trusts a key in another agent; an empty socket is the
        /// agent at `$SSH_AUTH_SOCK`.
        case otherAgent(socket: String)
    }

    public enum Outcome: Equatable, Sendable {
        case done(InitOutcome)
        case failed(String)
    }

    private enum Action { case setUp, replace }

    private struct HeldKey {
        var fingerprint: String
        var prompts: Bool
    }

    @ObservationIgnored private let store: OwnerKeyStore?
    @ObservationIgnored private let agentSocket: String
    @ObservationIgnored private let buildPrompts: Bool
    @ObservationIgnored private let state: @Sendable () async throws -> SetupState
    @ObservationIgnored private let initLaptop: @Sendable (_ fingerprint: String, _ newOwner: Bool) async throws -> InitOutcome

    /// Called once setup or a replacement has finished, so the app restarts
    /// `serve` with the laptop's new setup.
    @ObservationIgnored public var onChanged: (@MainActor () -> Void)?

    public private(set) var place: Place = .unknown
    public private(set) var isWorking = false
    public private(set) var outcome: Outcome?
    /// After a replacement: one line per dropped runner and sink.
    public private(set) var rejoinSteps: [String] = []
    /// Whether the question before a replacement is up.
    public var isAskingToReplace = false

    /// The last state `setup-state` gave.
    private var lastState: SetupState?
    /// Why the last `setup-state` failed; nil when it answered.
    private var stateError: String?
    private var owner: HeldKey?
    private var candidate: HeldKey?
    private var lastAction: Action?
    /// A replacement has started and has neither finished nor been cancelled.
    private var replacing = false
    /// `init` took the candidate but promoting it failed: Try Again only
    /// promotes, and reports what `init` said.
    private var initDoneForCandidate: (fingerprint: String, outcome: InitOutcome)?
    /// The laptop changed under a replacement: `replace()` waits until
    /// `askToReplace()` has put the question again.
    private var mustAskAgain = false

    /// `store` is nil when Hoard can't keep a key, as outside its bundle.
    /// `agentSocket` is Hoard's own agent's socket. `buildPrompts` is the
    /// policy for keys Hoard makes. `state` runs `allmyram setup-state`;
    /// `initLaptop` runs `allmyram init` for the key with that fingerprint
    /// in Hoard's agent, with `--new-owner` when `newOwner`.
    public init(store: OwnerKeyStore?, agentSocket: String, buildPrompts: Bool = OwnerKeyBuild.prompts,
                state: @escaping @Sendable () async throws -> SetupState,
                initLaptop: @escaping @Sendable (_ fingerprint: String, _ newOwner: Bool) async throws -> InitOutcome) {
        self.store = store
        self.agentSocket = agentSocket
        self.buildPrompts = buildPrompts
        self.state = state
        self.initLaptop = initLaptop
    }

    /// The window shows the setup screen in place of the runs.
    public var needsSetup: Bool { place == .notSetUp }

    // MARK: reading

    /// Reads the laptop's setup and Hoard's keys.
    public func refresh() async {
        readStore()
        do {
            lastState = try await state()
            stateError = nil
        } catch {
            stateError = Self.text(error)
        }
        updatePlace()
    }

    private func readStore() {
        func held(_ key: (any OwnerKeySigner)?) -> HeldKey? {
            key.map { HeldKey(fingerprint: SSHWire.fingerprint($0.publicKeyX963), prompts: $0.prompts) }
        }
        owner = held(store?.owner)
        candidate = held(store?.candidate)
    }

    private func updatePlace() {
        guard stateError == nil, let s = lastState else {
            place = .unknown
            return
        }
        if !s.setUp {
            place = .notSetUp
        } else if !isHoardsSocket(s.ownerAgentSocket) {
            place = .otherAgent(socket: s.ownerAgentSocket)
        } else if store == nil {
            // Hoard's agent holds the key, but this Hoard can't see its keys.
            place = .unknown
        } else if let key = [owner, candidate].compactMap({ $0 }).first(where: { $0.fingerprint == s.ownerFingerprint }) {
            place = .inHoard(prompts: key.prompts)
        } else {
            place = .lost
        }
    }

    // MARK: first setup

    public var setupTitle: String { "Set up this laptop" }

    /// Describes the key Set Up will use: one already made keeps its own
    /// policy; a new one gets the build's.
    public var setupParagraph: String {
        if owner?.prompts ?? buildPrompts {
            return "Hoard keeps allmyram's owner key in this Mac's Secure Enclave. The key never leaves this Mac. "
                + "macOS asks for your password, Touch ID or Apple Watch each time it signs."
        }
        return "Hoard keeps allmyram's owner key in this Mac's Secure Enclave. "
            + "The key never leaves this Mac, and nothing asks you to approve its use."
    }

    public var setupButtonTitle: String {
        if lastAction == .setUp, case .failed? = outcome { return "Try Again" }
        return "Set Up"
    }

    public var canSetUp: Bool { store != nil && !isWorking && place == .notSetUp }

    /// Under the button: why Set Up can't be used.
    public var setupLines: [NoticeLine] { store == nil ? [Self.noStore] : [] }

    public var setupAlternative: String {
        "Already keep an owner key in an ssh-agent?\nRun `allmyram init --owner-key …` in a terminal instead."
    }

    /// First setup: makes the owner key, or reuses one that loads, and runs
    /// `init` with it. A failed `init` keeps the key for Try Again.
    public func setUp() async {
        guard let store, canSetUp else { return }
        isWorking = true
        defer { isWorking = false }
        outcome = nil
        lastAction = .setUp
        let key: any OwnerKeySigner
        do {
            key = try store.makeOwner(prompts: buildPrompts)
        } catch {
            outcome = .failed("Hoard could not make the owner key: \(error.localizedDescription)")
            return
        }
        readStore()
        do {
            outcome = .done(try await initLaptop(SSHWire.fingerprint(key.publicKeyX963), false))
        } catch {
            outcome = .failed(Self.text(error))
            return
        }
        await refresh()
        onChanged?()
    }

    // MARK: Settings

    /// Where the key is, whether it prompts, and whether a new one would.
    public var lines: [NoticeLine] {
        var lines: [NoticeLine]
        switch place {
        case .unknown:
            lines = stateError.map { [NoticeLine(Mark(Symbols.wrong, .wrong), "Could not read this laptop's setup", detail: $0)] } ?? []
        case .notSetUp:
            lines = [NoticeLine(Mark(Symbols.attention, .attention), "This laptop is not set up",
                                detail: "Set it up from Hoard's window.")]
        case .inHoard(let prompts):
            let fp = lastState?.ownerFingerprint ?? ""
            lines = [
                NoticeLine(Mark(Symbols.allWell, .ok), "The owner key is in Hoard", detail: "\(fp), in this Mac's Secure Enclave"),
                NoticeLine(Mark(Symbols.certificate, .neutral),
                           prompts ? "macOS asks you to approve each signature" : "Nothing asks you to approve its signatures"),
                newKeyLine(comparedWith: prompts),
            ]
        case .lost:
            let fp = lastState?.ownerFingerprint ?? ""
            lines = [
                NoticeLine(Mark(Symbols.wrong, .wrong), "The owner key is lost",
                           detail: "Hoard has no key for \(fp). Make a new owner key, then rejoin each runner and the sink."),
                newKeyLine(comparedWith: nil),
            ]
        case .otherAgent(let socket):
            lines = [NoticeLine(Mark(Symbols.allWell, .ok), "The owner key is in another ssh-agent",
                                detail: socket.isEmpty ? "The agent at $SSH_AUTH_SOCK" : "Its socket is \(socket)")]
        }
        if store == nil { lines.append(Self.noStore) }
        return lines
    }

    /// Whether a key Hoard made now would prompt, said against the current
    /// key's policy when there is one.
    private func newKeyLine(comparedWith current: Bool?) -> NoticeLine {
        let text: String
        switch (buildPrompts, current) {
        case (true, true?): text = "A new owner key would ask too"
        case (false, false?): text = "A new owner key would not ask either"
        case (true, _): text = "A new owner key would ask you to approve each signature"
        case (false, _): text = "A new owner key would not ask you to approve its signatures"
        }
        return NoticeLine(Mark(Symbols.certificate, .neutral), text)
    }

    private static let noStore = NoticeLine(
        Mark(Symbols.attention, .attention), "This copy of Hoard can't hold the owner key",
        detail: "Only Hoard.app keeps the owner key, so it can't set up this laptop or replace the key.")

    // MARK: replacement

    public var replaceButtonTitle: String? {
        guard store != nil else { return nil }
        switch place {
        case .otherAgent: return "Move to Hoard…"
        case .inHoard, .lost: return "Make a New Owner Key…"
        case .unknown, .notSetUp: return nil
        }
    }

    private var trustsAnotherAgent: Bool {
        guard let s = lastState else { return false }
        return s.setUp && !isHoardsSocket(s.ownerAgentSocket)
    }

    /// Whether client.json's socket is Hoard's. The CLI saves a path given
    /// to `init` as typed, so `.` and `..` are taken out before comparing;
    /// empty is the agent at `$SSH_AUTH_SOCK`, never Hoard's.
    private func isHoardsSocket(_ socket: String) -> Bool {
        guard !socket.isEmpty else { return false }
        return URL(fileURLWithPath: socket).standardizedFileURL.path
            == URL(fileURLWithPath: agentSocket).standardizedFileURL.path
    }

    /// Asked before a replacement: every runner and sink it drops.
    public var replaceQuestion: String {
        let lead = trustsAnotherAgent
            ? "Hoard will make a new owner key in this Mac's Secure Enclave and set this laptop up with it, in place of the key in the other ssh-agent."
            : "Hoard will make a new owner key and set this laptop up with it."
        let runners = lastState?.runners ?? []
        let sinks = lastState?.sinks ?? []
        var dropped: [String] = []
        if !runners.isEmpty { dropped.append((runners.count == 1 ? "the runner " : "the runners ") + Self.listed(runners)) }
        if !sinks.isEmpty { dropped.append((sinks.count == 1 ? "the sink " : "the sinks ") + Self.listed(sinks)) }
        if dropped.isEmpty { return lead + " No runners or sinks have joined, so nothing will be dropped." }
        return lead + " This laptop will drop \(dropped.joined(separator: ", and ")); rejoin each one afterwards."
    }

    /// Reads the laptop again, so the question names every runner and sink
    /// joined since, then asks it. Asks nothing when the laptop can't be read.
    public func askToReplace() async {
        guard !isWorking else { return }
        await refresh()
        if replaceButtonTitle != nil {
            mustAskAgain = false
            isAskingToReplace = true
        }
    }

    /// The answer to `replaceQuestion` that goes ahead.
    public var replaceConfirmTitle: String { trustsAnotherAgent ? "Move to Hoard" : "Make New Key" }

    /// "a", "a and b", "a, b and c".
    static func listed(_ names: [String]) -> String {
        guard names.count > 1 else { return names.first ?? "" }
        return names.dropLast().joined(separator: ", ") + " and " + names.last!
    }

    /// Makes a candidate key, or reuses one that loads, runs `init
    /// --new-owner` with it, and makes it the owner key. A failure discards
    /// nothing: Try Again calls this again, Cancel calls `cancelReplace()`.
    public func replace() async {
        guard let store, !isWorking, !mustAskAgain, replaceButtonTitle != nil || replacing else { return }
        isWorking = true
        defer { isWorking = false }
        outcome = nil
        rejoinSteps = []
        lastAction = .replace
        replacing = true
        let key: any OwnerKeySigner
        do {
            key = try store.candidateForReplacement(prompts: buildPrompts)
        } catch {
            outcome = .failed("Hoard could not read or make the new owner key: \(error.localizedDescription)")
            await refresh()
            return
        }
        let fingerprint = SSHWire.fingerprint(key.publicKeyX963)
        if let done = initDoneForCandidate {
            // Promote only while the laptop still trusts the candidate. If it
            // has moved on, running init again would drop whatever joined
            // since without saying so: the owner starts over from the question.
            await refresh()
            if let stateError {
                outcome = .failed(stateError)
                return
            }
            if lastState?.ownerFingerprint != fingerprint || done.fingerprint != fingerprint {
                initDoneForCandidate = nil
                mustAskAgain = true
                outcome = .failed("This laptop's owner key has changed since. Start the replacement again to see what it would drop.")
                return
            }
        }
        let result: InitOutcome
        if let done = initDoneForCandidate {
            result = done.outcome
        } else {
            do {
                result = try await initLaptop(fingerprint, true)
            } catch {
                outcome = .failed(Self.text(error))
                // Whether init got far enough to trust the candidate decides
                // whether Cancel is safe.
                await refresh()
                return
            }
        }
        do {
            try store.promoteCandidate()
        } catch {
            initDoneForCandidate = (fingerprint, result)
            outcome = .failed("allmyram now trusts the new key, but Hoard could not save it as the owner key: \(error.localizedDescription)")
            await refresh()
            return
        }
        initDoneForCandidate = nil
        replacing = false
        outcome = .done(result)
        rejoinSteps = Self.rejoinSteps(result)
        await refresh()
        onChanged?()
    }

    /// Whether the laptop may already trust the candidate: `setup-state`
    /// names it, or `init` took it. False when there is no candidate.
    private var candidateMayBeTrusted: Bool {
        guard let candidate else { return false }
        if initDoneForCandidate?.fingerprint == candidate.fingerprint { return true }
        guard stateError == nil, let s = lastState else { return true }
        return s.ownerFingerprint == candidate.fingerprint
    }

    /// Cancel is offered while there is a candidate the laptop surely does
    /// not trust. Once `init` has recorded it, the way out is Try Again: the
    /// candidate is the only handle for the key the laptop trusts.
    public var canCancelReplace: Bool { !isWorking && candidate != nil && !candidateMayBeTrusted }

    /// Discards the candidate, after reading the laptop's setup again to be
    /// sure it doesn't trust it.
    public func cancelReplace() async {
        guard let store, canCancelReplace else { return }
        isWorking = true
        defer { isWorking = false }
        await refresh()
        guard candidate != nil, !candidateMayBeTrusted else { return }
        do {
            try store.discardCandidate()
            outcome = nil
            replacing = false
        } catch {
            outcome = .failed("Hoard could not remove the new key: \(error.localizedDescription)")
        }
        readStore()
    }

    static func rejoinSteps(_ o: InitOutcome) -> [String] {
        o.droppedRunners.map {
            "Rejoin \($0): run `allmyram invite` here, then paste the invite into "
                + "`sudo allmyram-warden install --name \($0) --join` on \($0) (`allmyram install --name \($0) --join` on a Mac)."
        } + o.droppedSinks.map {
            "Rejoin the sink \($0): run `allmyram invite --sink` here, then paste the invite into "
                + "`sudo allmyram-warden install --role sink --name \($0) --join` on \($0) "
                + "(`allmyram install --role sink --name \($0) --join` on a Mac)."
        }
    }

    // MARK: the outcome

    /// What the setup screen and the replacement sheet say of the outcome.
    public var outcomeLines: [NoticeLine] {
        switch outcome {
        case nil:
            return []
        case .done(let o):
            var lines = [
                NoticeLine(Mark(Symbols.allWell, .ok), lastAction == .replace ? "Hoard holds the new owner key" : "This laptop is set up"),
                NoticeLine(Mark(Symbols.certificate, .neutral), "Owner key", detail: o.ownerFingerprint),
                NoticeLine(Mark(Symbols.certificate, .neutral), "Client key", detail: o.clientKeyFingerprint),
            ]
            if lastAction == .setUp {
                lines.append(NoticeLine(Mark(Symbols.runnerUp, .neutral), "Next, add a runner",
                                        detail: "Run `allmyram invite` in a terminal, then paste the invite into "
                                            + "`sudo allmyram-warden install --name NAME --join` on the runner "
                                            + "(`allmyram install --name NAME --join` on a Mac)."))
            }
            return lines
        case .failed(let text):
            var lines = [NoticeLine(Mark(Symbols.wrong, .wrong),
                                    lastAction == .replace ? "The owner key was not replaced" : "Setup did not finish",
                                    detail: text)]
            if lastAction == .replace && candidate != nil && candidateMayBeTrusted && stateError == nil {
                lines.append(NoticeLine(Mark(Symbols.attention, .attention), "This laptop already trusts the new key",
                                        detail: "Try Again to finish. Cancelling now would lose the key it trusts."))
            }
            return lines
        }
    }

    /// An error as the owner reads it: the CLI's own line for a command
    /// that failed.
    private static func text(_ error: any Error) -> String {
        (error as? CLILinkError)?.description ?? error.localizedDescription
    }
}
