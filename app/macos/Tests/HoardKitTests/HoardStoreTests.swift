// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import Testing
@testable import HoardKit

@MainActor
@Suite struct HoardStoreTests {
    let store = HoardStore()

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
        #expect(store.problems == ["bravo's certificate expires in 3 days"])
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
        store.applyRunList(try Fixture.decode(RunList.self, Fixture.runList))
        #expect(Set(store.runs.map(\.id)) == ["k-old", "k-ended", "r-0000000000000001", "k-noreply"])
        #expect(store.ledger?.skippedLines == 2)
        #expect(store.runsSink?.dayKeyBusy == true)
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

    @Test func runsReadAsHistoryAreNeverToldOf() throws {
        store.beginRunList()
        store.applyRunList(try Fixture.decode(RunList.self, Fixture.runList)) // k-ended failed
        let again = try run(Fixture.endedRun)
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

    @Test func ignoresHealthOlderThanWhatItHolds() throws {
        // A GET /v1/hoard asked before a newer snapshot answers after it.
        let newer = Fixture.health(verdict: "ok", problems: [])
            .replacingOccurrences(of: #""time":"2026-12-15T14:07:00.250000000Z""#, with: #""time":"2026-12-15T14:08:00Z""#)
        try apply(Fixture.snapshot(newer))
        let older = try Fixture.decode(Health.self, Fixture.health(verdict: "wrong", problems: ["expired"]))
        #expect(store.applyHealth(older).isEmpty)
        #expect(store.verdict == .ok)
        #expect(store.health?.time.text == "2026-12-15T14:08:00Z")
    }

    // MARK: notices

    @Test func tellsOfAFailedRunOnce() throws {
        let line = Fixture.runEvent(Fixture.ownRun(key: "k1", state: "ended", reason: "Error", exitCode: 1))
        let first = try apply(line)
        #expect(first.count == 1)
        if case .runFailed(let r) = first.first { #expect(r.id == "k1") } else { Issue.record("not runFailed") }
        #expect(try apply(line).isEmpty)
    }

    @Test func tellsOfAVerdictChangeFromASnapshotOrFromHealth() throws {
        try apply(Fixture.snapshot(Fixture.health(verdict: "ok", problems: [])))
        let n = try apply(Fixture.snapshot(Fixture.health(verdict: "wrong", problems: ["charlie is lost"])))
        #expect(n == [.verdictChanged(.wrong, problems: ["charlie is lost"])])
        let h = try Fixture.decode(Health.self, Fixture.health(verdict: "attention", problems: ["x"]))
        #expect(store.applyHealth(h) == [.verdictChanged(.attention, problems: ["x"])])
        #expect(store.verdict == .attention)
        #expect(store.health == h)
    }
}
