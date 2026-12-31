// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import Testing
@testable import HoardKit

@Suite struct BackoffTests {
    @Test func doublesUpToTheMostAndStartsAgainAfterALongAttempt() {
        let b = Backoff()
        var wait: Duration? = nil
        var waits: [Duration] = []
        for _ in 0..<7 {
            let w = b.next(after: wait, lasted: .seconds(1))
            waits.append(w)
            wait = w
        }
        #expect(waits == [.seconds(1), .seconds(2), .seconds(4), .seconds(8), .seconds(16), .seconds(30), .seconds(30)])
        #expect(b.next(after: .seconds(30), lasted: .seconds(30)) == .seconds(1))
        #expect(b.next(after: .seconds(30), lasted: .seconds(29)) == .seconds(30))
    }
}

func isReady(_ u: ServeUpdate) -> Bool { if case .ready = u { true } else { false } }
func isExited(_ u: ServeUpdate) -> Bool { if case .exited = u { true } else { false } }
func readyOf(_ u: ServeUpdate) -> Ready? { if case .ready(let r) = u { r } else { nil } }

@Suite(.serialized) struct ServeProcessTests {
    @Test func startsServeWithItsConfigAndReadsTheReadyLine() async throws {
        let sc = Scenario()
        let p = ServeProcess(try sc.configuration())
        defer { Task { await p.stop() } }
        let updates = Collector(await p.start())
        let (u, _) = try await updates.wait(for: isReady)
        let ready = try #require(readyOf(u))
        #expect(ready.version == "fake")
        #expect(ready.listen.hasPrefix("127.0.0.1:"))
        #expect(!ready.token.isEmpty)
        let log = try await FakeControl(ready: ready).log()
        #expect(log.args == ["serve", "--config", sc.configFile.path])
        try await updates.wait { $0 == .warning("fakeserve: a warning on stderr, as serve gives") }
        if case .starting(let e) = updates.all.first { #expect(e.hasSuffix("/fakeserve")) } else {
            Issue.record("the first update was not starting: \(updates.all)")
        }
        await p.stop()
    }

    @Test func readsTheReadyLineWhileStderrIsSilent() async throws {
        // Real serve writes nothing on stderr when all goes well.
        var sc = Scenario()
        sc.silent = true
        let p = ServeProcess(try sc.configuration(readyTimeout: .seconds(5)))
        defer { Task { await p.stop() } }
        let updates = Collector(await p.start())
        let (u, _) = try await updates.wait( for: { isReady($0) || isExited($0) })
        #expect(isReady(u), "got \(updates.all)")
        await p.stop()
    }

    @Test func silentChildrenDoNotHoldTheThreadsTheReadyLinesNeed() async throws {
        // Reading a pipe must not hold a thread of the shared pool while
        // the pipe is quiet: with one more silent serve than the pool has
        // threads, each still becomes ready.
        var sc = Scenario()
        sc.silent = true
        let n = ProcessInfo.processInfo.activeProcessorCount + 1
        let configuration = try sc.configuration(readyTimeout: .seconds(20))
        let processes = (0..<n).map { _ in ServeProcess(configuration) }
        var collectors: [Collector<ServeUpdate>] = []
        for p in processes { collectors.append(Collector(await p.start())) }
        // Stopped whether or not each became ready, so none outlives the test.
        func stopAll() async { for p in processes { await p.stop() } }
        do {
            for c in collectors {
                let (u, _) = try await c.wait( for: { isReady($0) || isExited($0) })
                #expect(isReady(u), "got \(c.all)")
            }
        } catch {
            await stopAll()
            throw error
        }
        await stopAll()
    }

    @Test func findsAllmyramOnTheSearchPath() throws {
        let dir = Scenario().dir
        let bin = dir.appendingPathComponent("allmyram")
        try FileManager.default.copyItem(at: try GoBuild.fakeserve, to: bin)
        let found = ServeProcess.find(ServeConfiguration(searchPath: "/nonexistent:\(dir.path)"))
        #expect(try found.get().path == bin.path)
    }

    @Test func saysSoAndStopsWhenAllmyramIsNotFound() async throws {
        let empty = Scenario().dir
        let p = ServeProcess(ServeConfiguration(searchPath: empty.path))
        defer { Task { await p.stop() } }
        var all: [ServeUpdate] = []
        for await u in await p.start() { all.append(u) }
        #expect(all.count == 1)
        guard case .failed(let why) = all.first else { Issue.record("not failed: \(all)"); return }
        #expect(why.contains("allmyram was not found on the PATH (\(empty.path))"))
    }

    @Test func startsServeAgainWhenItDies() async throws {
        let p = ServeProcess(try Scenario().configuration())
        defer { Task { await p.stop() } }
        let updates = Collector(await p.start())
        let (u, i) = try await updates.wait(for: isReady)
        let first = try #require(readyOf(u))
        try await FakeControl(ready: first).exit(status: 3)
        let (exited, j) = try await updates.wait(after: i + 1, for: isExited)
        #expect(exited == .exited(status: 3, reason: "it exited",
                                  said: "fakeserve: exiting with status 3, as asked", restartIn: .milliseconds(50)))
        let (again, _) = try await updates.wait(after: j + 1, for: isReady)
        let second = try #require(readyOf(again))
        #expect(second.token != first.token)
        // A new process: it has seen only this request.
        #expect(try await FakeControl(ready: second).log().requests.map(\.path) == ["/fake/log"])
        await p.stop()
    }

    @Test func anExitQuotesOnlyWhatThatChildSaid() async throws {
        var sc = Scenario()
        let p = ServeProcess(try sc.configuration())
        defer { Task { await p.stop() } }
        let updates = Collector(await p.start())
        let (u, i) = try await updates.wait(for: isReady)
        // The next child reads this scenario: it says nothing and exits.
        sc.silent = true
        sc.exitBeforeReady = 4
        _ = try sc.configuration()
        try await FakeControl(ready: try #require(readyOf(u))).exit(status: 3)
        let (first, j) = try await updates.wait(after: i + 1, for: isExited)
        #expect(first == .exited(status: 3, reason: "it exited",
                                 said: "fakeserve: exiting with status 3, as asked", restartIn: .milliseconds(50)))
        let (second, _) = try await updates.wait(after: j + 1, for: isExited)
        await p.stop()
        #expect(second == .exited(status: 4, reason: "it exited before it was ready", said: nil,
                                  restartIn: .milliseconds(100)))
    }

    @Test func backsOffWhileServeKeepsDyingBeforeItIsReady() async throws {
        var sc = Scenario()
        sc.exitBeforeReady = 1
        let p = ServeProcess(try sc.configuration(backoff: Backoff(initial: .milliseconds(20), maximum: .milliseconds(80))))
        defer { Task { await p.stop() } }
        let updates = Collector(await p.start())
        try await updates.wait { u in updates.all.filter(isExited).count >= 4 }
        await p.stop()
        let waits = updates.all.compactMap { u -> Duration? in
            if case .exited(1, "it exited before it was ready", _, let d) = u { d } else { nil }
        }
        #expect(Array(waits.prefix(4)) == [.milliseconds(20), .milliseconds(40), .milliseconds(80), .milliseconds(80)])
        #expect(sc.starts() >= 4)
    }

    @Test func startsAgainWhenTheFirstLineIsNotAReadyLine() async throws {
        var sc = Scenario()
        sc.readyLine = "hello"
        let p = ServeProcess(try sc.configuration())
        defer { Task { await p.stop() } }
        let updates = Collector(await p.start())
        let (u, _) = try await updates.wait(for: isExited)
        guard case .exited(_, let reason, _, _) = u else { return }
        #expect(reason == "its first line was not a ready line: hello")
        await p.stop()
    }

    // A good token is 43 base64url characters (32 bytes); each line but
    // the last spoils one thing.
    static let goodToken = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAQ"
    @Test(arguments: [#"{"listen":"","token":"\#(goodToken)","version":"v"}"#,
                      #"{"listen":"127.0.0.1:0","token":"\#(goodToken)","version":"v"}"#,
                      #"{"listen":"192.0.2.1:80","token":"\#(goodToken)","version":"v"}"#,
                      #"{"listen":"127.0.0.1:4000","token":"","version":"v"}"#,
                      #"{"listen":"127.0.0.1:4000","token":"   ","version":"v"}"#,
                      #"{"listen":"127.0.0.1:4000","token":"=","version":"v"}"#,
                      #"{"listen":"127.0.0.1:4000","token":"\#(goodToken.dropLast())","version":"v"}"#,
                      #"{"listen":"127.0.0.1:4000","token":"\#(goodToken.dropLast())+","version":"v"}"#])
    func startsAgainWhenTheReadyLineNamesNothingToUse(line: String) async throws {
        var sc = Scenario()
        sc.readyLine = line
        let p = ServeProcess(try sc.configuration())
        defer { Task { await p.stop() } }
        let updates = Collector(await p.start())
        let (u, _) = try await updates.wait(for: isExited)
        guard case .exited(_, let reason, _, _) = u else { return }
        #expect(reason.hasPrefix("its ready line names no address and token to use"))
        #expect(!updates.all.contains(where: isReady))
    }

    @Test(arguments: ["AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAQ", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAQ="])
    func acceptsAWellFormedToken(token: String) {
        #expect(Ready(listen: "127.0.0.1:4000", token: token, version: "v").isUsable)
        #expect(Ready(listen: "[::1]:4000", token: token, version: "v").isUsable)
    }

    @Test func aStopWhileARestartWaitsHasTheLastWord() async throws {
        // fakeserve, once its input closes, waits for the test to release it.
        var sc = Scenario()
        sc.waitForRelease = true
        let p = ServeProcess(try sc.configuration())
        // Last, after what is checked, so a child it ends cannot hide one.
        defer { Task { await p.stop() } }
        defer { try? sc.release() } // so a child left waiting exits even if the test ends early
        _ = try await Collector(await p.start()).wait(for: isReady)
        let restart = Task { await p.start() }
        try await eventually("the restart waits for the first child") { await p.stopsWaiting == 1 }
        let stopped = Flag()
        let stop = Task {
            await p.stop()
            stopped.set()
        }
        try await eventually("the stop waits too") { await p.stopsWaiting == 2 }
        #expect(!stopped.isSet, "stop returned while the first child was running")
        #expect(try fakeserveRuns(sc.configFile.path))
        try sc.release()
        await stop.value
        #expect(try !fakeserveRuns(sc.configFile.path), "a fakeserve is running after the stop returned")
        var restarted = await restart.value.makeAsyncIterator()
        let first = await restarted.next()
        #expect(first == nil, "the superseded restart launched: \(String(describing: first))")
        #expect(try !fakeserveRuns(sc.configFile.path))
    }

    @Test func aSecondStartEndsTheFirstServe() async throws {
        let p = ServeProcess(try Scenario().configuration())
        defer { Task { await p.stop() } }
        let first = try #require(readyOf(try await Collector(await p.start()).wait(for: isReady).0))
        let second = try #require(readyOf(try await Collector(await p.start()).wait(for: isReady).0))
        #expect(first.token != second.token)
        await #expect(throws: (any Error).self) { try await FakeControl(ready: first).log() }
    }

    @Test func triesAgainWhenTheExecutableCannotBeRun() async throws {
        // Executable by its mode, but no program: the spawn itself fails.
        let sc = Scenario()
        let notAProgram = sc.dir.appendingPathComponent("allmyram")
        try Data("not a program\n".utf8).write(to: notAProgram)
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: notAProgram.path)
        var configuration = try sc.configuration(backoff: Backoff(initial: .milliseconds(20), maximum: .milliseconds(40)))
        configuration.executable = notAProgram
        let p = ServeProcess(configuration)
        defer { Task { await p.stop() } }
        let updates = Collector(await p.start())
        try await updates.wait { _ in updates.all.filter(isExited).count >= 2 }
        #expect(!updates.all.contains { if case .failed = $0 { true } else { false } })
        guard case .exited(let status, let reason, _, let wait) = updates.all.first(where: isExited) else { return }
        #expect(status == -1)
        #expect(reason.hasPrefix("\(notAProgram.path) could not be started: "))
        #expect(wait == .milliseconds(20))
    }

    @Test func serveSeesItsInputEndThoughAnotherChildWasSpawned() async throws {
        // A process spawned with every descriptor this one has open must
        // not hold serve's input open: serve's input ends when stop closes
        // it, and serve exits for that, before any signal.
        let sc = Scenario()
        let p = ServeProcess(try sc.configuration())
        defer { Task { await p.stop() } }
        _ = try await Collector(await p.start()).wait(for: isReady)
        var pid: pid_t = 0
        let argv: [UnsafeMutablePointer<CChar>?] = [strdup("/bin/sleep"), strdup("30"), nil]
        defer { argv.forEach { free($0) } }
        try #require(posix_spawn(&pid, "/bin/sleep", nil, nil, argv, environ) == 0)
        try #require(pid > 0)
        defer { kill(pid, SIGKILL); waitpid(pid, nil, 0) }
        await p.stop()
        #expect(sc.notes().contains("eof"))
        #expect(!sc.notes().contains("signal"), "serve needed a signal: \(sc.notes())")
    }

    @Test func startsAgainWhenServeGivesNoReadyLineInTime() async throws {
        var sc = Scenario()
        sc.noReady = true
        let p = ServeProcess(try sc.configuration(readyTimeout: .milliseconds(300)))
        defer { Task { await p.stop() } }
        let updates = Collector(await p.start())
        let (u, _) = try await updates.wait(for: isExited)
        guard case .exited(let status, let reason, _, _) = u else { return }
        #expect(reason == "it gave no ready line within 0.3 seconds")
        #expect(status == 9) // killed
        await p.stop()
    }

    @Test func stopEndsServeByClosingItsInput() async throws {
        let sc = Scenario()
        let p = ServeProcess(try sc.configuration())
        defer { Task { await p.stop() } }
        let updates = Collector(await p.start())
        let ready = try #require(readyOf(try await updates.wait(for: isReady).0))
        await p.stop()
        // Its input ending was enough: stop sent no SIGTERM.
        #expect(sc.notes().contains("eof"))
        #expect(!sc.notes().contains("signal"), "serve needed a signal: \(sc.notes())")
        await #expect(throws: (any Error).self) { try await FakeControl(ready: ready).log() }
        #expect(!updates.all.contains(where: isExited))
    }
}

/// What `serve`, and anything it starts, gets of the app's SIGTERM handling:
/// signals ignored in a process stay ignored in what it executes.
@Suite(.serialized) struct TerminationSignalTests {
    @Test func aChildGetsTheDefaultSIGTERMWhileTheAppRoutesIt() async throws {
        let sc = Scenario()
        // A shell keeps the dispositions it was started with: it notes it
        // started, sends itself SIGTERM, and notes it survived.
        let probe = sc.dir.appendingPathComponent("probe")
        let out = sc.dir.appendingPathComponent("disposition")
        try Data("""
        #!/bin/sh
        echo started > '\(out.path)'
        kill -TERM $$
        echo survived >> '\(out.path)'
        """.utf8).write(to: probe)
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: probe.path)

        // The test runner's own disposition is put back as it was. While
        // this test runs, a SIGTERM to the runner is taken by the empty
        // handler; the test lasts well under a second.
        var before = sigaction()
        sigaction(SIGTERM, nil, &before)
        let source = TerminationSignal.route(on: .main) {}
        defer {
            source.cancel()
            sigaction(SIGTERM, &before, nil)
        }
        // This process ignores it now, as the app does.
        var now = sigaction()
        sigaction(SIGTERM, nil, &now)
        #expect(unsafeBitCast(now.__sigaction_u.__sa_handler, to: Int.self) == unsafeBitCast(SIG_IGN, to: Int.self))
        let p = ServeProcess(ServeConfiguration(executable: probe, environment: ["PATH": "/usr/bin:/bin"],
                                                backoff: Backoff(initial: .seconds(60))))
        defer { Task { await p.stop() } }
        let updates = Collector(await p.start())
        let (exit, _) = try await updates.wait(for: isExited)
        await p.stop()
        // Ended by its own SIGTERM, not by the ready timeout's SIGKILL.
        if case .exited(let status, _, _, _) = exit { #expect(status == SIGTERM, "exit \(exit)") }
        let said = try String(contentsOf: out, encoding: .utf8).split(separator: "\n")
        #expect(said == ["started"], "the child ignored SIGTERM")
    }
}
