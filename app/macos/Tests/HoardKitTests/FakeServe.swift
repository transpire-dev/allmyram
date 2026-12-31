// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import Synchronization
import Testing
@testable import HoardKit

/// Go binaries the tests run, built once per test run from this checkout
/// into .build/test-bin (go's build cache makes a rebuild quick):
/// fakeserve (app/macos/fakeserve), which stands in for `allmyram serve`
/// on the network, and allmyram itself.
enum GoBuild {
    /// app/macos, found from this file's path.
    static let packageDir = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
    static let repoDir = packageDir.deletingLastPathComponent().deletingLastPathComponent()

    private static let outDir: URL = {
        let d = packageDir.appendingPathComponent(".build/test-bin")
        try? FileManager.default.createDirectory(at: d, withIntermediateDirectories: true)
        return d
    }()

    private static let built = Mutex<[String: Result<URL, BuildError>]>([:])

    struct BuildError: Error, CustomStringConvertible {
        let description: String
    }

    static var fakeserve: URL {
        get throws { try build(name: "fakeserve", in: packageDir.appendingPathComponent("fakeserve"), package: ".") }
    }

    static var allmyram: URL {
        get throws { try build(name: "allmyram", in: repoDir, package: "./cmd/allmyram") }
    }

    /// Builds `package` in `dir` with `go build`, once.
    static func build(name: String, in dir: URL, package: String) throws -> URL {
        try built.withLock { cache in
            if let r = cache[name] { return try r.get() }
            let out = outDir.appendingPathComponent(name)
            let p = Process()
            p.executableURL = URL(fileURLWithPath: "/usr/bin/env")
            p.arguments = ["go", "build", "-o", out.path, package]
            p.currentDirectoryURL = dir
            let errors = Pipe()
            p.standardError = errors
            p.standardOutput = errors
            let r: Result<URL, BuildError>
            do {
                try p.run()
                let text = String(decoding: errors.fileHandleForReading.readDataToEndOfFile(), as: UTF8.self)
                p.waitUntilExit()
                r = p.terminationStatus == 0 ? .success(out)
                    : .failure(BuildError(description: "go build \(package) in \(dir.path) failed: \(text)"))
            } catch {
                r = .failure(BuildError(description: "could not run go (is it on the PATH?): \(error)"))
            }
            cache[name] = r
            return try r.get()
        }
    }
}

/// A fakeserve scenario (see app/macos/fakeserve/main.go) and a temporary
/// directory to run it in.
struct Scenario {
    var routes: [String: (Int, String)] = [:]
    /// Routes held from the start until their file (`holdFile`) exists,
    /// as for a request asked as soon as serve is ready.
    var holds: [String: URL] = [:]
    var events: [String] = []
    var pingIntervalMS = 0
    var pingTimeoutMS = 0
    var unread = false
    var exitBeforeReady: Int32?
    var readyLine: String?
    var noReady = false
    /// Whether fakeserve writes nothing on stderr.
    var silent = false
    /// Whether fakeserve, once its input closes, waits for `release()`
    /// before it exits.
    var waitForRelease = false

    let dir: URL = {
        let d = FileManager.default.temporaryDirectory.appendingPathComponent("hoardkit-\(UUID().uuidString)")
        try? FileManager.default.createDirectory(at: d, withIntermediateDirectories: true)
        return d
    }()

    var startsFile: URL { dir.appendingPathComponent("starts") }
    var configFile: URL { dir.appendingPathComponent("scenario.json") }
    var releaseFile: URL { dir.appendingPathComponent("release") }

    /// Lets a fakeserve waiting for release exit.
    func release() throws { try Data().write(to: releaseFile) }

    /// The lines fakeserve wrote to the starts file: a time for each start,
    /// "eof" when its input ended, "signal" on SIGTERM or SIGINT.
    func notes() -> [String] {
        ((try? String(contentsOf: startsFile, encoding: .utf8)) ?? "").split(separator: "\n").map(String.init)
    }

    /// How many times fakeserve started.
    func starts() -> Int { notes().filter { $0 != "eof" && $0 != "signal" }.count }

    /// A file that does not exist yet, for a held route; create it to let
    /// the answer go.
    func holdFile(_ name: String) -> URL { dir.appendingPathComponent("hold-\(name)") }

    /// Writes the scenario and gives the configuration that runs fakeserve
    /// on it, with a home in the temporary directory.
    func configuration(backoff: Backoff = Backoff(initial: .milliseconds(50), maximum: .milliseconds(400)),
                       readyTimeout: Duration = .seconds(10)) throws -> ServeConfiguration {
        var routesJSON: [String] = []
        for (k, (status, body)) in routes.sorted(by: { $0.key < $1.key }) {
            let hold = holds[k].map { ",\"hold_file\":\(quote($0.path))" } ?? ""
            routesJSON.append("\(quote(k)):{\"status\":\(status),\"body\":\(body)\(hold)}")
        }
        var fields = [
            "\"routes\":{\(routesJSON.joined(separator: ","))}",
            "\"events\":[\(events.map(quote).joined(separator: ","))]",
            "\"ping_interval_ms\":\(pingIntervalMS)",
            "\"ping_timeout_ms\":\(pingTimeoutMS)",
            "\"unread\":\(unread)",
            "\"no_ready\":\(noReady)",
            "\"silent\":\(silent)",
            "\"starts_file\":\(quote(startsFile.path))",
        ]
        if waitForRelease { fields.append("\"release_file\":\(quote(releaseFile.path))") }
        if let e = exitBeforeReady { fields.append("\"exit_before_ready\":\(e)") }
        if let r = readyLine { fields.append("\"ready_line\":\(quote(r))") }
        try Data("{\(fields.joined(separator: ","))}".utf8).write(to: configFile)
        return ServeConfiguration(
            executable: try GoBuild.fakeserve, configPath: configFile.path,
            environment: ["HOME": dir.path, "PATH": "/usr/bin:/bin"],
            readyTimeout: readyTimeout, backoff: backoff)
    }

    private func quote(_ s: String) -> String {
        String(decoding: try! JSONEncoder().encode(s), as: UTF8.self)
    }
}

/// Talks to fakeserve's control endpoints.
struct FakeControl {
    let ready: Ready

    struct Log: Decodable {
        struct Request: Decodable {
            let method: String
            let path: String
            let query: String
            let tokenOk: Bool
            let status: Int
        }
        let requests: [Request]
        let viewers: Int
        let connections: Int
        let args: [String]
    }

    func request(_ method: String, _ path: String, body: String? = nil) async throws -> (Int, Data) {
        var r = URLRequest(url: URL(string: "http://\(ready.listen)\(path)")!)
        r.httpMethod = method
        r.setValue(ready.token, forHTTPHeaderField: "Allmyram-Token")
        r.httpBody = body.map { Data($0.utf8) }
        let (data, response) = try await URLSession.shared.data(for: r)
        return ((response as! HTTPURLResponse).statusCode, data)
    }

    func send(_ line: String) async throws { _ = try await request("POST", "/fake/send", body: line) }
    func close(code: Int) async throws { _ = try await request("POST", "/fake/close?code=\(code)") }
    func exit(status: Int) async throws { _ = try await request("POST", "/fake/exit?status=\(status)") }
    /// Sets route `key`'s answer; with `hold`, each answer waits until that
    /// file exists.
    func route(_ key: String, status: Int, body: String, hold: URL? = nil) async throws {
        let k = key.addingPercentEncoding(withAllowedCharacters: .alphanumerics)!
        var path = "/fake/route?key=\(k)&status=\(status)"
        if let hold { path += "&hold=" + hold.path.addingPercentEncoding(withAllowedCharacters: .alphanumerics)! }
        let (code, _) = try await request("POST", path, body: body)
        #expect(code == 204, "fakeserve took the route")
    }

    func log() async throws -> Log {
        try HoardJSON.decode(Log.self, from: try await request("GET", "/fake/log").1)
    }
}

/// Gathers what a stream gives, so a test can wait for an item.
final class Collector<T: Sendable>: Sendable {
    private final class Items: Sendable {
        let list = Mutex<[T]>([])
    }

    private let items = Items()
    private let task: Task<Void, Never>

    init(_ stream: AsyncStream<T>) {
        let items = self.items
        task = Task {
            for await x in stream { items.list.withLock { $0.append(x) } }
        }
    }

    deinit { task.cancel() }

    var all: [T] { items.list.withLock { $0 } }

    /// Waits until an item past the first `after` matches, and gives it
    /// and its index; records an issue after `timeout`.
    @discardableResult
    func wait(after: Int = 0, timeout: Duration = waitLimit,
              sourceLocation: SourceLocation = #_sourceLocation,
              for match: @Sendable (T) -> Bool) async throws -> (T, Int) {
        let deadline = ContinuousClock.now + timeout
        while true {
            let all = self.all
            if all.count > after, let i = all[after...].firstIndex(where: match) { return (all[i], i) }
            if ContinuousClock.now > deadline {
                Issue.record("nothing matched within \(timeout); got \(all)", sourceLocation: sourceLocation)
                throw CancellationError()
            }
            try await Task.sleep(for: .milliseconds(10))
        }
    }
}

/// How long a test waits for something that should happen before it gives
/// up. It bounds a failure, not a pass: a wait returns as soon as its
/// condition holds. It is long because GitHub's Mac machines have three
/// cores, where a whole run takes 10 to 15 seconds and a main-actor suite
/// can be starved for most of that.
let waitLimit: Duration = .seconds(60)

/// Waits on the main actor until `condition` holds; records an issue after
/// `timeout`.
@MainActor
func waitUntil(timeout: Duration = waitLimit, sourceLocation: SourceLocation = #_sourceLocation,
               _ what: String, _ condition: () -> Bool) async throws {
    let deadline = ContinuousClock.now + timeout
    while !condition() {
        if ContinuousClock.now > deadline {
            Issue.record("not within \(timeout): \(what)", sourceLocation: sourceLocation)
            throw CancellationError()
        }
        try await Task.sleep(for: .milliseconds(10))
    }
}

/// Waits until an async `condition` holds, such as fakeserve's log or an
/// actor's state; records an issue after `timeout`.
func eventually(isolation: isolated (any Actor)? = #isolation,
                timeout: Duration = waitLimit, sourceLocation: SourceLocation = #_sourceLocation,
                _ what: String, _ condition: () async throws -> Bool) async throws {
    let deadline = ContinuousClock.now + timeout
    while try await !condition() {
        if ContinuousClock.now > deadline {
            Issue.record("not within \(timeout): \(what)", sourceLocation: sourceLocation)
            throw CancellationError()
        }
        try await Task.sleep(for: .milliseconds(10))
    }
}

/// Whether a process whose arguments name this path is running, as pgrep
/// says: status 0 for yes, 1 for no; anything else is an error.
func fakeserveRuns(_ configPath: String) throws -> Bool {
    let p = Process()
    p.executableURL = URL(fileURLWithPath: "/usr/bin/pgrep")
    p.arguments = ["-f", configPath]
    p.standardOutput = FileHandle.nullDevice
    try p.run()
    p.waitUntilExit()
    struct PgrepFailed: Error { let status: Int32; let reason: Process.TerminationReason }
    guard p.terminationReason == .exit, [0, 1].contains(p.terminationStatus) else {
        throw PgrepFailed(status: p.terminationStatus, reason: p.terminationReason)
    }
    return p.terminationStatus == 0
}

/// A flag a task sets and a test reads.
final class Flag: Sendable {
    private let value = Mutex(false)
    func set() { value.withLock { $0 = true } }
    var isSet: Bool { value.withLock { $0 } }
}
