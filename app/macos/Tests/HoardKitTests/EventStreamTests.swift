// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import Testing
@testable import HoardKit

func isOpened(_ u: StreamUpdate) -> Bool { u == .opened }
func isClosed(_ u: StreamUpdate) -> Bool { if case .closed = u { true } else { false } }
func eventOf(_ u: StreamUpdate) -> Event? { if case .event(let e) = u { e } else { nil } }

@Suite struct EventStreamTests {
    let fast = StreamOptions(pingInterval: .seconds(60), pingTimeout: .seconds(60),
                             backoff: Backoff(initial: .milliseconds(50), maximum: .milliseconds(200)))

    @Test func givesTheEventsServeSendsAndSkipsWhatItCannotRead() async throws {
        var sc = Scenario()
        sc.events = [Fixture.snapshot()]
        let (p, client, control) = try await startFake(sc)
        defer { Task { await p.stop() } }
        let updates = Collector(client.events(fast))
        try await updates.wait { eventOf($0) != nil }
        #expect(updates.all.first == .opened)

        try await control.send(Fixture.runEvent(Fixture.runningElsewhere))
        try await control.send(#"{"type":"weather","time":"2026-12-15T14:07:00Z"}"#)
        try await control.send("not json")
        try await control.send(Fixture.connected)
        try await updates.wait { eventOf($0).map { if case .connected = $0 { true } else { false } } ?? false }

        let all = updates.all
        guard case .snapshot(_, let h) = eventOf(all[1]) else { Issue.record("not a snapshot: \(all)"); return }
        #expect(h.runners.count == 2)
        guard case .run(_, let r) = eventOf(all[2]) else { Issue.record("not a run: \(all)"); return }
        #expect(r.id == "r-0000000000000001")
        #expect(eventOf(all[3]) == .unknown(type: "weather"))
        #expect(all[4] == .unreadable("not json"))
        #expect(try await control.log().requests.first { $0.path == "/v1/events" }?.tokenOk == true)
    }

    @Test func opensAgainWhenServeClosesTheStream() async throws {
        var sc = Scenario()
        sc.events = [Fixture.snapshot()]
        let (p, client, control) = try await startFake(sc)
        defer { Task { await p.stop() } }
        let updates = Collector(client.events(fast))
        let (_, i) = try await updates.wait { eventOf($0) != nil }
        // A viewer that falls behind is closed with 1013.
        try await control.close(code: 1013)
        let (closed, j) = try await updates.wait(after: i + 1, for: isClosed)
        guard case .closed(let reason, let retryIn) = closed else { return }
        #expect(reason == "serve closed the stream (1013): closed by the test")
        #expect(retryIn == .milliseconds(50))
        // A new connection gets a new snapshot.
        let (_, k) = try await updates.wait(after: j + 1, for: isOpened)
        try await updates.wait(after: k + 1) { eventOf($0).map { if case .snapshot = $0 { true } else { false } } ?? false }
        #expect(try await control.log().connections == 2)
    }

    @Test func answersServesPings() async throws {
        var sc = Scenario()
        sc.events = [Fixture.snapshot()]
        sc.pingIntervalMS = 50
        sc.pingTimeoutMS = 300
        let (p, client, control) = try await startFake(sc)
        defer { Task { await p.stop() } }
        let updates = Collector(client.events(fast))
        try await updates.wait { eventOf($0) != nil }
        // Twenty of serve's pings, each answered, or serve would close.
        try await Task.sleep(for: .seconds(1))
        #expect(!updates.all.contains(where: isClosed))
        let log = try await control.log()
        #expect(log.connections == 1 && log.viewers == 1)
    }

    @Test func givesUpOnAServeThatAnswersNoPing() async throws {
        var sc = Scenario()
        sc.events = [Fixture.snapshot()]
        sc.unread = true
        let (p, client, control) = try await startFake(sc)
        defer { Task { await p.stop() } }
        var options = fast
        options.pingInterval = .milliseconds(100)
        options.pingTimeout = .milliseconds(200)
        let updates = Collector(client.events(options))
        let timeout = "serve did not answer a ping within 0.2 seconds"
        let (firstClose, _) = try await updates.wait(for: isClosed)
        #expect(firstClose == .closed(reason: timeout, retryIn: .milliseconds(50)))
        // The ping timer can expire during the handshake. Only an opened
        // stream counts toward the two connections observed by serve.
        let (_, opened) = try await updates.wait(for: isOpened)
        let (closed, i) = try await updates.wait(after: opened + 1, for: isClosed)
        guard case .closed(let reason, _) = closed else { return }
        #expect(reason == timeout)
        try await updates.wait(after: i + 1, for: isOpened)
        #expect(try await control.log().connections >= 2)
    }

    @Test func aDeadSocketIsGivenUpWithoutWaitingOutAPing() async throws {
        // serve answers no ping, and a ping waits up to a minute; the socket
        // dies meanwhile, and the stream says so at once.
        var sc = Scenario()
        sc.events = [Fixture.snapshot()]
        sc.unread = true
        let (p, client, control) = try await startFake(sc)
        defer { Task { await p.stop() } }
        var options = fast
        options.pingInterval = .milliseconds(10)
        options.pingTimeout = .seconds(60)
        let probe = PingProbe()
        options.pingProbe = probe
        let updates = Collector(client.events(options))
        try await updates.wait(for: isOpened)
        // A ping is sent; serve never reads, so it waits for a pong.
        try await eventually("a ping is sent") { probe.sent >= 1 }
        try await control.close(code: 1001)
        let (closed, _) = try await updates.wait(for: isClosed)
        guard case .closed(let reason, _) = closed else { return }
        #expect(!reason.contains("ping"))
    }

    @Test func saysWhenServeRefusesTheStream() async throws {
        var sc = Scenario()
        sc.routes = ["GET /v1/events": (503, #"{"error":"too many viewers"}"#)]
        let (p, client, _) = try await startFake(sc)
        defer { Task { await p.stop() } }
        let updates = Collector(client.events(fast))
        let (closed, _) = try await updates.wait(for: isClosed)
        #expect(closed == .closed(reason: "serve refused the stream (503)", retryIn: .milliseconds(50)))
    }

    @Test func readsTheCloseFrameURLSessionGivesAsTheReason() {
        #expect(APIClient.closeFrame(code: 1005, reason: Data([0x03, 0xF5]) + Data("behind".utf8)) == (1013, "behind"))
        #expect(APIClient.closeFrame(code: 1005, reason: Data()) == (1005, ""))
        #expect(APIClient.closeFrame(code: 1013, reason: Data("behind".utf8)) == (1013, "behind"))
    }

    @Test func backsOffWhileServeIsGone() async throws {
        var sc = Scenario()
        sc.events = [Fixture.snapshot()]
        let (p, client, control) = try await startFake(sc)
        let updates = Collector(client.events(fast))
        try await updates.wait(for: isOpened)
        _ = control
        await p.stop()
        try await updates.wait { _ in updates.all.filter(isClosed).count >= 4 }
        let waits = updates.all.compactMap { u -> Duration? in if case .closed(_, let d) = u { d } else { nil } }
        #expect(Array(waits.prefix(4)) == [.milliseconds(50), .milliseconds(100), .milliseconds(200), .milliseconds(200)])
    }

    @Test func stopsWhenNoLongerFollowed() async throws {
        var sc = Scenario()
        sc.events = [Fixture.snapshot()]
        let (p, client, control) = try await startFake(sc)
        defer { Task { await p.stop() } }
        var updates: Collector? = Collector(client.events(fast))
        try await updates!.wait { eventOf($0) != nil }
        updates = nil
        let deadline = ContinuousClock.now + waitLimit
        while try await control.log().viewers > 0, ContinuousClock.now < deadline {
            try await Task.sleep(for: .milliseconds(20))
        }
        #expect(try await control.log().viewers == 0)
    }
}
