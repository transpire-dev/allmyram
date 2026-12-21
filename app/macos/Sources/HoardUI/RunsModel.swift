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

/// The Runs tab: the list, newest first, its filters, and the selection.
/// It filters the runs the store holds; it asks `serve` for nothing but the
/// selected run's output and its cancel.
@MainActor
@Observable
public final class RunsModel {
    /// A repository's name, as the repo column shows it; nil for all.
    public var repo: String?
    public var runner: String?
    public var outcome: RunOutcome?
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

    public init(store: HoardStore, hoardRenewsDayKey: Bool = true,
                actions: @escaping @MainActor () -> (any RunActions)?) {
        self.store = store
        self.hoardRenewsDayKey = hoardRenewsDayKey
        self.actions = actions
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
        let names = Set(store.runs.compactMap(RunPresentation.repo)).sorted()
        var c = names.map { FilterChoice(value: $0, title: $0) }
        if store.runs.contains(where: \.elsewhere) {
            c.append(FilterChoice(value: Self.elsewhere, title: "sent from elsewhere"))
        }
        return c
    }

    /// Every runner the hoard knows, and any other a run names.
    public var runnerChoices: [FilterChoice] {
        let names = Set((store.health?.runners.map(\.name) ?? []) + store.runs.compactMap(\.runner)).sorted()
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

    /// Said in place of the list when it is empty.
    public var emptyText: String? {
        if !filtered.isEmpty { return nil }
        // Before a list was read, the stream's runs alone say nothing of
        // the runs a filter would match.
        if store.ledger == nil { return "Run list not read yet" }
        if store.runs.isEmpty { return "No runs in the last 24 hours." }
        return "No run matches these filters."
    }

    /// Said under the filters when the list may be missing something: the
    /// ledger or the sink could not be read whole, or the list could not be
    /// read at all. A sink not asked because of the day key is the app
    /// model's `runsDayKeyLine`, beside Renew Day Key.
    public func warnings(runsError: String?) -> [String] {
        var w: [String] = []
        if let e = runsError { w.append("The run list could not be read: \(e)") }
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

    /// The count under the list: "8 runs", "3 of 8 runs".
    public var countText: String {
        // Nothing is counted before a list was read: the stream's runs
        // alone are not all of them.
        if store.ledger == nil { return "" }
        let all = store.runs.count
        let shown = filtered.count
        let noun = all == 1 ? "run" : "runs"
        return filtering ? "\(shown) of \(all) \(noun)" : "\(all) \(noun)"
    }
}
