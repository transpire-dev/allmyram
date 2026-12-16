// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import Testing
@testable import HoardKit

@MainActor
@Suite struct HoardSessionTests {
    let options = StreamOptions(pingInterval: .seconds(60), pingTimeout: .seconds(60),
                                backoff: Backoff(initial: .milliseconds(50), maximum: .milliseconds(200)))

    func scenario() -> Scenario {
        var sc = Scenario()
        sc.routes = [
            "GET /v1/hoard": (200, Fixture.health(verdict: "ok", problems: [])),
            "GET /v1/runs": (200, Fixture.runList.replacingOccurrences(
                of: #""answered":false,"day_key_busy":true"#, with: #""answered":true,"day_key_busy":false"#)),
        ]
        sc.events = [Fixture.snapshot(Fixture.health(verdict: "ok", problems: []))]
        return sc
    }

    @Test func followsServeIntoTheStoreAndTellsOfAFailedRun() async throws {
        let session = HoardSession(configuration: try scenario().configuration(), streamOptions: options)
        var notices: [Notice] = []
        session.onNotice = { notices.append($0) }
        session.start()
        defer { Task { await session.stop() } }

        try await waitUntil("the snapshot and the run list") {
            session.store.freshness == .live && session.store.runs.count == 3
        }
        #expect(session.store.verdict == .ok)
        #expect(session.runsError == nil)
        let client = try #require(session.client)
        let control = FakeControl(ready: client.ready)
        let asked = try await control.log().requests.map(\.path)
        #expect(asked.contains("/v1/runs"))
        #expect(asked.contains("/v1/events"))
        try await waitUntil("serve's stderr") { !session.warnings.isEmpty }

        try await control.send(Fixture.runEvent(Fixture.ownRun(key: "k-new", runId: "r-9", state: "ended", reason: "Error", exitCode: 2)))
        try await waitUntil("the notice") { !notices.isEmpty }
        guard case .runFailed(let r) = notices.first else { Issue.record("not runFailed: \(notices)"); return }
        #expect(r.id == "k-new")

        try await control.send(Fixture.snapshot(Fixture.health(verdict: "wrong", problems: ["charlie is lost"])))
        try await waitUntil("the verdict's notice") { notices.count == 2 }
        #expect(notices[1] == .verdictChanged(.wrong, problems: ["charlie is lost"]))
    }

    @Test func marksThePictureStaleWhileServeIsGoneAndFollowsTheNewOne() async throws {
        let session = HoardSession(configuration: try scenario().configuration(), streamOptions: options)
        session.start()
        defer { Task { await session.stop() } }
        try await waitUntil("live") { session.store.freshness == .live && session.store.runs.count == 3 }
        let first = try #require(session.client)

        try await FakeControl(ready: first.ready).exit(status: 1)
        try await waitUntil("stale") {
            if case .serveLost = session.store.freshness { true } else { false }
        }
        #expect(session.store.health != nil) // the picture is kept

        try await waitUntil("live on the new serve") {
            session.store.freshness == .live && session.client != nil && session.client?.ready != first.ready
        }
        let second = try #require(session.client)
        let deadline = ContinuousClock.now + .seconds(10)
        while try await !FakeControl(ready: second.ready).log().requests.contains(where: { $0.path == "/v1/runs" }) {
            #expect(ContinuousClock.now < deadline, "the run list is asked of the new serve")
            if ContinuousClock.now > deadline { break }
            try await Task.sleep(for: .milliseconds(20))
        }
    }

    @Test func stopEndsServeAndTheStream() async throws {
        let session = HoardSession(configuration: try scenario().configuration(), streamOptions: options)
        session.start()
        try await waitUntil("live") { session.store.freshness == .live }
        let ready = try #require(session.client).ready
        await session.stop()
        #expect(session.client == nil)
        await #expect(throws: (any Error).self) { try await FakeControl(ready: ready).log() }
    }
}
