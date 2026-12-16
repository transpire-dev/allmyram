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

    @ObservationIgnored private let process: ServeProcess
    @ObservationIgnored private let streamOptions: StreamOptions
    @ObservationIgnored private let runsQuery: RunsQuery
    @ObservationIgnored private var serveTask: Task<Void, Never>?
    @ObservationIgnored private var streamTask: Task<Void, Never>?

    static let keptWarnings = 50

    public init(configuration: ServeConfiguration, store: HoardStore = HoardStore(),
                streamOptions: StreamOptions = StreamOptions(), runsQuery: RunsQuery = RunsQuery()) {
        self.store = store
        self.process = ServeProcess(configuration)
        self.streamOptions = streamOptions
        self.runsQuery = runsQuery
    }

    /// Starts `serve`, or starts it again after `stop` or a failure to
    /// start, as when the owner has set the path to `allmyram`.
    public func start() {
        serveTask?.cancel()
        serveTask = Task {
            let updates = await process.start()
            for await u in updates {
                self.take(u)
            }
        }
    }

    /// Stops following events and stops `serve`.
    public func stop() async {
        serveTask?.cancel()
        serveTask = nil
        dropStream("stopped")
        await process.stop()
    }

    /// Reads the run list again, as a view may ask after changing filters
    /// elsewhere or to be sure.
    public func refreshRuns() async {
        guard let client else { return }
        await readRuns(client)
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
            let c = APIClient(ready: r)
            client = c
            follow(c)
            // With no sink the stream sends no snapshot; this answer is
            // then the only Health there is. HoardStore ignores it once a
            // snapshot has come.
            let asked = store.beginHealth()
            Task {
                if let h = try? await c.health() { self.tell(self.store.applyHealth(h, asked: asked)) }
            }
        case .exited(let status, let reason, _):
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
                switch u {
                case .opened:
                    listDue = true
                case .event(let e):
                    self.tell(self.store.apply(e))
                    // Rule 1: the run list, once the stream has given its
                    // first event; again on each new stream, for what was
                    // missed while it was closed.
                    if listDue {
                        listDue = false
                        Task { await self.readRuns(c) }
                    }
                case .unreadable:
                    break
                case .closed(let reason, _):
                    self.store.serveLost(reason)
                }
            }
        }
    }

    private func readRuns(_ c: APIClient) async {
        store.beginRunList()
        do {
            let list = try await c.runs(runsQuery)
            guard client?.ready == c.ready else { return }
            store.applyRunList(list)
            runsError = nil
        } catch {
            store.abandonRunList()
            runsError = error.description
        }
    }

    private func tell(_ notices: [Notice]) {
        for n in notices { onNotice?(n) }
    }
}
