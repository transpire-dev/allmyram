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
    /// Whether the list on show has the sink's runs for its range: the
    /// sink answered a list of that range, or the laptop has no sink. Until
    /// then a run from another laptop may yet come.
    public private(set) var listHasTheSinksRuns = false
    /// Whether a list of the range asked of the sink has been taken,
    /// answered or not: after one the sink did not answer, nothing more
    /// comes until the list is read again.
    public private(set) var sinkListTaken = false
    public private(set) var freshness: Freshness = .waiting
    /// How far back each run list is asked for, as `GET /v1/runs` takes
    /// `since`; nil for serve's default, the last 24 hours. The next list
    /// taken of another range drops the runs it lacks.
    public var runsSince: String?
    /// The range of the last run list taken.
    public private(set) var listedSince: String?

    public var verdict: Verdict? { health?.verdict }
    public var problems: [Problem] { health?.problems ?? [] }
    public var isStale: Bool { freshness != .live }
    /// Whether the stream has sent a snapshot since the store began or
    /// `serve` was lost.
    public var hasSnapshot: Bool { snapshotSinceServeLost }

    @ObservationIgnored private var runsByID: [String: Run] = [:]
    @ObservationIgnored private var notifier = NotifierState()
    /// Runs a ledger list ended, without a failure, while the sink's list
    /// was still to come: told of by that list, whose figures say how long
    /// they took. The ledger's own times may be when the laptop learned
    /// of the ending, minutes after it.
    @ObservationIgnored private var endingsForTheSink: Set<String> = []
    /// What the stream changed since `beginRunList`, in order, done again
    /// over the list when it comes, since the list was asked for before.
    @ObservationIgnored private var sinceListAsked: [StreamStep]?
    /// The range of the list asked for at `beginRunList`.
    @ObservationIgnored private var askedSince: String?
    /// Whether that list was asked of the sink too.
    @ObservationIgnored private var askedSink = true
    /// How many lists were begun; the last is the one awaited.
    @ObservationIgnored private var asks = 0
    /// The range the runs held were last cut to.
    @ObservationIgnored private var prunedSince: String?
    /// False once a list of another range, not read whole, may have added
    /// runs outside `prunedSince`: the next whole list cuts them, even one
    /// of that range.
    @ObservationIgnored private var heldOnlyPrunedRange = true

    /// A snapshot has come since the store began or `serve` was lost.
    @ObservationIgnored private var snapshotSinceServeLost = false
    /// When, by `now`, an up runner's heartbeat listing each run ID last
    /// reached the store since the stream was last lost: the word that
    /// the run still runs. A row held as running can be from before an
    /// outage or a sleep, its run ended since; only fresh word
    /// (`Notifier.heardRunningFor`) counts. Snapshots, lists and run
    /// events do not refresh it: serve sends the snapshot it held when a
    /// stream opens, watch sends run events from the ledger with the last
    /// reading it had, and a list may be read from the sink before an
    /// ending reaches it. A runner event with a heartbeat other than the
    /// one held is a heartbeat as it arrives: watch sends one for each
    /// (picture.heartbeat), and serve holds none to send again.
    @ObservationIgnored private var heardRunningAt: [String: Date] = [:]
    /// The store's clock, for `heardRunningAt`.
    @ObservationIgnored public let now: @MainActor () -> Date
    /// How many snapshots have come, so an answer to a GET asked before
    /// one is known to be older than it.
    @ObservationIgnored private var snapshots = 0

    private enum StreamStep {
        case run(Run)
        /// A snapshot's rule 2, by the run IDs its runners list.
        case prune(listed: Set<String>)
        /// A runner's newest readings of its runs.
        case readings(RunnerHealth)
        /// The laptop was found to have no sink.
        case forgetSink
    }

    /// A run list asked for, from `beginRunList`.
    public struct RunListAsk: Sendable, Hashable {
        /// What to ask `GET /v1/runs` for.
        public let query: RunsQuery
        let number: Int
    }

    /// When a `GET /v1/hoard` was asked, for `applyHealth`.
    public struct HealthAsk: Sendable, Hashable {
        let snapshots: Int
    }

    /// Endings before `notifyEndingsAfter`, the time the session began, are
    /// shown but never told of, so a launch does not tell of old endings.
    /// `now` is the clock that times when a run was last heard running.
    public init(notifyEndingsAfter: Date = Date(), now: @escaping @MainActor () -> Date = Date.init) {
        notifier = NotifierState(notBefore: notifyEndingsAfter)
        self.now = now
    }

    /// Applies one event and returns what to tell the owner of.
    @discardableResult
    public func apply(_ event: Event) -> [Notice] {
        switch event {
        case .snapshot(_, let h):
            freshness = .live
            snapshotSinceServeLost = true
            snapshots += 1
            return takeHealth(h)
        case .runner(_, let r):
            // Rule 3. serve sends a snapshot first, so health is set; a
            // runner before it has nothing to join and waits for it.
            guard var h = health else { return [] }
            let held = h.runners.first { $0.name == r.name }
            // watch also sends a runner event, with the heartbeat it last
            // had, when a run ends or a runner settles: only one with a
            // heartbeat other than the one held is new word.
            if freshness == .live, r.state == .up, let beat = r.lastHeartbeat, held?.lastHeartbeat != beat {
                let at = now()
                for a in r.activeRuns { heardRunningAt[a.runId] = at }
            }
            if let i = h.runners.firstIndex(where: { $0.name == r.name }) {
                h.runners[i] = r
            } else {
                h.runners.append(r)
            }
            health = h
            sinceListAsked?.append(.readings(r))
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
            heardRunningAt = [:]
            if sink?.laptopHasNoSink == true {
                // The sink was removed: what only it said is no longer part
                // of the picture, so runs from elsewhere go, and so do
                // keyless runs not ended, which a ledger read in part may
                // have left unmarked; a keyless ending attach recorded is
                // the ledger's own. The list held had the sink's word, so
                // it is no longer taken as one that did. A sink merely lost
                // keeps all this, as it was when last known.
                sinceListAsked?.append(.forgetSink)
                forgetSink()
                runsSink = nil
                sortRuns()
            }
            return []
        case .connected, .unknown:
            // After connected a snapshot follows at once; until then the
            // picture stays as stale as it was.
            return []
        }
    }

    /// Call just before asking `GET /v1/hoard`; give the result to
    /// `applyHealth` with its answer.
    public func beginHealth() -> HealthAsk {
        HealthAsk(snapshots: snapshots)
    }

    /// Takes a whole `Health` from `GET /v1/hoard`, only while the stream
    /// has given none: before its first snapshot, or after `serve` was lost
    /// and before the new one's. Once a snapshot has come its events are
    /// newer than any answer, which may have been asked for before them, so
    /// the answer is ignored, as is one asked before a snapshot that has
    /// come since. A stream with no sink sends `disconnected` and no
    /// snapshot, so then the answer is the only `Health` there is.
    @discardableResult
    public func applyHealth(_ h: Health, asked: HealthAsk) -> [Notice] {
        guard !snapshotSinceServeLost, asked.snapshots == snapshots else { return [] }
        return takeHealth(h)
    }

    /// Rule 2, and the verdict's notice. A `Health` whose sink did not
    /// answer lists no active run, which does not mean none runs, so it
    /// drops nothing.
    private func takeHealth(_ h: Health) -> [Notice] {
        health = h
        if h.sink.status.answered {
            let listed = Set(h.runners.flatMap { $0.activeRuns.map(\.runId) })
            sinceListAsked?.append(.prune(listed: listed))
            prune(listed: listed)
        }
        sortRuns()
        return Notifier.notice(forHealth: h, state: &notifier).map { [$0] } ?? []
    }

    /// Call just before asking `GET /v1/runs`, and ask with the query it
    /// gives, so what the stream changes while it is asked for is done
    /// again over the list, and the list is taken as one of its range.
    /// `sink` false asks for the ledger's list alone (`sink=0`), which
    /// comes at once; see `applyRunList` for what it may change. A list
    /// begun overtakes any begun before it.
    @discardableResult
    public func beginRunList(sink: Bool = true) -> RunListAsk {
        sinceListAsked = []
        askedSince = runsSince
        askedSink = sink
        asks += 1
        return RunListAsk(query: RunsQuery(since: runsSince, sink: sink), number: asks)
    }

    /// Whether `ask`'s list is still the one awaited: no list was begun
    /// since, nor was it abandoned.
    public func awaits(_ ask: RunListAsk) -> Bool {
        ask.number == asks && sinceListAsked != nil
    }

    /// Call when `GET /v1/runs` failed, so the store stops keeping what
    /// the stream changes for a list that will not come. An ask overtaken
    /// by a newer one changes nothing; nil abandons whichever is awaited.
    public func abandonRunList(_ ask: RunListAsk? = nil) {
        if let ask, ask.number != asks { return }
        sinceListAsked = nil
    }

    /// Takes a run list from `GET /v1/runs`. Each of its runs replaces the
    /// run of the same identity. A run of this laptop's the list lacks is
    /// kept, as it may have passed out of the list's window; a run from
    /// elsewhere the list lacks is dropped, since `runs` lists those only
    /// while they run.
    ///
    /// A list of another range than the last list taken, as when the owner
    /// chose a narrower one, also drops each run it lacks that is not
    /// running or unknown: what the stream says runs now stays, whatever
    /// its age. The first list drops nothing, so the runs the stream
    /// brought before it stay; nor does a list whose ledger was not read
    /// whole, which may lack runs of its range: the next whole one does.
    ///
    /// A list the sink did not answer for may lack what the sink knows: a
    /// run's heartbeat, or its ending. Then a run the stream holds as
    /// `running` or `unknown`, by its identity or by its run ID alone, keeps
    /// that state and its readings under the list's other fields unless the
    /// list ends it, and runs from elsewhere stay.
    ///
    /// What the stream changed since `beginRunList` is done again on top.
    ///
    /// The ledger's list alone, asked with `sink` false, is taken as a
    /// list the sink did not answer, so it takes no reading, ending or run
    /// from elsewhere the store holds; it leaves `runsSink` as it was, as
    /// it asked the sink nothing, unless it is of another range, which
    /// the sink's word was not of. Its runs are those of the sink's list of
    /// the same range less the runs from elsewhere, so it narrows the range
    /// as that list would.
    ///
    /// A list asked with `asked` is dropped, and nothing told of, once a
    /// newer list was begun: the newer one is of the range now chosen.
    ///
    /// Returns what to tell the owner of: a run of this laptop's the store
    /// held unended that the list ends, as when the stream was down when
    /// it ended. A run the store did not hold is not told of.
    @discardableResult
    public func applyRunList(_ list: RunList, asked: RunListAsk? = nil) -> [Notice] {
        if let asked, !awaits(asked) { return [] }
        let ofSink = sinceListAsked == nil || askedSink
        let withSink = ofSink && list.sink.answered
        let ids = Set(list.runs.map(\.id))
        let since = sinceListAsked != nil ? askedSince : runsSince
        // A line skipped may have been a run's: such a list prunes nothing.
        let wholeLedger = list.ledger.error == nil && list.ledger.unreadFiles.isEmpty && list.ledger.skippedLines == 0
        if ledger == nil {
            prunedSince = since
        } else if since != prunedSince || !heldOnlyPrunedRange {
            if wholeLedger {
                for (id, r) in runsByID where !ids.contains(id) && r.state != .running && r.state != .unknown {
                    runsByID[id] = nil
                }
                prunedSince = since
                heldOnlyPrunedRange = true
            } else {
                heldOnlyPrunedRange = false
            }
        }
        // The sink's word on another range is not this one's, nor is a
        // word that the laptop had no sink once a ledger list names one.
        if !ofSink, since != listedSince || (runsSink?.laptopHasNoSink == true && !list.sink.laptopHasNoSink) {
            runsSink = nil
            listHasTheSinksRuns = false
            sinkListTaken = false
        }
        listedSince = since
        // Held unended by its key, or by its run ID alone from a heartbeat
        // before the ledger gave the key, as put merges them.
        let endedNow = list.runs.filter { r in
            guard r.key != nil, r.state == .ended, r.end != nil,
                  let held = runsByID[r.id] ?? r.runId.flatMap({ runsByID[$0] }) else { return false }
            return held.state != .ended
        }.map(\.id)
        if withSink {
            for (id, r) in runsByID where r.elsewhere && !ids.contains(id) {
                runsByID[id] = nil
            }
        }
        for var r in list.runs {
            // attach's keyless ending, when its keyed lines could not be
            // read, is the keyed run's, as put takes it.
            if !ofSink, let held = runsByID[r.id] ?? keyedRun(runId: r.key == nil ? r.runId : nil),
               held.state == .ended, held.end != nil {
                put(Self.ledgerEnding(r, over: held))
                continue
            }
            if !withSink, r.state != .ended, let held = heldInFlight(r) {
                // The newer reading wins, and with it its state.
                if r.live == nil || (held.live != nil && held.live!.seen > r.live!.seen) {
                    r.state = held.state
                    r.live = held.live
                }
                r.durationSeconds = r.durationSeconds ?? held.durationSeconds
            }
            put(r)
        }
        // A sink removed since the list was asked: its word in the list is
        // no longer the sink's answer.
        var forgotSink = false
        for step in sinceListAsked ?? [] {
            switch step {
            case .run(let r): put(r)
            case .prune(let listed): prune(listed: listed)
            case .readings(let runner): refreshLive(from: runner)
            case .forgetSink:
                forgetSink()
                forgotSink = true
            }
        }
        sinceListAsked = nil
        ledger = list.ledger
        if forgotSink {
            runsSink = nil
            listHasTheSinksRuns = false
            sinkListTaken = false
        } else if ofSink || list.sink.laptopHasNoSink {
            // A laptop with no sink, now: a retired sink's last word goes.
            runsSink = list.sink
            listHasTheSinksRuns = list.sink.answered || list.sink.laptopHasNoSink
            sinkListTaken = ofSink
        }
        sortRuns()
        var toTell = endedNow
        // A sink's list, or a ledger's that says the laptop has no sink
        // now, so none will come: what was left for the sink is told.
        if ofSink || list.sink.laptopHasNoSink {
            // One the list lacks, its ledger file unread, waits for a list
            // that has it.
            // The sink may give an ending under its run ID alone, which
            // put merges into the keyed row.
            let listedRunIDs = Set(list.runs.compactMap(\.runId))
            let had = endingsForTheSink.filter { id in
                guard let held = runsByID[id], held.state == .ended, !toTell.contains(id) else { return false }
                return ids.contains(id) || held.runId.map(listedRunIDs.contains) == true
            }
            toTell += had
            endingsForTheSink.subtract(had)
            endingsForTheSink.subtract(toTell)
        } else {
            let waiting = Set(endedNow.filter { id in runsByID[id]?.end.map { !Notifier.isFailure($0) } ?? false })
            endingsForTheSink.formUnion(waiting)
            toTell.removeAll { waiting.contains($0) }
        }
        // Told of as the store now holds it, so the notice and the row agree.
        return toTell.compactMap { id in
            runsByID[id].flatMap { Notifier.notice(forRun: $0, state: &notifier) }
        }
    }

    /// An ended run held, with what a ledger list newly says of it. The
    /// sink's ending, when held, stands over the client's the ledger has,
    /// taking only the artifacts attach recorded since; a client's ending
    /// held is the ledger's own, so the ledger's newer one replaces it.
    /// Either way timing and usage the ledger lacks stay as held, since
    /// the sink's figures may not have been kept in it.
    static func ledgerEnding(_ ledger: Run, over held: Run) -> Run {
        if held.end?.from == "sink" {
            var r = held
            r.end?.artifacts = ledger.end?.artifacts ?? held.end?.artifacts
            return r
        }
        // A row without its ending, a ledger file not read, is left to
        // put, which keeps a known ending.
        var r = ledger
        // A ledger file not read leaves fields the store held.
        r.key = r.key ?? held.key
        r.runner = r.runner ?? held.runner
        r.submitted = r.submitted ?? held.submitted
        r.started = r.started ?? held.started
        r.submit = r.submit ?? held.submit
        r.durationSeconds = r.durationSeconds ?? held.durationSeconds
        r.peakMemoryBytes = r.peakMemoryBytes ?? held.peakMemoryBytes
        if r.end?.usage == nil { r.end?.usage = held.end?.usage }
        return r
    }

    /// The app lost `serve` or its event stream.
    public func serveLost(_ reason: String) {
        freshness = .serveLost(reason)
        snapshotSinceServeLost = false
        heardRunningAt = [:]
    }

    /// What to tell the owner of at `now` of runs past their usual time
    /// (`Notifier.notice(overdue:)`): a run counts as current only while
    /// the picture is live and an up runner's heartbeat listing it came
    /// within `Notifier.heardRunningFor` of `now`. Call after each change,
    /// and at `nextOverdue`.
    public func overdueNotices(at now: Date) -> [Notice] {
        let live = freshness == .live
        // Word from after `now`, as when the clock is set back, is not
        // taken as fresh either.
        heardRunningAt = heardRunningAt.filter { (0...Notifier.heardRunningFor).contains(now.timeIntervalSince($0.value)) }
        return runs.compactMap { r in
            let current = live && r.runId.flatMap { heardRunningAt[$0] } != nil
            return Notifier.notice(overdue: r, at: now, current: current, state: &notifier)
        }
    }

    /// When `overdueNotices` may next have a notice with nothing else
    /// changed; nil for no such time.
    public func nextOverdue(after now: Date) -> Date? {
        Notifier.nextOverdue(runs, after: now, state: notifier)
    }

    /// The run held under its key with this run ID.
    private func keyedRun(runId: String?) -> Run? {
        guard let runId else { return nil }
        return runsByID.values.first { $0.key != nil && $0.runId == runId }
    }

    /// The row held for `r`, by its identity or by its run ID alone, that
    /// is running or unknown.
    private func heldInFlight(_ r: Run) -> Run? {
        [runsByID[r.id], r.runId.flatMap { runsByID[$0] }]
            .compactMap { $0 }
            .first { $0.state == .running || $0.state == .unknown }
    }

    /// Rules 4 and 6: replace by identity, or add, or drop a run from
    /// elsewhere that ended.
    ///
    /// A run ID alone, from a heartbeat, for a run held under its key, as
    /// when the list gave the key first, updates the keyed row: its state,
    /// readings and any ending, under the ledger's fields.
    private func put(_ r: Run) {
        if r.key == nil, let runId = r.runId,
           let (key, held) = runsByID.first(where: { $0.value.key != nil && $0.value.runId == runId }) {
            var merged = held
            if r.state == .ended && r.end == nil {
                // Rule 6's "no longer seen running": this run is the
                // laptop's own, so it stays, as watch sends such a run:
                // as its ledger has it, with no live.
                if held.state == .running || held.state == .unknown {
                    merged.state = .started
                    merged.live = nil
                    merged.durationSeconds = nil
                    runsByID[key] = merged
                }
                return
            }
            // A heartbeat does not undo a known ending, nor a newer reading.
            if held.state == .ended && held.end != nil && r.end == nil { return }
            if let h = held.live, let n = r.live, h.seen > n.seen { return }
            merged.state = r.state
            merged.live = r.live
            if r.end != nil {
                merged.end = r.end
                merged.ended = r.ended ?? held.ended
            }
            merged.durationSeconds = r.durationSeconds ?? held.durationSeconds
            merged.peakMemoryBytes = r.peakMemoryBytes ?? held.peakMemoryBytes
            runsByID[key] = merged
            return
        }
        if r.state == .ended && ((r.end == nil && r.key == nil) || r.elsewhere) {
            if let runId = r.runId { runsByID[runId] = nil }
            runsByID[r.id] = nil
            return
        }
        // A known ending stands: a keyed event without one, replayed over
        // a list that has it, is older news.
        if r.key != nil, r.end == nil, let held = runsByID[r.id], held.state == .ended, held.end != nil {
            return
        }
        if r.key != nil, let runId = r.runId, runsByID[runId]?.key == nil {
            runsByID[runId] = nil
        }
        runsByID[r.id] = r
    }

    /// Drops what only a sink said: runs from elsewhere, and keyless runs
    /// not ended.
    private func forgetSink() {
        for (id, r) in runsByID where r.elsewhere || (r.key == nil && r.state != .ended) {
            runsByID[id] = nil
        }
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
                // Never back in time: a list may hold a newer reading than
                // a runner event replayed over it.
                if let held = r.live, held.seen > seen { continue }
                runsByID[id]?.live = Live(seen: seen, ageSeconds: age, memoryBytes: a.memoryBytes, cpuSeconds: a.cpuSeconds)
            }
        }
    }

    private func sortRuns() {
        // As `runs` orders: newest first, then by run ID, then by key.
        runs = runsByID.values.sorted { a, b in
            switch (a.earliest, b.earliest) {
            case let (x?, y?) where x != y: return x > y
            case (_?, nil): return true
            case (nil, _?): return false
            default: return (a.runId ?? "", a.key ?? "") < (b.runId ?? "", b.key ?? "")
            }
        }
    }
}
