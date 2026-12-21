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
}
