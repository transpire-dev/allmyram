// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import HoardFixtures
import HoardKit
import Testing
@testable import HoardUI

@MainActor
@Suite struct OverviewTests {
    let clock = Fixtures.clock

    func overview(_ health: String, runs: [String] = Fixtures.runsAllWell,
                  serve: ServeCondition = .ready(version: "v0.9.0")) -> HoardOverview {
        let s = Fixtures.store(health: health, runs: runs)
        return HoardOverview(HoardPicture(health: s.health, runs: s.runs, freshness: s.freshness, serve: serve), clock)
    }

    @Test func aRowPerRunnerWithHoardsFigures() {
        let o = overview(Fixtures.healthWrong, runs: Fixtures.runsWrong)
        #expect(o.asOf == "Live, as of 14:07 UTC")
        #expect(o.serve == "allmyram serve v0.9.0")
        #expect(o.runners.map(\.name) == ["alpha", "bravo", "charlie"])
        let alpha = o.runners[0]
        #expect(alpha.state == "up")
        #expect(alpha.lastHeartbeat == "just now, at 14:06 UTC")
        #expect(alpha.hoardable == "41 GiB")
        #expect(alpha.activeRuns == "2 running")
        #expect(alpha.cert == CertLine(Fixtures.decode(Cert.self, Fixtures.longCert), host: true, clock))
        #expect(alpha.cert.words == "29 days left, ends 2027-01-14 00:00 UTC")
        #expect(alpha.cert.mark.tone == .ok)
        let bravo = o.runners[1]
        #expect(bravo.state == "asleep or off")
        #expect(bravo.lastHeartbeat == "5m ago, at 14:02 UTC")
        #expect(bravo.hoardable == "–")
        #expect(bravo.cert.words == "ended Dec 12 09:00 UTC")
        #expect(bravo.cert.mark == Mark(Symbols.wrong, .wrong))
        let charlie = o.runners[2]
        #expect(charlie.state == "lost")
        #expect(charlie.activeRuns == "1 unknown since 13:58 UTC")
        #expect(charlie.mark.symbol == Symbols.runnerLost)
    }

    @Test func aHostCertificateIsMarkedSoonByHoardsRule() throws {
        // hoard.CertWarning: within 7×24 h of its end, inclusive.
        func cert(endsIn seconds: TimeInterval) throws -> Cert {
            // The fixtures' now is a whole second.
            let expires = ISO8601DateFormatter().string(from: clock.now.addingTimeInterval(seconds))
            return Fixtures.decode(Cert.self, #"{"expires":"\#(expires)","days_left":\#(Int(seconds / 86_400))}"#)
        }
        let week: TimeInterval = 7 * 24 * 3600
        #expect(CertLine(try cert(endsIn: week), host: true, clock).mark.tone == .attention)
        #expect(CertLine(try cert(endsIn: week + 1), host: true, clock).mark.tone == .ok)
        #expect(CertLine(try cert(endsIn: week - 3600), host: true, clock).mark.tone == .attention)
        #expect(CertLine(try cert(endsIn: week), host: false, clock).mark.tone == .ok)
        // Measured from the Health's time, as the verdict above it is: two
        // hours before now, a week less an hour from now is not yet soon.
        let asOf = clock.now.addingTimeInterval(-7200)
        #expect(CertLine(try cert(endsIn: week - 3600), host: true, asOf: asOf, clock).mark.tone == .ok)
    }

    @Test func hoardableIsWhatIsLeftForNewJobs() {
        let busy = Fixtures.decode(RunnerHealth.self, Fixtures.runner("alpha", state: "up", hoardable: 54 << 30, available: 6 << 30))
        #expect(RunnerRow(busy, sinkAnswered: true, clock).hoardable == "6 GiB")
        // A runner too old to say what is left shows nothing, not its total.
        let older = Fixtures.decode(RunnerHealth.self, Fixtures.runner("alpha", state: "up", hoardable: 54 << 30, available: .some(nil)))
        #expect(RunnerRow(older, sinkAnswered: true, clock).hoardable == "–")
    }

    @Test func onlyARunnerThatIsUpShowsWhatItCanHoard() {
        let h = Fixtures.health(verdict: "wrong", problems: [("wrong", "charlie is lost")], runners: [
            Fixtures.runner("bravo", state: "quiet", lastHeartbeat: Fixtures.t("14:02"), age: 300, hoardable: 8 << 30),
            Fixtures.runner("charlie", state: "lost", lastHeartbeat: Fixtures.t("13:58"), age: 540, hoardable: 8 << 30),
        ])
        #expect(overview(h, runs: []).runners.map(\.hoardable) == ["–", "–"])
    }

    @Test func allWellIsSaidInWords() {
        #expect(overview(Fixtures.healthAllWell).headline == [NoticeLine(Mark(Symbols.allWell, .ok), "All well")])
        let wrong = overview(Fixtures.healthWrong, runs: Fixtures.runsWrong)
        #expect(wrong.headline == wrong.problems)
    }

    @Test func theSinkAndTheLaptopsKeys() {
        let o = overview(Fixtures.healthWrong, runs: Fixtures.runsWrong)
        #expect(o.sink?.name == "collector")
        #expect(o.sink?.words == "answered")
        #expect(o.sink?.cert.words == "5 days left, ends Dec 20 12:00 UTC")
        #expect(o.sink?.cert.mark.tone == .attention)
        // The day key lasts a day by design: not marked as a problem.
        #expect(o.dayKey?.words == "ends in 18h, Dec 16 09:00 UTC")
        #expect(o.dayKey?.mark.tone == .ok)
        #expect(o.clientCert?.words == "ends in 18h, Dec 16 09:00 UTC")
    }

    @Test func aSinkThatDidNotAnswerSaysWhy() {
        let h = Fixtures.health(verdict: "attention", problems: [("attention", "the sink did not answer: the sink is busy with other queries; try again")],
                                runners: [Fixtures.runner("alpha", state: nil, lastHeartbeat: nil, age: nil, hoardable: nil)],
                                sinkAnswered: false, sinkError: "the sink is busy with other queries; try again")
        let o = overview(h, runs: [])
        #expect(o.sink?.words == "the sink is busy with other queries; try again")
        #expect(o.sink?.mark.tone == .attention)
        #expect(o.runners[0].state == "no word from the sink")
        #expect(o.runners[0].lastHeartbeat == "–")
        #expect(o.problems.map(\.text) == ["the sink did not answer: the sink is busy with other queries; try again"])
    }

    @Test func withNoPictureItSaysSo() {
        let o = HoardOverview(HoardPicture(health: nil, runs: [], freshness: .waiting, serve: .notFound(searched: "")), clock)
        #expect(o.asOf == "No picture yet")
        #expect(o.runnersEmpty == "Nothing known of the runners yet.")
        #expect(o.sink == nil)
        #expect(o.dayKey == nil)
        #expect(o.serve == "allmyram not found")
    }

    @Test func aStalePictureIsNotLive() {
        let s = Fixtures.store(health: Fixtures.healthAllWell, runs: [])
        s.serveLost("gone")
        let o = HoardOverview(HoardPicture(health: s.health, runs: [], freshness: s.freshness, serve: .ready(version: "v0.9.0")), clock)
        #expect(o.asOf == "Not live; as of 14:07 UTC")
    }
}

@MainActor
@Suite struct NoticeContentTests {
    let clock = Fixtures.clock

    @Test func aFailedRun() throws {
        let r = Fixtures.decode(Run.self, Fixtures.runFailed)
        let n = try #require(NoticeContent(.runFailed(r), clock))
        #expect(n.title == "Failed, exit 1: example · go test ./...")
        #expect(n.body == "On charlie, after 11m.")
        #expect(n.identifier == "run-k-fail")
        #expect(n.sound)
        let oom = try #require(NoticeContent(.runFailed(Fixtures.decode(Run.self, Fixtures.runOutOfMemory)), clock))
        #expect(oom.title == "Out of memory, exit 137: toolkit · make all")
        #expect(oom.body == "On charlie, after 8m. the job used all 16 GiB it was given")
    }

    @Test func aLongRunThatPassedOrWasCancelled() throws {
        let n = try #require(NoticeContent(.longRunEnded(Fixtures.decode(Run.self, Fixtures.runPassed)), clock))
        #expect(n.title == "Passed: webshop · npm test")
        #expect(n.body == "On alpha, after 8m.")
        let c = try #require(NoticeContent(.longRunEnded(Fixtures.decode(Run.self, Fixtures.runCancelled)), clock))
        #expect(c.title == "Cancelled: example · just bench --count 10")
    }

    /// In the words of `allmyram hoard`'s line for the run, so both say
    /// the same; titled as the other runs' notices.
    @Test func aRunPastItsUsualTime() throws {
        let n = try #require(NoticeContent(.runOverdue(Fixtures.decode(Run.self, Fixtures.runRunningLong)), clock))
        #expect(n.title == "Running: example · just app-e2e")
        #expect(n.body == "r-00000000000000a3 on bravo has run 36m; it usually takes 2m")
        #expect(n.identifier == "run-k-e2e")
        #expect(!n.sound, "a remark, not an alarm")
    }

    /// With no true sentence to say, as of a run no longer past its usual
    /// time by the clock, there is no notice, never one with no body.
    @Test func noNoticeOfARunNotPastItsUsualTime() {
        let early = ViewClock(now: try! APITime(parsing: "2026-12-15T13:35:00Z").date, timeZone: clock.timeZone)
        #expect(NoticeContent(.runOverdue(Fixtures.decode(Run.self, Fixtures.runRunningLong)), early) == nil)
        let ended = Fixtures.decode(Run.self, Fixtures.runPassed)
        #expect(NoticeContent(.runOverdue(ended), clock) == nil)
    }

    @Test func aChangeOfVerdict() throws {
        let w = try #require(NoticeContent(.verdictChanged(.wrong, problems: [Problem(level: .wrong, text: "charlie is lost"),
                                                                              Problem(level: .attention, text: "alpha's certificate expires in 3 days")]), clock))
        #expect(w.title == "Something is wrong in the hoard")
        #expect(w.body == "charlie is lost\nalpha's certificate expires in 3 days")
        #expect(w.identifier == "verdict")
        #expect(w.sound)
        let a = try #require(NoticeContent(.verdictChanged(.attention, problems: []), clock))
        #expect(a.title == "The hoard needs attention")
    }

    /// Hoard's own version stands before serve's, which may differ when
    /// Settings names another allmyram.
    @Test func saysHoardsVersionBeforeServes() {
        let p = HoardPicture(health: nil, runs: [], freshness: .waiting, serve: .ready(version: "v0.1.2"))
        #expect(HoardOverview(p, clock, app: "Hoard v0.1.4").versions == "Hoard v0.1.4 · allmyram serve v0.1.2")
        #expect(HoardOverview(p, clock, app: nil).versions == "allmyram serve v0.1.2")
    }
}
