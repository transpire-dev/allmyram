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
    /// What the stream changed since `beginRunList`, in order, done again
    /// over the list when it comes, since the list was asked for before.
    @ObservationIgnored private var sinceListAsked: [StreamStep]?
    /// When the last snapshot was sent: a run that ended after it ended
    /// while the stream was open, and its event is still to be told of.
    @ObservationIgnored private var snapshotTime: APITime?
    /// When each runner's latest `runner` event since the last snapshot was
    /// sent, so a slower `GET /v1/hoard` does not undo it.
    @ObservationIgnored private var runnerEventTimes: [String: APITime] = [:]

    private enum StreamStep {
        case run(Run)
        /// A snapshot's rule 2, by the run IDs its runners list.
        case prune(listed: Set<String>)
    }

    public init() {}

    /// Applies one event and returns what to tell the owner of.
    @discardableResult
    public func apply(_ event: Event) -> [Notice] {
        switch event {
        case .snapshot(let t, let h):
            freshness = .live
            snapshotTime = t
            runnerEventTimes = [:]
            return takeHealth(h)
        case .runner(let t, let r):
            // Rule 3. serve sends a snapshot first, so health is set; a
            // runner before it has nothing to join and waits for it.
            guard var h = health else { return [] }
            if let i = h.runners.firstIndex(where: { $0.name == r.name }) {
                h.runners[i] = r
            } else {
                h.runners.append(r)
            }
            health = h
            runnerEventTimes[r.name] = t
            refreshLive(from: r)
            sortRuns()
            return []
        case .run(_, let r):
            sinceListAsked?.append(.run(r))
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

    /// Takes a whole `Health` from `GET /v1/hoard`. One older than the
    /// `Health` held is ignored, and a runner whose `runner` event was sent
    /// after this one was asked for is kept as that event gave it.
    @discardableResult
    public func applyHealth(_ h: Health) -> [Notice] {
        if let held = health, h.time < held.time { return [] }
        var merged = h
        for (i, r) in merged.runners.enumerated() {
            if let t = runnerEventTimes[r.name], t > h.time,
               let newer = health?.runners.first(where: { $0.name == r.name }) {
                merged.runners[i] = newer
            }
        }
        return takeHealth(merged)
    }

    /// Rule 2, and the verdict's notice.
    private func takeHealth(_ h: Health) -> [Notice] {
        health = h
        let listed = Set(h.runners.flatMap { $0.activeRuns.map(\.runId) })
        sinceListAsked?.append(.prune(listed: listed))
        prune(listed: listed)
        sortRuns()
        return Notifier.notice(forHealth: h, state: &notifier).map { [$0] } ?? []
    }

    /// Call just before asking `GET /v1/runs`, so what the stream changes
    /// while it is asked for is done again over the list.
    public func beginRunList() {
        sinceListAsked = []
    }

    /// Takes a run list from `GET /v1/runs`. Each of its runs replaces the
    /// run of the same identity. A run of this laptop's the list lacks is
    /// kept, as it may have passed out of the list's window; a run from
    /// elsewhere the list lacks is dropped, since `runs` lists those only
    /// while they run.
    ///
    /// A list the sink did not answer for is the ledger alone: it knows no
    /// heartbeat, so it cannot say a run is running. Then a run the stream
    /// holds as `running` or `unknown` stays so unless the list ends it,
    /// and runs from elsewhere stay.
    ///
    /// What the stream changed since `beginRunList` is done again on top.
    /// No run of the list that ended before the last snapshot is told of,
    /// then or later, unless the stream saw it in flight.
    public func applyRunList(_ list: RunList) {
        let withSink = list.sink.answered
        let ids = Set(list.runs.map(\.id))
        if withSink {
            for (id, r) in runsByID where r.elsewhere && !ids.contains(id) {
                runsByID[id] = nil
            }
        }
        for r in list.runs {
            if !withSink, r.state != .ended, let held = runsByID[r.id],
               held.state == .running || held.state == .unknown {
                continue
            }
            put(r)
        }
        Notifier.settle(list.runs, endedBy: snapshotTime, state: &notifier)
        for step in sinceListAsked ?? [] {
            switch step {
            case .run(let r): put(r)
            case .prune(let listed): prune(listed: listed)
            }
        }
        sinceListAsked = nil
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

    /// Rule 2: drop every run from elsewhere that no runner lists.
    private func prune(listed: Set<String>) {
        for (id, r) in runsByID where r.elsewhere && !listed.contains(r.runId ?? id) {
            runsByID[id] = nil
        }
    }

    /// A `run` event carries a running run's `live` only when its state
    /// changes; its runner's heartbeat has the newest figures. Copy them to
    /// the runs it lists that are running or unknown.
    private func refreshLive(from runner: RunnerHealth) {
        guard let seen = runner.lastHeartbeat, let age = runner.ageSeconds else { return }
        for a in runner.activeRuns {
            for (id, r) in runsByID where r.runId == a.runId && (r.state == .running || r.state == .unknown) {
                runsByID[id]?.live = Live(seen: seen, ageSeconds: age, memoryBytes: a.memoryBytes, cpuSeconds: a.cpuSeconds)
            }
        }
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
