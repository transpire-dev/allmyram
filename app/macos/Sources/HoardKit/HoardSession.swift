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
    /// serve's recent stderr lines, newest last.
    public private(set) var warnings: [String] = []

    /// Called on the main actor for each notice.
    @ObservationIgnored public var onNotice: (@MainActor (Notice) -> Void)?

    @ObservationIgnored let process: ServeProcess
    @ObservationIgnored private let streamOptions: StreamOptions
    @ObservationIgnored private var serveTask: Task<Void, Never>?
    @ObservationIgnored private var streamTask: Task<Void, Never>?
    /// One run list is asked for at a time, since the store keeps what the
    /// stream changes for one list; each read waits for the one before.
    @ObservationIgnored private var lastRead: Task<Void, Never>?
    @ObservationIgnored private var queuedRead: Task<Void, Never>?
    /// A run list is being read, and a snapshot came while it was.
    @ObservationIgnored private var readingRuns = false
    @ObservationIgnored private var snapshotDuringRead = false

    /// For tests to wait on: stops under way, and callers waiting for a
    /// run list.
    @ObservationIgnored private(set) var stopsInProgress = 0
    @ObservationIgnored private(set) var runListWaiters = 0

    static let keptWarnings = 50

    /// The store holds every run of its list (`GET /v1/runs` over the
    /// store's `runsSince`) and what the stream adds; views filter what
    /// they show, or ask the client for other lists.
    public init(configuration: ServeConfiguration, store: HoardStore = HoardStore(),
                streamOptions: StreamOptions = StreamOptions()) {
        self.store = store
        self.process = ServeProcess(configuration)
        self.streamOptions = streamOptions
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
        // A start still on its way to ServeProcess gets there first, so the
        // stop below finds its child.
        await t?.value
        dropStream("stopped")
        await process.stop()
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
            let c = APIClient(ready: r)
            client = c
            follow(c)
            askHealth(c)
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
        store.serveLost(reason)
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
                        } else if self.store.runsSink?.answered != true || self.runsError != nil {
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

    private func readRunsOnce() async {
        guard let c = client else { return }
        readingRuns = true
        defer {
            readingRuns = false
            if snapshotDuringRead {
                snapshotDuringRead = false
                if client?.ready == c.ready, runsError != nil || store.runsSink?.answered != true {
                    Task { await self.readRuns() }
                }
            }
        }
        let query = store.beginRunList()
        do {
            let list = try await c.runs(query)
            guard client?.ready == c.ready else {
                store.abandonRunList()
                return
            }
            tell(store.applyRunList(list))
            runsError = nil
        } catch {
            store.abandonRunList()
            if client?.ready == c.ready { runsError = error.description }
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
    }
}
