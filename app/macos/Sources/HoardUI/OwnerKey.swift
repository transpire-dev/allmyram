// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import CryptoKit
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
        /// The laptop trusts Hoard's agent, and Hoard has a key file it
        /// could not use just now, for this reason: macOS refuses the
        /// Secure Enclave's keys while the Mac is locked.
        case unusableNow(reason: String)
        /// The laptop trusts a key in another agent; an empty socket is the
        /// agent at `$SSH_AUTH_SOCK`.
        case otherAgent(socket: String)
    }

    public enum Outcome: Equatable, Sendable {
        case done(InitOutcome)
        case failed(String)
    }

    private enum Action { case setUp, replace }

    /// What the model is doing while `isWorking`, for `workingText`.
    private enum Work { case settingUp, reading, replacing, cancelling }

    private struct HeldKey {
        var fingerprint: String
        var prompts: Bool
    }

    @ObservationIgnored private let store: OwnerKeyStore?
    @ObservationIgnored private let agentSocket: String
    @ObservationIgnored private let buildPrompts: Bool
    @ObservationIgnored private let agent: OwnerKeyHost.Started?
    @ObservationIgnored private let state: @Sendable () async throws -> SetupState
    @ObservationIgnored private let initLaptop: @Sendable (_ fingerprint: String, _ newOwner: Bool) async throws -> InitOutcome

    /// Called once the laptop's setup has changed, so the app restarts
    /// `serve` with it: when `init` has rewritten it, by Set Up or by a
    /// replacement (even one whose promotion is still to finish), and when
    /// a read finds it set up, or set up with another owner key, by
    /// something else, such as `allmyram init` in a terminal.
    @ObservationIgnored public var onChanged: (@MainActor () -> Void)?

    /// The setup `onChanged` last announced, or the first read found.
    private struct AnnouncedSetup: Equatable {
        var setUp: Bool
        var ownerFingerprint: String
    }
    @ObservationIgnored private var announced: AnnouncedSetup?

    public private(set) var place: Place = .unknown
    public private(set) var isWorking = false
    @ObservationIgnored private var work = Work.reading

    /// The progress line while `isWorking`; nil otherwise.
    public var workingText: String? {
        guard isWorking else { return nil }
        switch work {
        case .settingUp: return "Setting this laptop up with the owner key…"
        case .reading: return "Reading this laptop's setup…"
        case .replacing: return "Setting this laptop up with the new owner key…"
        case .cancelling: return "Removing the new key…"
        }
    }
    public private(set) var outcome: Outcome?
    /// After a replacement: one line per dropped runner and sink.
    public private(set) var rejoinSteps: [CodeText] = []
    /// Whether the question before a replacement is up. The view binds its
    /// dialog to this. Putting it down by any route drops what the question
    /// asked, so a dismissed question can never be confirmed; the drop waits
    /// for the end of the main actor's turn, because SwiftUI may put the
    /// binding down just before it runs the confirm button's action.
    public var isAskingToReplace = false {
        didSet {
            guard !isAskingToReplace, asked != nil else { return }
            let question = questionNumber
            pendingDismissal = Task { [weak self] in
                guard let self, self.questionNumber == question else { return }
                self.asked = nil
            }
        }
    }
    /// The drop of a dismissed question, still to run; tests wait on it.
    @ObservationIgnored var pendingDismissal: Task<Void, Never>?
    /// Counts questions opened, so a late drop never touches a newer one.
    @ObservationIgnored private var questionNumber = 0

    /// The last state `setup-state` gave.
    private var lastState: SetupState?
    /// Why the last `setup-state` failed; nil when it answered.
    private var stateError: String?
    private var owner: HeldKey?
    private var candidate: HeldKey?
    /// Why a key file Hoard has could not be used; nil when none failed.
    private var keyFileError: String?
    private var lastAction: Action?
    /// A replacement has started and has neither finished nor been cancelled.
    private var replacing = false
    /// `init` took the candidate but promoting it failed: Try Again only
    /// promotes, and reports what `init` said.
    private var initDoneForCandidate: (fingerprint: String, outcome: InitOutcome)?
    /// What `replaceQuestion` named when `askToReplace()` opened it; the
    /// question shows this, whatever later reads find.
    private var asked: Asked?
    /// What the owner agreed to: `confirmReplace()` takes it from `asked`,
    /// and the `init --new-owner` it allows uses it up. `init` runs only
    /// while the laptop still matches it.
    private var confirmed: Asked?
    /// Set Up succeeded and the setup screen still shows the result.
    private var showingSetupResult = false
    /// Counts reads of `setup-state`, so a read that answers after a later
    /// one is dropped.
    private var readGeneration = 0

    private struct Asked {
        var ownerFingerprint: String
        var runners: [String]
        var sinks: [String]
        var fromAnotherAgent: Bool
        /// An `init` has run under this agreement, so the laptop may name
        /// the candidate as its owner because of it.
        var initRan = false
    }

    /// `store` is nil when Hoard can't keep a key, as outside its bundle,
    /// or when its agent doesn't serve the key: `agent` is what starting
    /// the agent answered, nil when Hoard has no agent at all.
    /// `agentSocket` is Hoard's own agent's socket. `buildPrompts` is the
    /// policy for keys Hoard makes. `state` runs `allmyram setup-state`;
    /// `initLaptop` runs `allmyram init` for the key with that fingerprint
    /// in Hoard's agent, with `--new-owner` when `newOwner`.
    public init(store: OwnerKeyStore?, agent: OwnerKeyHost.Started? = nil, agentSocket: String,
                buildPrompts: Bool = OwnerKeyBuild.prompts,
                state: @escaping @Sendable () async throws -> SetupState,
                initLaptop: @escaping @Sendable (_ fingerprint: String, _ newOwner: Bool) async throws -> InitOutcome) {
        self.store = store
        self.agent = agent
        self.agentSocket = agentSocket
        self.buildPrompts = buildPrompts
        self.state = state
        self.initLaptop = initLaptop
    }

    /// The laptop is not set up.
    public var needsSetup: Bool { place == .notSetUp }

    /// The window shows the setup screen in place of the runs: while the
    /// laptop is not set up, and after Set Up has succeeded until the owner
    /// has seen the result and pressed Done.
    public var showsSetupScreen: Bool { needsSetup || showingSetupResult }

    /// The setup screen's Done button.
    public func finishSetup() {
        showingSetupResult = false
        outcome = nil
        lastAction = nil
    }

    // MARK: reading

    /// Reads the laptop's setup and Hoard's keys. Does nothing while an
    /// action is working: each reads the laptop itself, and its decisions
    /// must rest on the latest read.
    public func refresh() async {
        guard !isWorking else { return }
        _ = await read()
    }

    /// Reads the laptop's setup and Hoard's keys, and gives what this read
    /// found, whether or not a later read has overtaken it. A read that
    /// answers after a later one changes nothing.
    private func read() async -> Result<SetupState, CLILinkError> {
        readGeneration += 1
        let generation = readGeneration
        let result: Result<SetupState, CLILinkError>
        do {
            result = .success(try await state())
        } catch {
            result = .failure(CLILinkError(Self.text(error)))
        }
        guard generation == readGeneration else { return result }
        readStore()
        switch result {
        case .success(let s):
            lastState = s
            stateError = nil
        case .failure(let e):
            stateError = e.description
        }
        updatePlace()
        if case .success(let s) = result { noticeChange(s) }
        return result
    }

    /// Announces a setup changed outside the model's own actions: the
    /// laptop newly set up, or set up with another owner key. The first
    /// read only notes the setup, since the app started `serve` on it.
    private func noticeChange(_ s: SetupState) {
        let now = AnnouncedSetup(setUp: s.setUp, ownerFingerprint: s.ownerFingerprint)
        guard let before = announced else {
            announced = now
            return
        }
        guard now != before else { return }
        announced = now
        if now.setUp && (!before.setUp || now.ownerFingerprint != before.ownerFingerprint) {
            onChanged?()
        }
    }

    /// `init` has set the laptop up with `ownerFingerprint`.
    private func announceInit(ownerFingerprint: String) {
        announced = AnnouncedSetup(setUp: true, ownerFingerprint: ownerFingerprint)
        onChanged?()
    }

    private func readStore() {
        func held(_ key: (any OwnerKeySigner)?) -> HeldKey? {
            key.map { HeldKey(fingerprint: SSHWire.fingerprint($0.publicKeyX963), prompts: $0.prompts) }
        }
        owner = held(store?.owner)
        candidate = held(store?.candidate)
        keyFileError = store?.keyFileError.map(Self.describe)
    }

    /// A key's load error in words: CryptoKit's errors name their case only
    /// when described, Security's and Foundation's by their message.
    private static func describe(_ error: any Error) -> String {
        if error is CryptoKitError { return String(describing: error) }
        return error.localizedDescription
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
        } else if let keyFileError {
            // The file that failed may hold the key the laptop trusts.
            place = .unusableNow(reason: keyFileError)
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
    public var setupLines: [NoticeLine] { store == nil ? [noStore] : [] }

    public var setupAlternative: CodeText {
        CodeText(fixed: "Already keep an owner key in an ssh-agent?\nRun `allmyram init --owner-key …` in a terminal instead.")
    }

    /// First setup: makes the owner key, or reuses one that loads, and runs
    /// `init` with it. A failed `init` keeps the key for Try Again.
    public func setUp() async {
        guard let store, canSetUp else { return }
        work = .settingUp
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
        let done: InitOutcome
        do {
            done = try await initLaptop(SSHWire.fingerprint(key.publicKeyX963), false)
        } catch {
            outcome = .failed(Self.text(error))
            return
        }
        outcome = .done(done)
        showingSetupResult = true
        announceInit(ownerFingerprint: done.ownerFingerprint)
        _ = await read()
    }

    // MARK: Settings

    /// Where the key is, whether it prompts, and whether a new one would.
    public var lines: [NoticeLine] {
        var lines: [NoticeLine]
        switch place {
        case .unknown:
            lines = stateError.map { [NoticeLine(Mark(Symbols.wrong, .wrong), "Could not read this laptop's setup", detail: $0)] } ?? []
        case .notSetUp:
            // allmyram init sends the owner here when Hoard's key won't load.
            let why = keyFileError.map { " Hoard could not use the key it keeps for that: \($0)." } ?? ""
            lines = [NoticeLine(Mark(Symbols.attention, .attention), "This laptop is not set up",
                                detail: "Set it up from Hoard's window." + why)]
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
        case .unusableNow(let reason):
            let fp = lastState?.ownerFingerprint ?? ""
            lines = [NoticeLine(Mark(Symbols.attention, .attention), "Hoard can't use the owner key just now",
                                detail: "Hoard has a key file for \(fp), but could not use it: \(reason). "
                                    + "macOS refuses while the Mac is locked. Hoard keeps the file; close Settings and open it again to look again. "
                                    // A handle restored from another Mac never loads, and
                                    // Hoard won't replace a file it can't use on its own.
                                    + "If it stays so with the Mac unlocked, the file may be from another Mac, where it never works: "
                                    + "move owner-key out of Hoard's folder, keeping a copy, and Settings offers a new key.")]
        case .otherAgent(let socket):
            lines = [NoticeLine(Mark(Symbols.allWell, .ok), "The owner key is in another ssh-agent",
                                detail: socket.isEmpty ? "The agent at $SSH_AUTH_SOCK" : "Its socket is \(socket)")]
        }
        if store == nil { lines.append(noStore) }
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

    /// Why this Hoard can't set the laptop up or replace the key.
    private var noStore: NoticeLine {
        switch agent {
        case .anotherHoard?:
            // Said of Hoard's agent, not the key: the first copy holds the
            // agent even with no key, or while the key is in another agent.
            return NoticeLine(Mark(Symbols.attention, .attention), "Another copy of Hoard was running Hoard's agent when this one opened",
                              detail: "Only that copy can set up this laptop or replace the owner key. If it has quit, open this one again.")
        case .failed(let why)?:
            // The agent's own errors start in lower case, as Go's do.
            let reason = why.prefix(1).uppercased() + why.dropFirst()
            return NoticeLine(Mark(Symbols.wrong, .wrong), "Hoard could not serve the owner key",
                              detail: (reason.hasSuffix(".") ? reason : reason + ".")
                                  + " Hoard can't set up this laptop or replace the key until it is opened again.")
        case .serving?, nil:
            return NoticeLine(Mark(Symbols.attention, .attention), "This copy of Hoard can't hold the owner key",
                              detail: "Only Hoard.app keeps the owner key, so it can't set up this laptop or replace the key.")
        }
    }

    // MARK: replacement

    public var replaceButtonTitle: String? {
        guard store != nil else { return nil }
        switch place {
        case .otherAgent: return "Move to Hoard…"
        case .inHoard, .lost: return "Make a New Owner Key…"
        // The key may only be out of reach for now: nothing to replace yet.
        case .unknown, .notSetUp, .unusableNow: return nil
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

    /// What the question names: what it named when opened, else the laptop
    /// as last read.
    private var toAsk: Asked {
        asked ?? Asked(ownerFingerprint: lastState?.ownerFingerprint ?? "", runners: lastState?.runners ?? [],
                       sinks: lastState?.sinks ?? [], fromAnotherAgent: trustsAnotherAgent)
    }

    /// The laptop already names the candidate (an earlier init got that
    /// far): confirming reuses it rather than making another.
    private var questionFinishesWithCandidate: Bool {
        let owner = toAsk.ownerFingerprint
        return !owner.isEmpty && owner == candidate?.fingerprint
    }

    /// Asked before a replacement: every runner and sink it drops.
    public var replaceQuestion: String {
        let question = toAsk
        let owner = question.ownerFingerprint
        let lead: String
        if questionFinishesWithCandidate {
            lead = "Hoard will finish setting this laptop up with the new owner key \(owner)."
        } else if question.fromAnotherAgent {
            lead = "Hoard will make a new owner key in this Mac's Secure Enclave and set this laptop up with it, in place of the key "
                + (owner.isEmpty ? "" : owner + " ") + "in the other ssh-agent."
        } else {
            lead = "Hoard will make a new owner key and set this laptop up with it"
                + (owner.isEmpty ? "." : ", in place of the owner key \(owner).")
        }
        let runners = question.runners
        let sinks = question.sinks
        var dropped: [String] = []
        if !runners.isEmpty { dropped.append((runners.count == 1 ? "the runner " : "the runners ") + Self.listed(runners)) }
        if !sinks.isEmpty { dropped.append((sinks.count == 1 ? "the sink " : "the sinks ") + Self.listed(sinks)) }
        if dropped.isEmpty { return lead + " No runners or sinks have joined, so nothing will be dropped." }
        return lead + " This laptop will drop \(dropped.joined(separator: ", and ")); rejoin each one afterwards."
    }

    /// Reads the laptop again, so the question names every runner and sink
    /// joined since, then asks it, with the last result cleared. Asks
    /// nothing when the laptop can't be read. Asking agrees to nothing:
    /// only `confirmReplace()` does.
    public func askToReplace() async {
        guard store != nil, !isWorking else { return }
        work = .reading
        isWorking = true
        defer { isWorking = false }
        // A replacement's outcome must not land on the setup screen.
        if showingSetupResult { finishSetup() }
        outcome = nil
        lastAction = nil
        rejoinSteps = []
        // A new question withdraws any agreement to an older one, and
        // closes one still open.
        asked = nil
        confirmed = nil
        isAskingToReplace = false
        questionNumber += 1
        guard case .success(let s) = await read(), replaceButtonTitle != nil else { return }
        asked = Asked(ownerFingerprint: s.ownerFingerprint, runners: s.runners, sinks: s.sinks,
                      fromAnotherAgent: trustsAnotherAgent)
        isAskingToReplace = true
    }

    /// The question's confirming button, called straight from the button's
    /// action (not from a Task inside it): agrees to the runners, sinks and
    /// owner key the open question named, closes it, and starts the
    /// replacement in the task it returns. Without an open question it does
    /// nothing and returns nil. The agreement is taken in the caller's turn,
    /// before any pending dismissal can drop the question.
    @discardableResult
    public func confirmReplace() -> Task<Void, Never>? {
        guard store != nil, !isWorking, let question = asked else { return nil }
        asked = nil
        confirmed = question
        isAskingToReplace = false
        // Taken now, so nothing else starts before the task runs, and
        // awaiting the task sees the replacement's outcome.
        work = .replacing
        isWorking = true
        return Task { await self.runReplacement() }
    }

    /// The answer to `replaceQuestion` that goes ahead.
    public var replaceConfirmTitle: String {
        if questionFinishesWithCandidate { return "Finish Setup" }
        return toAsk.fromAnotherAgent ? "Move to Hoard" : "Make New Key"
    }

    /// "a", "a and b", "a, b and c".
    static func listed(_ names: [String]) -> String {
        guard names.count > 1 else { return names.first ?? "" }
        return names.dropLast().joined(separator: ", ") + " and " + names.last!
    }

    /// Try Again, and the work behind `confirmReplace()`: makes a candidate
    /// key, or reuses one that loads, runs `init --new-owner` with it, and
    /// makes it the owner key. A failure discards nothing: Try Again calls
    /// this again, Cancel calls `cancelReplace()`. With nothing confirmed,
    /// or once the laptop no longer matches what was, it runs nothing and
    /// puts the question again.
    public func replace() async {
        guard store != nil, !isWorking else { return }
        // A promotion left over from an init that worked needs no
        // confirmation; anything that would run init does.
        guard confirmed != nil || initDoneForCandidate != nil else {
            await askToReplace()
            if !isAskingToReplace {
                // Nothing to ask: say why nothing happened. A read that
                // answered leaves a place with a replace button, which asks.
                lastAction = .replace
                switch place {
                case .notSetUp:
                    outcome = .failed("This laptop is not set up any more, so there is no owner key to replace.")
                case .unusableNow(let reason):
                    outcome = .failed("Hoard can't use the owner key just now, so it did not replace it: \(reason).")
                case .unknown, .inHoard, .lost, .otherAgent:
                    outcome = stateError.map { .failed($0) }
                }
            }
            return
        }
        work = .replacing
        isWorking = true
        await runReplacement()
    }

    /// The replacement itself, with `isWorking` already taken for it.
    private func runReplacement() async {
        guard let store else {
            isWorking = false
            return
        }
        defer { isWorking = false }
        outcome = nil
        rejoinSteps = []
        lastAction = .replace
        replacing = true
        // Every run starts from a fresh read: nothing runs on a laptop that
        // can't be read, or that has changed since the owner confirmed.
        let s: SetupState
        switch await read() {
        case .failure(let e):
            outcome = .failed(e.description)
            return
        case .success(let read):
            s = read
        }
        let key: any OwnerKeySigner
        do {
            key = try store.candidateForReplacement(prompts: buildPrompts)
        } catch {
            outcome = .failed("Hoard could not read or make the new owner key: \(error.localizedDescription)")
            readStore()
            return
        }
        let fingerprint = SSHWire.fingerprint(key.publicKeyX963)
        readStore()
        let result: InitOutcome
        if let done = initDoneForCandidate, done.fingerprint == fingerprint, s.ownerFingerprint == fingerprint {
            // init took the candidate and the laptop still trusts it: only
            // the promotion is left.
            result = done.outcome
        } else {
            initDoneForCandidate = nil
            guard let c = confirmed, matches(s, c, candidate: fingerprint) else {
                confirmed = nil
                outcome = .failed("This laptop's runners, sinks or owner key have changed since you confirmed. Try Again to see what it would drop now.")
                return
            }
            // An init that works uses the confirmation up. After one that
            // fails, Try Again may run init again while the laptop still
            // matches what the owner agreed to.
            do {
                confirmed?.initRan = true
                result = try await initLaptop(fingerprint, true)
                confirmed = nil
            } catch {
                outcome = .failed(Self.text(error))
                // Whether init got far enough to trust the candidate decides
                // whether Cancel is safe.
                _ = await read()
                return
            }
            // client.json is rewritten: serve restarts on it whether or not
            // the promotion below works, and not again when Try Again
            // finishes the promotion.
            announceInit(ownerFingerprint: result.ownerFingerprint)
        }
        do {
            try store.promoteCandidate()
        } catch {
            initDoneForCandidate = (fingerprint, result)
            outcome = .failed("allmyram now trusts the new key, but Hoard could not save it as the owner key: \(error.localizedDescription)")
            _ = await read()
            return
        }
        initDoneForCandidate = nil
        confirmed = nil
        replacing = false
        outcome = .done(result)
        rejoinSteps = Self.rejoinSteps(result)
        _ = await read()
    }

    /// Whether `init --new-owner` would drop only what the owner confirmed:
    /// no runner or sink beyond those named, and the owner key the one
    /// confirmed, or the candidate once an `init` under this agreement could
    /// have made it so.
    private func matches(_ s: SetupState, _ c: Asked, candidate: String) -> Bool {
        Set(s.runners).isSubset(of: Set(c.runners)) && Set(s.sinks).isSubset(of: Set(c.sinks))
            && (s.ownerFingerprint == c.ownerFingerprint || (c.initRan && s.ownerFingerprint == candidate))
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
    public var canCancelReplace: Bool { replacing && !isWorking && candidate != nil && !candidateMayBeTrusted }

    /// Discards the candidate, after reading the laptop's setup again to be
    /// sure it doesn't trust it.
    public func cancelReplace() async {
        guard let store, canCancelReplace else { return }
        work = .cancelling
        isWorking = true
        defer { isWorking = false }
        // Decide on this read itself, never on an older cached state.
        let result = await read()
        guard case .success(let s) = result, let held = candidate,
              s.ownerFingerprint != held.fingerprint, initDoneForCandidate?.fingerprint != held.fingerprint
        else {
            // Kept: say why, so the sheet stays up with Try Again.
            lastAction = .replace
            if case .failure(let e) = result {
                outcome = .failed(e.description)
            } else if candidate == nil {
                outcome = .failed("Hoard could not load the new key, so it did not cancel.")
            } else {
                outcome = .failed("Hoard kept the new key, because this laptop now trusts it.")
            }
            return
        }
        do {
            try store.discardCandidate()
            outcome = nil
            replacing = false
            confirmed = nil
        } catch {
            outcome = .failed("Hoard could not remove the new key: \(error.localizedDescription)")
        }
        readStore()
    }

    /// The names come from the laptop's setup, so they go into parts,
    /// never into a sentence read for backticks.
    static func rejoinSteps(_ o: InitOutcome) -> [CodeText] {
        o.droppedRunners.map {
            CodeText([.words("Rejoin \($0): run "), .command("allmyram invite"), .words(" here, then paste the invite into "),
                      .command("sudo allmyram-warden install --name \($0) --join"), .words(" on \($0) ("),
                      .command("allmyram install --name \($0) --join"), .words(" on a Mac).")])
        } + o.droppedSinks.map {
            CodeText([.words("Rejoin the sink \($0): run "), .command("allmyram invite --sink"),
                      .words(" here, then paste the invite into "),
                      .command("sudo allmyram-warden install --role sink --name \($0) --join"), .words(" on \($0) ("),
                      .command("allmyram install --role sink --name \($0) --join"), .words(" on a Mac).")])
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
                                        commands: CodeText(fixed: "Run `allmyram invite` in a terminal, then paste the invite into "
                                            + "`sudo allmyram-warden install --name NAME --join` on the runner "
                                            + "(`allmyram install --name NAME --join` on a Mac).")))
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
