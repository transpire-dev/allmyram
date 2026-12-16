// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import Observation

/// How current the picture is.
public enum Freshness: Hashable, Sendable {
    /// No snapshot yet.
    case waiting
    /// Following the hoard as it changes.
    case live
    /// `serve` lost the sink (a `disconnected` event); the picture is as it
    /// was then, until the next snapshot.
    case sinkLost(error: String, sink: SinkStatus?)
    /// The app lost `serve`, or the event stream from it; the picture is as
    /// it was then.
    case serveLost(String)
}

/// What the app knows of the hoard: what `hoard --json` and `runs --json`
/// would give, kept current by the events of `/v1/events` as "Rules for a
/// viewer" in docs/reference/hoard-json.md say. It decides nothing that
/// `serve` decides: the verdict and the problems are `serve`'s.
@MainActor
@Observable
public final class HoardStore {
    /// The last `Health`, its runners replaced by later `runner` events.
    public private(set) var health: Health?
    /// The runs, newest first by their earliest time.
    public private(set) var runs: [Run] = []
    /// The last run list's ledger status; nil before the first list.
    public private(set) var ledger: LedgerStatus?
    /// The last run list's sink status; nil before the first list.
    public private(set) var runsSink: SinkStatus?
    public private(set) var freshness: Freshness = .waiting

    public var verdict: Verdict? { health?.verdict }
    public var problems: [String] { health?.problems ?? [] }
    public var isStale: Bool { freshness != .live }

    @ObservationIgnored private var runsByID: [String: Run] = [:]
    @ObservationIgnored private var notifier = NotifierState()
    /// The run events applied since `beginRunList`, applied again over the
    /// list when it comes, since the list was asked for before them.
    @ObservationIgnored private var runEventsDuringList: [Run]?
    /// When the last snapshot was sent: a run that ended after it ended
    /// while the stream was open, and its event is still to be told of.
    @ObservationIgnored private var snapshotTime: APITime?

    public init() {}

    /// Applies one event and returns what to tell the owner of.
    @discardableResult
    public func apply(_ event: Event) -> [Notice] {
        switch event {
        case .snapshot(let t, let h):
            freshness = .live
            snapshotTime = t
            return applyHealth(h)
        case .runner(_, let r):
            // Rule 3. serve sends a snapshot first, so health is set; a
            // runner before it has nothing to join and waits for it.
            guard var h = health else { return [] }
            if let i = h.runners.firstIndex(where: { $0.name == r.name }) {
                h.runners[i] = r
            } else {
                h.runners.append(r)
            }
            health = h
            return []
        case .run(_, let r):
            runEventsDuringList?.append(r)
            put(r)
            sortRuns()
            return Notifier.notice(forRun: r, state: &notifier).map { [$0] } ?? []
        case .disconnected(_, let error, let sink):
            freshness = .sinkLost(error: error, sink: sink)
            return []
        case .connected, .unknown:
            // After connected a snapshot follows at once; until then the
            // picture stays as stale as it was.
            return []
        }
    }

    /// Takes a whole `Health`, from a snapshot or `GET /v1/hoard`: rule 2.
    /// A `Health` older than the one held, as a `GET` asked for before a
    /// newer snapshot and answered after it, is ignored.
    @discardableResult
    public func applyHealth(_ h: Health) -> [Notice] {
        if let held = health, h.time < held.time { return [] }
        health = h
        let listed = Set(h.runners.flatMap { $0.activeRuns.map(\.runId) })
        for (id, r) in runsByID where r.elsewhere && !listed.contains(r.runId ?? id) {
            runsByID[id] = nil
        }
        sortRuns()
        return Notifier.notice(forHealth: h, state: &notifier).map { [$0] } ?? []
    }

    /// Call just before asking `GET /v1/runs`, so the run events that arrive
    /// while it is asked for are applied again over the list.
    public func beginRunList() {
        runEventsDuringList = []
    }

    /// Takes a run list from `GET /v1/runs`. Each of its runs replaces the
    /// run of the same identity. A run of this laptop's the list lacks is
    /// kept, as it may have passed out of the list's window; a run from
    /// elsewhere the list lacks is dropped, since `runs` lists those only
    /// while they run. The run events since `beginRunList` are applied
    /// again on top. No run of the list that ended before the last snapshot
    /// is told of, then or later.
    public func applyRunList(_ list: RunList) {
        let ids = Set(list.runs.map(\.id))
        for (id, r) in runsByID where r.elsewhere && !ids.contains(id) {
            runsByID[id] = nil
        }
        for r in list.runs { put(r) }
        Notifier.settle(list.runs, endedBy: snapshotTime, state: &notifier)
        for r in runEventsDuringList ?? [] { put(r) }
        runEventsDuringList = nil
        ledger = list.ledger
        runsSink = list.sink
        sortRuns()
    }

    /// The app lost `serve` or its event stream.
    public func serveLost(_ reason: String) {
        freshness = .serveLost(reason)
    }

    /// Rules 4 and 6: replace by identity, or add, or drop a run from
    /// elsewhere that ended.
    private func put(_ r: Run) {
        if r.state == .ended && ((r.end == nil && r.key == nil) || r.elsewhere) {
            if let runId = r.runId { runsByID[runId] = nil }
            runsByID[r.id] = nil
            return
        }
        if r.key != nil, let runId = r.runId, runsByID[runId]?.key == nil {
            runsByID[runId] = nil
        }
        runsByID[r.id] = r
    }

    private func sortRuns() {
        runs = runsByID.values.sorted { a, b in
            switch (a.earliest, b.earliest) {
            case let (x?, y?) where x != y: return x > y
            case (_?, nil): return true
            case (nil, _?): return false
            default: return a.id < b.id
            }
        }
    }
}
