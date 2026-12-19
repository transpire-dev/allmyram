// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import Synchronization

/// How to start `allmyram serve`.
public struct ServeConfiguration: Sendable {
    /// The `allmyram` binary; nil to look for it on `searchPath`.
    public var executable: URL?
    /// The directories to look in, `:`-separated; nil for this process's
    /// `PATH`. An app started from the Finder has a short `PATH`, so the
    /// owner may need to set `executable`.
    public var searchPath: String?
    /// Given to `serve` as `--config`; nil for its default.
    public var configPath: String?
    /// The child's environment; nil for this process's.
    public var environment: [String: String]?
    /// How long `serve` may take to print its ready line before it is
    /// stopped and started again.
    public var readyTimeout: Duration
    public var backoff: Backoff

    public init(executable: URL? = nil, searchPath: String? = nil, configPath: String? = nil,
                environment: [String: String]? = nil, readyTimeout: Duration = .seconds(10),
                backoff: Backoff = Backoff()) {
        self.executable = executable
        self.searchPath = searchPath
        self.configPath = configPath
        self.environment = environment
        self.readyTimeout = readyTimeout
        self.backoff = backoff
    }
}

/// How long to wait before trying again: `initial`, doubling up to
/// `maximum`, and from `initial` again after an attempt that lasted at
/// least `resetAfter`, as `watch` backs off.
public struct Backoff: Sendable, Hashable {
    public var initial: Duration
    public var maximum: Duration
    public var resetAfter: Duration

    public init(initial: Duration = .seconds(1), maximum: Duration = .seconds(30), resetAfter: Duration = .seconds(30)) {
        self.initial = initial
        self.maximum = maximum
        self.resetAfter = resetAfter
    }

    /// The wait after an attempt that lasted `lasted`, the wait before it
    /// having been `previous` (nil for the first).
    public func next(after previous: Duration?, lasted: Duration) -> Duration {
        guard let previous, lasted < resetAfter else { return initial }
        return min(previous * 2, maximum)
    }
}

/// What the `serve` child is doing.
public enum ServeUpdate: Sendable, Hashable {
    /// Started; waiting for its ready line.
    case starting(executable: String)
    /// Listening; talk to it with `APIClient(ready:)`.
    case ready(Ready)
    /// A line it wrote on stderr: a warning.
    case warning(String)
    /// It ended, or was stopped for giving no ready line, or could not be
    /// started (status -1); it is started again after `restartIn`. `said`
    /// is the last line this child wrote on stderr, if it wrote any.
    case exited(status: Int32, reason: String, said: String?, restartIn: Duration)
    /// It cannot be started at all, as when `allmyram` is not found. It is
    /// not tried again until `start` is called again.
    case failed(String)
}

/// Runs `allmyram serve` as a child, as the serve contract says: with a
/// pipe as its standard input, so it exits when this process does, even
/// killed; reading its one ready line; and starting it again with backoff
/// when it dies.
public actor ServeProcess {
    private let configuration: ServeConfiguration
    private var supervisor: Task<Void, Never>?
    private var stopping: Task<Void, Never>?
    private var generation = 0
    private var child: Child?
    private var continuation: AsyncStream<ServeUpdate>.Continuation?

    public init(_ configuration: ServeConfiguration) {
        self.configuration = configuration
    }

    /// Starts `serve` and gives what it does. A second call first stops
    /// the first's child, waiting for it to exit, and ends its stream.
    public func start() async -> AsyncStream<ServeUpdate> {
        let mine = generation + 1
        await stop()
        let (stream, continuation) = AsyncStream<ServeUpdate>.makeStream()
        // A stop or start that came while this one waited has the last
        // word; this start launches nothing.
        guard generation == mine else {
            continuation.finish()
            return stream
        }
        self.continuation = continuation
        supervisor = Task { await self.supervise(continuation) }
        return stream
    }

    /// Stops `serve`: closes its standard input, which the contract says
    /// ends it, and after 2 seconds sends SIGTERM, after 2 more SIGKILL.
    /// Returns once it has exited.
    public func stop() async {
        generation += 1
        let c = child
        child = nil
        supervisor?.cancel()
        supervisor = nil
        continuation?.finish()
        continuation = nil
        // Each stop also waits for the stops before it, so none returns
        // while an earlier child is still exiting.
        let previous = stopping
        let task = Task {
            await previous?.value
            await c?.stop()
        }
        stopping = task
        stopsWaiting += 1
        await task.value
        stopsWaiting -= 1
    }

    /// How many stops, `start`'s own included, are waiting for a child to
    /// exit; tests wait on it.
    private(set) var stopsWaiting = 0

    /// The executable to run, or why there is none. Public so the app can
    /// tell the owner, before starting `serve`, that it is not found.
    public static func find(_ configuration: ServeConfiguration) -> Result<URL, ServeError> {
        if let e = configuration.executable {
            // An app opened from Downloads or a disk image runs from a mount
            // macOS makes for it and takes away later. The tunnel serve
            // starts outlives Hoard, and once its program is gone it hangs,
            // holding the sockets every allmyram command uses.
            if e.path.contains("/AppTranslocation/") { return .failure(.translocated) }
            return FileManager.default.isExecutableFile(atPath: e.path)
                ? .success(e) : .failure(.notExecutable(e.path))
        }
        let path = configuration.searchPath ?? ProcessInfo.processInfo.environment["PATH"] ?? ""
        for dir in path.split(separator: ":") where !dir.isEmpty {
            let candidate = URL(fileURLWithPath: String(dir)).appendingPathComponent("allmyram")
            if FileManager.default.isExecutableFile(atPath: candidate.path) { return .success(candidate) }
        }
        return .failure(.notFound(path))
    }

    private func supervise(_ out: AsyncStream<ServeUpdate>.Continuation) async {
        let executable: URL
        switch Self.find(configuration) {
        case .success(let e): executable = e
        case .failure(let e):
            out.yield(.failed(e.description))
            out.finish()
            return
        }
        var wait: Duration?
        while !Task.isCancelled {
            let began = ContinuousClock.now
            out.yield(.starting(executable: executable.path))
            let c: Child
            do {
                c = try Child(executable: executable, configuration: configuration, warnings: { out.yield(.warning($0)) })
            } catch {
                // Found and executable, yet not started: tried again, as
                // when it exits.
                let next = configuration.backoff.next(after: wait, lasted: ContinuousClock.now - began)
                wait = next
                out.yield(.exited(status: -1, reason: "\(executable.path) could not be started: \(error.localizedDescription)",
                                  said: nil, restartIn: next))
                try? await Task.sleep(for: next)
                continue
            }
            child = c

            // Each way but a ready line ends the child, within the bounds
            // of Child.stop, so a child that ignores its closed input or
            // SIGTERM cannot hold up the restart.
            let reason: String
            switch await c.waitForReady(timeout: configuration.readyTimeout) {
            case .ready(let r) where r.isUsable:
                out.yield(.ready(r))
                reason = "it exited"
            case .ready(let r):
                reason = "its ready line names no address and token to use: \(r.listen)"
                await c.stop()
            case .badLine(let line):
                reason = "its first line was not a ready line: \(line.prefix(200))"
                await c.stop()
            case .timedOut:
                reason = "it gave no ready line within \(configuration.readyTimeout)"
                // Not trusted to heed its input or SIGTERM by now.
                c.kill()
            case .exited:
                reason = "it exited before it was ready"
                await c.stop()
            case .cancelled:
                // stop() ends the child.
                return
            }
            guard let status = await c.exitStatus(), !Task.isCancelled else { return }
            let said = await c.lastSaid()
            guard !Task.isCancelled else { return }
            child = nil
            let next = configuration.backoff.next(after: wait, lasted: ContinuousClock.now - began)
            wait = next
            out.yield(.exited(status: status, reason: reason, said: said, restartIn: next))
            try? await Task.sleep(for: next)
        }
    }
}

extension Ready {
    /// Whether the ready line names a loopback address with a port, and a
    /// token, as the contract says it does.
    public var isUsable: Bool {
        // The token is 32 bytes in base64url, as the contract says: 43
        // characters, with or without its one "=" of padding.
        let base64url = CharacterSet(charactersIn: "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_")
        let bare = token.hasSuffix("=") ? token.dropLast() : Substring(token)
        guard let colon = listen.lastIndex(of: ":"), let port = Int(listen[listen.index(after: colon)...]),
              (1...65535).contains(port), bare.unicodeScalars.count == 43,
              bare.unicodeScalars.allSatisfy(base64url.contains) else { return false }
        let host = listen[..<colon]
        return host == "127.0.0.1" || host == "[::1]" || host == "localhost"
    }
}

public enum ServeError: Error, Hashable, CustomStringConvertible {
    case notFound(String)
    case notExecutable(String)
    /// It is inside an app macOS runs from a temporary location.
    case translocated

    public var description: String {
        switch self {
        case .notFound(let path): "allmyram was not found on the PATH (\(path)); set its path in the settings"
        case .notExecutable(let path): "\(path) is not an executable file"
        case .translocated: "Hoard is running from a temporary location; move it to Applications, then open it from there"
        }
    }
}

/// One `allmyram serve` process.
private final class Child: Sendable {
    enum Start: Sendable { case ready(Ready), badLine(String), timedOut, exited, cancelled }

    private let process: Process
    private let input: Pipe
    private let output: Pipe
    private let exit = ExitLatch()
    private let shutdown = Mutex<Task<Void, Never>?>(nil)
    /// Reads stderr to its end, passing each line on, and gives the last.
    private let errorReader: Task<String?, Never>

    init(executable: URL, configuration: ServeConfiguration, warnings: @escaping @Sendable (String) -> Void) throws {
        let p = Process()
        p.executableURL = executable
        var args = ["serve"]
        if let c = configuration.configPath { args += ["--config", c] }
        p.arguments = args
        if let env = configuration.environment { p.environment = env }
        input = Pipe()
        output = Pipe()
        let errors = Pipe()
        // The child holds the only read end of this pipe and this process
        // the only write end, so the child sees end of file on stdin when
        // this process ends, however it ends.
        p.standardInput = input
        p.standardOutput = output
        p.standardError = errors
        // Close on exec, so no other process this one spawns holds them:
        // one holding the write end of serve's input would keep it from
        // ever seeing end of file. serve gets its ends as 0, 1 and 2, which
        // the spawn makes afresh without the flag.
        for pipe in [input, output, errors] {
            for fd in [pipe.fileHandleForReading.fileDescriptor, pipe.fileHandleForWriting.fileDescriptor] {
                _ = fcntl(fd, F_SETFD, fcntl(fd, F_GETFD) | FD_CLOEXEC)
            }
        }
        let exit = self.exit
        p.terminationHandler = { p in exit.set(p.terminationStatus) }
        process = p
        try p.run()
        // Not ours to read: the child's ends of the pipes.
        try? input.fileHandleForReading.close()
        try? output.fileHandleForWriting.close()
        try? errors.fileHandleForWriting.close()
        let errorLines = Self.lines(of: errors.fileHandleForReading)
        errorReader = Task.detached {
            var last: String?
            for await line in errorLines {
                warnings(line)
                last = line
            }
            return last
        }
    }

    func waitForReady(timeout: Duration) async -> Start {
        let output = self.output
        return await withTaskGroup(of: Start.self) { g in
            g.addTask {
                // The ready line is the first and only line on stdout.
                for await line in Self.lines(of: output.fileHandleForReading) {
                    if let r = try? HoardJSON.decode(Ready.self, from: Data(line.utf8)) {
                        return .ready(r)
                    }
                    return .badLine(line)
                }
                return .exited
            }
            g.addTask {
                do { try await Task.sleep(for: timeout) } catch { return .cancelled }
                return .timedOut
            }
            let first = await g.next() ?? .cancelled
            g.cancelAll()
            switch first {
            case .timedOut:
                // The reader is still blocked on the pipe; ending the child
                // ends it with end of file. A serve that has not answered
                // in this long is not trusted to heed SIGTERM.
                self.kill()
            case .cancelled:
                // stop() closes the child's input, and the reader ends with
                // its stdout; this waits no longer.
                break
            default:
                break
            }
            return first
        }
    }

    /// The lines a pipe gives, the last one even without its newline, until
    /// it ends. Read as data comes, on a dispatch queue: `FileHandle.bytes`
    /// would block a thread of the shared pool in read(2) for as long as
    /// the pipe is quiet, and serve's stderr is quiet for its whole life,
    /// so with enough of them no thread is left to read its ready line.
    static func lines(of handle: FileHandle) -> AsyncStream<String> {
        final class Pending: Sendable { let data = Mutex(Data()) }
        let pending = Pending()
        @Sendable func text(_ d: Data.SubSequence) -> String {
            String(decoding: d.last == 0x0D ? d.dropLast() : d, as: UTF8.self)
        }
        return AsyncStream { continuation in
            continuation.onTermination = { _ in handle.readabilityHandler = nil }
            handle.readabilityHandler = { h in
                let more = h.availableData
                let (lines, ended) = pending.data.withLock { buffer -> ([String], Bool) in
                    if more.isEmpty {
                        // End of file: what is left is the last line.
                        defer { buffer = Data() }
                        return (buffer.isEmpty ? [] : [text(buffer[...])], true)
                    }
                    buffer.append(more)
                    var lines: [String] = []
                    while let newline = buffer.firstIndex(of: 0x0A) {
                        lines.append(text(buffer[..<newline]))
                        buffer.removeSubrange(...newline)
                    }
                    return (lines, false)
                }
                for line in lines { continuation.yield(line) }
                if ended {
                    h.readabilityHandler = nil
                    continuation.finish()
                }
            }
        }
    }

    /// The child's exit status once it has exited; nil if the waiting task
    /// is cancelled first.
    func exitStatus() async -> Int32? {
        await exit.wait()
    }

    /// The last line the child wrote on stderr, once stderr has ended, as
    /// it does when the child exits.
    func lastSaid() async -> String? {
        await errorReader.value
    }

    func closeInput() {
        try? input.fileHandleForWriting.close()
    }

    func terminate() {
        if process.isRunning { process.terminate() }
    }

    func kill() {
        if process.isRunning { Darwin.kill(process.processIdentifier, SIGKILL) }
    }

    /// Ends the child: closes its input, then after 2 s SIGTERM, after 2
    /// more SIGKILL. Every caller shares one shutdown, run in a task of its
    /// own so that a caller's cancellation does not cut the grace periods.
    func stop() async {
        let task = shutdown.withLock { t in
            if t == nil { t = Task { await self.shutDown() } }
            return t!
        }
        await task.value
    }

    private func shutDown() async {
        closeInput()
        for (wait, signal) in [(Duration.seconds(2), SIGTERM), (.seconds(2), SIGKILL)] {
            if await exited(within: wait) { return }
            if process.isRunning { Darwin.kill(process.processIdentifier, signal) }
        }
        _ = await exitStatus()
    }

    private func exited(within wait: Duration) async -> Bool {
        await withTaskGroup(of: Bool.self) { g in
            g.addTask { await self.exitStatus() != nil }
            g.addTask { try? await Task.sleep(for: wait); return false }
            let first = await g.next() ?? false
            g.cancelAll()
            return first
        }
    }
}

/// A child's exit status, set once, for any number of waiters.
private final class ExitLatch: Sendable {
    private struct State {
        var status: Int32?
        var waiters: [UUID: CheckedContinuation<Int32?, Never>] = [:]
    }

    private let state = Mutex(State())

    var value: Int32? { state.withLock { $0.status } }

    func set(_ status: Int32) {
        let waiters = state.withLock { st in
            st.status = status
            defer { st.waiters = [:] }
            return Array(st.waiters.values)
        }
        for w in waiters { w.resume(returning: status) }
    }

    /// The status once set, or nil if the waiting task is cancelled first.
    func wait() async -> Int32? {
        let id = UUID()
        return await withTaskCancellationHandler {
            await withCheckedContinuation { (c: CheckedContinuation<Int32?, Never>) in
                let now: Int32?? = state.withLock { st in
                    if let s = st.status { return .some(s) }
                    if Task.isCancelled { return .some(nil) }
                    st.waiters[id] = c
                    return nil
                }
                if let now { c.resume(returning: now) }
            }
        } onCancel: {
            state.withLock { $0.waiters.removeValue(forKey: id) }?.resume(returning: nil)
        }
    }
}
