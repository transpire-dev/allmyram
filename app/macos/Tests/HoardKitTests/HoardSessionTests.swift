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
            // The ledger's list, asked first, at once.
            "GET /v1/runs?sink=0": (200, Fixture.ledgerList(Fixture.endedRun)),
        ]
        sc.events = [Fixture.snapshot(Fixture.health(verdict: "ok", problems: []))]
        return sc
    }

    @Test func followsServeIntoTheStoreAndTellsOfAFailedRun() async throws {
        let session = HoardSession(configuration: try scenario().configuration(),
                                   store: HoardStore(notifyEndingsAfter: .distantPast), streamOptions: options)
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
        #expect(notices[1] == .verdictChanged(.wrong, problems: wrongs("charlie is lost")))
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

    @Test func asksForHealthAgainUntilAStreamWithNoSinkHasOne() async throws {
        var sc = Scenario()
        sc.routes = ["GET /v1/hoard": (502, #"{"error":"the ledger could not be read"}"#),
                     "GET /v1/runs": (200, Fixture.runList)]
        sc.events = [Fixture.disconnected]
        let session = HoardSession(configuration: try sc.configuration(), streamOptions: options)
        session.start()
        defer { Task { await session.stop() } }
        try await waitUntil("serve is ready") { session.client != nil }
        let control = FakeControl(ready: try #require(session.client).ready)
        let deadline = ContinuousClock.now + .seconds(10)
        while try await control.log().requests.filter({ $0.path == "/v1/hoard" }).count < 2 {
            if ContinuousClock.now > deadline { Issue.record("health was not asked again"); return }
            try await Task.sleep(for: .milliseconds(20))
        }
        #expect(session.store.health == nil)
        try await control.route("GET /v1/hoard", status: 200, body: Fixture.health(verdict: "attention", problems: ["no sink"]))
        try await waitUntil("the store holds a Health") { session.store.health != nil }
        #expect(session.store.problems.map(\.text) == ["no sink"])
        if case .sinkLost = session.store.freshness {} else { Issue.record("not sinkLost: \(session.store.freshness)") }
    }

    /// How many run lists were asked of the sink too: each read asks the
    /// ledger's list first.
    func listsAsked(_ control: FakeControl) async throws -> Int {
        try await control.log().requests.filter { $0.path == "/v1/runs" && !$0.query.contains("sink=0") }.count
    }

    @Test func refreshesThatComeTogetherShareAQueuedRead() async throws {
        let sc = scenario()
        let session = HoardSession(configuration: try sc.configuration(), streamOptions: options)
        session.start()
        defer { Task { await session.stop() } }
        try await waitUntil("serve is ready") { session.client != nil }
        let control = FakeControl(ready: try #require(session.client).ready)
        try await waitUntil("the first list is read") { session.store.runsSink != nil && session.runListWaiters == 0 && session.runsSinkAwaitedSince == nil }

        // The next list is held until the test lets it go: the first
        // refresh's read is in flight while the other four come, so they
        // share one read after it.
        let hold = sc.holdFile("runs")
        try await control.route("GET /v1/runs", status: 200, body: Fixture.list(Fixture.endedRun), hold: hold)
        let before = try await listsAsked(control)
        let first = Task { await session.refreshRuns() }
        try await eventually("the first read is in flight") { try await listsAsked(control) == before + 1 }
        let rest = (0..<4).map { _ in Task { await session.refreshRuns() } }
        try await waitUntil("all five wait for a list") { session.runListWaiters == 5 }
        try Data().write(to: hold)
        await first.value
        for t in rest { await t.value }
        #expect(try await listsAsked(control) - before == 2)
    }

    // MARK: the ledger's list, then the sink's

    func runQueries(_ control: FakeControl) async throws -> [String] {
        try await control.log().requests.filter { $0.path == "/v1/runs" }.map(\.query)
    }

    /// A session whose first list has been read, its clock at `now`.
    func readSession(_ sc: Scenario, now: @escaping @MainActor () -> Date = Date.init) async throws -> (HoardSession, FakeControl) {
        let session = HoardSession(configuration: try sc.configuration(), store: HoardStore(now: now), streamOptions: options)
        session.start()
        try await waitUntil("serve is ready") { session.client != nil }
        let control = FakeControl(ready: try #require(session.client).ready)
        // The ledger's list comes first, with nothing awaited until the
        // stream's first event asks the sink's.
        try await waitUntil("the first list is read") {
            session.store.runsSink != nil && session.runListWaiters == 0 && session.runsSinkAwaitedSince == nil
        }
        return (session, control)
    }

    @Test func showsTheLedgersListThenWaitsForTheSinks() async throws {
        let sc = scenario()
        var now = Date(timeIntervalSince1970: 0)
        let (session, control) = try await readSession(sc, now: { now })
        defer { Task { await session.stop() } }
        #expect(session.runsSinkTook == 0)

        // The ledger knows k1 not yet started; the sink, held, knows it
        // runs and a run from elsewhere. A second read queues behind.
        try await control.route("GET /v1/runs?sink=0", status: 200, body: Fixture.ledgerList(Fixture.ownRun(key: "k1", runId: "r-1", state: "started")))
        let first = sc.holdFile("first"), second = sc.holdFile("second")
        try await control.route("GET /v1/runs", status: 200, body: Fixture.list(
            Fixture.ownRun(key: "k1", runId: "r-1", state: "running", live: true), Fixture.runningElsewhere), hold: first)
        now = Date(timeIntervalSince1970: 100)
        let before = try await runQueries(control).count
        let one = Task { await session.refreshRuns() }
        try await eventually("the sink's list is asked") { try await runQueries(control).count == before + 2 }
        #expect(try await runQueries(control).suffix(2) == ["sink=0", ""], "the ledger's list first")
        #expect(session.store.runs.contains { $0.id == "k1" && $0.state == .started }, "shown before the sink answers")
        #expect(session.runsSinkAwaitedSince == Date(timeIntervalSince1970: 100))
        #expect(session.runsSinkTook == nil)

        let two = Task { await session.refreshRuns() }
        try await waitUntil("the second waits") { session.runListWaiters == 2 }
        try await control.route("GET /v1/runs", status: 200, body: Fixture.list(
            Fixture.ownRun(key: "k1", runId: "r-1", state: "running", live: true), Fixture.runningElsewhere), hold: second)
        now = Date(timeIntervalSince1970: 103)
        try Data().write(to: first)
        await one.value
        #expect(session.store.runs.contains { $0.id == "k1" && $0.state == .running })
        #expect(session.store.runs.contains { $0.elsewhere })
        try await eventually("the second read waits for the sink") { try await runQueries(control).count == before + 4 }
        // Waiting since the first began, through the second's ledger list.
        #expect(session.runsSinkAwaitedSince == Date(timeIntervalSince1970: 100))
        #expect(session.store.runs.contains { $0.id == "k1" && $0.state == .running }, "the ledger's list takes nothing the sink gave")
        now = Date(timeIntervalSince1970: 112.8)
        try Data().write(to: second)
        await two.value
        #expect(session.runsSinkAwaitedSince == nil)
        // The same span the bar counted: from the first sink request
        // through the read queued behind it.
        #expect(abs((session.runsSinkTook ?? 0) - 12.8) < 1e-6)
    }

    @Test func aSinkThatDoesNotAnswerLeavesTheLedgersList() async throws {
        let (session, control) = try await readSession(scenario())
        defer { Task { await session.stop() } }
        try await control.route("GET /v1/runs?sink=0", status: 200, body: Fixture.ledgerList(Fixture.ownRun(key: "k1", runId: "r-1", state: "started")))
        try await control.route("GET /v1/runs", status: 200, body: #"{"runs":[\#(Fixture.ownRun(key: "k1", runId: "r-1", state: "started"))],"ledger":{"skipped_lines":0,"unread_files":[]},"sink":{"name":"collector","asked":true,"answered":false,"day_key_busy":false,"error":"the sink did not answer within 30s"}}"#)
        await session.refreshRuns()
        #expect(session.runsError == nil)
        #expect(session.runsSinkAwaitedSince == nil)
        #expect(session.runsSinkTook == nil)
        #expect(session.store.runsSink?.error == "the sink did not answer within 30s")
        #expect(session.store.runs.contains { $0.id == "k1" })

        // serve itself failing the sink's request says the sink's list
        // could not be read; the ledger's list was, and stays on show.
        try await control.route("GET /v1/runs", status: 502, body: #"{"error":"serve broke"}"#)
        await session.refreshRuns()
        #expect(session.runsError == nil)
        #expect(session.runsSinkError?.contains("serve broke") == true)
        #expect(session.runsSinkAwaitedSince == nil)
        #expect(session.store.runs.contains { $0.id == "k1" })

        // A sink list read again clears it.
        try await control.route("GET /v1/runs", status: 200, body: Fixture.list(Fixture.ownRun(key: "k1", runId: "r-1", state: "running", live: true)))
        await session.refreshRuns()
        #expect(session.runsSinkError == nil)
    }

    @Test func aFailedLedgerListAsksNothingOfTheSink() async throws {
        let (session, control) = try await readSession(scenario())
        defer { Task { await session.stop() } }
        try await control.route("GET /v1/runs?sink=0", status: 502, body: #"{"error":"the ledger could not be read"}"#)
        let before = try await runQueries(control).count
        await session.refreshRuns()
        #expect(session.runsError != nil)
        #expect(session.runsSinkAwaitedSince == nil)
        #expect(session.runsSinkTook == nil)
        #expect(try await runQueries(control).count == before + 1)
    }

    @Test func aLaptopWithNoSinkIsAskedOnce() async throws {
        let (session, control) = try await readSession(scenario())
        defer { Task { await session.stop() } }
        try await control.route("GET /v1/runs?sink=0", status: 200, body: #"{"runs":[\#(Fixture.endedRun)],"ledger":{"skipped_lines":0,"unread_files":[]},"sink":{"asked":false,"answered":false,"day_key_busy":false,"skipped":"the laptop has no sink"}}"#)
        let before = try await runQueries(control).count
        await session.refreshRuns()
        #expect(try await runQueries(control).suffix(from: before) == ["sink=0"])
        #expect(session.runsSinkAwaitedSince == nil)
        #expect(session.runsSinkTook == nil)
        #expect(session.runsError == nil)
    }

    @Test func aSinkWhoseNameCannotBeReadIsAskedWhy() async throws {
        let (session, control) = try await readSession(scenario())
        defer { Task { await session.stop() } }
        try await control.route("GET /v1/runs?sink=0", status: 200, body: #"{"runs":[\#(Fixture.endedRun)],"ledger":{"skipped_lines":0,"unread_files":[]},"sink":{"asked":false,"answered":false,"day_key_busy":false,"skipped":"not asked (--no-sink)"}}"#)
        try await control.route("GET /v1/runs", status: 200, body: #"{"runs":[\#(Fixture.endedRun)],"ledger":{"skipped_lines":0,"unread_files":[]},"sink":{"asked":true,"answered":false,"day_key_busy":false,"error":"owner.pub is missing"}}"#)
        let before = try await runQueries(control).count
        await session.refreshRuns()
        #expect(try await runQueries(control).suffix(from: before) == ["sink=0", ""])
        #expect(session.store.runsSink?.error == "owner.pub is missing")
    }

    @Test func aLedgersListOfARangeLeftIsNotTaken() async throws {
        // The week's list with the sink ends an older run with figures the
        // ledger lacks. The day is chosen and, while its ledger list comes,
        // the week again; the day's list would drop the older run, and the
        // week's sink, failing now, could not give its ending back.
        let sc = scenario()
        let (session, control) = try await readSession(sc)
        defer { Task { await session.stop() } }
        let older = Fixture.ownRun(key: "k-older", runId: "r-older", state: "ended", reason: "Error", exitCode: 2, duration: 600)
        try await control.route("GET /v1/runs?since=7d&sink=0", status: 200, body: Fixture.ledgerList(
            Fixture.ownRun(key: "k-older", runId: "r-older", state: "started")))
        try await control.route("GET /v1/runs?since=7d", status: 200, body: Fixture.list(older))
        session.store.runsSince = "7d"
        await session.refreshRuns()
        #expect(session.store.runs.first { $0.id == "k-older" }?.state == .ended)

        let hold = sc.holdFile("day")
        defer { try? Data().write(to: hold) }
        try await control.route("GET /v1/runs?sink=0", status: 200, body: Fixture.ledgerList(Fixture.endedRun), hold: hold)
        session.store.runsSince = nil
        let day = Task { await session.refreshRuns() }
        try await eventually("the day's ledger list is asked") { try await runQueries(control).last == "sink=0" }
        try await control.route("GET /v1/runs?since=7d", status: 502, body: #"{"error":"serve broke"}"#)
        session.store.runsSince = "7d"
        let week = Task { await session.refreshRuns() }
        try await waitUntil("the week's read waits") { session.runListWaiters == 2 }
        try Data().write(to: hold)
        await day.value
        await week.value
        #expect(session.store.listedSince == "7d")
        #expect(session.store.runs.first { $0.id == "k-older" }?.state == .ended, "the day's list was taken")
        #expect(session.runsError == nil)
    }

    @Test func aLedgersFailureOfARangeLeftIsNotSaid() async throws {
        let sc = scenario()
        let (session, control) = try await readSession(sc)
        defer { Task { await session.stop() } }
        let hold = sc.holdFile("day")
        defer { try? Data().write(to: hold) }
        try await control.route("GET /v1/runs?sink=0", status: 502, body: #"{"error":"the ledger could not be read"}"#, hold: hold)
        let weekHold = sc.holdFile("week")
        defer { try? Data().write(to: weekHold) }
        try await control.route("GET /v1/runs?since=7d&sink=0", status: 200, body: Fixture.ledgerList(Fixture.endedRun), hold: weekHold)
        try await control.route("GET /v1/runs?since=7d", status: 200, body: Fixture.list(Fixture.endedRun))
        let day = Task { await session.refreshRuns() }
        try await eventually("the day's ledger list is asked") { try await runQueries(control).last == "sink=0" }
        session.store.runsSince = "7d"
        let week = Task { await session.refreshRuns() }
        try await waitUntil("the week's read waits") { session.runListWaiters == 2 }
        try Data().write(to: hold)
        await day.value
        // The week's ledger list is still held: the day's failure is not
        // said over it.
        #expect(session.runsError == nil)
        try Data().write(to: weekHold)
        await week.value
        #expect(session.runsError == nil)
    }

    @Test func theLedgersListAtServeReadyOfARangeLeftIsNotTaken() async throws {
        // The ledger's list asked as serve is ready is held while the
        // week is chosen; the day's list would set the store's range.
        var sc = scenario()
        sc.events = []
        let hold = sc.holdFile("ready")
        sc.holds["GET /v1/runs?sink=0"] = hold
        defer { try? Data().write(to: hold) }
        let session = HoardSession(configuration: try sc.configuration(), streamOptions: options)
        session.start()
        defer { Task { await session.stop() } }
        try await waitUntil("serve is ready") { session.client != nil }
        let control = FakeControl(ready: try #require(session.client).ready)
        try await eventually("the ledger's list is asked") { try await runQueries(control) == ["sink=0"] }
        session.store.runsSince = "7d"
        try Data().write(to: hold)
        try await waitUntil("the held list is answered") { session.readsAtServeReady == 0 }
        // Answered, and dropped: nothing is listed yet for the week.
        #expect(session.store.ledger == nil, "the day's list was taken with the week chosen")
    }

    @Test func aSinksListOfARangeLeftIsNotTaken() async throws {
        // The Runs tab sets the range at once and reads again a moment
        // later, so the day's sink list can come before the read for the
        // week has cancelled it.
        let sc = scenario()
        let (session, control) = try await readSession(sc)
        defer { Task { await session.stop() } }
        let hold = sc.holdFile("sink")
        defer { try? Data().write(to: hold) }
        try await control.route("GET /v1/runs", status: 200, body: Fixture.list(Fixture.endedRun, Fixture.ownRun(key: "k-sink-only", state: "running", live: true)), hold: hold)
        let day = Task { await session.refreshRuns() }
        try await waitUntil("the day's sink is awaited") { session.runsSinkAwaitedSince != nil }
        session.store.runsSince = "7d"
        try Data().write(to: hold)
        await day.value
        #expect(!session.store.runs.contains { $0.id == "k-sink-only" }, "the day's sink list was taken")
        #expect(session.store.listedSince == nil)
    }

    @Test func anotherRangeChosenWhileTheLedgersListComesAsksTheSinkOnlyOfIt() async throws {
        let sc = scenario()
        let (session, control) = try await readSession(sc)
        defer { Task { await session.stop() } }
        let hold = sc.holdFile("ledger")
        try await control.route("GET /v1/runs?sink=0", status: 200, body: Fixture.ledgerList(Fixture.endedRun), hold: hold)
        try await control.route("GET /v1/runs?since=7d&sink=0", status: 200, body: Fixture.ledgerList(Fixture.endedRun))
        try await control.route("GET /v1/runs?since=7d", status: 200, body: Fixture.list(Fixture.endedRun))
        let before = try await runQueries(control).count
        let day = Task { await session.refreshRuns() }
        try await eventually("the day's ledger list is asked") { try await runQueries(control).count == before + 1 }
        session.store.runsSince = "7d"
        let week = Task { await session.refreshRuns() }
        try await waitUntil("the week's read waits") { session.runListWaiters == 2 }
        try Data().write(to: hold)
        await day.value
        await week.value
        #expect(try await runQueries(control).suffix(from: before) == ["sink=0", "since=7d&sink=0", "since=7d"])
        #expect(session.store.listedSince == "7d")
        #expect(session.runsSinkAwaitedSince == nil)
    }

    @Test func anotherRangeDoesNotWaitForTheSinksListOfTheLast() async throws {
        let sc = scenario()
        var now = Date(timeIntervalSince1970: 0)
        let (session, control) = try await readSession(sc, now: { now })
        defer { Task { await session.stop() } }
        let hold = sc.holdFile("never")
        defer { try? Data().write(to: hold) } // so fakeserve's held answer ends
        try await control.route("GET /v1/runs", status: 200, body: Fixture.list(Fixture.endedRun), hold: hold)
        let before = try await runQueries(control).count
        let day = Task { await session.refreshRuns() }
        try await eventually("the sink's list is asked") { try await runQueries(control).count == before + 2 }
        try await control.route("GET /v1/runs?since=7d&sink=0", status: 200, body: Fixture.ledgerList(Fixture.endedRun))
        try await control.route("GET /v1/runs?since=7d", status: 200, body: Fixture.list(Fixture.endedRun))
        session.store.runsSince = "7d"
        now = Date(timeIntervalSince1970: 5)
        // Never let go: the day's sink list is dropped for the week's.
        await session.refreshRuns()
        await day.value
        #expect(try await runQueries(control).suffix(2) == ["since=7d&sink=0", "since=7d"])
        #expect(session.store.listedSince == "7d")
        #expect(session.store.runsSink?.answered == true)
        #expect(session.runsSinkAwaitedSince == nil)
        #expect(session.runsError == nil)
        // The week's sink answered at once: its clock started with its own
        // request, not the day's.
        #expect(session.runsSinkTook == 0)
    }

    /// A session whose last sink list serve failed to give.
    func sinkListFailed() async throws -> (HoardSession, FakeControl, Scenario) {
        let sc = scenario()
        let (session, control) = try await readSession(sc)
        try await control.route("GET /v1/runs", status: 502, body: #"{"error":"serve broke"}"#)
        await session.refreshRuns()
        #expect(session.runsSinkError != nil)
        return (session, control, sc)
    }

    @Test func anotherRangeForgetsTheLastRangesSinkFailure() async throws {
        let (session, control, sc) = try await sinkListFailed()
        defer { Task { await session.stop() } }
        let hold = sc.holdFile("week")
        defer { try? Data().write(to: hold) }
        try await control.route("GET /v1/runs?since=7d&sink=0", status: 200, body: Fixture.ledgerList(Fixture.endedRun), hold: hold)
        try await control.route("GET /v1/runs?since=7d", status: 200, body: Fixture.list(Fixture.endedRun))
        session.store.runsSince = "7d"
        let week = Task { await session.refreshRuns() }
        try await eventually("the week's ledger list is asked") { try await runQueries(control).last == "since=7d&sink=0" }
        #expect(session.runsSinkError == nil, "the day's failure is not the week's")
        try Data().write(to: hold)
        await week.value
    }

    @Test func anotherRangeForgetsTheLastRangesWait() async throws {
        let sc = scenario()
        var now = Date(timeIntervalSince1970: 0)
        let (session, control) = try await readSession(sc, now: { now })
        defer { Task { await session.stop() } }
        // A slow day's list leaves a time; another day's list is awaited.
        let slow = sc.holdFile("slow")
        try await control.route("GET /v1/runs", status: 200, body: Fixture.list(Fixture.endedRun), hold: slow)
        let day = Task { await session.refreshRuns() }
        try await waitUntil("the day's sink is awaited") { session.runsSinkAwaitedSince != nil }
        now = Date(timeIntervalSince1970: 4)
        try Data().write(to: slow)
        await day.value
        #expect(session.runsSinkTook == 4)
        let never = sc.holdFile("never")
        defer { try? Data().write(to: never) }
        try await control.route("GET /v1/runs", status: 200, body: Fixture.list(Fixture.endedRun), hold: never)
        let again = Task { await session.refreshRuns() }
        try await waitUntil("the day's sink is awaited again") { session.runsSinkAwaitedSince != nil }

        let weekHold = sc.holdFile("week")
        defer { try? Data().write(to: weekHold) }
        try await control.route("GET /v1/runs?since=7d&sink=0", status: 200, body: Fixture.ledgerList(Fixture.endedRun), hold: weekHold)
        try await control.route("GET /v1/runs?since=7d", status: 200, body: Fixture.list(Fixture.endedRun))
        session.store.runsSince = "7d"
        let week = Task { await session.refreshRuns() }
        try await eventually("the week's ledger list is asked") { try await runQueries(control).last == "since=7d&sink=0" }
        #expect(session.runsSinkAwaitedSince == nil, "the day's wait is not the week's")
        try Data().write(to: weekHold)
        await again.value
        await week.value
    }

    @Test func anotherRangeForgetsTheLastRangesTime() async throws {
        let sc = scenario()
        var now = Date(timeIntervalSince1970: 0)
        let (session, control) = try await readSession(sc, now: { now })
        defer { Task { await session.stop() } }
        let slow = sc.holdFile("slow")
        try await control.route("GET /v1/runs", status: 200, body: Fixture.list(Fixture.endedRun), hold: slow)
        let day = Task { await session.refreshRuns() }
        try await waitUntil("the day's sink is awaited") { session.runsSinkAwaitedSince != nil }
        now = Date(timeIntervalSince1970: 4)
        try Data().write(to: slow)
        await day.value
        #expect(session.runsSinkTook == 4)

        let weekHold = sc.holdFile("week")
        defer { try? Data().write(to: weekHold) }
        try await control.route("GET /v1/runs?since=7d&sink=0", status: 200, body: Fixture.ledgerList(Fixture.endedRun), hold: weekHold)
        try await control.route("GET /v1/runs?since=7d", status: 200, body: Fixture.list(Fixture.endedRun))
        session.store.runsSince = "7d"
        let week = Task { await session.refreshRuns() }
        try await eventually("the week's ledger list is asked") { try await runQueries(control).last == "since=7d&sink=0" }
        #expect(session.runsSinkTook == nil, "the day's time is not the week's")
        try Data().write(to: weekHold)
        await week.value
    }

    @Test func aNewServeForgetsTheLastServesSink() async throws {
        let (session, _, _) = try await sinkListFailed()
        defer { Task { await session.stop() } }
        let old = try #require(session.client).ready
        // A second start, as when the owner sets another allmyram, gives no
        // exit for the first serve.
        session.start()
        try await waitUntil("the new serve is ready") { session.client != nil && session.client?.ready != old }
        #expect(session.runsSinkError == nil)
    }

    @Test func aNewServesLedgerListClearsTheLastListsFailure() async throws {
        // No stream event, so the ledger's list at serve ready is the only
        // list the new serve gives.
        var sc = scenario()
        sc.events = []
        sc.routes["GET /v1/runs?sink=0"] = (200, #"{"runs":[\#(Fixture.endedRun)],"ledger":{"skipped_lines":2,"unread_files":[]},"sink":{"name":"collector","asked":false,"answered":false,"day_key_busy":false,"skipped":"not asked (--no-sink)"}}"#)
        let session = HoardSession(configuration: try sc.configuration(), streamOptions: options)
        session.start()
        defer { Task { await session.stop() } }
        try await waitUntil("the ledger's list") { session.store.ledger != nil }
        let control = FakeControl(ready: try #require(session.client).ready)
        try await control.route("GET /v1/runs?sink=0", status: 502, body: #"{"error":"the ledger could not be read"}"#)
        await session.refreshRuns()
        #expect(session.runsError != nil)

        let old = try #require(session.client).ready
        session.start()
        try await waitUntil("the new serve's ledger list") {
            session.client != nil && session.client?.ready != old && session.runListWaiters == 0 && session.runsError == nil
        }
        // What the accepted list says of the ledger still shows.
        #expect(session.store.ledger?.skippedLines == 2)
    }

    @Test func aNewServeStartsWithNothingAwaited() async throws {
        let sc = scenario()
        var now = Date(timeIntervalSince1970: 0)
        let (session, control) = try await readSession(sc, now: { now })
        defer { Task { await session.stop() } }
        let hold = sc.holdFile("never")
        defer { try? Data().write(to: hold) }
        try await control.route("GET /v1/runs", status: 200, body: Fixture.list(Fixture.endedRun), hold: hold)
        let read = Task { await session.refreshRuns() }
        try await waitUntil("the sink is awaited") { session.runsSinkAwaitedSince != nil }
        let old = try #require(session.client).ready
        now = Date(timeIntervalSince1970: 50)
        session.start()
        try await waitUntil("the new serve is ready") { session.client != nil && session.client?.ready != old }
        // The new serve may already be asking its own sink, from 50; the
        // old serve's wait, from 0, is gone.
        #expect(session.runsSinkAwaitedSince.map { $0 == now } ?? true)
        await read.value
    }

    @Test func stoppingWhileTheSinkIsAwaitedLeavesNothingWaiting() async throws {
        let sc = scenario()
        let (session, control) = try await readSession(sc)
        let hold = sc.holdFile("never")
        defer { try? Data().write(to: hold) }
        try await control.route("GET /v1/runs", status: 200, body: Fixture.list(Fixture.endedRun), hold: hold)
        let before = try await runQueries(control).count
        let read = Task { await session.refreshRuns() }
        try await eventually("the sink's list is asked") { try await runQueries(control).count == before + 2 }
        let sink = session.store.runsSink
        await session.stop()
        await read.value
        #expect(session.runsSinkAwaitedSince == nil)
        #expect(session.runsError == nil)
        #expect(session.store.runsSink == sink)
    }

    @Test func stopWhileAStartIsOnItsWayLeavesNoServe() async throws {
        // The first serve waits, once its input closes, until released; so
        // a second start is held inside ServeProcess.start while it exits.
        var sc = scenario()
        sc.waitForRelease = true
        let session = HoardSession(configuration: try sc.configuration(), streamOptions: options)
        session.start()
        defer { Task { await session.stop() } }
        defer { try? sc.release() } // so a serve left waiting exits even if the test ends early
        try await waitUntil("serve is ready") { session.client != nil }
        session.start()
        try await eventually("the second start waits for the first serve") { await session.process.stopsWaiting == 1 }
        let stopping = Task { await session.stop() }
        try await waitUntil("the stop is under way") { session.stopsInProgress == 1 }
        try sc.release()
        await stopping.value
        #expect(try !fakeserveRuns(sc.configFile.path), "a fakeserve is still running")
        #expect(session.client == nil)
    }

    @Test func asksForTheRunListOnlyAfterTheStreamsFirstEvent() async throws {
        var sc = scenario()
        sc.events = []
        let session = HoardSession(configuration: try sc.configuration(), streamOptions: options)
        session.start()
        defer { Task { await session.stop() } }
        try await waitUntil("serve is ready") { session.client != nil }
        let control = FakeControl(ready: try #require(session.client).ready)
        try await eventually("the stream is open and Health asked") {
            let log = try await control.log()
            return log.viewers == 1 && log.requests.contains { $0.path == "/v1/hoard" }
        }
        #expect(try await listsAsked(control) == 0)
        try await control.send(Fixture.snapshot())
        try await eventually("the list is asked") { try await listsAsked(control) == 1 }
    }

    @Test func showsTheLedgersListBeforeTheStreamsFirstEvent() async throws {
        // A new serve's stream gives its first event once the sink has
        // answered or failed, which on a slow link takes seconds; the
        // ledger's list does not wait for it.
        // Until then no sink request has been made, so nothing says the
        // sink is awaited; the clock starts with the sink's request.
        var sc = scenario()
        sc.events = []
        var now = Date(timeIntervalSince1970: 0)
        let session = HoardSession(configuration: try sc.configuration(), store: HoardStore(now: { now }), streamOptions: options)
        session.start()
        defer { Task { await session.stop() } }
        try await waitUntil("the ledger's list") { session.store.ledger != nil }
        #expect(session.store.runs.map(\.id) == ["k-ended"])
        #expect(session.runsSinkAwaitedSince == nil, "no sink request is under way")
        let control = FakeControl(ready: try #require(session.client).ready)
        #expect(try await listsAsked(control) == 0)
        let hold = sc.holdFile("sink")
        try await control.route("GET /v1/runs", status: 200, body: Fixture.list(Fixture.endedRun), hold: hold)
        now = Date(timeIntervalSince1970: 10)
        // The ledger's list can come before the stream is open; a snapshot
        // sent with no viewer is dropped.
        try await eventually("the stream is open") { try await control.log().viewers == 1 }
        try await control.send(Fixture.snapshot())
        try await eventually("the list with the sink") { try await listsAsked(control) == 1 }
        try await waitUntil("the sink is awaited") { session.runsSinkAwaitedSince != nil }
        #expect(session.runsSinkAwaitedSince == Date(timeIntervalSince1970: 10))
        now = Date(timeIntervalSince1970: 13.1)
        try Data().write(to: hold)
        try await waitUntil("the sink's list taken") { session.store.runsSink?.answered == true && session.runListWaiters == 0 }
        #expect(session.runsSinkAwaitedSince == nil)
        #expect(abs((session.runsSinkTook ?? 0) - 3.1) < 1e-6)
    }

    @Test func readsTheRunListAgainWhenTheSinkComesBack() async throws {
        // The stream starts without the sink, and so does the first list.
        var sc = scenario()
        sc.events = [Fixture.disconnected]
        sc.routes["GET /v1/runs"] = (200, Fixture.runList)
        let session = HoardSession(configuration: try sc.configuration(), streamOptions: options)
        session.start()
        defer { Task { await session.stop() } }
        try await waitUntil("serve is ready") { session.client != nil }
        let control = FakeControl(ready: try #require(session.client).ready)
        try await waitUntil("the list without the sink") {
            session.store.runsSink?.answered == false && session.runListWaiters == 0
        }
        #expect(session.store.runsSink?.shouldWarn == true)
        let before = try await listsAsked(control)

        try await control.route("GET /v1/runs", status: 200, body: Fixture.list(Fixture.endedRun))
        try await control.send(Fixture.connected)
        try await control.send(Fixture.snapshot())
        try await waitUntil("the list with the sink") { session.store.runsSink?.answered == true }
        try await waitUntil("no read under way") { session.runListWaiters == 0 }
        #expect(try await listsAsked(control) == before + 1)
        #expect(session.store.runsSink?.shouldWarn == false)

        // A later snapshot, with the sink's list held, reads nothing more.
        try await control.send(Fixture.snapshot())
        try await control.send(Fixture.runEvent(#"{"key":"marker","state":"no_reply"}"#))
        try await waitUntil("the marker") { session.store.runs.contains { $0.id == "marker" } }
        #expect(try await listsAsked(control) == before + 1)
    }

    @Test func aSnapshotDuringAReadThatLacksTheSinkReadsAgainAfterIt() async throws {
        let sc = scenario()
        var now = Date(timeIntervalSince1970: 0)
        let session = HoardSession(configuration: try sc.configuration(), store: HoardStore(now: { now }), streamOptions: options)
        session.start()
        defer { Task { await session.stop() } }
        try await waitUntil("serve is ready") { session.client != nil }
        let control = FakeControl(ready: try #require(session.client).ready)
        try await waitUntil("the first list") { session.store.runsSink?.answered == true && session.runListWaiters == 0 }

        // A read the sink does not answer is in flight when it comes back.
        let hold = sc.holdFile("runs")
        try await control.route("GET /v1/runs", status: 200, body: Fixture.runList, hold: hold)
        let before = try await listsAsked(control)
        now = Date(timeIntervalSince1970: 100)
        let read = Task { await session.refreshRuns() }
        try await eventually("the read is in flight") { try await listsAsked(control) == before + 1 }
        try await control.send(Fixture.snapshot())
        try await control.send(Fixture.runEvent(#"{"key":"marker","state":"no_reply"}"#))
        try await waitUntil("the snapshot is taken") { session.store.runs.contains { $0.id == "marker" } }
        try await control.route("GET /v1/runs", status: 200, body: Fixture.list(Fixture.endedRun))
        now = Date(timeIntervalSince1970: 103)
        try Data().write(to: hold)
        await read.value
        try await waitUntil("the list with the sink") { session.store.runsSink?.answered == true }
        try await waitUntil("no read under way") { session.runListWaiters == 0 }
        #expect(try await listsAsked(control) == before + 2)
        // One wait from the first read's sink request through the read
        // again, which the sink answered at once.
        #expect(abs((session.runsSinkTook ?? 0) - 3) < 1e-6)
    }

    @Test func aSnapshotDuringAReadWithTheSinkReadsNoMore() async throws {
        // The held list lacks the sink; the read in flight when it comes
        // back has it, so no read follows.
        var sc = scenario()
        sc.events = [Fixture.disconnected]
        sc.routes["GET /v1/runs"] = (200, Fixture.runList)
        let session = HoardSession(configuration: try sc.configuration(), streamOptions: options)
        session.start()
        defer { Task { await session.stop() } }
        try await waitUntil("serve is ready") { session.client != nil }
        let control = FakeControl(ready: try #require(session.client).ready)
        try await waitUntil("the list without the sink") {
            session.store.runsSink?.answered == false && session.runListWaiters == 0
        }
        let hold = sc.holdFile("runs")
        try await control.route("GET /v1/runs", status: 200, body: Fixture.list(Fixture.endedRun), hold: hold)
        let before = try await listsAsked(control)
        let read = Task { await session.refreshRuns() }
        try await eventually("the read is in flight") { try await listsAsked(control) == before + 1 }
        try await control.send(Fixture.snapshot())
        try await control.send(Fixture.runEvent(#"{"key":"marker","state":"no_reply"}"#))
        try await waitUntil("the snapshot is taken") { session.store.runs.contains { $0.id == "marker" } }
        try Data().write(to: hold)
        await read.value
        try await waitUntil("no read under way") { session.runListWaiters == 0 }
        try await Task.sleep(for: .milliseconds(200))
        #expect(session.store.runsSink?.answered == true)
        #expect(try await listsAsked(control) == before + 1)
    }

    @Test func readsTheRunListAgainOnASnapshotAfterAListFailed() async throws {
        // A list with the sink is held; a later read fails.
        let sc = scenario()
        let session = HoardSession(configuration: try sc.configuration(), streamOptions: options)
        session.start()
        defer { Task { await session.stop() } }
        try await waitUntil("serve is ready") { session.client != nil }
        let control = FakeControl(ready: try #require(session.client).ready)
        try await waitUntil("the first list") { session.store.runsSink?.answered == true && session.runListWaiters == 0 }
        try await control.route("GET /v1/runs", status: 500, body: #"{"error":"boom"}"#)
        await session.refreshRuns()
        #expect(session.runsSinkError != nil)
        #expect(session.store.runsSink?.answered == true, "the held list still had the sink")

        try await control.route("GET /v1/runs", status: 200, body: Fixture.list(Fixture.ownRun(key: "k-after", state: "no_reply")))
        try await control.send(Fixture.snapshot())
        try await waitUntil("the list is read") {
            session.runsSinkError == nil && session.store.runs.contains { $0.id == "k-after" }
        }
    }

    @Test func tellsOnceOfARunThatEndedWhileServeWasGone() async throws {
        var sc = scenario()
        sc.routes["GET /v1/runs"] = (200, Fixture.list(Fixture.ownRun(key: "k-1", runId: "r-1", state: "running")))
        sc.routes["GET /v1/runs?sink=0"] = (200, Fixture.ledgerList(Fixture.ownRun(key: "k-1", runId: "r-1", state: "started")))
        let session = HoardSession(configuration: try sc.configuration(),
                                   store: HoardStore(notifyEndingsAfter: .distantPast), streamOptions: options)
        var notices: [Notice] = []
        session.onNotice = { notices.append($0) }
        session.start()
        defer { Task { await session.stop() } }
        try await waitUntil("the run is held running") { session.store.runs.first?.state == .running }
        let first = try #require(session.client)

        // The serve that starts next has it failed in its list.
        sc.routes["GET /v1/runs"] = (200, Fixture.list(
            Fixture.ownRun(key: "k-1", runId: "r-1", state: "ended", reason: "Error", exitCode: 2)))
        _ = try sc.configuration()
        try await FakeControl(ready: first.ready).exit(status: 1)
        try await waitUntil("the new serve's list") { session.store.runs.first?.state == .ended }
        #expect(notices.count == 1)
        guard case .runFailed(let r) = notices.first else { Issue.record("not runFailed: \(notices)"); return }
        #expect(r.id == "k-1")
    }

    @Test func tellsOnceAcrossAReconnectAndARestart() async throws {
        // Each stream gives the ending, and each list has it.
        var sc = scenario()
        let failed = Fixture.ownRun(key: "k-1", runId: "r-1", state: "ended", reason: "Error", exitCode: 2)
        sc.events = [Fixture.snapshot(Fixture.health(verdict: "ok", problems: [])), Fixture.runEvent(failed)]
        sc.routes["GET /v1/runs"] = (200, Fixture.list(failed))
        let session = HoardSession(configuration: try sc.configuration(),
                                   store: HoardStore(notifyEndingsAfter: .distantPast), streamOptions: options)
        var notices: [Notice] = []
        session.onNotice = { notices.append($0) }
        session.start()
        defer { Task { await session.stop() } }

        /// Waits until this serve has read `lists` run lists and taken them,
        /// and the stream has given all it gave before a marker sent now.
        func caughtUp(_ ready: Ready, _ lists: Int, marker: String) async throws {
            try await eventually("\(lists) lists asked") { try await listsAsked(FakeControl(ready: ready)) >= lists }
            try await waitUntil("the list taken") { session.runListWaiters == 0 }
            try await eventually("a viewer to send to") { try await FakeControl(ready: ready).log().viewers == 1 }
            try await FakeControl(ready: ready).send(Fixture.runEvent(#"{"key":"\#(marker)","state":"no_reply"}"#))
            try await waitUntil("the marker") { session.store.runs.contains { $0.id == marker } }
        }
        try await waitUntil("serve is ready") { session.client != nil }
        let first = try #require(session.client).ready
        try await caughtUp(first, 1, marker: "m1")
        #expect(notices.count == 1)

        try await FakeControl(ready: first).close(code: 1001)
        try await eventually("a second stream") { try await FakeControl(ready: first).log().connections == 2 }
        try await caughtUp(first, 2, marker: "m2")
        #expect(notices.count == 1, "after a reconnect: \(notices)")

        try await FakeControl(ready: first).exit(status: 1)
        try await waitUntil("a new serve") { session.client != nil && session.client?.ready != first }
        try await caughtUp(try #require(session.client).ready, 1, marker: "m3")
        #expect(notices.count == 1, "after a restart: \(notices)")
    }

    /// The `since` of each run list asked of this serve with the sink, in
    /// order.
    func sincesAsked(_ ready: Ready) async throws -> [String] {
        try await FakeControl(ready: ready).log().requests
            .filter { $0.path == "/v1/runs" && !$0.query.contains("sink=0") }.map(\.query)
    }

    @Test func everyRunListIsAskedForTheStoresRange() async throws {
        var sc = scenario()
        let older = Fixture.ownRun(key: "k-older", runId: "r-older", state: "ended", reason: "Completed")
        sc.routes["GET /v1/runs"] = (200, Fixture.list(Fixture.endedRun))
        sc.routes["GET /v1/runs?since=7d"] = (200, Fixture.list(Fixture.endedRun, older))
        let store = HoardStore(notifyEndingsAfter: .distantPast)
        store.runsSince = "7d"
        let session = HoardSession(configuration: try sc.configuration(), store: store, streamOptions: options)
        session.start()
        defer { Task { await session.stop() } }

        // The first list, once the stream has given its first event.
        try await waitUntil("the week's list") { store.runs.count == 2 && session.runListWaiters == 0 }
        let first = try #require(session.client).ready
        #expect(try await sincesAsked(first) == ["since=7d"])

        // Each new stream reads the list again.
        try await FakeControl(ready: first).close(code: 1001)
        try await eventually("the list read on the new stream") { try await sincesAsked(first).count == 2 }
        try await waitUntil("the list taken") { session.runListWaiters == 0 }
        #expect(try await sincesAsked(first) == ["since=7d", "since=7d"])

        // The owner narrows the range: the older run goes.
        store.runsSince = "24h"
        await session.refreshRuns()
        #expect(store.runs.map(\.id) == ["k-ended"])
        #expect(try await sincesAsked(first).last == "since=24h")

        // A new serve asks for the range the store holds.
        try await FakeControl(ready: first).exit(status: 1)
        try await waitUntil("a new serve") { session.client != nil && session.client?.ready != first }
        let second = try #require(session.client).ready
        try await eventually("the new serve's list") { try await sincesAsked(second).count == 1 }
        #expect(try await sincesAsked(second) == ["since=24h"])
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

    // MARK: runs past their usual time

    /// Started 13:00:10; past its usual time after 13:07:10.
    static let long = Fixture.ownRun(key: "k1", runId: "r-1", state: "running", usual: 120,
                                     overdueAt: "2026-12-15T13:07:10.000000000Z")
    static let snapshotRunningLong = Fixture.snapshot(Fixture.health(
        verdict: "ok", problems: [], runners: [Fixture.runner("alpha", state: "up", activeRunIds: ["r-1"])]))
    /// alpha's heartbeat, as watch relays each one; `age` tells one from
    /// another, and each has its own time.
    static func heartbeat(running: [String] = ["r-1"], age: Double = 0.4) -> String {
        let beat = String(format: "2026-12-15T14:07:%02d.000000000Z", Int(age * 10))
        return Fixture.runnerEvent(Fixture.runner("alpha", state: "up", activeRunIds: running, age: age, heartbeat: beat))
    }

    func longScenario() -> Scenario {
        var sc = Scenario()
        sc.routes = [
            "GET /v1/hoard": (200, Fixture.health(verdict: "ok", problems: [])),
            "GET /v1/runs": (200, Fixture.list(Self.long)),
            "GET /v1/runs?sink=0": (200, Fixture.ledgerList(Self.long.replacingOccurrences(of: #""state":"running""#, with: #""state":"started""#))),
        ]
        sc.events = [Self.snapshotRunningLong, Self.heartbeat()]
        return sc
    }

    /// The overdue notices, each with whether the picture was live when
    /// it was given.
    func overdueNotices(_ session: HoardSession) -> () -> [(id: String, live: Bool)] {
        var told: [(id: String, live: Bool)] = []
        session.onNotice = { n in
            if case .runOverdue(let r) = n { told.append((r.id, session.store.freshness == .live)) }
        }
        return { told }
    }

    @Test func tellsOfARunPastItsUsualTimeByItsOwnClockWithNoEventOrView() async throws {
        let clock = ManualClock(HoardStoreTests.at("13:05:00"))
        let session = HoardSession(configuration: try longScenario().configuration(),
                                   store: HoardStore(now: { clock.now }), streamOptions: options, waitUntil: clock.wait(until:))
        let told = overdueNotices(session)
        session.start()
        defer { Task { await session.stop() } }
        try await waitUntil("the run held running, and its time awaited") {
            session.store.runs.first?.state == .running && session.runListWaiters == 0 && !clock.waiting.isEmpty
        }
        let client = try #require(session.client)
        func asked() async throws -> [String] {
            try await FakeControl(ready: client.ready).log().requests.map(\.path).filter { $0.hasPrefix("/v1/") }
        }
        #expect(told().isEmpty)
        // A heartbeat, before the run passes its time, says it runs.
        clock.advance(to: HoardStoreTests.at("13:07:00"))
        try await FakeControl(ready: client.ready).send(Self.heartbeat(age: 0.7))
        try await waitUntil("the heartbeat taken") { session.store.health?.runners.first?.ageSeconds == 0.7 }
        let askedBefore = try await asked()

        clock.advance(to: HoardStoreTests.at("13:07:10"))
        #expect(told().isEmpty, "not yet after it")
        clock.advance(to: HoardStoreTests.at("13:07:11"))
        try await waitUntil("the notice") { !told().isEmpty }
        #expect(told().map(\.id) == ["k1"])
        // Timed by the session: serve was asked nothing more for it.
        #expect(try await asked() == askedBefore)

        clock.advance(to: HoardStoreTests.at("13:30:00"))
        try await FakeControl(ready: client.ready).send(Fixture.snapshot(Fixture.health(
            verdict: "attention", problems: ["bravo is quiet"],
            runners: [Fixture.runner("alpha", state: "up", activeRunIds: ["r-1"])])))
        try await waitUntil("the snapshot taken") { session.store.verdict == .attention }
        #expect(told().map(\.id) == ["k1"], "once")
        #expect(!session.overdueTimerSet)
    }

    @Test func tellsOfNothingWhileTheSinkIsLostAndOfTheRunOnceItIsHeardAgain() async throws {
        let clock = ManualClock(HoardStoreTests.at("13:05:00"))
        let session = HoardSession(configuration: try longScenario().configuration(),
                                   store: HoardStore(now: { clock.now }), streamOptions: options, waitUntil: clock.wait(until:))
        let told = overdueNotices(session)
        session.start()
        defer { Task { await session.stop() } }
        try await waitUntil("the run's time awaited") {
            session.store.runs.first?.state == .running && session.runListWaiters == 0 && !clock.waiting.isEmpty
        }
        let control = FakeControl(ready: try #require(session.client).ready)
        try await control.send(HoardStoreTests.sinkLost)
        try await waitUntil("the sink lost") {
            if case .sinkLost = session.store.freshness { true } else { false }
        }
        clock.advance(to: HoardStoreTests.at("13:20:00"))
        // The timer has fired and found the picture not live.
        try await waitUntil("the timer done") { clock.waiting.isEmpty && session.overdueTimerSet == false }
        #expect(told().isEmpty)

        try await control.send(Fixture.connected)
        try await control.send(Self.snapshotRunningLong)
        try await waitUntil("the snapshot taken") { session.store.freshness == .live }
        #expect(told().isEmpty, "a snapshot does not say the run still runs")
        try await control.send(Self.heartbeat(age: 0.5))
        try await waitUntil("the notice") { !told().isEmpty }
        #expect(told().map(\.id) == ["k1"])
        #expect(told().allSatisfy { $0.live })
    }

    @Test func tellsOfARunAfterServeIsLostOnlyOnceTheNewStreamHasItRunning() async throws {
        let clock = ManualClock(HoardStoreTests.at("13:05:00"))
        let session = HoardSession(configuration: try longScenario().configuration(),
                                   store: HoardStore(now: { clock.now }), streamOptions: options, waitUntil: clock.wait(until:))
        let told = overdueNotices(session)
        session.start()
        defer { Task { await session.stop() } }
        try await waitUntil("the run's time awaited") {
            session.store.runs.first?.state == .running && session.runListWaiters == 0 && !clock.waiting.isEmpty
        }
        let first = try #require(session.client).ready
        try await FakeControl(ready: first).exit(status: 1)
        try await waitUntil("serve lost") {
            if case .serveLost = session.store.freshness { true } else { false }
        }
        clock.advance(to: HoardStoreTests.at("13:20:00"))
        try await waitUntil("the new serve's snapshot") {
            session.client != nil && session.client?.ready != first && session.store.freshness == .live
        }
        try await waitUntil("the notice") { !told().isEmpty }
        #expect(told().map(\.id) == ["k1"])
        #expect(told().allSatisfy { $0.live }, "never while serve was lost")
    }

    /// The laptop sleeps: the timer fires at wake, hours past the run's
    /// time, on a stream that still says live. What was heard before is
    /// stale; only a heartbeat since says the run still runs.
    @Test(arguments: [true, false])
    func tellsOfNothingAtWakeUntilAHeartbeatSaysTheRunStillRuns(_ stillRuns: Bool) async throws {
        let clock = ManualClock(HoardStoreTests.at("13:05:00"))
        let session = HoardSession(configuration: try longScenario().configuration(),
                                   store: HoardStore(now: { clock.now }), streamOptions: options, waitUntil: clock.wait(until:))
        let told = overdueNotices(session)
        session.start()
        defer { Task { await session.stop() } }
        try await waitUntil("the run's time awaited") {
            session.store.runs.first?.state == .running && session.runListWaiters == 0 && !clock.waiting.isEmpty
        }
        clock.advance(to: HoardStoreTests.at("19:00:00"))
        try await waitUntil("the timer done") { clock.waiting.isEmpty && !session.overdueTimerSet }
        #expect(told().isEmpty)
        #expect(session.store.freshness == .live)

        let control = FakeControl(ready: try #require(session.client).ready)
        if stillRuns {
            try await control.send(Self.heartbeat(age: 0.6))
            try await waitUntil("the notice") { !told().isEmpty }
            #expect(told().map(\.id) == ["k1"])
        } else {
            try await control.send(Fixture.runEvent(Fixture.ownRun(key: "k1", runId: "r-1", state: "ended",
                                                                    reason: "Completed", usual: 120)))
            try await control.send(Self.heartbeat(running: [], age: 0.6))
            try await waitUntil("the heartbeat taken") {
                session.store.runs.first?.state == .ended && session.store.health?.runners.first?.activeRuns.isEmpty == true
            }
            #expect(told().isEmpty)
        }
    }

    @Test func stopLeavesNoTimer() async throws {
        let clock = ManualClock(HoardStoreTests.at("13:05:00"))
        let session = HoardSession(configuration: try longScenario().configuration(),
                                   store: HoardStore(now: { clock.now }), streamOptions: options, waitUntil: clock.wait(until:))
        session.start()
        try await waitUntil("the run's time awaited") {
            session.store.runs.first?.state == .running && session.runListWaiters == 0 && session.overdueTimerSet
        }
        await session.stop()
        #expect(!session.overdueTimerSet)
        try await waitUntil("the timer's wait cancelled") { clock.waiting.isEmpty }
    }
}

/// A clock a test moves by hand, for `HoardSession`'s `now` and
/// `waitUntil`.
@MainActor
final class ManualClock {
    private(set) var now: Date
    private var waiters: [(id: Int, until: Date, resume: CheckedContinuation<Void, any Error>)] = []
    private var nextID = 0

    init(_ now: Date) { self.now = now }

    /// The times waited for.
    var waiting: [Date] { waiters.map(\.until) }

    func wait(until: Date) async throws {
        if until <= now { return }
        let id = nextID
        nextID += 1
        try await withTaskCancellationHandler {
            try await withCheckedThrowingContinuation { (c: CheckedContinuation<Void, any Error>) in
                if Task.isCancelled {
                    c.resume(throwing: CancellationError())
                } else {
                    self.waiters.append((id: id, until: until, resume: c))
                }
            }
        } onCancel: { [weak self] in
            Task { @MainActor in self?.cancel(id) }
        }
    }

    /// Sets the time and lets each wait it reaches end.
    func advance(to date: Date) {
        now = date
        let due = waiters.filter { $0.until <= date }
        waiters.removeAll { $0.until <= date }
        for w in due { w.resume.resume() }
    }

    private func cancel(_ id: Int) {
        guard let i = waiters.firstIndex(where: { $0.id == id }) else { return }
        waiters.remove(at: i).resume.resume(throwing: CancellationError())
    }
}
