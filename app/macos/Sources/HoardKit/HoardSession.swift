// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import Observation

/// The app's link to the hoard: it runs `allmyram serve`, follows its
/// events into a `HoardStore`, reads the run list when each stream opens,
/// and hands what to tell the owner to `onNotice`.
@MainActor
@Observable
public final class HoardSession {
    public let store: HoardStore
    /// The client of the `serve` running now; nil while there is none.
    /// Views ask it for a run, its output, or to cancel it.
    public private(set) var client: APIClient?
    /// What `serve` last did.
    public private(set) var serve: ServeUpdate?
    /// Why the last run list could not be read; nil once one is.
    public private(set) var runsError: String?
    /// Why serve could not give the run list with the sink's figures, the
    /// ledger's list read and on show; nil once one is given.
    public private(set) var runsSinkError: String?
    /// serve's recent stderr lines, newest last.
    public private(set) var warnings: [String] = []
    /// When the run list was first asked of the sink, the ledger's list
    /// shown; nil while no sink request is under way. A read of the same
    /// range queued behind, or read again on a snapshot, keeps it, so a
    /// view shows one wait.
    public private(set) var runsSinkAwaitedSince: Date?
    /// How long the sink's figures took, over the same span the wait was
    /// shown for, in seconds; nil while they are awaited, when the sink did
    /// not answer, and when it was not asked.
    public private(set) var runsSinkTook: TimeInterval?

    /// Called on the main actor for each notice.
    @ObservationIgnored public var onNotice: (@MainActor (Notice) -> Void)?

    @ObservationIgnored let process: ServeProcess
    @ObservationIgnored private let streamOptions: StreamOptions
    @ObservationIgnored private let now: @MainActor () -> Date
    @ObservationIgnored private let waitUntil: @MainActor (Date) async throws -> Void
    /// Wakes the session when a held run's `overdue_at` comes, so a run
    /// past its usual time is told of with no window or menu open and no
    /// event from serve; and the time it is set for.
    @ObservationIgnored private var overdueTimer: (due: Date, task: Task<Void, Never>)?
    @ObservationIgnored private var serveTask: Task<Void, Never>?
    @ObservationIgnored private var streamTask: Task<Void, Never>?
    /// One run list is asked for at a time, since the store keeps what the
    /// stream changes for one list; each read waits for the one before.
    @ObservationIgnored private var lastRead: Task<Void, Never>?
    @ObservationIgnored private var queuedRead: Task<Void, Never>?
    /// The sink's list awaited, and the range it is of.
    @ObservationIgnored private var sinkList: (task: Task<RunList, any Error>, since: String?)?
    /// The range the wait, error and time for the sink are of.
    @ObservationIgnored private var sinkRange: String?
    /// A run list is being read, and a snapshot came while it was.
    @ObservationIgnored private var readingRuns = false
    @ObservationIgnored private var snapshotDuringRead = false

    /// For tests to wait on: stops under way, and callers waiting for a
    /// run list.
    @ObservationIgnored private(set) var stopsInProgress = 0
    @ObservationIgnored private(set) var runListWaiters = 0
    /// For tests: a held run's `overdue_at` is awaited.
    var overdueTimerSet: Bool { overdueTimer != nil }
    /// Ledger lists asked as serve was ready and not yet taken or dropped.
    @ObservationIgnored private(set) var readsAtServeReady = 0

    static let keptWarnings = 50

    /// The store holds every run of its list (`GET /v1/runs` over the
    /// store's `runsSince`) and what the stream adds; views filter what
    /// they show, or ask the client for other lists.
    /// The store's clock (`HoardStore.now`) times the run list's reads and
    /// says when a run is past its usual time. `waitUntil` returns once
    /// that clock has reached a time, or throws when cancelled; nil waits
    /// on the system's clock.
    public init(configuration: ServeConfiguration, store: HoardStore = HoardStore(),
                streamOptions: StreamOptions = StreamOptions(),
                waitUntil: (@MainActor (Date) async throws -> Void)? = nil) {
        self.store = store
        self.process = ServeProcess(configuration)
        self.streamOptions = streamOptions
        let now = store.now
        self.now = now
        self.waitUntil = waitUntil ?? { date in
            try await Task.sleep(for: .seconds(max(0, date.timeIntervalSince(now()))))
        }
    }

    /// Starts `serve`, or starts it again after `stop` or a failure to
    /// start, as when the owner has set the path to `allmyram`.
    public func start() {
        let previous = serveTask
        previous?.cancel()
        serveTask = Task {
            await previous?.value
            guard !Task.isCancelled else { return }
            let updates = await process.start()
            for await u in updates {
                self.take(u)
            }
        }
    }

    /// Stops following events and stops `serve`, and returns once it has
    /// exited.
    public func stop() async {
        stopsInProgress += 1
        defer { stopsInProgress -= 1 }
        let t = serveTask
        serveTask = nil
        t?.cancel()
        sinkList?.task.cancel()
        overdueTimer?.task.cancel()
        overdueTimer = nil
        // A start still on its way to ServeProcess gets there first, so the
        // stop below finds its child.
        await t?.value
        dropStream("stopped")
        await process.stop()
        // A read that ended during the waits above may have set it again.
        overdueTimer?.task.cancel()
        overdueTimer = nil
    }

    /// Reads the run list again, as when the store's range changed.
    public func refreshRuns() async {
        await readRuns()
    }

    private func take(_ u: ServeUpdate) {
        switch u {
        case .warning(let line):
            warnings.append(line)
            if warnings.count > Self.keptWarnings { warnings.removeFirst(warnings.count - Self.keptWarnings) }
            return
        case .starting:
            break
        case .ready(let r):
            // A new serve: its first snapshot or Health replaces what the
            // store holds, which is kept on show until then.
            store.serveLost("waiting for the new serve's first snapshot")
            // A serve replaced by a second start gives no exit, so what was
            // said of the last serve's sink is forgotten here too.
            forgetSinkState()
            let c = APIClient(ready: r)
            client = c
            follow(c)
            askHealth(c)
            Task { await self.readLedgerAtOnce(c) }
        case .exited(-1, let reason, _, _):
            dropStream("allmyram serve: \(reason)")
        case .exited(let status, let reason, _, _):
            dropStream("allmyram serve exited with status \(status): \(reason)")
        case .failed(let why):
            dropStream(why)
        }
        serve = u
    }

    private func dropStream(_ reason: String) {
        streamTask?.cancel()
        streamTask = nil
        client = nil
        forgetSinkState()
        store.serveLost(reason)
    }

    /// What was said of the sink was of another range: the range now
    /// chosen starts with nothing awaited, failed or timed.
    private func forgetSinkStateOfAnotherRange() {
        if store.runsSince != sinkRange {
            forgetSinkState()
            sinkRange = store.runsSince
        }
    }

    /// No sink awaited, failed or timed: as for a new serve or range.
    private func forgetSinkState() {
        runsSinkAwaitedSince = nil
        runsSinkError = nil
        runsSinkTook = nil
    }

    private func follow(_ c: APIClient) {
        streamTask?.cancel()
        streamTask = Task {
            var listDue = false
            for await u in c.events(streamOptions) {
                // What an earlier serve's stream gives after a new serve
                // is ready is no longer news.
                guard self.client?.ready == c.ready else { break }
                switch u {
                case .opened:
                    listDue = true
                case .event(let e):
                    // A snapshot means the sink answers now (`connected`
                    // always comes with one right after it); a list read
                    // without the sink, or not read at all, lacks what it
                    // knows, so it is read again.
                    if case .snapshot = e {
                        if self.readingRuns {
                            // A read under way may have been answered before
                            // the sink came back; it is judged by its own
                            // result when it ends, not by the list before it.
                            self.snapshotDuringRead = true
                        } else if self.store.runsSink?.answered != true || self.runsError != nil || self.runsSinkError != nil {
                            listDue = true
                        }
                    }
                    self.tell(self.store.apply(e))
                    // Rule 1: the run list, once the stream has given its
                    // first event; again on each new stream, for what was
                    // missed while it was closed.
                    if listDue {
                        listDue = false
                        Task { await self.readRuns() }
                    }
                case .unreadable:
                    break
                case .closed(let reason, _):
                    self.store.serveLost(reason)
                }
            }
        }
    }

    /// Asks the current serve for the run list, after the read before it,
    /// and returns once this one has been taken or has failed. The read is
    /// the session's own task, so a caller that is cancelled does not cut
    /// it short.
    private func readRuns() async {
        runListWaiters += 1
        defer { runListWaiters -= 1 }
        // The sink's list of a range no longer chosen is not waited for:
        // the ledger's list of the new one shows at once.
        if let awaited = sinkList, awaited.since != store.runsSince {
            awaited.task.cancel()
        }
        forgetSinkStateOfAnotherRange()
        // Callers that come while a read waits for its turn share it.
        if let q = queuedRead {
            await q.value
            return
        }
        let previous = lastRead
        let read = Task {
            await previous?.value
            self.queuedRead = nil
            await self.readRunsOnce()
        }
        queuedRead = read
        lastRead = read
        await read.value
    }

    /// The ledger's list as soon as serve is ready. The list with the
    /// sink is asked once the stream has given its first event (rule 1),
    /// which a new serve gives only once the sink has answered or failed;
    /// nothing says the sink is awaited before it is asked. A read begun
    /// since overtakes this.
    private func readLedgerAtOnce(_ c: APIClient) async {
        readsAtServeReady += 1
        defer { readsAtServeReady -= 1 }
        let ask = store.beginRunList(sink: false)
        guard let list = try? await c.runs(ask.query), client?.ready == c.ready, store.awaits(ask),
              store.runsSince == ask.query.since else {
            store.abandonRunList(ask)
            return
        }
        tell(store.applyRunList(list, asked: ask))
        runsError = nil
    }

    /// The ledger's list, shown at once, then the same list with the
    /// sink's figures, which may take serve's whole sink budget.
    private func readRunsOnce() async {
        guard let c = client else { return }
        // A read queued before the range changed reads the range now chosen.
        forgetSinkStateOfAnotherRange()
        readingRuns = true
        defer {
            readingRuns = false
            let current = client?.ready == c.ready
            var again = false
            if snapshotDuringRead {
                snapshotDuringRead = false
                again = current && (runsError != nil || runsSinkError != nil || store.runsSink?.answered != true)
            }
            if again {
                Task { await self.readRuns() }
            } else if current, queuedRead == nil {
                // A read queued behind this one, or read again above, goes
                // on with the wait; a new serve's wait is its own.
                runsSinkAwaitedSince = nil
            }
        }
        let ledgerAsk = store.beginRunList(sink: false)
        let ledgerList: RunList
        do {
            ledgerList = try await c.runs(ledgerAsk.query)
        } catch {
            store.abandonRunList(ledgerAsk)
            if client?.ready == c.ready, store.runsSince == ledgerAsk.query.since {
                runsError = error.description
                runsSinkError = nil
                runsSinkTook = nil
            }
            return
        }
        // A list of a range since left is not taken: it would drop runs
        // of the range now chosen, whose read is queued behind this one.
        guard client?.ready == c.ready, store.runsSince == ledgerAsk.query.since else {
            store.abandonRunList(ledgerAsk)
            return
        }
        tell(store.applyRunList(ledgerList, asked: ledgerAsk))
        runsError = nil
        // A laptop with no sink has nothing more to say. A name that could
        // not be read is asked about, so the sink's list says why.
        guard !ledgerList.sink.laptopHasNoSink else {
            runsSinkError = nil
            runsSinkTook = nil
            return
        }
        let sinkAsk = store.beginRunList()
        if runsSinkAwaitedSince == nil { runsSinkAwaitedSince = now() }
        runsSinkTook = nil
        let task = Task { try await c.runs(sinkAsk.query) }
        sinkList = (task, sinkAsk.query.since)
        let result = await task.result
        sinkList = nil
        // A range left before the read for the new one cancelled this.
        guard client?.ready == c.ready, !task.isCancelled, store.runsSince == sinkAsk.query.since else {
            store.abandonRunList(sinkAsk)
            return
        }
        switch result {
        case .success(let list):
            tell(store.applyRunList(list, asked: sinkAsk))
            runsSinkError = nil
            if list.sink.answered, let since = runsSinkAwaitedSince {
                runsSinkTook = now().timeIntervalSince(since)
            }
        case .failure(let error):
            store.abandonRunList(sinkAsk)
            runsSinkError = (error as? APIError)?.description ?? error.localizedDescription
        }
    }

    /// With no sink the stream sends no snapshot, so `GET /v1/hoard` is
    /// then the only Health there is. Asked once serve is ready, and again
    /// with the stream's backoff while it fails, until a snapshot comes or
    /// this serve is gone. HoardStore ignores an answer once a snapshot has
    /// come.
    private func askHealth(_ c: APIClient) {
        Task {
            var wait: Duration?
            while client?.ready == c.ready, !store.hasSnapshot {
                let asked = store.beginHealth()
                do {
                    let h = try await c.health()
                    guard client?.ready == c.ready else { return }
                    tell(store.applyHealth(h, asked: asked))
                    return
                } catch {
                    let next = streamOptions.backoff.next(after: wait, lasted: .zero)
                    wait = next
                    try? await Task.sleep(for: next)
                }
            }
        }
    }

    private func tell(_ notices: [Notice]) {
        for n in notices { onNotice?(n) }
        tellOverdue()
    }

    /// Tells of the runs past their usual time now, and sets the timer for
    /// the next `overdue_at` to come.
    private func tellOverdue() {
        // With no serve there is nothing live to tell of, nor a timer to
        // keep: the next serve's events set it again.
        guard client != nil else {
            overdueTimer?.task.cancel()
            overdueTimer = nil
            return
        }
        // One reading of the clock for both, so a time passed between
        // them is not left with neither notice nor timer.
        let at = now()
        for n in store.overdueNotices(at: at) { onNotice?(n) }
        let next = store.nextOverdue(after: at)
        guard next != overdueTimer?.due else { return }
        overdueTimer?.task.cancel()
        overdueTimer = nil
        guard let next else { return }
        let wait = waitUntil
        let task = Task { [weak self] in
            do { try await wait(next) } catch { return }
            guard let self, !Task.isCancelled, self.overdueTimer?.due == next else { return }
            self.overdueTimer = nil
            self.tellOverdue()
        }
        overdueTimer = (next, task)
    }
}
