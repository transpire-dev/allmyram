// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import HoardKit
import Observation

/// A choice in a filter: its value, and the words for it.
public struct FilterChoice: Sendable, Hashable, Identifiable {
    public var value: String
    public var title: String
    public var id: String { value }
}

/// Where the app keeps a setting between launches: `UserDefaults` in the
/// app, `MemoryDefaults` in tests, so they leave nothing in the home.
/// Previews give none, and remember nothing.
public protocol SettingsDefaults: AnyObject {
    func string(forKey defaultName: String) -> String?
    func set(_ value: Any?, forKey defaultName: String)
}

extension UserDefaults: SettingsDefaults {}

/// The run list's wait for the sink's figures, the ledger's list shown,
/// as the link to `serve` says it.
public struct SinkWait: Sendable, Hashable {
    /// When the wait began; nil while there is none.
    public var since: Date?
    /// How long the sink took to answer the last list, in seconds; nil
    /// when it did not answer or was not asked.
    public var took: TimeInterval?
    /// serve could not give the sink's list: nothing more is to come
    /// until the list is read again.
    public var failed: Bool

    public init(since: Date? = nil, took: TimeInterval? = nil, failed: Bool = false) {
        self.since = since
        self.took = took
        self.failed = failed
    }

    public static let idle = SinkWait()
}

/// What the filter bar shows at its end: the count, or that the sink's
/// figures are awaited.
public struct RunCountLine: Sendable, Hashable {
    public var text: String
    /// The sink is awaited: the bar shows a spinner with `text`.
    public var waiting: Bool
    /// `text` with how long the sink took, shown in its place when the bar
    /// has room.
    public var withTime: String?
    /// What is shown in place of `text` when the bar has no room for it:
    /// the seconds alone beside the spinner.
    public var short: String?
    public var help: String?
    /// What VoiceOver says in place of `text`, which changes each second.
    public var accessibilityLabel: String?
    /// How long the sink is awaited, or took, for VoiceOver in any width.
    public var accessibilityValue: String?

    public init(text: String, waiting: Bool = false, withTime: String? = nil, short: String? = nil,
                help: String? = nil, accessibilityLabel: String? = nil, accessibilityValue: String? = nil) {
        self.text = text
        self.waiting = waiting
        self.withTime = withTime
        self.short = short
        self.help = help
        self.accessibilityLabel = accessibilityLabel
        self.accessibilityValue = accessibilityValue
    }
}

/// How far back the Runs tab lists runs.
public enum RunsSince: String, CaseIterable, Identifiable, Sendable {
    case day = "24h"
    case week = "7d"
    case month = "30d"
    case all = "all"

    public var id: Self { self }

    /// The `since` of `GET /v1/runs`.
    public var query: String { rawValue }

    public var title: String {
        switch self {
        case .day: "Last 24 hours"
        case .week: "Last 7 days"
        case .month: "Last 30 days"
        case .all: "All"
        }
    }

    /// The range in a sentence: "the last 7 days", "all runs".
    var phrase: String {
        switch self {
        case .day: "the last 24 hours"
        case .week: "the last 7 days"
        case .month: "the last 30 days"
        case .all: "all runs"
        }
    }

    /// Said in place of the list when no run is in the range.
    var noRuns: String {
        switch self {
        case .day: "No runs in the last 24 hours."
        case .week: "No runs in the last 7 days."
        case .month: "No runs in the last 30 days."
        case .all: "No runs yet."
        }
    }

    /// The list is empty, and the ledger could not be read whole: a file,
    /// or a line, not read may have held a run.
    var noRunsReadFromTheLedger: String {
        switch self {
        case .day: "No runs could be read from this laptop's ledger for the last 24 hours."
        case .week: "No runs could be read from this laptop's ledger for the last 7 days."
        case .month: "No runs could be read from this laptop's ledger for the last 30 days."
        case .all: "No runs could be read from this laptop's ledger."
        }
    }

    /// The list is empty, but the sink has yet to say whether runs from
    /// other laptops are in it.
    var noRunsInTheLedger: String {
        switch self {
        case .day: "No runs in this laptop's ledger for the last 24 hours."
        case .week: "No runs in this laptop's ledger for the last 7 days."
        case .month: "No runs in this laptop's ledger for the last 30 days."
        case .all: "No runs in this laptop's ledger yet."
        }
    }
}

/// The Runs tab: the list, newest first, its filters, and the selection.
/// It filters the runs the store holds, and chooses how far back the
/// store's list reaches; it asks `serve` itself for nothing but the
/// selected run's output and its cancel.
@MainActor
@Observable
public final class RunsModel {
    /// A repository's name, as the repo column shows it; nil for all.
    public var repo: String?
    public var runner: String?
    public var outcome: RunOutcome?
    /// How far back the list reaches. Choosing another range reads the
    /// list again at once, and is remembered.
    public var since: RunsSince {
        didSet {
            guard since != oldValue else { return }
            store.runsSince = since.query
            defaults?.set(since.rawValue, forKey: Self.sinceKey)
            reading = Task { await reread() }
        }
    }
    public private(set) var selection: String?
    /// The selected run's output and cancel.
    public private(set) var detail: RunDetailModel?

    /// The value of the repo filter that picks runs from elsewhere.
    public static let elsewhere = "\u{0}elsewhere"

    @ObservationIgnored private let store: HoardStore
    @ObservationIgnored private let actions: @MainActor () -> (any RunActions)?
    /// Whether Hoard has an `allmyram` of its own to renew the day key, so a
    /// run's details can point at Renew Day Key.
    @ObservationIgnored private let hoardRenewsDayKey: Bool
    /// Where the range is remembered; nil for nowhere.
    @ObservationIgnored private let defaults: (any SettingsDefaults)?
    /// Reads the run list again, over the store's range.
    @ObservationIgnored private let reread: @MainActor () async -> Void
    /// How the list is being read now.
    @ObservationIgnored private let sinkWait: @MainActor () -> SinkWait
    /// The read a choice of range started, for tests to wait on.
    @ObservationIgnored private(set) var reading: Task<Void, Never>?

    /// The defaults key under which the range is remembered.
    public static let sinceKey = "runsSince"

    /// The range is the one remembered in `defaults`, else the last 24
    /// hours; the store asks for it from the start.
    public init(store: HoardStore, hoardRenewsDayKey: Bool = true, defaults: (any SettingsDefaults)? = nil,
                reread: @escaping @MainActor () async -> Void = {},
                sinkWait: @escaping @MainActor () -> SinkWait = { .idle },
                actions: @escaping @MainActor () -> (any RunActions)?) {
        self.sinkWait = sinkWait
        self.store = store
        self.hoardRenewsDayKey = hoardRenewsDayKey
        self.defaults = defaults
        self.reread = reread
        self.actions = actions
        since = defaults?.string(forKey: Self.sinceKey).flatMap(RunsSince.init(rawValue:)) ?? .day
        store.runsSince = since.query
    }

    /// The detail of a run's open window, if it has one, for the pane to
    /// share.
    @ObservationIgnored var openDetail: (@MainActor (String) -> RunDetailModel?)?

    /// Selects a run, or none; a new run gets a fresh detail, so output and
    /// a cancel's words never carry over from another, unless the run's
    /// window is open, whose detail the pane then shares.
    public func select(_ id: String?) {
        guard id != selection else { return }
        if let d = detail, d.save.progress != nil { saving[d.runID] = d }
        saving = saving.filter { $0.value.save.progress != nil }
        selection = id
        detail = id.map { openDetail?($0) ?? saving[$0] ?? newDetail($0) }
    }

    /// Details left while their Save Output was reading, so that coming
    /// back to the run shows its progress and Cancel.
    @ObservationIgnored private var saving: [String: RunDetailModel] = [:]

    /// Keeps a detail whose save is under way, as when its run's window
    /// closes, so the pane shows the save when the run is selected.
    func keepWhileSaving(_ d: RunDetailModel) {
        if d.save.progress != nil { saving[d.runID] = d }
    }

    func newDetail(_ id: String) -> RunDetailModel {
        RunDetailModel(runID: id, hoardRenewsDayKey: hoardRenewsDayKey, actions: actions)
    }

    /// How often the list and the detail are drawn again: see `ClockTicks`.
    public func tickInterval(live: Bool) -> TimeInterval { ClockTicks.interval(store.runs, live: live) }

    public var selectedRun: Run? {
        guard let s = selection else { return nil }
        return store.runs.first { $0.id == s }
    }

    /// The runs the filters let through, newest first. While the picture
    /// is not `live`, a running run says since when it runs, not a time
    /// that grows.
    public func rows(_ clock: ViewClock, live: Bool = true) -> [RunRow] {
        filtered.map { RunRow($0, clock, live: live) }
    }

    var filtered: [Run] {
        store.runs.filter { r in
            if let repo, Self.repoValue(r) != repo { return false }
            if let runner, r.runner != runner { return false }
            if let outcome, RunOutcome(r) != outcome { return false }
            return true
        }
    }

    /// A run's value in the repo filter: its repository's name, or
    /// `elsewhere` for a run sent from another machine. A run with neither,
    /// as a keyless run `attach` alone recorded, matches no choice.
    static func repoValue(_ r: Run) -> String? {
        RunPresentation.repo(r) ?? (r.elsewhere ? elsewhere : nil)
    }

    /// Every repository the runs name, in order, and "sent from elsewhere"
    /// last when any run was.
    public var repoChoices: [FilterChoice] {
        // The repo chosen stays a choice when a narrower range has none of
        // its runs, so the pop-up still shows what filters the list.
        let chosen = repo.flatMap { $0 == Self.elsewhere ? nil : $0 }
        let names = Set(store.runs.compactMap(RunPresentation.repo) + (chosen.map { [$0] } ?? [])).sorted()
        var c = names.map { FilterChoice(value: $0, title: $0) }
        if store.runs.contains(where: \.elsewhere) || repo == Self.elsewhere {
            c.append(FilterChoice(value: Self.elsewhere, title: "sent from elsewhere"))
        }
        return c
    }

    /// Every runner the hoard knows, and any other a run names.
    public var runnerChoices: [FilterChoice] {
        // The runner chosen stays a choice, as the repo does.
        let names = Set((store.health?.runners.map(\.name) ?? []) + store.runs.compactMap(\.runner)
                        + (runner.map { [$0] } ?? [])).sorted()
        return names.map { FilterChoice(value: $0, title: $0) }
    }

    public var outcomeChoices: [RunOutcome] {
        [.running, .unknown, .started, .noReply, .passed, .failed, .cancelled]
    }

    public var filtering: Bool { repo != nil || runner != nil || outcome != nil }

    public func clearFilters() {
        repo = nil
        runner = nil
        outcome = nil
    }

    /// The range of the list the store holds; nil before one was taken. A
    /// list asked with no range is serve's default, the day's.
    var listedRange: RunsSince? {
        guard store.ledger != nil else { return nil }
        return RunsSince(rawValue: store.listedSince ?? RunsSince.day.query)
    }

    /// Said in place of the list when it is empty.
    public var emptyText: String? {
        if !filtered.isEmpty { return nil }
        // Before a list was read, the stream's runs alone say nothing of
        // the runs a filter would match.
        // Until a list of the range chosen comes, the last list says
        // nothing of it, filtered or not.
        if store.ledger == nil || listedRange != since { return "Run list not read yet" }
        if store.runs.isEmpty {
            if let l = store.ledger, l.error != nil || !l.unreadFiles.isEmpty || l.skippedLines > 0 {
                return since.noRunsReadFromTheLedger
            }
            return store.listHasTheSinksRuns ? since.noRuns : since.noRunsInTheLedger
        }
        return "No run matches these filters."
    }

    /// Said under the filters when the list may be missing something: the
    /// ledger or the sink could not be read whole, serve could not give the
    /// sink's list, or the list could not be read at all. A sink not asked because of the day key is the app
    /// model's `runsDayKeyLine`, beside Renew Day Key.
    public func warnings(runsError: String?, runsSinkError: String? = nil) -> [String] {
        var w: [String] = []
        if let e = runsSinkError {
            w.append("The sink's figures could not be read: \(e). Only this laptop's ledger was read.")
        }
        if let e = runsError {
            w.append("The run list could not be read: \(e)")
            // The list on show is still the last one taken, of the range
            // before; while the new one is on its way, nothing need be said.
            if let shown = listedRange, shown != since {
                w.append("The last list read is of \(shown.phrase), not \(since.phrase).")
            }
        }
        if let l = store.ledger {
            if let e = l.error { w.append("This laptop's ledger could not be read: \(e)") }
            if l.skippedLines > 0 {
                w.append("\(l.skippedLines) line\(l.skippedLines == 1 ? "" : "s") of the ledger could not be read.")
            }
            if !l.unreadFiles.isEmpty {
                w.append("Ledger files not read to the end: \(l.unreadFiles.joined(separator: ", ")).")
            }
        }
        if let s = store.runsSink, s.shouldWarn, s.dayKeyProblem == nil {
            w.append("Without the sink's figures: \(s.error ?? "the sink did not answer").")
        }
        return w
    }

    /// How long the sink is awaited before the bar says so: a quicker
    /// answer shows nothing, so nothing flashes.
    public static let waitShownAfter: TimeInterval = 0.4

    /// When the wait for the sink began, for a view to draw the bar again
    /// each second from; nil while there is none.
    public var sinkAwaitedSince: Date? { sinkWait().since }

    /// The end of the filter bar at `now`: "Waiting for the sink… 4s"
    /// once the sink has been awaited for `waitShownAfter`, else the
    /// count, with how long the sink took when that was a second or more.
    public func countLine(_ now: Date) -> RunCountLine {
        let state = sinkWait()
        if let since = state.since {
            let elapsed = now.timeIntervalSince(since)
            if elapsed >= Self.waitShownAfter {
                let time = elapsed < 1 ? "" : Self.seconds(elapsed)
                let text = time.isEmpty ? "Waiting for the sink…" : "Waiting for the sink… \(time)"
                return RunCountLine(text: text, waiting: true, short: time,
                                    help: "The sink's figures, and runs from other laptops, follow.",
                                    accessibilityLabel: "Waiting for the sink's figures",
                                    accessibilityValue: Self.seconds(elapsed))
            }
        }
        if let took = state.took, took >= 1 {
            let time = took < 60 ? String(format: "%.1fs", took) : Self.seconds(took)
            return RunCountLine(text: countText, withTime: "\(countText) · sink took \(time)",
                                help: "The sink took \(time) to answer", accessibilityValue: "sink took \(time)")
        }
        return RunCountLine(text: countText)
    }

    /// Whole seconds: "9s", "1m05s".
    static func seconds(_ t: TimeInterval) -> String {
        let s = Int(t.rounded(.down))
        return s < 60 ? "\(s)s" : "\(s / 60)m" + String(format: "%02ds", s % 60)
    }

    /// The count under the list: "8 runs", "3 of 8 runs", or "8 runs so
    /// far" while the sink's answer for the range is still to come.
    public var countText: String {
        // Nothing is counted before a list was read: the stream's runs
        // alone are not all of them.
        if store.ledger == nil { return "" }
        let all = store.runs.count
        let shown = filtered.count
        let noun = all == 1 ? "run" : "runs"
        let count = filtering ? "\(shown) of \(all) \(noun)" : "\(all) \(noun)"
        // Until the sink has answered for the range, the list is the
        // ledger's, and a run from another laptop may yet come.
        // A sink that did not answer gives nothing more until the list is
        // read again, so the count says "so far" only while one is to come.
        let wait = sinkWait()
        let more = !store.listHasTheSinksRuns && (wait.since != nil || (!store.sinkListTaken && !wait.failed))
        return more ? "\(count) so far" : count
    }
}
