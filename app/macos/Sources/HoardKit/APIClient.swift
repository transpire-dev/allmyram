// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import Synchronization

/// Why a request to `serve` failed.
public enum APIError: Error, Hashable, Sendable, CustomStringConvertible {
    /// `serve` answered with this status and, from its `{"error":…}` body,
    /// these words.
    case status(Int, String)
    /// As `status`, when serve's body also says `day_key_problem`: the
    /// laptop's day key stopped the request, so a new one mends it. The
    /// words are serve's, for a terminal.
    case dayKey(DayKeyProblem, Int, String)
    /// `serve` could not be reached, or the request did not finish.
    case transport(String)
    /// `serve` answered 200 with something that is not the shape asked for.
    case badAnswer(String)

    public var description: String {
        switch self {
        case .status(let code, let words), .dayKey(_, let code, let words): "serve answered \(code): \(words)"
        case .transport(let words): "serve could not be reached: \(words)"
        case .badAnswer(let words): "serve's answer could not be read: \(words)"
        }
    }
}

/// The filters of `GET /v1/runs`, as `runs`'s flags.
public struct RunsQuery: Sendable, Hashable {
    /// A Go duration such as `90m`, whole days such as `7d`, or `all`; nil
    /// for serve's default, 24h.
    public var since: String?
    public var repo: String?
    public var runner: String?
    public var state: RunState?
    /// False for `sink=0`: the ledger alone, answered at once.
    public var sink: Bool

    public init(since: String? = nil, repo: String? = nil, runner: String? = nil, state: RunState? = nil, sink: Bool = true) {
        self.since = since
        self.repo = repo
        self.runner = runner
        self.state = state
        self.sink = sink
    }

    var items: [URLQueryItem] {
        var q: [URLQueryItem] = []
        if let since { q.append(.init(name: "since", value: since)) }
        if let repo { q.append(.init(name: "repo", value: repo)) }
        if let runner { q.append(.init(name: "runner", value: runner)) }
        if let state { q.append(.init(name: "state", value: state.rawValue)) }
        if !sink { q.append(.init(name: "sink", value: "0")) }
        return q
    }
}

/// A client of one `allmyram serve`, from its ready line.
public struct APIClient: Sendable {
    public let ready: Ready
    private let session: URLSession

    /// The header every request carries.
    public static let tokenHeader = "Allmyram-Token"

    public init(ready: Ready, session: URLSession = APIClient.defaultSession) {
        self.ready = ready
        self.session = session
    }

    /// No cache, no cookies: every answer is asked afresh, as serve keeps
    /// no cache either.
    public static let defaultSession: URLSession = {
        let c = URLSessionConfiguration.ephemeral
        c.requestCachePolicy = .reloadIgnoringLocalCacheData
        c.urlCache = nil
        c.httpCookieStorage = nil
        return URLSession(configuration: c)
    }()

    /// `GET /v1/hoard`.
    public func health() async throws(APIError) -> Health {
        try await get(["v1", "hoard"])
    }

    /// `GET /v1/runs`.
    public func runs(_ query: RunsQuery = RunsQuery()) async throws(APIError) -> RunList {
        try await send(runsRequest(query))
    }

    /// serve gives the run list's sink 30 s (hoard.SinkQueryBudget), as
    /// for output; this waits longer, so its words come in place of a
    /// timeout of its own.
    func runsRequest(_ query: RunsQuery) -> URLRequest {
        request(["v1", "runs"], query: query.items, timeout: 40)
    }

    /// `GET /v1/runs/ID`; `id` is a run's key or run ID.
    public func run(_ id: String) async throws(APIError) -> RunAnswer {
        try await get(["v1", "runs", id])
    }

    /// The `run` member of `GET /v1/runs/ID`, its bytes as serve wrote
    /// them, for a viewer that shows the JSON itself. The answer is read as
    /// `run(_:)` reads it first, so a run that is not a Run is refused the
    /// same way.
    public func runJSON(_ id: String) async throws(APIError) -> Data {
        let data = try await body(request(["v1", "runs", id]))
        do {
            _ = try HoardJSON.decode(RunAnswer.self, from: data)
        } catch {
            throw .badAnswer(String(describing: error))
        }
        guard let run = JSONText.member("run", of: data) else { throw .badAnswer("no run in the answer") }
        return run
    }

    /// `GET /v1/runs/ID/output`, one page from `cursor`. The next page
    /// starts at `answer.next(after: cursor)`, while `answer.more`.
    public func output(_ id: String, from cursor: OutputCursor = OutputCursor()) async throws(APIError) -> OutputAnswer {
        try await send(outputRequest(id, from: cursor))
    }

    /// serve gives the sink's output query 30 s (hoard.SinkQueryBudget)
    /// before it answers in its own words; this waits longer, so those
    /// words arrive in place of a timeout of its own.
    func outputRequest(_ id: String, from cursor: OutputCursor) -> URLRequest {
        request(["v1", "runs", id, "output"], query: [
            .init(name: "stdout", value: String(cursor.stdout)),
            .init(name: "stderr", value: String(cursor.stderr)),
        ], timeout: 40)
    }

    /// `POST /v1/runs/ID/cancel`. A refusal, such as 409 while the runner
    /// is still stopping the sandbox, throws `.status` with serve's words.
    public func cancel(_ id: String) async throws(APIError) -> CancelAnswer {
        try await send(request(["v1", "runs", id, "cancel"], method: "POST", timeout: 60))
    }

    // MARK: requests

    func url(scheme: String, _ path: [String], query: [URLQueryItem] = []) -> URL {
        var c = URLComponents()
        c.scheme = scheme
        // The contract wants Host to be the listening address, as here.
        let parts = ready.listen.split(separator: ":", omittingEmptySubsequences: false)
        c.host = parts.dropLast().joined(separator: ":")
        c.port = Int(parts.last ?? "")
        // A key or run ID is one segment, so a "/" in it must not split it.
        var segment = CharacterSet.urlPathAllowed
        segment.remove("/")
        c.percentEncodedPath = "/" + path.map { $0.addingPercentEncoding(withAllowedCharacters: segment) ?? $0 }
            .joined(separator: "/")
        // URLComponents leaves "+" as it is in a query, and Go reads it as
        // a space, so a value is encoded here, "+" included.
        var value = CharacterSet.urlQueryAllowed
        value.remove(charactersIn: "+&=;")
        c.percentEncodedQueryItems = query.isEmpty ? nil : query.map {
            URLQueryItem(name: $0.name, value: $0.value?.addingPercentEncoding(withAllowedCharacters: value))
        }
        return c.url!
    }

    func request(_ path: [String], query: [URLQueryItem] = [], method: String = "GET",
                 timeout: TimeInterval = 30, scheme: String = "http") -> URLRequest {
        var r = URLRequest(url: url(scheme: scheme, path, query: query))
        r.httpMethod = method
        r.timeoutInterval = timeout
        r.setValue(ready.token, forHTTPHeaderField: Self.tokenHeader)
        return r
    }

    private func get<T: Decodable>(_ path: [String], query: [URLQueryItem] = []) async throws(APIError) -> T {
        try await send(request(path, query: query))
    }

    private func send<T: Decodable>(_ r: URLRequest) async throws(APIError) -> T {
        let data = try await body(r)
        do {
            return try HoardJSON.decode(T.self, from: data)
        } catch {
            throw .badAnswer(String(describing: error))
        }
    }

    /// The body of a 200 answer; any other status throws with serve's words.
    private func body(_ r: URLRequest) async throws(APIError) -> Data {
        let data: Data
        let response: URLResponse
        do {
            (data, response) = try await session.data(for: r)
        } catch {
            throw .transport(error.localizedDescription)
        }
        let code = (response as? HTTPURLResponse)?.statusCode ?? 0
        guard code == 200 else {
            let said = try? HoardJSON.decode(ErrorBody.self, from: data)
            let words = said?.error ?? String(decoding: data.prefix(200), as: UTF8.self)
            if let problem = said?.dayKeyProblem { throw .dayKey(problem, code, words) }
            throw .status(code, words)
        }
        return data
    }
}

// MARK: events

/// What the event stream does.
public enum StreamUpdate: Sendable, Hashable {
    /// The WebSocket is open and its first message has come; the event
    /// follows. Ask `GET /v1/runs` now (rule 1 of "Rules for a viewer").
    case opened
    case event(Event)
    /// A message that is not an event this reader can read; skipped.
    case unreadable(String)
    /// The WebSocket closed or could not open; it is opened again after
    /// `retryIn`.
    case closed(reason: String, retryIn: Duration)
}

/// How the event stream keeps itself alive.
public struct StreamOptions: Sendable, Hashable {
    /// How often to ping serve. serve pings every 15 s and closes a viewer
    /// silent for 30 s; this side pings too, to find a serve that has gone.
    public var pingInterval: Duration
    /// How long a ping may wait for its pong before the socket is given up.
    public var pingTimeout: Duration
    public var backoff: Backoff
    /// The largest message taken; a snapshot is a few kB.
    public var maximumMessageSize: Int
    /// Counts the pings sent, for tests to wait on.
    var pingProbe: PingProbe?

    public init(pingInterval: Duration = .seconds(15), pingTimeout: Duration = .seconds(15),
                backoff: Backoff = Backoff(), maximumMessageSize: Int = 4 << 20) {
        self.pingInterval = pingInterval
        self.pingTimeout = pingTimeout
        self.backoff = backoff
        self.maximumMessageSize = maximumMessageSize
    }
}

/// How many pings a stream has sent; compared by identity.
final class PingProbe: Sendable, Hashable {
    private let count = Mutex(0)
    var sent: Int { count.withLock { $0 } }
    func add() { count.withLock { $0 += 1 } }
    static func == (a: PingProbe, b: PingProbe) -> Bool { a === b }
    func hash(into h: inout Hasher) { h.combine(ObjectIdentifier(self)) }
}

extension APIClient {
    /// `GET /v1/events`: the events, kept open, opened again with backoff
    /// whenever it closes, until the stream is no longer iterated.
    public func events(_ options: StreamOptions = StreamOptions()) -> AsyncStream<StreamUpdate> {
        let (stream, out) = AsyncStream<StreamUpdate>.makeStream(bufferingPolicy: .unbounded)
        let task = Task { await self.follow(options, out) }
        out.onTermination = { _ in task.cancel() }
        return stream
    }

    private func follow(_ options: StreamOptions, _ out: AsyncStream<StreamUpdate>.Continuation) async {
        var wait: Duration?
        while !Task.isCancelled {
            let began = ContinuousClock.now
            let reason = await connectOnce(options, out)
            guard !Task.isCancelled else { break }
            let next = options.backoff.next(after: wait, lasted: ContinuousClock.now - began)
            wait = next
            out.yield(.closed(reason: reason, retryIn: next))
            try? await Task.sleep(for: next)
        }
        out.finish()
    }

    /// One WebSocket, until it closes; gives why it closed.
    private func connectOnce(_ options: StreamOptions, _ out: AsyncStream<StreamUpdate>.Continuation) async -> String {
        let socket = session.webSocketTask(with: request(["v1", "events"], timeout: 30, scheme: "ws"))
        socket.maximumMessageSize = options.maximumMessageSize
        socket.resume()
        let pinger = Task { await Self.keepPinging(socket, options) }
        defer {
            pinger.cancel()
            socket.cancel(with: .goingAway, reason: nil)
        }
        var opened = false
        while true {
            let message: URLSessionWebSocketTask.Message
            do {
                message = try await withTaskCancellationHandler {
                    try await socket.receive()
                } onCancel: {
                    socket.cancel(with: .goingAway, reason: nil)
                }
            } catch {
                pinger.cancel()
                if await pinger.value {
                    return "serve did not answer a ping within \(options.pingTimeout)"
                }
                if let code = (socket.response as? HTTPURLResponse)?.statusCode, code != 101 {
                    // As 503 for a seventeenth viewer.
                    return "serve refused the stream (\(code))"
                }
                return Self.closeReason(socket) ?? error.localizedDescription
            }
            if !opened {
                opened = true
                out.yield(.opened)
            }
            let data: Data
            switch message {
            case .string(let s): data = Data(s.utf8)
            case .data(let d): data = d
            @unknown default: continue
            }
            do {
                out.yield(.event(try Event(json: data)))
            } catch {
                out.yield(.unreadable(String(decoding: data.prefix(200), as: UTF8.self)))
            }
        }
    }

    private static func closeReason(_ socket: URLSessionWebSocketTask) -> String? {
        guard socket.closeCode != .invalid else { return nil }
        let (code, words) = closeFrame(code: socket.closeCode.rawValue, reason: socket.closeReason ?? Data())
        return "serve closed the stream (\(code))" + (words.isEmpty ? "" : ": \(words)")
    }

    /// The close status and words from what URLSessionWebSocketTask gives.
    /// On macOS 27 it gives 1005, "no status", and the whole close payload
    /// as the reason, status bytes included. 1005 is never sent in a close
    /// frame, so a payload beside it is read as the frame: two bytes of
    /// status, big-endian, then the words.
    static func closeFrame(code: Int, reason: Data) -> (Int, String) {
        let b = [UInt8](reason)
        if code == 1005, b.count >= 2 {
            return (Int(b[0]) << 8 | Int(b[1]), String(decoding: b[2...], as: UTF8.self))
        }
        return (code, String(decoding: b, as: UTF8.self))
    }

    /// Pings every `pingInterval`; a ping with no pong within `pingTimeout`
    /// gives the socket up, which ends its receive. True when it gave up.
    /// A ping that could not be sent stops the pinging: the socket has
    /// failed, and its receive says why.
    private static func keepPinging(_ socket: URLSessionWebSocketTask, _ options: StreamOptions) async -> Bool {
        while !Task.isCancelled {
            do { try await Task.sleep(for: options.pingInterval) } catch { return false }
            switch await ping(socket, timeout: options.pingTimeout, probe: options.pingProbe) {
            case .pong: continue
            case .failed: return false
            case .timedOut:
                if Task.isCancelled { return false }
                socket.cancel(with: .goingAway, reason: Data("no pong".utf8))
                return true
            }
        }
        return false
    }

    enum Ping: Sendable { case pong, failed, timedOut }

    /// One ping. Cancellation answers `.failed` at once, so a socket being
    /// given up never waits out the timeout: URLSession may never call the
    /// ping's handler once the socket has closed.
    private static func ping(_ socket: URLSessionWebSocketTask, timeout: Duration, probe: PingProbe?) async -> Ping {
        let once = Once()
        let answer = await withTaskCancellationHandler {
            await withCheckedContinuation { (c: CheckedContinuation<Ping, Never>) in
                once.set(c)
                socket.sendPing { error in once.resume(error == nil ? .pong : .failed) }
                probe?.add()
                once.timer = Task {
                    try? await Task.sleep(for: timeout)
                    once.resume(.timedOut)
                }
            }
        } onCancel: {
            once.resume(.failed)
        }
        once.timer?.cancel()
        return answer
    }
}

/// A continuation resumed by whichever comes first: the pong, the timer or
/// cancellation. An answer that comes before the continuation is set, as
/// cancellation can, is kept for it.
private final class Once: Sendable {
    private enum State {
        case waiting(CheckedContinuation<APIClient.Ping, Never>?)
        case answered(APIClient.Ping)
        case done
    }
    private let state = Mutex<State>(.waiting(nil))
    private let t = Mutex<Task<Void, Never>?>(nil)
    var timer: Task<Void, Never>? {
        get { t.withLock { $0 } }
        set { t.withLock { $0 = newValue } }
    }

    func set(_ continuation: CheckedContinuation<APIClient.Ping, Never>) {
        let early: APIClient.Ping? = state.withLock { s in
            if case .answered(let value) = s {
                s = .done
                return value
            }
            s = .waiting(continuation)
            return nil
        }
        if let early { continuation.resume(returning: early) }
    }

    func resume(_ value: APIClient.Ping) {
        let c: CheckedContinuation<APIClient.Ping, Never>? = state.withLock { s in
            switch s {
            case .waiting(let c?):
                s = .done
                return c
            case .waiting(nil):
                s = .answered(value)
                return nil
            case .answered, .done:
                return nil
            }
        }
        c?.resume(returning: value)
    }
}
