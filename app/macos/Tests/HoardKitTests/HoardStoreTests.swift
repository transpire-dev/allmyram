// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import Testing
@testable import HoardKit

@MainActor
@Suite struct HoardStoreTests {
    // The fixtures' runs end on 2026-12-15, before any session these tests
    // run in; the tests of that rule make their own store.
    let store: HoardStore
    /// The store's clock, which times when a run was last heard running.
    let clock: ManualClock

    init() {
        let c = ManualClock(Self.at("13:00:00"))
        clock = c
        store = HoardStore(notifyEndingsAfter: .distantPast, now: { c.now })
    }

    static func runID(_ n: Notice) -> String {
        switch n {
        case .runFailed(let r), .longRunEnded(let r), .runOverdue(let r): r.id
        case .verdictChanged: "verdict"
        }
    }

    func applyList(_ json: String) throws -> [Notice] {
        store.beginRunList()
        return store.applyRunList(try Fixture.decode(RunList.self, json))
    }

    @Test func aLaptopFoundToHaveNoSinkKeepsNoRunsFromElsewhere() throws {
        _ = try applyList(Fixture.list(Fixture.runningElsewhere, Fixture.endedRun))
        // A sink lost is not a sink removed: what it said is kept.
        store.apply(try Fixture.decode(Event.self, Fixture.event("disconnected", #""error":"no route to host","sink":{"asked":true,"answered":false,"day_key_busy":false,"error":"no route to host"}"#)))
        #expect(store.runs.map(\.id) == ["r-0000000000000001", "k-ended"])
        store.apply(try Fixture.decode(Event.self, Fixture.disconnected))
        #expect(store.runs.map(\.id) == ["k-ended"])
        // The list held had the sink's word; a sink added later is asked.
        #expect(store.runsSink == nil)
    }

    @Test func aSinkRemovedWhileAListIsAskedIsForgottenOverTheList() throws {
        store.beginRunList()
        store.apply(try Fixture.decode(Event.self, Fixture.disconnected))
        // The list was answered before the sink was removed.
        store.applyRunList(try Fixture.decode(RunList.self, Fixture.list(Fixture.runningElsewhere, Fixture.endedRun)))
        #expect(store.runs.map(\.id) == ["k-ended"])
        #expect(store.runsSink == nil, "the removed sink's answer is not kept")
    }

    @Test func aLaptopFoundToHaveNoSinkDropsRunsKnownOnlyFromTheSink() throws {
        // A ledger read in part leaves a run from elsewhere unmarked: no
        // key, running. A keyless ending attach recorded is the ledger's.
        let unmarked = #"{"run_id":"r-0000000000000002","runner":"alpha","state":"running","live":{"seen":"2026-12-15T14:06:59.850000000Z","age_seconds":0.4,"memory_bytes":1,"cpu_seconds":1}}"#
        let attached = #"{"run_id":"r-0000000000000003","runner":"alpha","state":"ended","ended":"2026-12-15T13:10:00.000000000Z","end":{"state":"exited","reason":"Completed","exit_code":0,"from":"client"}}"#
        _ = try applyList(Fixture.list(unmarked, attached))
        store.apply(try Fixture.decode(Event.self, Fixture.disconnected))
        #expect(store.runs.map(\.id) == ["r-0000000000000003"])
    }

    @Test func tellsOfARunHeldUnendedThatAListEnds() throws {
        // As when the stream was down when it ended.
        _ = try applyList(Fixture.list(Fixture.ownRun(key: "k1", runId: "r-1", state: "running"),
                                       Fixture.ownRun(key: "k2", state: "started")))
        let n = try applyList(Fixture.list(
            Fixture.ownRun(key: "k1", runId: "r-1", state: "ended", reason: "Error", exitCode: 2),
            Fixture.ownRun(key: "k2", state: "ended", reason: "Completed"),
            // Not held before: shown, not told of.
            Fixture.ownRun(key: "k3", state: "ended", reason: "Error", exitCode: 1)))
        #expect(n.map(Self.runID) == ["k1"])
        if case .runFailed = n.first {} else { Issue.record("not runFailed: \(n)") }
        // A later list, or event, for the same ending tells nothing more.
        #expect(try applyList(Fixture.list(Fixture.ownRun(key: "k1", runId: "r-1", state: "ended", reason: "Error", exitCode: 2))).isEmpty)
        #expect(try apply(Fixture.runEvent(Fixture.ownRun(key: "k1", runId: "r-1", state: "ended", reason: "Error", exitCode: 2))).isEmpty)
    }

    @Test func tellsOfARunHeldByItsRunIDAloneThatAListEndsUnderItsKey() throws {
        // A heartbeat showed it running before the ledger gave its key.
        try apply(Fixture.runEvent(#"{"run_id":"r-1","state":"running","elsewhere":true,"live":\#(Self.live("2026-12-15T13:05:00Z"))}"#))
        let n = try applyList(Fixture.list(Fixture.ownRun(key: "k1", runId: "r-1", state: "ended", reason: "Error", exitCode: 2)))
        #expect(n.map(Self.runID) == ["k1"])
        #expect(store.runs.map(\.id) == ["k1"])
    }

    @Test func anOlderRunningEventDoesNotUndoAnEndingTheListTellsOf() throws {
        _ = try applyList(Fixture.list(Fixture.ownRun(key: "k1", runId: "r-1", state: "running")))
        store.beginRunList()
        try apply(Fixture.runEvent(Fixture.ownRun(key: "k1", runId: "r-1", state: "running")))
        let n = store.applyRunList(try Fixture.decode(RunList.self, Fixture.list(
            Fixture.ownRun(key: "k1", runId: "r-1", state: "ended", reason: "Error", exitCode: 2))))
        #expect(store.runs.map(\.state) == [.ended])
        guard case .runFailed(let r) = n.first, n.count == 1 else { Issue.record("not one runFailed: \(n)"); return }
        #expect(r.state == .ended)
    }

    @Test func tellsOfNoEndingFromBeforeTheSessionBegan() throws {
        // The fixtures end at 13:10 on 2026-12-15.
        let store = HoardStore(notifyEndingsAfter: try APITime(parsing: "2026-12-15T13:30:00Z").date)
        store.beginRunList()
        store.applyRunList(try Fixture.decode(RunList.self, Fixture.list(Fixture.ownRun(key: "k1", state: "running"),
                                                                         Fixture.ownRun(key: "k2", state: "running"))))
        let failed = Fixture.ownRun(key: "k1", state: "ended", reason: "Error", exitCode: 2)
        #expect(store.apply(try Event(json: Data(Fixture.runEvent(failed).utf8))).isEmpty)
        store.beginRunList()
        let n = store.applyRunList(try Fixture.decode(RunList.self, Fixture.list(
            Fixture.ownRun(key: "k2", state: "ended", reason: "Error", exitCode: 2))))
        #expect(n.isEmpty)
        #expect(store.runs.allSatisfy { $0.state == .ended }) // shown in the list all the same

        // An ending after the session began is told of.
        let later = failed.replacingOccurrences(of: "k1", with: "k4")
            .replacingOccurrences(of: "2026-12-15T13:10:00", with: "2026-12-15T13:40:00")
        #expect(store.apply(try Event(json: Data(Fixture.runEvent(later).utf8))).count == 1)
    }

    @Test func takesARunnerBeforeAnyHealthThenTheSnapshot() throws {
        // A runner event before any Health has nothing to join; the
        // snapshot that follows is the whole picture, and later runner
        // events change it.
        try apply(Fixture.runnerEvent(Fixture.runner("charlie", state: "up")))
        #expect(store.health == nil)
        try apply(Fixture.snapshot())
        #expect(store.health?.runners.map(\.name) == ["alpha", "bravo"])
        #expect(store.freshness == .live)
        try apply(Fixture.runnerEvent(Fixture.runner("bravo", state: "lost")))
        #expect(store.health?.runners.map(\.name) == ["alpha", "bravo"])
        #expect(store.health?.runners.last?.state == .lost)
    }

    @discardableResult
    func apply(_ line: String) throws -> [Notice] {
        try store.apply(Event(json: Data(line.utf8)))
    }

    func run(_ json: String) throws -> Run { try Fixture.decode(Run.self, json) }

    @Test func waitsUntilTheFirstSnapshot() throws {
        #expect(store.freshness == .waiting)
        #expect(store.isStale)
        #expect(store.health == nil)
        try apply(Fixture.snapshot())
        #expect(store.freshness == .live)
        #expect(!store.isStale)
        #expect(store.health?.runners.map(\.name) == ["alpha", "bravo"])
        #expect(store.verdict == .attention)
        #expect(store.problems.map(\.text) == ["bravo's certificate expires in 3 days"])
    }

    @Test func replacesARunnerByNameAndAddsANewOne() throws {
        try apply(Fixture.snapshot())
        try apply(Fixture.runnerEvent(Fixture.runner("bravo", state: "up", age: 1)))
        try apply(Fixture.runnerEvent(Fixture.runner("charlie", state: "lost")))
        #expect(store.health?.runners.map(\.name) == ["alpha", "bravo", "charlie"])
        #expect(store.health?.runners[1].state == .up)
        #expect(store.health?.runners[2].state == .lost)
        // The verdict is serve's, from the snapshot; a runner event does not
        // change it.
        #expect(store.verdict == .attention)
    }

    @Test func replacesARunByItsKey() throws {
        try apply(Fixture.runEvent(Fixture.ownRun(key: "k1", state: "no_reply")))
        try apply(Fixture.runEvent(Fixture.ownRun(key: "k1", runId: "r-1", state: "started")))
        #expect(store.runs.count == 1)
        #expect(store.runs[0].state == .started)
        #expect(store.runs[0].runId == "r-1")
    }

    @Test func aRunWithKeyAndRunIdReplacesTheRowHeldByRunIdAlone() throws {
        // Seen first through a heartbeat as a bare run ID, then from the
        // ledger with its key.
        try apply(Fixture.runEvent(#"{"run_id":"r-1","runner":"alpha","state":"running","live":{"seen":"2026-12-15T14:06:59.850000000Z","age_seconds":0.4,"memory_bytes":1,"cpu_seconds":1}}"#))
        try apply(Fixture.runEvent(Fixture.ownRun(key: "k1", runId: "r-1", state: "running", live: true)))
        #expect(store.runs.map(\.id) == ["k1"])
    }

    @Test func dropsARunFromElsewhereThatEndedOrWasLost() throws {
        try apply(Fixture.runEvent(Fixture.runningElsewhere))
        #expect(store.runs.count == 1)
        // Rule 6: ended with neither end nor key.
        try apply(Fixture.runEvent(#"{"run_id":"r-0000000000000001","runner":"alpha","state":"ended","elsewhere":true}"#))
        #expect(store.runs.isEmpty)

        try apply(Fixture.runEvent(Fixture.runningElsewhere))
        try apply(Fixture.runEvent(#"{"run_id":"r-0000000000000001","state":"ended"}"#))
        #expect(store.runs.isEmpty)

        // Ended with an end and elsewhere true: dropped too.
        try apply(Fixture.runEvent(Fixture.runningElsewhere))
        try apply(Fixture.runEvent(#"{"run_id":"r-0000000000000001","state":"ended","elsewhere":true,"end":{"reason":"Completed","exit_code":0,"from":"sink"}}"#))
        #expect(store.runs.isEmpty)
    }

    @Test func keepsAKeylessRunOfTheLedgerThatEnded() throws {
        // As `attach` alone records one: no key, no elsewhere, an end.
        try apply(Fixture.runEvent(#"{"run_id":"r-9","runner":"alpha","state":"ended","ended":"2026-12-15T13:00:00Z","end":{"reason":"Completed","exit_code":0,"from":"client"}}"#))
        #expect(store.runs.map(\.id) == ["r-9"])
    }

    @Test func aSnapshotDropsRunsFromElsewhereNoRunnerLists() throws {
        try apply(Fixture.runEvent(Fixture.runningElsewhere)) // r-...0001, listed by alpha
        try apply(Fixture.runEvent(#"{"run_id":"r-2","runner":"bravo","state":"unknown","elsewhere":true,"live":{"seen":"2026-12-15T14:00:00Z","age_seconds":420,"memory_bytes":1,"cpu_seconds":1}}"#))
        try apply(Fixture.runEvent(Fixture.ownRun(key: "k1", runId: "r-3", state: "started")))
        try apply(Fixture.snapshot())
        #expect(Set(store.runs.map(\.id)) == ["r-0000000000000001", "k1"])
    }

    @Test func keepsThePictureButMarksItStaleWhenTheSinkIsLost() throws {
        try apply(Fixture.snapshot())
        try apply(Fixture.disconnected)
        #expect(store.freshness == .sinkLost(error: "the laptop has no sink",
                                             sink: try Fixture.decode(SinkStatus.self, #"{"asked":false,"answered":false,"day_key_busy":false,"skipped":"the laptop has no sink"}"#)))
        #expect(store.isStale)
        #expect(store.health != nil)
        try apply(Fixture.connected)
        #expect(store.isStale) // until the snapshot that follows
        try apply(Fixture.snapshot())
        #expect(store.freshness == .live)
    }

    @Test func takesADisconnectedBeforeAnySnapshot() throws {
        // serve, with no snapshot yet, may send a new viewer this first.
        try apply(Fixture.disconnected)
        #expect(store.health == nil)
        if case .sinkLost(let error, _) = store.freshness { #expect(error == "the laptop has no sink") } else {
            Issue.record("not sinkLost: \(store.freshness)")
        }
        try apply(Fixture.runnerEvent(Fixture.runner("alpha", state: "up"))) // nothing to join yet
        try apply(Fixture.runEvent(Fixture.ownRun(key: "k1", state: "started")))
        #expect(store.runs.map(\.id) == ["k1"])
        try apply(Fixture.snapshot())
        #expect(store.freshness == .live)
        #expect(store.health?.runners.map(\.name) == ["alpha", "bravo"])
    }

    @Test func marksThePictureStaleWhenServeIsLost() throws {
        try apply(Fixture.snapshot())
        store.serveLost("allmyram serve exited with status 1")
        #expect(store.freshness == .serveLost("allmyram serve exited with status 1"))
        #expect(store.health != nil)
    }

    @Test func skipsAnEventTypeItDoesNotKnow() throws {
        try apply(Fixture.snapshot())
        let before = store.health
        try apply(#"{"type":"weather","time":"2026-12-15T14:07:00Z"}"#)
        #expect(store.health == before)
        #expect(store.freshness == .live)
    }

    @Test func ordersRunsOfOneTimeByRunIdThenKey() throws {
        try apply(Fixture.runEvent(#"{"key":"a","run_id":"r-2","state":"started","submitted":"2026-12-15T10:00:00Z"}"#))
        try apply(Fixture.runEvent(#"{"key":"b","run_id":"r-1","state":"started","submitted":"2026-12-15T10:00:00Z"}"#))
        try apply(Fixture.runEvent(#"{"key":"c","state":"no_reply","submitted":"2026-12-15T10:00:00Z"}"#))
        #expect(store.runs.map(\.id) == ["c", "b", "a"])
    }

    @Test func listsRunsNewestFirst() throws {
        try apply(Fixture.runEvent(#"{"key":"old","state":"no_reply","submitted":"2026-12-15T10:00:00.000000001Z"}"#))
        try apply(Fixture.runEvent(#"{"key":"new","state":"no_reply","submitted":"2026-12-15T10:00:00.000000002Z"}"#))
        try apply(Fixture.runEvent(#"{"key":"mid","state":"no_reply","submitted":"2026-12-15T10:00:00.000000001Z","started":"2026-12-15T09:00:00Z"}"#))
        #expect(store.runs.map(\.id) == ["new", "old", "mid"])
    }

    // MARK: the run list

    @Test func takesTheRunListAndKeepsOwnRunsPastItsWindow() throws {
        try apply(Fixture.runEvent(Fixture.ownRun(key: "k-old", runId: "r-old", state: "ended", reason: "Completed")))
        try apply(Fixture.runEvent(#"{"run_id":"r-gone","runner":"bravo","state":"running","elsewhere":true,"live":{"seen":"2026-12-15T14:00:00Z","age_seconds":1,"memory_bytes":1,"cpu_seconds":1}}"#))
        store.beginRunList()
        let answered = Fixture.runList.replacingOccurrences(of: #""answered":false,"day_key_busy":true"#,
                                                            with: #""answered":true,"day_key_busy":false"#)
        store.applyRunList(try Fixture.decode(RunList.self, answered))
        #expect(Set(store.runs.map(\.id)) == ["k-old", "k-ended", "r-0000000000000001", "k-noreply"])
        #expect(store.ledger?.skippedLines == 2)
        #expect(store.runsSink?.answered == true)
    }

    // MARK: the run list's range

    @Test func eachListIsAskedForTheStoresRange() throws {
        #expect(store.beginRunList().query == RunsQuery(since: nil))
        store.abandonRunList()
        store.runsSince = "7d"
        #expect(store.beginRunList().query == RunsQuery(since: "7d"))
        #expect(store.beginRunList(sink: false).query == RunsQuery(since: "7d", sink: false))
    }

    // MARK: the ledger's list, then the sink's

    func applyLedgerList(_ json: String) throws -> [Notice] {
        let ask = store.beginRunList(sink: false)
        return store.applyRunList(try Fixture.decode(RunList.self, json), asked: ask)
    }

    @Test func theLedgersListShowsAtOnceAndTheSinksFillsIn() throws {
        _ = try applyLedgerList(Fixture.ledgerList(Fixture.ownRun(key: "k1", runId: "r-1", state: "started")))
        #expect(store.runs.map(\.state) == [.started])
        #expect(store.ledger != nil, "the list is read")
        #expect(store.runsSink == nil, "a list not asked of the sink says nothing of it")
        _ = try applyList(Fixture.list(Fixture.ownRun(key: "k1", runId: "r-1", state: "running", live: true),
                                       Fixture.runningElsewhere))
        #expect(Set(store.runs.map(\.id)) == ["k1", "r-0000000000000001"])
        #expect(store.runs.first { $0.id == "k1" }?.state == .running)
        #expect(store.runsSink?.answered == true)
    }

    @Test func theLedgersListTakesNothingTheSinkGave() throws {
        // The sink's last list: a run live, one ended with its figures, one
        // from elsewhere.
        _ = try applyList(Fixture.list(
            Fixture.ownRun(key: "k-live", runId: "r-live", state: "running", duration: 30, live: true),
            Fixture.ownRun(key: "k-ended", runId: "r-ended", state: "ended", reason: "Error", exitCode: 2, duration: 600),
            Fixture.runningElsewhere))
        let before = store.runs
        // The ledger alone knows neither the reading nor the ending, nor
        // the run from elsewhere.
        let told = try applyLedgerList(Fixture.ledgerList(
            Fixture.ownRun(key: "k-live", runId: "r-live", state: "started"),
            Fixture.ownRun(key: "k-ended", runId: "r-ended", state: "started")))
        #expect(told.isEmpty)
        #expect(store.runs == before)
        #expect(store.runsSink?.answered == true, "the sink's word stands, never 'not asked'")
    }

    @Test func theLedgersListEndsARunItsLinesEnd() throws {
        _ = try applyList(Fixture.list(Fixture.ownRun(key: "k1", runId: "r-1", state: "running", live: true)))
        let told = try applyLedgerList(Fixture.ledgerList(
            Fixture.ownRun(key: "k1", runId: "r-1", state: "ended", reason: "Error", exitCode: 2)))
        #expect(told.map(Self.runID) == ["k1"])
        #expect(store.runs.first?.state == .ended)
    }

    /// A run of this laptop's that the ledger ended `minutes` after its
    /// start, succeeding, as JSON.
    static func passedAfter(_ minutes: Int, key: String = "k1", duration: Double? = nil) -> String {
        let d = duration.map { #","duration_seconds":\#($0)"# } ?? ""
        return #"{"key":"\#(key)","run_id":"r-\#(key)","runner":"alpha","state":"ended","submitted":"2026-12-15T13:00:00.000000000Z","started":"2026-12-15T13:00:00.000000000Z","ended":"2026-12-15T13:0\#(minutes):00.000000000Z","end":{"state":"exited","reason":"Completed","exit_code":0,"from":"client"}\#(d)}"#
    }

    @Test func theLedgersListLeavesASuccessfulEndingForTheSinkToTell() throws {
        // attach recorded the ending six minutes after the start; the
        // sink knows the run took two.
        _ = try applyList(Fixture.list(Fixture.ownRun(key: "k1", runId: "r-k1", state: "running", live: true)))
        #expect(try applyLedgerList(Fixture.ledgerList(Self.passedAfter(6))).isEmpty)
        #expect(store.runs.first?.state == .ended)
        #expect(try applyList(Fixture.list(Self.passedAfter(6, duration: 120))).isEmpty, "no long-run notice")

        // A long run the sink confirms is told of then.
        _ = try applyList(Fixture.list(Fixture.ownRun(key: "k2", runId: "r-k2", state: "running", live: true)))
        #expect(try applyLedgerList(Fixture.ledgerList(Self.passedAfter(9, key: "k2"))).isEmpty)
        #expect(try applyList(Fixture.list(Self.passedAfter(9, key: "k2", duration: 480))).map(Self.runID) == ["k2"])
    }

    @Test func anEndingLeftForTheSinkWaitsForAListThatHasIt() throws {
        _ = try applyList(Fixture.list(Fixture.ownRun(key: "k3", runId: "r-k3", state: "running", live: true)))
        #expect(try applyLedgerList(Fixture.ledgerList(Self.passedAfter(9, key: "k3"))).isEmpty)
        // The sink's list could not read the run's ledger file.
        #expect(try applyList(Fixture.list()).isEmpty)
        #expect(try applyList(Fixture.list(Self.passedAfter(9, key: "k3", duration: 480))).map(Self.runID) == ["k3"])
    }

    @Test func anEndingLeftForTheSinkIsToldOnceTheLaptopHasNoSink() throws {
        // The sink was dropped from the config and serve restarted: no
        // sink list will come.
        _ = try applyList(Fixture.list(Fixture.ownRun(key: "k4", runId: "r-k4", state: "running", live: true)))
        #expect(try applyLedgerList(Fixture.ledgerList(Self.passedAfter(9, key: "k4"))).isEmpty)
        let told = try applyLedgerList(#"{"runs":[\#(Self.passedAfter(9, key: "k4"))],"ledger":{"skipped_lines":0,"unread_files":[]},"sink":{"asked":false,"answered":false,"day_key_busy":false,"skipped":"the laptop has no sink"}}"#)
        #expect(told.map(Self.runID) == ["k4"])
    }

    @Test func aPartLedgerRowLeavesARunHeldEndedEnded() throws {
        // A ledger file not read leaves only the start of a run whose
        // ending, attach's, was held.
        func noSink(_ row: String) -> String {
            #"{"runs":[\#(row)],"ledger":{"skipped_lines":0,"unread_files":["2026-W51.jsonl.zst"]},"sink":{"asked":false,"answered":false,"day_key_busy":false,"skipped":"the laptop has no sink"}}"#
        }
        _ = try applyLedgerList(noSink(Self.passedAfter(2, key: "k5")))
        _ = try applyLedgerList(noSink(Fixture.ownRun(key: "k5", runId: "r-k5", state: "started", duration: nil)))
        let r = try #require(store.runs.first { $0.id == "k5" })
        #expect(r.state == .ended)
        #expect(r.end?.reason == "Completed")
    }

    @Test func aLedgerEndingWithoutUsageKeepsTheUsageHeld() throws {
        func noSink(_ row: String) -> String {
            #"{"runs":[\#(row)],"ledger":{"skipped_lines":0,"unread_files":[]},"sink":{"asked":false,"answered":false,"day_key_busy":false,"skipped":"the laptop has no sink"}}"#
        }
        _ = try applyLedgerList(noSink(Self.ended(#"{"state":"exited","reason":"Completed","exit_code":0,"from":"client","usage":{"memory_peak_bytes":4096,"cpu_seconds":7.5}}"#)))
        _ = try applyLedgerList(noSink(Self.ended(#"{"state":"exited","reason":"Completed","exit_code":0,"from":"client","artifacts":{"files":1,"bytes":1}}"#)))
        let r = try #require(store.runs.first)
        #expect(r.end?.usage?.cpuSeconds == 7.5)
        #expect(r.end?.artifacts?.files == 1)
    }

    @Test func aLaptopWithNoSinkIsToldOfALongRunByItsLedger() throws {
        func noSink(_ row: String) -> String {
            #"{"runs":[\#(row)],"ledger":{"skipped_lines":0,"unread_files":[]},"sink":{"asked":false,"answered":false,"day_key_busy":false,"skipped":"the laptop has no sink"}}"#
        }
        _ = try applyLedgerList(noSink(Fixture.ownRun(key: "k1", runId: "r-k1", state: "started")))
        #expect(try applyLedgerList(noSink(Self.passedAfter(6))).map(Self.runID) == ["k1"])
    }

    @Test func theLedgersListKeepsAnEndingWithTheSinksFigures() throws {
        // The sink's ending could not be kept in the ledger, which has the
        // client's alone.
        _ = try applyList(Fixture.list(Fixture.endedRun))
        let before = store.runs
        _ = try applyLedgerList(Fixture.ledgerList(Fixture.ownRun(key: "k-ended", runId: "r-00000000000000e1", state: "ended",
                                                                  reason: "Error", exitCode: 3)))
        #expect(store.runs == before)
    }

    @Test func narrowingTakesEffectOnTheLedgersList() throws {
        store.runsSince = "7d"
        _ = try applyList(Fixture.list(
            Fixture.ownRun(key: "k-older", runId: "r-older", state: "ended", reason: "Completed"),
            Fixture.ownRun(key: "k-recent", runId: "r-recent", state: "ended", reason: "Completed"),
            Fixture.ownRun(key: "k-live", runId: "r-live", state: "running", live: true),
            Fixture.runningElsewhere))
        store.runsSince = "24h"
        _ = try applyLedgerList(Fixture.ledgerList(Fixture.ownRun(key: "k-recent", runId: "r-recent", state: "ended", reason: "Completed")))
        // The older run goes at once; what runs, here or elsewhere, stays
        // for the sink's list to say.
        #expect(Set(store.runs.map(\.id)) == ["k-recent", "k-live", "r-0000000000000001"])
        #expect(store.listedSince == "24h")
    }

    @Test func anotherRangesLedgerListSaysNothingOfTheLastRangesSink() throws {
        // The day's sink did not answer; the week's ledger list is not
        // the day's, so the day's word on the sink goes with it.
        store.runsSince = "24h"
        _ = try applyList(#"{"runs":[\#(Fixture.endedRun)],"ledger":{"skipped_lines":0,"unread_files":[]},"sink":{"name":"collector","asked":true,"answered":false,"day_key_busy":false,"error":"the sink did not answer within 30s"}}"#)
        #expect(store.runsSink?.shouldWarn == true)
        _ = try applyLedgerList(Fixture.ledgerList(Fixture.endedRun))
        #expect(store.runsSink?.shouldWarn == true, "the same range's ledger list keeps it")
        store.runsSince = "7d"
        _ = try applyLedgerList(Fixture.ledgerList(Fixture.endedRun))
        #expect(store.runsSink == nil)
    }

    @Test func aLedgerListOfALaptopWithNoSinkReplacesTheSinksWord() throws {
        // A sink retired: its last word, a timeout, goes with it.
        _ = try applyList(#"{"runs":[\#(Fixture.endedRun)],"ledger":{"skipped_lines":0,"unread_files":[]},"sink":{"name":"collector","asked":true,"answered":false,"day_key_busy":false,"error":"the sink did not answer within 30s"}}"#)
        _ = try applyLedgerList(Fixture.ledgerList(Fixture.endedRun))
        #expect(store.runsSink?.shouldWarn == true, "a ledger list that skipped the sink keeps its word")
        _ = try applyLedgerList(#"{"runs":[\#(Fixture.endedRun)],"ledger":{"skipped_lines":0,"unread_files":[]},"sink":{"asked":false,"answered":false,"day_key_busy":false,"skipped":"the laptop has no sink"}}"#)
        #expect(store.runsSink?.laptopHasNoSink == true)
        #expect(store.runsSink?.shouldWarn == false)
    }

    @Test func aListHasTheSinksRunsOnceTheSinkAnswersForItsRange() throws {
        _ = try applyLedgerList(Fixture.ledgerList(Fixture.endedRun))
        #expect(!store.listHasTheSinksRuns)
        _ = try applyList(Fixture.list(Fixture.endedRun))
        #expect(store.listHasTheSinksRuns)
        _ = try applyLedgerList(Fixture.ledgerList(Fixture.endedRun))
        #expect(store.listHasTheSinksRuns, "the same range's ledger list keeps what the sink gave")
        store.runsSince = "7d"
        _ = try applyLedgerList(Fixture.ledgerList(Fixture.endedRun))
        #expect(!store.listHasTheSinksRuns)
    }

    /// An ended run of this laptop's with the given end, as JSON.
    static func ended(_ end: String, duration: Double? = nil) -> String {
        let d = duration.map { #","duration_seconds":\#($0)"# } ?? ""
        return #"{"key":"k-art","run_id":"r-art","runner":"alpha","state":"ended","submitted":"2026-12-15T13:00:00.000000000Z","ended":"2026-12-15T13:10:00.000000000Z","end":\#(end)\#(d)}"#
    }

    @Test func aLaptopWithNoSinksLedgerListGivesAnEndingItsArtifacts() throws {
        // attach recorded the artifacts while serve was down; the ledger's
        // list after a restart has them.
        func noSink(_ row: String) -> String {
            #"{"runs":[\#(row)],"ledger":{"skipped_lines":0,"unread_files":[]},"sink":{"asked":false,"answered":false,"day_key_busy":false,"skipped":"the laptop has no sink"}}"#
        }
        _ = try applyLedgerList(noSink(Self.ended(#"{"state":"exited","reason":"Completed","exit_code":0,"from":"client"}"#)))
        #expect(store.runs.first?.end?.artifacts == nil)
        _ = try applyLedgerList(noSink(Self.ended(#"{"state":"exited","reason":"Completed","exit_code":0,"from":"client","artifacts":{"files":3,"bytes":2048}}"#)))
        #expect(store.runs.first?.end?.artifacts?.files == 3)
    }

    @Test func aLedgerListMissingTheSubmitKeepsWhatWasHeld() throws {
        // The earlier week's file, with the submit, could not be read; the
        // ending is in this week's.
        func noSink(_ row: String) -> String {
            #"{"runs":[\#(row)],"ledger":{"skipped_lines":0,"unread_files":["2026-W50.jsonl.zst"]},"sink":{"asked":false,"answered":false,"day_key_busy":false,"skipped":"the laptop has no sink"}}"#
        }
        let submit = #""submitted":"2026-12-15T13:00:00.000000000Z","started":"2026-12-15T13:00:01.000000000Z","submit":{"repo_path":"/src/example","repo_key":"0123abcd","snapshot":"s-1","image":"alpine:3","command":["just","check"],"limits":{"memory_bytes":1,"cpu_millis":1,"pids":1},"client_version":"v0.9.0"},"#
        let end = #""ended":"2026-12-15T13:10:00.000000000Z","end":{"state":"exited","reason":"Completed","exit_code":0,"from":"client""#
        _ = try applyLedgerList(noSink(#"{"key":"k-w","run_id":"r-w","runner":"alpha","state":"ended",\#(submit)\#(end)}}"#))
        let held = try #require(store.runs.first)
        #expect(held.submit != nil)
        _ = try applyLedgerList(noSink(#"{"key":"k-w","run_id":"r-w","runner":"alpha","state":"ended",\#(end),"artifacts":{"files":2,"bytes":5}}}"#))
        let r = try #require(store.runs.first)
        #expect(r.submit == held.submit)
        #expect(r.started == held.started)
        #expect(r.end?.artifacts?.files == 2)
    }

    @Test func aKeylessLedgerEndingKeepsTheSinksEnding() throws {
        // Only attach's keyless ending could be read.
        _ = try applyList(Fixture.list(Self.ended(
            #"{"reason":"Error","exit_code":2,"from":"sink","usage":{"memory_peak_bytes":4096,"cpu_seconds":12.5}}"#, duration: 600)))
        _ = try applyLedgerList(Fixture.ledgerList(
            #"{"run_id":"r-art","runner":"alpha","state":"ended","ended":"2026-12-15T13:10:00.000000000Z","end":{"state":"exited","reason":"Error","exit_code":3,"from":"client","artifacts":{"files":1,"bytes":10}}}"#))
        let r = try #require(store.runs.first { $0.id == "k-art" })
        #expect(store.runs.count == 1)
        #expect(r.end?.from == "sink")
        #expect(r.end?.usage?.cpuSeconds == 12.5)
        #expect(r.end?.artifacts?.files == 1)
    }

    @Test func aLedgerListOfASinkAddedTakesBackTheNoSinkWord() throws {
        _ = try applyLedgerList(#"{"runs":[],"ledger":{"skipped_lines":0,"unread_files":[]},"sink":{"asked":false,"answered":false,"day_key_busy":false,"skipped":"the laptop has no sink"}}"#)
        #expect(store.listHasTheSinksRuns)
        _ = try applyLedgerList(Fixture.ledgerList())
        #expect(!store.listHasTheSinksRuns)
        #expect(store.runsSink == nil)
    }

    @Test func aLedgerListGivesArtifactsAndKeepsTheSinksFigures() throws {
        _ = try applyList(Fixture.list(Self.ended(
            #"{"reason":"Error","exit_code":2,"from":"sink","usage":{"memory_peak_bytes":4096,"cpu_seconds":12.5}}"#, duration: 600)))
        _ = try applyLedgerList(Fixture.ledgerList(Self.ended(
            #"{"state":"exited","reason":"Error","exit_code":3,"from":"client","artifacts":{"files":1,"bytes":10}}"#)))
        let r = try #require(store.runs.first)
        #expect(r.end?.artifacts?.files == 1, "the ledger's artifacts are taken")
        #expect(r.end?.from == "sink", "the sink's ending stands")
        #expect(r.end?.exitCode == 2)
        #expect(r.end?.usage?.cpuSeconds == 12.5)
        #expect(r.durationSeconds == 600)
    }

    @Test func aListAskedBeforeANewerOneIsDropped() throws {
        let sinkAsk = store.beginRunList()
        store.runsSince = "24h"
        let ledgerAsk = store.beginRunList(sink: false)
        let recent = Fixture.ownRun(key: "k-recent", runId: "r-recent", state: "ended", reason: "Completed")
        store.applyRunList(try Fixture.decode(RunList.self, Fixture.ledgerList(recent)), asked: ledgerAsk)
        // The sink's list of the range before comes late.
        let late = store.applyRunList(try Fixture.decode(RunList.self, Fixture.list(
            recent, Fixture.ownRun(key: "k-older", runId: "r-older", state: "ended", reason: "Error", exitCode: 1))), asked: sinkAsk)
        #expect(!store.awaits(sinkAsk))
        #expect(late.isEmpty)
        #expect(store.runs.map(\.id) == ["k-recent"])
        #expect(store.listedSince == "24h")
        #expect(store.runsSink == nil)
    }

    @Test func abandoningAnOvertakenListKeepsTheNewOnesEvents() throws {
        let first = store.beginRunList(sink: false)
        let second = store.beginRunList()
        store.abandonRunList(first)
        // The stream says it runs while the list, which says not yet, is
        // asked for: done again over the list.
        try apply(Fixture.runEvent(Fixture.ownRun(key: "k1", runId: "r-1", state: "running", live: true)))
        store.applyRunList(try Fixture.decode(RunList.self, Fixture.list(Fixture.ownRun(key: "k1", runId: "r-1", state: "started"))),
                           asked: second)
        #expect(store.runs.map(\.state) == [.running])
    }

    @Test func aNarrowerRangeDropsTheRunsItsListLacks() throws {
        let older = Fixture.ownRun(key: "k-older", runId: "r-older", state: "ended", reason: "Completed")
        let recent = Fixture.ownRun(key: "k-recent", runId: "r-recent", state: "ended", reason: "Completed")
        let running = Fixture.ownRun(key: "k-running", runId: "r-running", state: "running")
        let unknown = Fixture.ownRun(key: "k-unknown", runId: "r-unknown", state: "unknown")
        store.runsSince = "7d"
        _ = try applyList(Fixture.list(older, recent, running, unknown, Fixture.runningElsewhere))
        #expect(Set(store.runs.map(\.id)) == ["k-older", "k-recent", "k-running", "k-unknown", "r-0000000000000001"])

        // The day's list lacks the older run, and the running ones, as a
        // list the sink did not answer would.
        store.runsSince = "24h"
        store.beginRunList()
        // A run the stream brings while the list is asked for stays,
        // whatever its age.
        try apply(Fixture.runEvent(Fixture.ownRun(key: "k-streamed", runId: "r-streamed", state: "ended", reason: "Completed")))
        store.applyRunList(try Fixture.decode(RunList.self, Fixture.list(recent).replacingOccurrences(
            of: #""answered":true"#, with: #""answered":false"#)))
        // What runs now stays: running here, or elsewhere.
        #expect(Set(store.runs.map(\.id)) == ["k-recent", "k-running", "k-unknown", "r-0000000000000001", "k-streamed"])
    }

    @Test func aWiderRangeAddsTheRunsItsListHas() throws {
        let recent = Fixture.ownRun(key: "k-recent", runId: "r-recent", state: "ended", reason: "Completed")
        _ = try applyList(Fixture.list(recent))
        store.runsSince = "all"
        _ = try applyList(Fixture.list(recent, Fixture.ownRun(key: "k-older", runId: "r-older", state: "ended", reason: "Completed")))
        #expect(Set(store.runs.map(\.id)) == ["k-recent", "k-older"])
    }

    @Test func aListOfTheSameRangeKeepsOwnRunsPastItsWindow() throws {
        // A list asked before the range changed comes in after: it is of
        // the range it was asked for, which is the range the store holds.
        store.runsSince = "7d"
        _ = try applyList(Fixture.list(Fixture.ownRun(key: "k-older", runId: "r-older", state: "ended", reason: "Completed")))
        store.beginRunList()
        store.runsSince = "24h"
        store.applyRunList(try Fixture.decode(RunList.self, Fixture.list()))
        #expect(store.runs.map(\.id) == ["k-older"])
        // The next list, of the new range, drops it.
        _ = try applyList(Fixture.list())
        #expect(store.runs.isEmpty)
    }

    @Test func aListWhoseLedgerWasNotReadWholeDropsNothing() throws {
        let older = Fixture.ownRun(key: "k-older", runId: "r-older", state: "ended", reason: "Completed")
        let recent = Fixture.ownRun(key: "k-recent", runId: "r-recent", state: "ended", reason: "Completed")
        store.runsSince = "7d"
        _ = try applyList(Fixture.list(older, recent))
        store.runsSince = "24h"
        // This week's file could not be read: the list lacks a run it has.
        _ = try applyList(Fixture.list().replacingOccurrences(
            of: #""unread_files":[]"#, with: #""unread_files":["2026-W51.jsonl"]"#))
        #expect(Set(store.runs.map(\.id)) == ["k-older", "k-recent"])
        #expect(store.listedSince == "24h")
        // The next whole list of the day cuts to it.
        _ = try applyList(Fixture.list(recent))
        #expect(store.runs.map(\.id) == ["k-recent"])
    }

    @Test func aListWithSkippedLinesDropsNothing() throws {
        let older = Fixture.ownRun(key: "k-older", runId: "r-older", state: "ended", reason: "Completed")
        let recent = Fixture.ownRun(key: "k-recent", runId: "r-recent", state: "ended", reason: "Completed")
        store.runsSince = "7d"
        _ = try applyList(Fixture.list(older, recent))
        store.runsSince = "24h"
        // The line with the recent run's ending could not be read.
        _ = try applyList(Fixture.list().replacingOccurrences(of: #""skipped_lines":0"#, with: #""skipped_lines":1"#))
        #expect(Set(store.runs.map(\.id)) == ["k-older", "k-recent"])
    }

    @Test func anEndingLeftForTheSinkIsToldWhenTheSinkGivesItKeyless() throws {
        // The sink's list could not read the week the run started in, and
        // gives its ending under its run ID alone.
        _ = try applyList(Fixture.list(Fixture.ownRun(key: "k6", runId: "r-k6", state: "running", live: true)))
        #expect(try applyLedgerList(Fixture.ledgerList(Self.passedAfter(9, key: "k6"))).isEmpty)
        let keyless = #"{"run_id":"r-k6","runner":"alpha","state":"ended","started":"2026-12-15T13:00:00.000000000Z","ended":"2026-12-15T13:09:00.000000000Z","duration_seconds":480,"end":{"reason":"Completed","exit_code":0,"from":"sink"}}"#
        #expect(try applyList(Fixture.list(keyless)).map(Self.runID) == ["k6"])
    }

    @Test func aWholeListCutsRunsAPartialListOfAnotherRangeAdded() throws {
        let recent = Fixture.ownRun(key: "k-recent", runId: "r-recent", state: "ended", reason: "Completed")
        let older = Fixture.ownRun(key: "k-older", runId: "r-older", state: "ended", reason: "Completed")
        store.runsSince = "24h"
        _ = try applyList(Fixture.list(recent))
        // All, with a week that could not be read, adds an older run.
        store.runsSince = "all"
        _ = try applyList(Fixture.list(recent, older).replacingOccurrences(
            of: #""unread_files":[]"#, with: #""unread_files":["2026-W40.jsonl"]"#))
        #expect(Set(store.runs.map(\.id)) == ["k-recent", "k-older"])
        // Back to the day, read whole: the older run goes.
        store.runsSince = "24h"
        _ = try applyList(Fixture.list(recent))
        #expect(store.runs.map(\.id) == ["k-recent"])
    }

    @Test func theFirstListDropsNothingTheStreamBrought() throws {
        store.runsSince = "24h"
        try apply(Fixture.runEvent(Fixture.ownRun(key: "k-streamed", runId: "r-streamed", state: "ended", reason: "Completed")))
        _ = try applyList(Fixture.list())
        #expect(store.runs.map(\.id) == ["k-streamed"])
    }

    @Test func eventsThatArriveWhileTheListIsAskedForWin() throws {
        store.beginRunList()
        // The run ends while GET /v1/runs is on its way; the list, asked
        // for earlier, still has it as started.
        let notices = try apply(Fixture.runEvent(Fixture.ownRun(key: "k-noreply", runId: "r-5", state: "ended", reason: "Error", exitCode: 1)))
        #expect(notices.count == 1)
        store.applyRunList(try Fixture.decode(RunList.self, Fixture.runList))
        let r = try #require(store.runs.first { $0.id == "k-noreply" })
        #expect(r.state == .ended)
        #expect(r.runId == "r-5")
    }

    @Test func aRunListIsNeverToldOfButALaterEventIs() throws {
        // The stream sends no history, so an ending event after the list is
        // news, though the list, asked for at the same time, had it.
        store.beginRunList()
        store.applyRunList(try Fixture.decode(RunList.self, Fixture.runList)) // k-ended failed
        let again = try run(Fixture.endedRun)
        #expect(store.apply(.run(time: again.ended!, run: again)).count == 1)
        #expect(store.apply(.run(time: again.ended!, run: again)).isEmpty)
    }

    @Test func aRunThatEndedAfterTheSnapshotIsStillToldOfFromItsEvent() throws {
        // The snapshot opens the connection at 14:07:00.25; the run ends at
        // 14:08 while the list is asked for, and the list, answered first,
        // already has the ending. Its event, after, is still told of.
        try apply(Fixture.snapshot())
        store.beginRunList()
        var ended = Fixture.ownRun(key: "k-late", runId: "r-7", state: "ended", reason: "Error", exitCode: 1)
        ended = ended.replacingOccurrences(of: "2026-12-15T13:10:00.000000000Z", with: "2026-12-15T14:08:00.000000000Z")
        let list = #"{"runs":[\#(ended)],"ledger":{"skipped_lines":0,"unread_files":[]},"sink":{"asked":false,"answered":false,"day_key_busy":false,"skipped":"not asked (--no-sink)"}}"#
        store.applyRunList(try Fixture.decode(RunList.self, list))
        #expect(try apply(Fixture.runEvent(ended)).count == 1)
    }

    @Test func takesHealthFromAGetWhenTheStreamHasNoSinkToSnapshot() throws {
        // With no sink the stream says disconnected and sends no snapshot.
        try apply(Fixture.disconnected)
        let h = try Fixture.decode(Health.self, Fixture.health(verdict: "attention", problems: ["no sink"]))
        store.applyHealth(h, asked: store.beginHealth())
        #expect(store.health == h)
        #expect(store.isStale)
    }

    @Test func takesHealthFromAGetOnlyWhileTheStreamGivesNone() throws {
        let wrong = try Fixture.decode(Health.self, Fixture.health(verdict: "wrong", problems: ["expired"]))
        // Before the first snapshot. The first verdict seen is not told of.
        #expect(store.applyHealth(wrong, asked: store.beginHealth()).isEmpty)
        #expect(store.verdict == .wrong)
        #expect(store.freshness == .waiting)
        // While the stream is open, a GET asked before a newer snapshot may
        // answer after it, so its answer is ignored.
        try apply(Fixture.snapshot(Fixture.health(verdict: "ok", problems: [])))
        #expect(store.applyHealth(wrong, asked: store.beginHealth()).isEmpty)
        #expect(store.verdict == .ok)
        try apply(Fixture.disconnected)
        #expect(store.applyHealth(wrong, asked: store.beginHealth()).isEmpty)
        #expect(store.verdict == .ok)
        // With serve lost, the answer of a new serve is the newest there is.
        store.serveLost("gone")
        #expect(store.applyHealth(wrong, asked: store.beginHealth()) == [.verdictChanged(.wrong, problems: wrongs("expired"))])
        #expect(store.verdict == .wrong)
    }

    static let noSinkList = #"""
    {"runs":[\#(Fixture.ownRun(key: "k1", runId: "r-1", state: "started"))],"ledger":{"skipped_lines":0,"unread_files":[]},
     "sink":{"name":"collector","asked":true,"answered":false,"day_key_busy":false,"error":"the sink did not answer within 10s"}}
    """#

    @Test func aListWithoutTheSinkKeepsWhatTheStreamSaysIsRunning() throws {
        try apply(Fixture.snapshot())
        try apply(Fixture.runEvent(Fixture.runningElsewhere))
        try apply(Fixture.runEvent(Fixture.ownRun(key: "k1", runId: "r-1", state: "running", live: true)))
        store.beginRunList()
        store.applyRunList(try Fixture.decode(RunList.self, Self.noSinkList))
        #expect(store.runs.first { $0.id == "k1" }?.state == .running)
        #expect(store.runs.contains { $0.id == "r-0000000000000001" })
        #expect(store.runsSink?.error == "the sink did not answer within 10s")
    }

    @Test func aListWithoutTheSinkStillTakesAnEnding() throws {
        try apply(Fixture.runEvent(Fixture.ownRun(key: "k1", runId: "r-1", state: "running", live: true)))
        let ended = Fixture.ownRun(key: "k1", runId: "r-1", state: "ended", reason: "Completed")
        let list = Self.noSinkList.replacingOccurrences(of: Fixture.ownRun(key: "k1", runId: "r-1", state: "started"), with: ended)
        store.beginRunList()
        store.applyRunList(try Fixture.decode(RunList.self, list))
        #expect(store.runs.first { $0.id == "k1" }?.state == .ended)
    }

    @Test func aSnapshotWhileTheListIsAskedForStillDropsRunsFromElsewhere() throws {
        try apply(Fixture.runEvent(#"{"run_id":"r-2","runner":"bravo","state":"running","elsewhere":true,"live":{"seen":"2026-12-15T14:00:00Z","age_seconds":1,"memory_bytes":1,"cpu_seconds":1}}"#))
        store.beginRunList()
        // bravo lists no run in this snapshot, so r-2 goes; the list, asked
        // for before, still has it.
        try apply(Fixture.snapshot())
        let list = #"{"runs":[{"run_id":"r-2","runner":"bravo","state":"running","elsewhere":true,"live":{"seen":"2026-12-15T14:00:00Z","age_seconds":1,"memory_bytes":1,"cpu_seconds":1}}],"ledger":{"skipped_lines":0,"unread_files":[]},"sink":{"asked":true,"answered":true,"day_key_busy":false}}"#
        store.applyRunList(try Fixture.decode(RunList.self, list))
        #expect(!store.runs.contains { $0.id == "r-2" })
    }

    @Test func aRunEventAfterTheSnapshotAddsTheRunBack() throws {
        store.beginRunList()
        try apply(Fixture.snapshot())
        try apply(Fixture.runEvent(#"{"run_id":"r-2","runner":"bravo","state":"running","elsewhere":true,"live":{"seen":"2026-12-15T14:08:00Z","age_seconds":1,"memory_bytes":1,"cpu_seconds":1}}"#))
        store.applyRunList(try Fixture.decode(RunList.self, Fixture.runList))
        #expect(store.runs.contains { $0.id == "r-2" })
    }

    @Test func aRunSeenRunningIsToldOfOnceWhenTheListEndsItFirst() throws {
        // The runner's clock is behind: the ending's time is before the
        // snapshot, but the stream saw the run running.
        try apply(Fixture.runEvent(Fixture.ownRun(key: "k1", runId: "r-1", state: "running", live: true)))
        try apply(Fixture.snapshot())
        store.beginRunList()
        let ended = Fixture.ownRun(key: "k1", runId: "r-1", state: "ended", reason: "Error", exitCode: 1)
        let list = #"{"runs":[\#(ended)],"ledger":{"skipped_lines":0,"unread_files":[]},"sink":{"asked":true,"answered":true,"day_key_busy":false}}"#
        // The list tells of it, since the store held it running; the event
        // that follows tells nothing more.
        #expect(store.applyRunList(try Fixture.decode(RunList.self, list)).count == 1)
        #expect(try apply(Fixture.runEvent(ended)).isEmpty)
    }

    @Test func aRunnerEventBringsItsRunsFiguresUpToDate() throws {
        try apply(Fixture.snapshot())
        try apply(Fixture.runEvent(Fixture.runningElsewhere)) // seen 14:06:59.85, 1 MiB
        var r = Fixture.runner("alpha", state: "up", activeRunIds: ["r-0000000000000001"])
        r = r.replacingOccurrences(of: "2026-12-15T14:06:59.850000000Z", with: "2026-12-15T14:07:29.850000000Z")
            .replacingOccurrences(of: #""memory_bytes":1048576"#, with: #""memory_bytes":2097152"#)
        try apply(Fixture.runnerEvent(r))
        let live = try #require(store.runs.first?.live)
        #expect(live.seen.text == "2026-12-15T14:07:29.850000000Z")
        #expect(live.memoryBytes == 2_097_152)
    }

    @Test func ignoresAGetAskedBeforeASnapshotThatCameSince() throws {
        // Asked, then a snapshot, then serve lost, then the answer.
        let asked = store.beginHealth()
        try apply(Fixture.snapshot(Fixture.health(verdict: "ok", problems: [])))
        store.serveLost("gone")
        let old = try Fixture.decode(Health.self, Fixture.health(verdict: "wrong", problems: ["expired"]))
        #expect(store.applyHealth(old, asked: asked).isEmpty)
        #expect(store.verdict == .ok)
    }

    @Test func healthWhoseSinkDidNotAnswerDropsNoRun() throws {
        try apply(Fixture.runEvent(Fixture.runningElsewhere))
        let h = Fixture.health(runners: [Fixture.runner("alpha", state: nil)])
            .replacingOccurrences(of: #""answered":true"#, with: #""answered":false"#)
        store.applyHealth(try Fixture.decode(Health.self, h), asked: store.beginHealth())
        #expect(store.runs.map(\.id) == ["r-0000000000000001"])
    }

    @Test func readingsThatArriveWhileTheListIsAskedForWin() throws {
        try apply(Fixture.snapshot())
        store.beginRunList()
        var r = Fixture.runner("alpha", state: "up", activeRunIds: ["r-0000000000000001"])
        r = r.replacingOccurrences(of: "2026-12-15T14:06:59.850000000Z", with: "2026-12-15T14:09:00.000000000Z")
        try apply(Fixture.runnerEvent(r))
        let answered = Fixture.runList.replacingOccurrences(of: #""answered":false,"day_key_busy":true"#,
                                                            with: #""answered":true,"day_key_busy":false"#)
        store.applyRunList(try Fixture.decode(RunList.self, answered))
        #expect(store.runs.first { $0.id == "r-0000000000000001" }?.live?.seen.text == "2026-12-15T14:09:00.000000000Z")
    }

    @Test func aListWithoutTheSinkKeepsARunningRunHeldByItsRunIdAlone() throws {
        // Seen running through a heartbeat before the ledger had its key.
        try apply(Fixture.runEvent(#"{"run_id":"r-1","runner":"alpha","state":"running","elsewhere":true,"live":{"seen":"2026-12-15T14:06:59.850000000Z","age_seconds":0.4,"memory_bytes":1,"cpu_seconds":1}}"#))
        store.beginRunList()
        store.applyRunList(try Fixture.decode(RunList.self, Self.noSinkList))
        #expect(store.runs.map(\.id) == ["k1"])
        #expect(store.runs[0].state == .running)
        #expect(store.runs[0].live?.memoryBytes == 1)
        #expect(store.runs[0].submitted != nil)
    }

    static func live(_ seen: String, memory: Int = 1) -> String {
        #"{"seen":"\#(seen)","age_seconds":1,"memory_bytes":\#(memory),"cpu_seconds":1}"#
    }

    @Test func aListWithoutTheSinkPicksTheHeldRowThatIsRunning() throws {
        // The ledger's no_reply row under the key, and the heartbeat's
        // running row under the run ID, before the ledger caught up.
        try apply(Fixture.runEvent(#"{"key":"k1","runner":"alpha","state":"no_reply","submitted":"2026-12-15T13:00:00Z"}"#))
        try apply(Fixture.runEvent(#"{"run_id":"r-1","runner":"alpha","state":"running","elsewhere":true,"live":\#(Self.live("2026-12-15T14:00:00Z", memory: 7))}"#))
        store.beginRunList()
        store.applyRunList(try Fixture.decode(RunList.self, Self.noSinkList))
        #expect(store.runs.map(\.id) == ["k1"])
        #expect(store.runs[0].state == .running)
        #expect(store.runs[0].live?.memoryBytes == 7)
    }

    @Test func aListWithoutTheSinkKeepsTheNewerReadingAndTheDuration() throws {
        var held = Fixture.ownRun(key: "k1", runId: "r-1", state: "running", duration: 60)
        held.removeLast()
        try apply(Fixture.runEvent(held + #","live":\#(Self.live("2026-12-15T14:00:00Z", memory: 1))}"#))
        // A partial list: endings failed, active answered with a newer reading.
        var row = Fixture.ownRun(key: "k1", runId: "r-1", state: "unknown")
        row.removeLast()
        row += #","live":\#(Self.live("2026-12-15T14:05:00Z", memory: 9))}"#
        let list = Self.noSinkList.replacingOccurrences(of: Fixture.ownRun(key: "k1", runId: "r-1", state: "started"), with: row)
        store.beginRunList()
        store.applyRunList(try Fixture.decode(RunList.self, list))
        #expect(store.runs[0].state == .unknown)
        #expect(store.runs[0].live?.memoryBytes == 9)
        #expect(store.runs[0].durationSeconds == 60)

        // A ledger-only row keeps the held state, readings and duration.
        store.beginRunList()
        store.applyRunList(try Fixture.decode(RunList.self, Self.noSinkList))
        #expect(store.runs[0].state == .unknown)
        #expect(store.runs[0].live?.memoryBytes == 9)
        #expect(store.runs[0].durationSeconds == 60)
    }

    @Test func aRunIdOnlyEventUpdatesTheRowHeldUnderTheKey() throws {
        store.beginRunList()
        try apply(Fixture.runEvent(#"{"run_id":"r-1","runner":"alpha","state":"running","elsewhere":true,"live":\#(Self.live("2026-12-15T14:00:00Z", memory: 5))}"#))
        let list = #"{"runs":[\#(Fixture.ownRun(key: "k1", runId: "r-1", state: "started"))],"ledger":{"skipped_lines":0,"unread_files":[]},"sink":{"asked":true,"answered":true,"day_key_busy":false}}"#
        store.applyRunList(try Fixture.decode(RunList.self, list))
        #expect(store.runs.map(\.id) == ["k1"])
        #expect(store.runs[0].state == .running)
        #expect(store.runs[0].live?.memoryBytes == 5)
        #expect(store.runs[0].submitted != nil)
        #expect(!store.runs[0].elsewhere)
    }

    @Test func aRunIdOnlyEventKeepsAKnownEndingAndANewerReading() throws {
        let key = #"{"runs":[%@],"ledger":{"skipped_lines":0,"unread_files":[]},"sink":{"asked":true,"answered":true,"day_key_busy":false}}"#
        // The list knows the ending; a heartbeat's event, older, comes after.
        store.beginRunList()
        let ended = Fixture.ownRun(key: "k1", runId: "r-1", state: "ended", reason: "Completed")
        store.applyRunList(try Fixture.decode(RunList.self, key.replacingOccurrences(of: "%@", with: ended)))
        try apply(Fixture.runEvent(#"{"run_id":"r-1","state":"running","elsewhere":true,"live":\#(Self.live("2026-12-15T13:05:00Z"))}"#))
        #expect(store.runs.map(\.state) == [.ended])

        // The list has a newer reading than a heartbeat event replayed over it.
        var running = Fixture.ownRun(key: "k2", runId: "r-2", state: "running")
        running.removeLast()
        running += #","live":\#(Self.live("2026-12-15T14:10:00Z", memory: 9))}"#
        store.beginRunList()
        try apply(Fixture.runEvent(#"{"run_id":"r-2","state":"running","elsewhere":true,"live":\#(Self.live("2026-12-15T14:00:00Z", memory: 1))}"#))
        store.applyRunList(try Fixture.decode(RunList.self, key.replacingOccurrences(of: "%@", with: running)))
        #expect(store.runs.first { $0.id == "k2" }?.live?.memoryBytes == 9)
        #expect(store.runs.count == 2)
    }

    @Test func aRunIdOnlyRemovalSettlesTheKeyedRow() throws {
        var running = Fixture.ownRun(key: "k1", runId: "r-1", state: "running")
        running.removeLast()
        try apply(Fixture.runEvent(running + #","live":\#(Self.live("2026-12-15T14:00:00Z"))}"#))
        // The heartbeat no longer lists it: rule 6's keyless ended event.
        try apply(Fixture.runEvent(#"{"run_id":"r-1","state":"ended"}"#))
        #expect(store.runs.map(\.id) == ["k1"])
        #expect(store.runs[0].state == .started)
        #expect(store.runs[0].live == nil)
    }

    @Test func readingsNeverGoBackInTime() throws {
        try apply(Fixture.snapshot())
        var held = Fixture.ownRun(key: "k1", runId: "r-0000000000000001", state: "running")
        held.removeLast()
        try apply(Fixture.runEvent(held + #","live":\#(Self.live("2026-12-15T14:10:00Z", memory: 9))}"#))
        // alpha's heartbeat in this runner event is from 14:06:59.85.
        try apply(Fixture.runnerEvent(Fixture.runner("alpha", state: "up", activeRunIds: ["r-0000000000000001"])))
        #expect(store.runs[0].live?.memoryBytes == 9)
    }

    // MARK: notices

    @Test func tellsOfAFailedRunOnce() throws {
        let line = Fixture.runEvent(Fixture.ownRun(key: "k1", state: "ended", reason: "Error", exitCode: 1))
        let first = try apply(line)
        #expect(first.count == 1)
        if case .runFailed(let r) = first.first { #expect(r.id == "k1") } else { Issue.record("not runFailed") }
        #expect(try apply(line).isEmpty)
    }

    @Test func tellsOfAVerdictChangeFromASnapshot() throws {
        try apply(Fixture.snapshot(Fixture.health(verdict: "ok", problems: [])))
        let n = try apply(Fixture.snapshot(Fixture.health(verdict: "wrong", problems: ["charlie is lost"])))
        #expect(n == [.verdictChanged(.wrong, problems: wrongs("charlie is lost"))])
        #expect(store.verdict == .wrong)
        #expect(store.problems.map(\.text) == ["charlie is lost"])
    }

    // MARK: runs past their usual time

    /// Started 13:00:10; past its usual time after 13:07:10.
    static let long = Fixture.ownRun(key: "k1", runId: "r-1", state: "running", usual: 120,
                                     overdueAt: "2026-12-15T13:07:10.000000000Z")

    static func at(_ hhmmss: String) -> Date { try! APITime(parsing: "2026-12-15T\(hhmmss)Z").date }

    /// A snapshot whose sink lists these runs as running on alpha.
    static func snapshot(running: [String]) -> String {
        Fixture.snapshot(Fixture.health(verdict: "ok", problems: [],
                                        runners: [Fixture.runner("alpha", state: "up", activeRunIds: running)]))
    }

    static let sinkLost = Fixture.event("disconnected", #""error":"no route to host","sink":{"asked":true,"answered":false,"day_key_busy":false,"error":"no route to host"}"#)

    /// alpha's heartbeat, listing these runs, sent at hhmmss by alpha's
    /// clock, reaches the store at hhmmss.
    func hear(at hhmmss: String, running: [String] = ["r-1"]) throws {
        clock.advance(to: Self.at(hhmmss))
        try apply(Fixture.runnerEvent(Fixture.runner("alpha", state: "up", activeRunIds: running,
                                                     heartbeat: "2026-12-15T\(hhmmss).000000000Z")))
    }

    /// Holds the long run, live and heard running, first seen at 13:05.
    func holdLongRun() throws {
        try apply(Self.snapshot(running: ["r-1"]))
        try apply(Fixture.runEvent(Self.long))
        try hear(at: "13:05:00")
        #expect(store.overdueNotices(at: Self.at("13:05:00")).isEmpty)
    }

    @Test func tellsOnceOfAHeldRunPastItsUsualTime() throws {
        try holdLongRun()
        #expect(store.nextOverdue(after: Self.at("13:05:00")).map { $0 > Self.at("13:07:10") } == true)
        try hear(at: "13:07:00")
        let n = store.overdueNotices(at: Self.at("13:07:11"))
        #expect(n.map(Self.runID) == ["k1"])
        if case .runOverdue(let r) = n.first { #expect(r.runner == "alpha" && r.usualSeconds == 120) }
        try hear(at: "13:07:30")
        #expect(store.overdueNotices(at: Self.at("13:08:00")).isEmpty)
        #expect(store.nextOverdue(after: Self.at("13:08:00")) == nil)
        // A re-send for a moved usual time does not tell again.
        try apply(Fixture.runEvent(Self.long.replacingOccurrences(of: "13:07:10", with: "13:09:00")))
        try hear(at: "13:09:30")
        #expect(store.overdueNotices(at: Self.at("13:10:00")).isEmpty)
    }

    /// Word that a run runs is fresh for Notifier.heardRunningFor, by the
    /// store's clock: as after the laptop sleeps, a timer that fires
    /// hours late finds only old word and tells of nothing.
    @Test func wordThatARunRunsGoesStale() throws {
        try holdLongRun()
        try hear(at: "13:07:00")
        clock.advance(to: Self.at("13:08:00"))
        #expect(store.overdueNotices(at: Self.at("13:08:00")).map(Self.runID) == ["k1"], "60 seconds is fresh")
        try apply(Fixture.runEvent(Fixture.ownRun(key: "k2", runId: "r-2", state: "running", usual: 120,
                                                  overdueAt: "2026-12-15T13:09:00.000000000Z")))
        try hear(at: "13:08:10", running: ["r-1", "r-2"])
        #expect(store.overdueNotices(at: Self.at("13:08:10")).isEmpty)
        #expect(store.overdueNotices(at: Self.at("13:09:11")).isEmpty, "61 seconds is stale")
        try hear(at: "13:09:12", running: ["r-1", "r-2"])
        #expect(store.overdueNotices(at: Self.at("13:09:12")).map(Self.runID) == ["k2"])
    }

    @Test(arguments: [true, false])
    func afterHoursWithNothingHeardTellsOnlyOfARunHeardStillRunning(_ stillRuns: Bool) throws {
        try holdLongRun()
        try hear(at: "13:06:00")
        // The laptop slept; its clock jumped hours past overdue_at.
        clock.advance(to: Self.at("19:00:00"))
        #expect(store.overdueNotices(at: Self.at("19:00:00")).isEmpty)
        if stillRuns {
            try hear(at: "19:00:05")
            #expect(store.overdueNotices(at: Self.at("19:00:05")).map(Self.runID) == ["k1"])
        } else {
            try apply(Fixture.runEvent(Fixture.ownRun(key: "k1", runId: "r-1", state: "ended", reason: "Completed", usual: 120)))
            try hear(at: "19:00:05", running: [])
            #expect(store.overdueNotices(at: Self.at("19:00:05")).isEmpty)
        }
    }

    /// Only an up runner's heartbeat says a run still runs: a snapshot,
    /// a run event or a list may be old, as serve and watch send them.
    @Test func onlyAHeartbeatSaysARunStillRuns() throws {
        try apply(Self.snapshot(running: ["r-1"]))
        try apply(Fixture.runEvent(Self.long))
        _ = store.overdueNotices(at: Self.at("13:05:00"))
        clock.advance(to: Self.at("13:07:11"))
        try apply(Self.snapshot(running: ["r-1"]))
        try apply(Fixture.runEvent(Self.long))
        _ = try applyList(Fixture.list(Self.long))
        #expect(store.overdueNotices(at: Self.at("13:07:11")).isEmpty)
        try apply(Fixture.runnerEvent(Fixture.runner("alpha", state: "quiet", activeRunIds: ["r-1"],
                                                     heartbeat: "2026-12-15T13:07:11.000000000Z")))
        #expect(store.overdueNotices(at: Self.at("13:07:11")).isEmpty, "a quiet runner says nothing runs")
        try hear(at: "13:07:12")
        #expect(store.overdueNotices(at: Self.at("13:07:12")).map(Self.runID) == ["k1"])
    }

    /// watch sends a runner event when a run ends, with the heartbeat it
    /// already had: the other runs it lists are not heard again.
    @Test func aRunnerEventWithTheHeartbeatHeldSaysNothingNew() throws {
        try holdLongRun()
        clock.advance(to: Self.at("13:07:11"))
        try apply(Fixture.runnerEvent(Fixture.runner("alpha", state: "up", activeRunIds: ["r-1"],
                                                     heartbeat: "2026-12-15T13:05:00.000000000Z")))
        #expect(store.overdueNotices(at: Self.at("13:07:11")).isEmpty)
        // After a reconnect, another run's ending takes it out of the
        // snapshot's heartbeat: the runner changes, its heartbeat does not.
        try lose("sink")
        try apply(Fixture.connected)
        try apply(Self.snapshot(running: ["r-1", "r-2"]))
        try apply(Fixture.runnerEvent(Fixture.runner("alpha", state: "up", activeRunIds: ["r-1"])))
        #expect(store.health?.runners.first?.activeRuns.map(\.runId) == ["r-1"])
        #expect(store.overdueNotices(at: Self.at("13:07:11")).isEmpty)
        try hear(at: "13:07:12")
        #expect(store.overdueNotices(at: Self.at("13:07:12")).map(Self.runID) == ["k1"])
    }

    @Test func tellsOfNoRunAlreadyPastItsUsualTimeWhenTheListBringsIt() throws {
        try apply(Self.snapshot(running: ["r-1"]))
        #expect(try applyList(Fixture.list(Self.long)).isEmpty)
        try hear(at: "13:20:00")
        #expect(store.overdueNotices(at: Self.at("13:20:00")).isEmpty)
        try hear(at: "13:30:00")
        #expect(store.overdueNotices(at: Self.at("13:30:00")).isEmpty)
        #expect(store.nextOverdue(after: Self.at("13:30:00")) == nil)
    }

    /// The first sight that carries an overdue_at is the first sight: a
    /// run whose usual time arrives when it is already past it is settled.
    @Test func tellsOfNoRunAlreadyPastTheUsualTimeItGainsMidRun() throws {
        try apply(Self.snapshot(running: ["r-1"]))
        try apply(Fixture.runEvent(Fixture.ownRun(key: "k1", runId: "r-1", state: "running")))
        try hear(at: "13:05:00")
        #expect(store.overdueNotices(at: Self.at("13:05:00")).isEmpty)
        try apply(Fixture.runEvent(Self.long))
        try hear(at: "13:20:00")
        #expect(store.overdueNotices(at: Self.at("13:20:00")).isEmpty)
        try hear(at: "13:21:00")
        #expect(store.overdueNotices(at: Self.at("13:21:00")).isEmpty)
    }

    @Test func tellsOfNoRunThatEndedOrIsOnlyStarted() throws {
        try holdLongRun()
        try apply(Fixture.runEvent(Fixture.ownRun(key: "k1", runId: "r-1", state: "ended", reason: "Completed", usual: 120)))
        try hear(at: "13:07:30")
        #expect(store.overdueNotices(at: Self.at("13:08:00")).isEmpty)
        try apply(Fixture.runEvent(Fixture.ownRun(key: "k2", runId: "r-2", state: "started", usual: 120,
                                                  overdueAt: "2026-12-15T13:07:10.000000000Z")))
        #expect(store.overdueNotices(at: Self.at("13:06:00")).isEmpty)
        try hear(at: "13:07:40", running: ["r-2"])
        #expect(store.overdueNotices(at: Self.at("13:08:00")).isEmpty)
    }

    /// The two ways the stream is lost, as the tests' arguments name
    /// them: serve or its stream gone, and the sink lost on a stream still
    /// open.
    func lose(_ how: String) throws {
        if how == "serve" { store.serveLost("the stream closed") } else { try apply(Self.sinkLost) }
    }

    /// A loss forgets what was heard, however recent: only a heartbeat
    /// since says the run still runs.
    @Test(arguments: ["serve", "sink"])
    func tellsOfNothingWhileTheStreamIsLostAndThenOnlyOfARunStillRunning(_ how: String) throws {
        try holdLongRun()
        try hear(at: "13:07:00")
        try lose(how)
        #expect(store.overdueNotices(at: Self.at("13:07:30")).isEmpty)
        #expect(store.overdueNotices(at: Self.at("13:20:00")).isEmpty)
        clock.advance(to: Self.at("13:20:01"))
        if how == "sink" { try apply(Fixture.connected) }
        // The snapshot after connected, or the one serve held, which may
        // be from before the outage: neither says what runs.
        try apply(Self.snapshot(running: ["r-1"]))
        #expect(store.overdueNotices(at: Self.at("13:20:01")).isEmpty)
        try hear(at: "13:20:02")
        #expect(store.overdueNotices(at: Self.at("13:20:02")).map(Self.runID) == ["k1"])
    }

    @Test func theSnapshotServeHeldThroughASinkOutageSaysNothingRuns() throws {
        try holdLongRun()
        store.serveLost("the stream closed")
        // serve sends the snapshot it held, then the disconnected it holds.
        try apply(Self.snapshot(running: ["r-1"]))
        #expect(store.overdueNotices(at: Self.at("13:20:00")).isEmpty)
        try apply(Self.sinkLost)
        #expect(store.overdueNotices(at: Self.at("13:20:01")).isEmpty)
    }

    @Test func aListReadWhileTheStreamWasClosedSaysNothingOnceItOpens() throws {
        try holdLongRun()
        store.serveLost("the stream closed")
        // The owner changes the range meanwhile; serve answers with the sink.
        _ = try applyList(Fixture.list(Self.long))
        // The run ends unseen; the new stream opens with serve's snapshot.
        try apply(Self.snapshot(running: []))
        #expect(store.overdueNotices(at: Self.at("13:20:00")).isEmpty)
    }

    @Test func aSnapshotSaysWhatRunsInPlaceOfAListReadBeforeIt() throws {
        // A new serve whose sink is not followed yet: disconnected first.
        try holdLongRun()
        store.serveLost("a new serve")
        try apply(Self.sinkLost)
        // The sink answers a list, then the run ends unseen.
        _ = try applyList(Fixture.list(Self.long))
        try apply(Fixture.connected)
        try apply(Self.snapshot(running: []))
        #expect(store.overdueNotices(at: Self.at("13:20:00")).isEmpty)
    }

    @Test func aListAskedBeforeASnapshotSaysNothingWhenItComesAfter() throws {
        try holdLongRun()
        try apply(Self.sinkLost)
        let ask = store.beginRunList()
        try apply(Fixture.connected)
        try apply(Self.snapshot(running: []))
        store.applyRunList(try Fixture.decode(RunList.self, Fixture.list(Self.long)), asked: ask)
        #expect(store.overdueNotices(at: Self.at("13:20:00")).isEmpty)
    }

    @Test func aRunEventWhileTheSinkIsLostSaysNothingRuns() throws {
        try holdLongRun()
        try apply(Self.sinkLost)
        // As watch sends from the ledger, its last reading from before.
        try apply(Fixture.runEvent(Self.long.replacingOccurrences(of: "13:07:10", with: "13:07:30")))
        try apply(Fixture.connected)
        try apply(Self.snapshot(running: []))
        #expect(store.overdueNotices(at: Self.at("13:20:00")).isEmpty)
    }

    @Test(arguments: ["serve", "sink"])
    func aListAfterALossDoesNotSayTheRunStillRuns(_ how: String) throws {
        try holdLongRun()
        store.beginRunList()
        try lose(how)
        if how == "sink" { try apply(Fixture.connected) }
        try apply(Self.snapshot(running: []))
        store.applyRunList(try Fixture.decode(RunList.self, Fixture.list(Self.long)))
        #expect(store.overdueNotices(at: Self.at("13:20:00")).isEmpty)
        // Nor does a list asked since: only a heartbeat does.
        _ = try applyList(Fixture.list(Self.long))
        #expect(store.overdueNotices(at: Self.at("13:20:01")).isEmpty)
        try hear(at: "13:20:02")
        #expect(store.overdueNotices(at: Self.at("13:20:02")).map(Self.runID) == ["k1"])
    }

    @Test func aLostRunnersLastHeartbeatSaysNothingRuns() throws {
        try holdLongRun()
        try apply(Self.sinkLost)
        clock.advance(to: Self.at("13:20:00"))
        try apply(Fixture.connected)
        try apply(Fixture.snapshot(Fixture.health(verdict: "ok", problems: [],
                                                  runners: [Fixture.runner("alpha", state: "lost", activeRunIds: ["r-1"])])))
        #expect(store.overdueNotices(at: Self.at("13:20:00")).isEmpty)
        try apply(Fixture.runnerEvent(Fixture.runner("alpha", state: "lost", activeRunIds: ["r-1"])))
        #expect(store.overdueNotices(at: Self.at("13:20:01")).isEmpty)
        try hear(at: "13:20:02")
        #expect(store.overdueNotices(at: Self.at("13:20:02")).map(Self.runID) == ["k1"])
    }

    @Test(arguments: ["serve", "sink"])
    func tellsOfNoRunThatEndedWhileTheStreamWasLost(_ how: String) throws {
        try holdLongRun()
        try lose(how)
        if how == "sink" { try apply(Fixture.connected) }
        // The new snapshot no longer lists it; the row held still says
        // running until watch settles it and the sink gives its ending.
        try apply(Self.snapshot(running: []))
        try hear(at: "13:20:00", running: [])
        #expect(store.runs.first { $0.id == "k1" }?.state == .running)
        #expect(store.overdueNotices(at: Self.at("13:20:00")).isEmpty)
        try apply(Fixture.runEvent(Fixture.ownRun(key: "k1", runId: "r-1", state: "started", usual: 120,
                                                  overdueAt: "2026-12-15T13:07:10.000000000Z")))
        #expect(store.overdueNotices(at: Self.at("13:20:01")).isEmpty)
        try apply(Fixture.runEvent(Fixture.ownRun(key: "k1", runId: "r-1", state: "ended", reason: "Completed", usual: 120)))
        #expect(store.overdueNotices(at: Self.at("13:20:02")).isEmpty)
    }
}
