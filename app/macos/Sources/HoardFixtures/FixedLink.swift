// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import HoardKit
import HoardUI
import Observation
import Synchronization

/// A link to a `serve` that is not there: its state is set by hand.
@MainActor
@Observable
public final class FixedLink: ServeLink {
    public var serve: ServeUpdate?
    public var client: APIClient? { nil }
    public var runsError: String?
    public var runsSinkError: String?
    public var runsSinkAwaitedSince: Date?
    public var runsSinkTook: TimeInterval?
    /// How many times the run list was asked to be read again.
    public private(set) var refreshes = 0

    public func refreshRuns() async { refreshes += 1 }

    public init(serve: ServeUpdate?, runsError: String? = nil) {
        self.serve = serve
        self.runsError = runsError
    }

    /// serve as it is once ready.
    public static var ready: FixedLink {
        FixedLink(serve: .ready(Fixtures.decode(Ready.self,
            #"{"listen":"127.0.0.1:49152","token":"q3Jx8m0Zr5tY1uVwB2cD4eF6gH8iJ0kL2mN4oP6qR8s","version":"v0.9.0"}"#)))
    }
}

/// Answers for the detail pane, from pages given in advance.
public final class FixedActions: RunActions, @unchecked Sendable {
    // Read and written on the main actor only, by tests and previews.
    public var pages: [OutputAnswer]
    public var cancelError: APIError?
    /// The run's JSON as serve would send it; nil answers 404.
    public var runJSONBody: String?
    /// While set, each output and run JSON request waits for it to open,
    /// so a test can see what is shown while one is under way.
    public var gate: Gate?
    /// How many requests are answered before the gate holds them, and how
    /// many it holds; those after are answered at once.
    public var gateFrom = 0
    public var gateCount = Int.max
    /// Fails a request whose task was cancelled while it waited, as
    /// URLSession does.
    public var failsWhenCancelled = false
    private var requests = 0
    public private(set) var asked: [OutputCursor] = []
    public private(set) var askedJSON: [String] = []
    public private(set) var cancelled: [String] = []

    public init(pages: [OutputAnswer] = [], cancelError: APIError? = nil, runJSONBody: String? = nil) {
        self.pages = pages
        self.cancelError = cancelError
        self.runJSONBody = runJSONBody
    }

    public func output(_ id: String, from cursor: OutputCursor) async throws(APIError) -> OutputAnswer {
        asked.append(cursor)
        await held()
        if failsWhenCancelled, Task.isCancelled { throw .transport("cancelled") }
        guard !pages.isEmpty else { throw .status(404, "run \"\(id)\": no output") }
        return pages.removeFirst()
    }

    public func runJSON(_ id: String) async throws(APIError) -> Data {
        askedJSON.append(id)
        await held()
        guard let body = runJSONBody else { throw .status(404, "run \"\(id)\": no such run in this laptop's ledger") }
        return Data(body.utf8)
    }

    private func held() async {
        requests += 1
        if requests > gateFrom, requests - gateFrom <= gateCount { await gate?.wait() }
    }

    public func cancel(_ id: String) async throws(APIError) -> CancelAnswer {
        cancelled.append(id)
        if let e = cancelError { throw e }
        return Fixtures.decode(CancelAnswer.self, #"{"cancelled":true}"#)
    }
}

/// A gate requests wait at until it is opened; open once, it stays open.
public final class Gate: Sendable {
    private let state = Mutex<(open: Bool, waiting: [CheckedContinuation<Void, Never>])>((false, []))

    public init() {}

    /// How many requests wait at the gate now.
    public var waiting: Int { state.withLock { $0.waiting.count } }

    public func wait() async {
        await withCheckedContinuation { (c: CheckedContinuation<Void, Never>) in
            let go = state.withLock { s in
                if s.open { return true }
                s.waiting.append(c)
                return false
            }
            if go { c.resume() }
        }
    }

    public func open() {
        let waiting = state.withLock { s in
            s.open = true
            defer { s.waiting = [] }
            return s.waiting
        }
        waiting.forEach { $0.resume() }
    }
}

/// Settings kept in memory alone, for tests and previews.
public final class MemoryDefaults: SettingsDefaults {
    public private(set) var values: [String: Any] = [:]

    public init() {}

    public func string(forKey defaultName: String) -> String? { values[defaultName] as? String }
    public func set(_ value: Any?, forKey defaultName: String) { values[defaultName] = value }
}
