// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import Testing
@testable import HoardKit

@Suite struct ModelTests {
    @Test func decodesARunListWithEveryField() throws {
        let list = try Fixture.decode(RunList.self, Fixture.runList)
        #expect(list.runs.count == 3)
        #expect(list.ledger.skippedLines == 2)
        #expect(list.ledger.unreadFiles == ["2026-W50.jsonl.zst"])
        #expect(list.ledger.cacheError == "disk full")
        #expect(list.ledger.error == nil)
        #expect(list.sink.name == "collector")
        #expect(list.sink.asked && !list.sink.answered && list.sink.dayKeyBusy)
        #expect(!list.sink.tooOld)
        #expect(list.sink.shouldWarn)

        let ended = list.runs[1]
        #expect(ended.id == "k-ended")
        #expect(ended.runId == "r-00000000000000e1")
        #expect(ended.state == .ended)
        #expect(ended.submitted?.nanoseconds == 1)
        #expect(ended.started?.text == "2026-12-15T13:00:01.5Z")
        #expect(!ended.elsewhere)
        #expect(ended.durationSeconds == 600)
        #expect(ended.peakMemoryBytes == 104_857_600)

        let submit = try #require(ended.submit)
        #expect(submit.repoPath == "/src/example")
        #expect(submit.origin == "git@example.org:team/example.git")
        #expect(submit.composeFiles == ["compose.yaml"])
        #expect(submit.entrypoint == [])
        #expect(submit.command == ["just", "check"])
        #expect(submit.services?.first?.image == "postgres:17")
        #expect(submit.limits.memoryBytes == 4_294_967_296)
        #expect(submit.limits.cpuMillis == 4000)
        #expect(submit.timeLimitSeconds == 3600)
        #expect(submit.gpu)
        #expect(!submit.commandTruncated)

        let end = try #require(ended.end)
        #expect(end.reason == "Error" && end.exitCode == 3 && end.from == "sink" && end.state == "exited")
        #expect(end.usage?.discarded?.largest?.first?.memory == true)
        #expect(end.usage?.discarded?.largestTruncated == true)
        #expect(end.sink?.usedGibMinutes == nil)
        #expect(end.sink?.reservedGibMinutes == 40)
        #expect(end.sink?.finished?.text == "2026-12-15T13:10:01.000000000Z")

        let elsewhere = list.runs[0]
        #expect(elsewhere.id == "r-0000000000000001")
        #expect(elsewhere.key == nil)
        #expect(elsewhere.elsewhere)
        #expect(elsewhere.live?.memoryBytes == 1_048_576)
        #expect(elsewhere.submit == nil)

        let noReply = list.runs[2]
        #expect(noReply.state == .noReply)
        #expect(noReply.submit?.entrypoint == nil)
        #expect(noReply.end == nil)
    }

    @Test func decodesAnEndingsArtifacts() throws {
        let kept = try Fixture.decode(Run.self, #"""
        {"run_id":"r-1","state":"ended","end":{"reason":"Exited","exit_code":0,"from":"client",
         "artifacts":{"files":3,"bytes":1024,"skipped":2,"expires":"2026-12-16T13:10:01.000000000Z"}}}
        """#)
        let a = try #require(kept.end?.artifacts)
        #expect(a.files == 3 && a.bytes == 1024 && a.skipped == 2)
        #expect(a.expires?.text == "2026-12-16T13:10:01.000000000Z")
        #expect(a.notKept == nil)

        let notKept = try Fixture.decode(Run.self, #"""
        {"run_id":"r-2","state":"ended","end":{"reason":"Exited","exit_code":0,"from":"client",
         "artifacts":{"files":0,"bytes":0,"not_kept":"artifacts over 1 GiB, not kept"}}}
        """#)
        #expect(notKept.end?.artifacts?.notKept == "artifacts over 1 GiB, not kept")
        #expect(notKept.end?.artifacts?.expires == nil)

        let older = try Fixture.decode(Run.self, Fixture.endedRun)
        #expect(older.end?.artifacts == nil)
    }

    @Test func keepsAStateItDoesNotKnow() throws {
        let run = try Fixture.decode(Run.self, #"{"run_id":"r-1","state":"paused"}"#)
        #expect(run.state.rawValue == "paused")
        #expect(run.state != .running)
    }

    @Test func decodesHealthWithAVerdict() throws {
        let h = try Fixture.decode(Health.self, Fixture.health(verdict: "wrong", problems: ["charlie is lost", "x"]))
        #expect(h.verdict == .wrong)
        #expect(h.problems == wrongs("charlie is lost", "x"))
        #expect(h.runners.map(\.name) == ["alpha", "bravo"])
        #expect(h.runners[0].state == .up)
        #expect(h.runners[0].activeRuns.first?.runId == "r-0000000000000001")
        #expect(h.runners[0].hostCert.daysLeft == 29)
        #expect(h.sink.status.name == "collector")
        #expect(h.sink.hostCert.expires?.text == "2027-01-14T00:00:00.000000000Z")
        #expect(h.laptop.dayKey.daysLeft == 0)
        #expect(h.laptop.clientCert.expires == nil)
        #expect(h.laptop.clientCert.daysLeft == nil)
    }

    @Test func keepsEachProblemsOwnLevelWorstFirst() throws {
        let json = Fixture.health(verdict: "wrong", problems: [])
            .replacingOccurrences(of: #""problems":[]"#, with: #""problems":[{"level":"wrong","text":"charlie is lost"},{"level":"attention","text":"bravo's certificate expires in 3 days"}]"#)
        let h = try Fixture.decode(Health.self, json)
        #expect(h.problems == [Problem(level: .wrong, text: "charlie is lost"),
                               Problem(level: .attention, text: "bravo's certificate expires in 3 days")])
    }

    @Test func keepsAProblemLevelItDoesNotKnow() throws {
        let json = Fixture.health(verdict: "ok", problems: [])
            .replacingOccurrences(of: #""problems":[]"#, with: #""problems":[{"level":"curious","text":"odd","more":1}]"#)
        let h = try Fixture.decode(Health.self, json)
        #expect(h.problems == [Problem(level: ProblemLevel(rawValue: "curious"), text: "odd")])
    }

    @Test func decodesHealthFromAnOlderServeWithNoVerdict() throws {
        let h = try Fixture.decode(Health.self, Fixture.health(verdict: nil))
        #expect(h.verdict == nil)
        #expect(h.problems == nil)
    }

    @Test func decodesHealthOfALaptopWithNoRunner() throws {
        // Go writes a nil slice as null.
        var json = Fixture.health(runners: [])
        json = json.replacingOccurrences(of: #""runners":[]"#, with: #""runners":null"#)
        #expect(json.contains(#""runners":null"#))
        let h = try Fixture.decode(Health.self, json)
        #expect(h.runners.isEmpty)
        let e = try Event(json: Data(Fixture.snapshot(json).utf8))
        guard case .snapshot(_, let sh) = e else { Issue.record("not a snapshot"); return }
        #expect(sh.runners.isEmpty)
        #expect(sh.sink.status.name == "collector")
    }

    @Test func ordersALedgerRunByItsLedgerTimesNotItsHeartbeat() throws {
        // A runner whose clock is behind gives a heartbeat older than the
        // submit; the ledger's times still decide.
        let r = try Fixture.decode(Run.self, #"""
        {"key":"k1","state":"running","submitted":"2026-12-15T13:00:00Z",
         "live":{"seen":"2026-12-15T12:00:00Z","age_seconds":1,"memory_bytes":1,"cpu_seconds":1}}
        """#)
        #expect(r.earliest?.text == "2026-12-15T13:00:00Z")
        let elsewhere = try Fixture.decode(Run.self, Fixture.runningElsewhere)
        #expect(elsewhere.earliest?.text == "2026-12-15T14:06:59.850000000Z")
    }

    @Test func decodesAnEventWithHoardJSONToo() throws {
        let e = try HoardJSON.decode(Event.self, from: Data(Fixture.connected.utf8))
        #expect(e == .connected(time: try APITime(parsing: "2026-12-15T14:07:00.250000000Z")))
        #expect(throws: (any Error).self) {
            try HoardJSON.decode(Event.self, from: Data(#"{"type":"run","time":"2026-12-15T14:07:00Z","run":{"key":1}}"#.utf8))
        }
    }

    /// serve says a day key problem stopped the query by `day_key_problem`,
    /// left out when there is none; a problem added later is kept.
    @Test func decodesWhatDayKeyProblemStoppedTheSink() throws {
        func status(_ problem: String) throws -> SinkStatus {
            try Fixture.decode(SinkStatus.self, #"{"name":"collector","asked":true,"answered":false,"day_key_busy":false,"day_key_problem":"\#(problem)","error":"the day key has expired"}"#)
        }
        let ended = try status("ended")
        #expect(ended.dayKeyProblem == .ended && ended.shouldWarn && !ended.dayKeyBusy)
        #expect(try status("missing").dayKeyProblem == .missing)
        #expect(try status("broken").dayKeyProblem == .broken)
        #expect(try status("frozen").dayKeyProblem == DayKeyProblem(rawValue: "frozen"))
        let other = try Fixture.decode(SinkStatus.self, #"{"name":"collector","asked":true,"answered":false,"day_key_busy":false,"error":"the day key has expired"}"#)
        #expect(other.dayKeyProblem == nil)
    }

    /// Hoard's words for each problem, which never send the owner to a
    /// terminal; one added later reads as a day key that can't be used.
    @Test func saysEachDayKeyProblemInHoardsWords() {
        #expect(DayKeyProblem.ended.words == "the day key has ended")
        #expect(DayKeyProblem.missing.words == "this laptop has no day key yet")
        #expect(DayKeyProblem.broken.words == "the day key can't be used")
        #expect(DayKeyProblem(rawValue: "frozen").words == "the day key can't be used")
    }

    @Test func refusesANullOrMissingListThatMustBeThere() {
        #expect(throws: (any Error).self) {
            try Fixture.decode(RunList.self, #"{"runs":null,"ledger":{"skipped_lines":0,"unread_files":[]},"sink":{"asked":false,"answered":false,"day_key_busy":false}}"#)
        }
        #expect(throws: (any Error).self) {
            try Fixture.decode(Health.self, Fixture.health().replacingOccurrences(of: #""runners":["#, with: #""x":["#))
        }
    }

    @Test func decodesWhatIsLeftForNewJobsBesideTheTotal() throws {
        let json = #"""
        {"name":"alpha","state":"up","last_heartbeat":"2026-12-15T14:06:59.850000000Z","age_seconds":0.4,
         "hoardable_bytes":57982058496,"available_for_jobs_bytes":6442450944,
         "active_runs":[],"host_cert":{"expires":null,"days_left":null}}
        """#
        let r = try Fixture.decode(RunnerHealth.self, json)
        #expect(r.hoardableBytes == 54 << 30)
        #expect(r.availableForJobsBytes == 6 << 30)
    }

    @Test func decodesARunnerTheSinkDidNotAnswerFor() throws {
        let json = #"""
        {"name":"charlie","state":null,"last_heartbeat":null,"age_seconds":null,"hoardable_bytes":null,
         "active_runs":[],"host_cert":{"expires":null,"days_left":null}}
        """#
        let r = try Fixture.decode(RunnerHealth.self, json)
        #expect(r.state == nil)
        #expect(r.lastHeartbeat == nil)
        #expect(r.hoardableBytes == nil)
        // From a serve older than the field, which leaves it out.
        #expect(r.availableForJobsBytes == nil)
    }

    @Test func decodesOneEventOfEachType() throws {
        // The lines of hoard-json.md's "One event of each type".
        let lines = [
            Fixture.snapshot(Fixture.health(verdict: "ok", problems: [])),
            Fixture.runnerEvent(Fixture.runner("bravo", state: "quiet", age: 61.25)),
            Fixture.runEvent(Fixture.runningElsewhere),
            Fixture.disconnected,
            Fixture.connected,
        ]
        let events = try lines.map { try Event(json: Data($0.utf8)) }
        guard case .snapshot(let t, let h) = events[0] else { Issue.record("not a snapshot"); return }
        #expect(t.text == "2026-12-15T14:07:00.250000000Z")
        #expect(h.verdict == .ok && h.problems == [])
        guard case .runner(_, let r) = events[1] else { Issue.record("not a runner"); return }
        #expect(r.name == "bravo" && r.state == .quiet && r.ageSeconds == 61.25)
        guard case .run(_, let run) = events[2] else { Issue.record("not a run"); return }
        #expect(run.runId == "r-0000000000000001")
        guard case .disconnected(_, let error, let sink) = events[3] else { Issue.record("not disconnected"); return }
        #expect(error == "the laptop has no sink")
        #expect(sink?.skipped == "the laptop has no sink")
        #expect(sink?.shouldWarn == false)
        guard case .connected = events[4] else { Issue.record("not connected"); return }
    }

    @Test func skipsAnEventTypeItDoesNotKnow() throws {
        let e = try Event(json: Data(#"{"type":"weather","time":"2026-12-15T14:07:00.250000000Z","rain":true}"#.utf8))
        #expect(e == .unknown(type: "weather"))
    }

    @Test func decodesARunsUsualTimeAndWhenItIsPastIt() throws {
        let r = try Fixture.decode(Run.self, Fixture.ownRun(key: "k", runId: "r-1", state: "running",
                                                            usual: 330.5, overdueAt: "2026-12-15T13:10:40.000000001Z"))
        #expect(r.usualSeconds == 330.5)
        #expect(r.overdueAt?.text == "2026-12-15T13:10:40.000000001Z")
        #expect(r.overdueAt?.nanoseconds == 1)

        let none = try Fixture.decode(Run.self, Fixture.ownRun(key: "k", runId: "r-1", state: "running"))
        #expect(none.usualSeconds == nil && none.overdueAt == nil)
        #expect(!none.isOverdue(at: .distantFuture))
        // An ended run keeps its usual time and has no overdue_at.
        let ended = try Fixture.decode(Run.self, Fixture.ownRun(key: "k", state: "ended", reason: "Completed", usual: 120))
        #expect(ended.usualSeconds == 120 && ended.overdueAt == nil)
        #expect(!ended.isOverdue(at: .distantFuture))
    }

    @Test func aRunIsOverdueOnlyWhileTheSinkSaysItRunsAndOnlyAfterItsTime() throws {
        // overdue_at is 13:10:40 and one nanosecond.
        let due = try APITime(parsing: "2026-12-15T13:10:40.000000001Z")
        func run(_ state: String, elsewhere: Bool = false) throws -> Run {
            var r = try Fixture.decode(Run.self, Fixture.ownRun(key: "k", runId: "r-1", state: state,
                                                                usual: 120, overdueAt: due.text))
            r.elsewhere = elsewhere
            return r
        }
        let at = Date(timeIntervalSince1970: TimeInterval(due.seconds))
        let after = at.addingTimeInterval(0.001)
        let running = try run("running")
        // At the whole second it is a nanosecond short, and at overdue_at
        // itself it is not yet after it.
        #expect(!running.isOverdue(at: at))
        #expect(!running.isOverdue(at: due.date.addingTimeInterval(-1e-6)))
        #expect(running.isOverdue(at: after))
        for state in ["started", "unknown", "no_reply", "ended"] {
            #expect(try !run(state).isOverdue(at: .distantFuture), "\(state)")
        }
        #expect(try !run("running", elsewhere: true).isOverdue(at: .distantFuture))
    }

    @Test func refusesAnEventThatIsNotJSON() {
        #expect(throws: (any Error).self) { try Event(json: Data("not json".utf8)) }
    }

    @Test func decodesTheContractsSmallShapes() throws {
        let ready = try Fixture.decode(Ready.self, #"{"listen":"127.0.0.1:49152","token":"abc_-","version":"v0.9.0"}"#)
        #expect(ready.listen == "127.0.0.1:49152" && ready.token == "abc_-" && ready.version == "v0.9.0")

        let answer = try Fixture.decode(RunAnswer.self, #"{"run":\#(Fixture.endedRun),"sink":{"asked":false,"answered":false,"day_key_busy":false,"skipped":"not asked (--no-sink)"}}"#)
        #expect(answer.run.id == "k-ended")
        #expect(answer.sink.skipped == "not asked (--no-sink)")

        let output = try Fixture.decode(OutputAnswer.self, #"""
        {"frames":[{"stream":"stdout","offset":0,"bytes":6,"time":1797343620123456789,"text":"hello\n","binary":false},
                   {"stream":"stderr","offset":0,"bytes":3,"time":"2026-12-15T14:07:00.5Z","text":"\\x00","binary":true}],
         "more":true}
        """#)
        #expect(output.more)
        #expect(output.frames[0].stream == .stdout)
        #expect(output.frames[0].time.nanoseconds == 123_456_789)
        #expect(output.frames[0].nextOffset == 6)
        #expect(output.frames[1].binary)
        #expect(output.frames[1].stream == .stderr)

        // The next page resumes each stream past its last frame here, and
        // a stream with no frame here where it was.
        let next = output.next(after: OutputCursor(stdout: 0, stderr: 0))
        #expect(next == OutputCursor(stdout: 6, stderr: 3))
        let onlyStdout = OutputAnswer(frames: [output.frames[0]], more: false)
        #expect(onlyStdout.next(after: OutputCursor(stdout: 0, stderr: 40)) == OutputCursor(stdout: 6, stderr: 40))

        #expect(try Fixture.decode(CancelAnswer.self, #"{"cancelled":true}"#).cancelled)
        #expect(try Fixture.decode(ErrorBody.self, #"{"error":"no such run"}"#).error == "no such run")
    }
}
