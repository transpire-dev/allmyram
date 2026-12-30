// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import Testing
@testable import HoardKit

@Suite struct NotifierTests {
    func run(_ json: String) throws -> Run { try Fixture.decode(Run.self, json) }

    @Test func tellsOfAFailedRun() throws {
        var s = NotifierState()
        let r = try run(Fixture.ownRun(key: "k1", state: "ended", reason: "Error", exitCode: 3, duration: 10))
        #expect(Notifier.notice(forRun: r, state: &s) == .runFailed(r))
    }

    @Test func tellsOfNoEndingBeforeItsCutoff() throws {
        // ownRun ends at 2026-12-15T13:10:00Z.
        let r = try run(Fixture.ownRun(key: "k1", state: "ended", reason: "Error", exitCode: 3))
        var after = NotifierState(notBefore: try APITime(parsing: "2026-12-15T13:10:00.001Z").date)
        #expect(Notifier.notice(forRun: r, state: &after) == nil)
        #expect(after.settledKeys == ["k1"])
        var at = NotifierState(notBefore: try APITime(parsing: "2026-12-15T13:10:00Z").date)
        #expect(Notifier.notice(forRun: r, state: &at) == .runFailed(r))
        // A nanosecond before the cutoff is before it, though a Date
        // cannot tell the two apart.
        let justBefore = try run(Fixture.ownRun(key: "k3", state: "ended", reason: "Error", exitCode: 3)
            .replacingOccurrences(of: "2026-12-15T13:10:00.000000000Z", with: "2026-12-15T13:09:59.999999999Z"))
        var cut = NotifierState(notBefore: try APITime(parsing: "2026-12-15T13:10:00Z").date)
        #expect(Notifier.notice(forRun: justBefore, state: &cut) == nil)
        // An ending with no time cannot be placed, so it is told of.
        var noTime = NotifierState(notBefore: .distantFuture)
        let untimed = try run(Fixture.ownRun(key: "k2", state: "ended", reason: "Error", exitCode: 3)
            .replacingOccurrences(of: #","ended":"2026-12-15T13:10:00.000000000Z""#, with: ""))
        #expect(Notifier.notice(forRun: untimed, state: &noTime) == .runFailed(untimed))
    }

    @Test(arguments: [("Completed", 1), ("OOMKilled", 137), ("TimedOut", 0), ("StartFailed", 0),
                      ("Refused", 0), ("RunnerRestarted", 0), ("DiskFull", 0)])
    func countsEveryEndingButAPassOrACancelAsAFailure(reason: String, exitCode: Int) throws {
        var s = NotifierState()
        let r = try run(Fixture.ownRun(key: "k1", state: "ended", reason: reason, exitCode: exitCode, duration: 1))
        #expect(Notifier.notice(forRun: r, state: &s) == .runFailed(r))
    }

    @Test func tellsOfALongRunThatPassed() throws {
        var s = NotifierState()
        let r = try run(Fixture.ownRun(key: "k1", state: "ended", reason: "Completed", duration: 300.5))
        #expect(Notifier.notice(forRun: r, state: &s) == .longRunEnded(r))
    }

    @Test func takesTheDurationFromStartAndEndWhenTheRunHasNone() throws {
        // Fixture.ownRun's run ended at 13:10:00; started is set here 6
        // minutes before.
        var json = Fixture.ownRun(key: "k1", state: "ended", reason: "Completed")
        json.removeLast()
        json += #","started":"2026-12-15T13:04:00.000000000Z"}"#
        var s = NotifierState()
        let r = try run(json)
        #expect(Notifier.notice(forRun: r, state: &s) == .longRunEnded(r))
    }

    @Test(arguments: [("Completed", 299.0), ("Completed", 300.0), ("Cancelled", 5.0)])
    func saysNothingOfAShortPassOrAShortCancel(reason: String, duration: Double) throws {
        var s = NotifierState()
        let r = try run(Fixture.ownRun(key: "k1", state: "ended", reason: reason, duration: duration))
        #expect(Notifier.notice(forRun: r, state: &s) == nil)
    }

    @Test func tellsOfALongCancelledRunAsEnded() throws {
        var s = NotifierState()
        let r = try run(Fixture.ownRun(key: "k1", state: "ended", reason: "Cancelled", duration: 600))
        #expect(Notifier.notice(forRun: r, state: &s) == .longRunEnded(r))
    }

    /// An idle stop is neither a failure nor news, however long the run
    /// served: the runner did what the run asked for.
    @Test(arguments: [5.0, 1800.0])
    func saysNothingOfARunStoppedAsUnused(duration: Double) throws {
        var s = NotifierState()
        let r = try run(Fixture.ownRun(key: "k1", state: "ended", reason: "Idle", exitCode: -1, duration: duration))
        #expect(Notifier.notice(forRun: r, state: &s) == nil)
        #expect(s.settledKeys == ["k1"])
        #expect(!Notifier.isFailure(try #require(r.end)))
    }

    @Test func tellsOfEachRunAtMostOnce() throws {
        var s = NotifierState()
        let first = try run(Fixture.ownRun(key: "k1", state: "ended", reason: "Error", exitCode: 1, duration: 10))
        #expect(Notifier.notice(forRun: first, state: &s) != nil)
        // The sink's ending of the same run arrives later.
        let again = try run(Fixture.ownRun(key: "k1", runId: "r-1", state: "ended", reason: "Error", exitCode: 1, duration: 11))
        #expect(Notifier.notice(forRun: again, state: &s) == nil)
    }

    @Test func aShortPassStillSettlesItsKey() throws {
        // Rule 5: the first ended event for a key decides, and no later one.
        var s = NotifierState()
        let pass = try run(Fixture.ownRun(key: "k1", state: "ended", reason: "Completed", duration: 3))
        #expect(Notifier.notice(forRun: pass, state: &s) == nil)
        let later = try run(Fixture.ownRun(key: "k1", state: "ended", reason: "Completed", duration: 900))
        #expect(Notifier.notice(forRun: later, state: &s) == nil)
    }

    @Test func waitsForAnEndingAndForAKey() throws {
        var s = NotifierState()
        let running = try run(Fixture.ownRun(key: "k1", state: "running", live: true))
        #expect(Notifier.notice(forRun: running, state: &s) == nil)
        // Ended with no end: not yet; the event with the end still counts.
        let noEnd = try run(Fixture.ownRun(key: "k1", state: "ended"))
        #expect(Notifier.notice(forRun: noEnd, state: &s) == nil)
        let failed = try run(Fixture.ownRun(key: "k1", state: "ended", reason: "Error", exitCode: 2))
        #expect(Notifier.notice(forRun: failed, state: &s) == .runFailed(failed))
        // A run from elsewhere has no key and is never told of.
        let elsewhere = try run(#"{"run_id":"r-2","state":"ended","elsewhere":true,"end":{"reason":"Error","exit_code":1,"from":"sink"}}"#)
        #expect(Notifier.notice(forRun: elsewhere, state: &s) == nil)
    }

    func health(_ verdict: String?, _ problems: [String] = ["p"]) throws -> Health {
        try Fixture.decode(Health.self, Fixture.health(verdict: verdict, problems: problems))
    }

    @Test func tellsOfAChangeToAttentionOrWrong() throws {
        var s = NotifierState()
        #expect(Notifier.notice(forHealth: try health("ok", []), state: &s) == nil)
        #expect(Notifier.notice(forHealth: try health("attention", ["a"]), state: &s)
                == .verdictChanged(.attention, problems: attentions("a")))
        #expect(Notifier.notice(forHealth: try health("attention", ["a", "b"]), state: &s) == nil)
        #expect(Notifier.notice(forHealth: try health("wrong", ["w"]), state: &s)
                == .verdictChanged(.wrong, problems: wrongs("w")))
        #expect(Notifier.notice(forHealth: try health("attention", ["a"]), state: &s)
                == .verdictChanged(.attention, problems: attentions("a")))
        #expect(Notifier.notice(forHealth: try health("ok", []), state: &s) == nil)
        #expect(s.verdict == .ok)
    }

    /// serve's words for an ended day key send the owner to a terminal; the
    /// notice says it in Hoard's, by `day_key_problem`, and keeps the rest.
    @Test func tellsOfAnEndedDayKeyInHoardsOwnWords() throws {
        var s = NotifierState()
        _ = Notifier.notice(forHealth: try health("ok", []), state: &s)
        let cli = "the sink did not answer: the day key has expired; run an allmyram command at a terminal to renew it (or run `allmyram renew-day-key`)"
        let ended = try Fixture.decode(Health.self, Fixture.health(verdict: "attention", problems: ["bravo's certificate expires in 3 days", cli])
            .replacingOccurrences(of: #""answered":true,"day_key_busy":false"#,
                                  with: #""answered":false,"day_key_busy":false,"day_key_problem":"ended","error":"the day key has expired""#))
        let said = "the day key has ended, so the sink could not be asked; Hoard's window says how to renew it"
        #expect(Notifier.notice(forHealth: ended, state: &s)
                == .verdictChanged(.attention, problems: attentions("bravo's certificate expires in 3 days", said)))
        #expect(Notifier.dayKeyProblemText(.missing) == "this laptop has no day key yet, so the sink could not be asked; Hoard's window says how to renew it")
    }

    @Test func saysNothingOfTheFirstVerdictItSees() throws {
        // The menu shows the state at start; only a change is told of.
        var s = NotifierState()
        #expect(Notifier.notice(forHealth: try health("wrong"), state: &s) == nil)
        #expect(s.verdict == .wrong)
    }

    @Test func keepsTheVerdictThroughHealthFromAnOlderServe() throws {
        var s = NotifierState()
        _ = Notifier.notice(forHealth: try health("ok", []), state: &s)
        #expect(Notifier.notice(forHealth: try health(nil), state: &s) == nil)
        #expect(s.verdict == .ok)
    }

    // MARK: a run past its usual time

    /// ownRun starts at 13:00:10; this one is past its usual time after
    /// 13:07:10.
    static let due = "2026-12-15T13:07:10.000000000Z"

    func time(_ text: String) throws -> Date { try APITime(parsing: text).date }

    func long(_ state: String = "running", due: String = NotifierTests.due) throws -> Run {
        try run(Fixture.ownRun(key: "k1", runId: "r-1", state: state, usual: 120, overdueAt: due))
    }

    @Test func tellsOnceOfARunHeldAsItPassesItsUsualTime() throws {
        var s = NotifierState()
        let r = try long()
        #expect(Notifier.notice(overdue: r, at: try time("2026-12-15T13:05:00Z"), current: true, state: &s) == nil)
        #expect(Notifier.notice(overdue: r, at: try time("2026-12-15T13:07:10Z"), current: true, state: &s) == nil,
                "not yet after it")
        #expect(Notifier.notice(overdue: r, at: try time("2026-12-15T13:07:11Z"), current: true, state: &s) == .runOverdue(r))
        #expect(Notifier.notice(overdue: r, at: try time("2026-12-15T13:30:00Z"), current: true, state: &s) == nil)
        // Its overdue_at moved, as when its usual time did: still once.
        let moved = try long(due: "2026-12-15T13:40:00.000000000Z")
        #expect(Notifier.notice(overdue: moved, at: try time("2026-12-15T13:41:00Z"), current: true, state: &s) == nil)
    }

    @Test func tellsOfNoRunAlreadyPastItsUsualTimeWhenFirstSeen() throws {
        var s = NotifierState()
        let r = try long("started")
        // First seen past it, as when Hoard starts: settled, whatever comes.
        #expect(Notifier.notice(overdue: r, at: try time("2026-12-15T13:20:00Z"), current: false, state: &s) == nil)
        let running = try long()
        #expect(Notifier.notice(overdue: running, at: try time("2026-12-15T13:21:00Z"), current: true, state: &s) == nil)
        #expect(s.overdueKeys == ["k1"])
        let later = try long(due: "2026-12-15T13:40:00.000000000Z")
        #expect(Notifier.notice(overdue: later, at: try time("2026-12-15T13:41:00Z"), current: true, state: &s) == nil)
    }

    /// The first sight that carries an overdue_at is the first sight for
    /// the rule: a usual time that arrives once the run is past it is
    /// history; one that arrives before is told of when passed.
    @Test func judgesARunByTheFirstSightThatCarriesItsUsualTime() throws {
        let none = try run(Fixture.ownRun(key: "k1", runId: "r-1", state: "running"))
        let r = try long()
        var late = NotifierState()
        #expect(Notifier.notice(overdue: none, at: try time("2026-12-15T13:01:00Z"), current: true, state: &late) == nil)
        #expect(Notifier.notice(overdue: r, at: try time("2026-12-15T13:08:00Z"), current: true, state: &late) == nil)
        #expect(late.overdueKeys == ["k1"], "settled")
        var early = NotifierState()
        #expect(Notifier.notice(overdue: none, at: try time("2026-12-15T13:01:00Z"), current: true, state: &early) == nil)
        #expect(Notifier.notice(overdue: r, at: try time("2026-12-15T13:02:00Z"), current: true, state: &early) == nil)
        #expect(Notifier.notice(overdue: r, at: try time("2026-12-15T13:08:00Z"), current: true, state: &early) == .runOverdue(r))
    }

    @Test func tellsOfARunWhoseUsualTimeMovedEarlierAfterItWasFirstSeen() throws {
        var s = NotifierState()
        let r = try long(due: "2026-12-15T13:20:00.000000000Z")
        #expect(Notifier.notice(overdue: r, at: try time("2026-12-15T13:10:00Z"), current: true, state: &s) == nil)
        // A run that passed since makes its usual time shorter.
        let moved = try long(due: "2026-12-15T13:08:00.000000000Z")
        #expect(Notifier.notice(overdue: moved, at: try time("2026-12-15T13:12:00Z"), current: true, state: &s) == .runOverdue(moved))
    }

    @Test func tellsOnlyOfARunningRunAndOnlyWhileWhatIsHeldIsCurrent() throws {
        let past = try time("2026-12-15T13:08:00Z")
        for state in ["started", "unknown", "no_reply", "ended"] {
            var s = NotifierState()
            _ = Notifier.notice(overdue: try long(state), at: try time("2026-12-15T13:01:00Z"), current: true, state: &s)
            #expect(Notifier.notice(overdue: try long(state), at: past, current: true, state: &s) == nil, "\(state)")
        }
        var s = NotifierState()
        let r = try long()
        _ = Notifier.notice(overdue: r, at: try time("2026-12-15T13:01:00Z"), current: true, state: &s)
        #expect(Notifier.notice(overdue: r, at: past, current: false, state: &s) == nil)
        #expect(s.overdueKeys.isEmpty, "not settled: it is told of once current")
        #expect(Notifier.notice(overdue: r, at: past, current: true, state: &s) == .runOverdue(r))
        // A run with no key is from elsewhere or not this laptop's own.
        var noKey = r
        noKey.key = nil
        var s2 = NotifierState()
        _ = Notifier.notice(overdue: noKey, at: try time("2026-12-15T13:01:00Z"), current: true, state: &s2)
        #expect(Notifier.notice(overdue: noKey, at: past, current: true, state: &s2) == nil)
    }

    @Test func nextOverdueIsJustAfterTheEarliestToComeOfARunningRun() throws {
        let now = try time("2026-12-15T13:05:00Z")
        let first = try long()
        let second = try run(Fixture.ownRun(key: "k2", runId: "r-2", state: "running", usual: 120,
                                            overdueAt: "2026-12-15T13:09:00.000000000Z"))
        let started = try run(Fixture.ownRun(key: "k3", runId: "r-3", state: "started", usual: 120,
                                             overdueAt: "2026-12-15T13:06:00.000000000Z"))
        var s = NotifierState()
        let next = try #require(Notifier.nextOverdue([second, first, started], after: now, state: s))
        #expect(abs(next.timeIntervalSince(try time(NotifierTests.due)) - 0.001) < 1e-5)
        #expect(first.isOverdue(at: next))
        s.overdueKeys = ["k1"]
        #expect(Notifier.nextOverdue([second, first], after: now, state: s).map { $0 > (try! time("2026-12-15T13:09:00Z")) } == true)
        #expect(Notifier.nextOverdue([first], after: try time("2026-12-15T13:08:00Z"), state: NotifierState()) == nil)
    }
}
