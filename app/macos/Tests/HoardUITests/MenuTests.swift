// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import AppKit
import Foundation
import HoardFixtures
import HoardKit
import Testing
@testable import HoardUI

@MainActor
@Suite struct MenuTests {
    let clock = Fixtures.clock
    let ready = ServeCondition.ready(version: "v0.9.0")

    func picture(_ health: String, runs: [String] = Fixtures.runsAllWell, serve: ServeCondition? = nil) -> HoardPicture {
        let s = Fixtures.store(health: health, runs: runs)
        return HoardPicture(health: s.health, runs: s.runs, freshness: s.freshness, serve: serve ?? ready)
    }

    @Test func allWellShowsACheckAndNoCount() {
        let m = MenuContent(picture(Fixtures.healthAllWell), clock)
        #expect(m.badge.state == .allWell)
        #expect(m.badge.mark.symbol == Symbols.allWell)
        #expect(m.badge.count == nil)
        #expect(m.badge.words == "Hoard: all well")
        #expect(m.headline.map(\.text) == ["All well"])
        #expect(!m.offersSettings)
    }

    @Test func needsAttentionSaysWhatInWordsWithATriangleAndACount() {
        let m = MenuContent(picture(Fixtures.healthAttention), clock)
        #expect(m.badge.state == .needsAttention)
        #expect(m.badge.mark.symbol == Symbols.attention)
        #expect(m.badge.count == 1)
        #expect(m.headline == [NoticeLine(Mark(Symbols.attention, .attention), "alpha's certificate expires in 3 days")])
    }

    @Test func wrongCountsEveryProblemWorstFirst() {
        let m = MenuContent(picture(Fixtures.healthWrong, runs: Fixtures.runsWrong), clock)
        #expect(m.badge.state == .wrong)
        #expect(m.badge.mark.symbol == Symbols.wrong)
        #expect(m.badge.count == 3)
        #expect(m.headline.map(\.mark.symbol) == [Symbols.wrong, Symbols.wrong, Symbols.attention])
        #expect(m.headline[0].text == "charlie is lost, with 1 run in flight when last seen 13:58 UTC")
    }

    @Test func theThreeStatesDifferByShapeNotOnlyByColour() {
        let shapes = Set([Symbols.allWell, Symbols.attention, Symbols.wrong])
        #expect(shapes.count == 3)
    }

    @Test func aStalePictureNeedsAttentionAndSaysWhy() {
        let s = Fixtures.store(health: Fixtures.healthAllWell, runs: Fixtures.runsAllWell)
        s.apply(Fixtures.event("disconnected", #""error":"the sink did not answer within 10s""#))
        let p = HoardPicture(health: s.health, runs: s.runs, freshness: s.freshness, serve: ready)
        let m = MenuContent(p, clock)
        #expect(m.badge.state == .needsAttention)
        #expect(m.badge.count == 1)
        #expect(m.headline == [NoticeLine(Mark(Symbols.stale, .attention), "Not live: lost the sink",
                                          detail: "the sink did not answer within 10s")])
        // What it last knew is still shown.
        #expect(m.runners.count == 3)
    }

    @Test func aLivePictureHasPlainHeadings() {
        let m = MenuContent(picture(Fixtures.healthAllWell), clock)
        #expect(m.runnersHeading == "Runners")
        #expect(m.runningHeading == "Running now")
        #expect(m.runners[0].activity == "2 running")
        #expect(m.runners[0].mark == Mark(Symbols.runnerUp, .ok))
    }

    @Test func aStalePictureLooksStaleEverywhere() {
        let s = Fixtures.store(health: Fixtures.healthAllWell, runs: Fixtures.runsAllWell)
        s.serveLost("the event stream closed")
        let p = HoardPicture(health: s.health, runs: s.runs, freshness: s.freshness, serve: ready)
        // Twelve minutes on, in the owner's zone.
        let later = ViewClock(now: clock.now.addingTimeInterval(720),
                              timeZone: TimeZone(identifier: "America/Los_Angeles")!)
        let m = MenuContent(p, later)
        #expect(m.runnersHeading == "Runners, as of 06:07 PST")
        #expect(m.runningHeading == "Running now, as of 06:07 PST")
        // Up runners keep their shape, said in the past and drawn quieter.
        #expect(m.runners.map(\.activity) == ["had 2 running", "asleep or off, last seen 06:02 PST", "had 1 running"])
        #expect(m.runners.map(\.mark.symbol) == [Symbols.runnerUp, Symbols.runnerQuiet, Symbols.runnerUp])
        #expect(m.runners.map(\.dimmed) == [true, true, true])
        // Running runs say since when, not a time that keeps growing.
        #expect(m.running.map(\.duration) == ["since 05:55 PST", "since 06:05 PST", "–"])
    }

    @Test func aStalePictureIsAsOfItsNewestNews() throws {
        // A run event came after the snapshot, then the stream was lost.
        let s = Fixtures.store(health: Fixtures.healthAllWell, runs: Fixtures.runsAllWell)
        s.serveLost("the event stream closed")
        var runs = s.runs
        var late = Fixtures.decode(Run.self, Fixtures.runRunningCheck)
        late.key = "k-late"
        late.submitted = try APITime(parsing: "2026-12-15T14:11:58Z")
        late.started = try APITime(parsing: "2026-12-15T14:12:00Z")
        runs.insert(late, at: 0)
        let p = HoardPicture(health: s.health, runs: runs, freshness: s.freshness, serve: ready)
        let m = MenuContent(p, ViewClock(now: clock.now.addingTimeInterval(900), timeZone: clock.timeZone))
        #expect(m.runnersHeading == "Runners, as of 14:12 UTC")
        #expect(m.runningHeading == "Running now, as of 14:12 UTC")
    }

    @Test func aStaleWrongPictureStaysWrongAndCountsTheStaleLine() {
        let s = Fixtures.store(health: Fixtures.healthWrong, runs: Fixtures.runsWrong)
        s.serveLost("the event stream closed")
        let p = HoardPicture(health: s.health, runs: s.runs, freshness: s.freshness, serve: ready)
        let m = MenuContent(p, clock)
        #expect(m.badge.state == .wrong)
        #expect(m.badge.count == 4)
        #expect(m.headline.last == NoticeLine(Mark(Symbols.stale, .attention), "Not live: lost allmyram serve",
                                              detail: "the event stream closed"))
    }

    @Test func allmyramNotFoundSaysSoAndOffersSettings() {
        let p = HoardPicture(health: nil, runs: [], freshness: .waiting, serve: .notFound(searched: "/usr/bin:/bin"))
        let m = MenuContent(p, clock)
        #expect(m.badge.state == .needsAttention)
        #expect(m.badge.count == 1)
        #expect(m.headline.map(\.text) == ["allmyram was not found"])
        #expect(m.headline[0].detail == "Looked in\n/usr/bin\n/bin\nSet where it is in Settings.")
        #expect(m.offersSettings)
        #expect(m.runners.isEmpty)
        #expect(m.runnersEmpty == "Nothing known of the runners yet")
        #expect(m.runningEmpty == "Not known yet")
    }

    @Test func anAppRunFromATemporaryLocationSaysToMoveIt() {
        let p = HoardPicture(health: nil, runs: [], freshness: .waiting, serve: .translocated)
        let m = MenuContent(p, clock)
        #expect(m.badge.state == .needsAttention)
        #expect(m.headline.map(\.text) == ["Move Hoard to Applications"])
        #expect(m.headline[0].detail == "macOS is running Hoard from a temporary location, because it was opened from Downloads or a disk image. Quit Hoard, move it to Applications, then open it from there.")
        #expect(!m.offersSettings)
        #expect(HoardOverview(p, clock).serve == "allmyram serve not started: Hoard must be moved to Applications")
    }

    @Test func aServeThatKeepsExitingSaysWhatItSaid() {
        let serve = ServeCondition(.exited(status: 2, reason: "it exited before it was ready",
                                           said: "allmyram: unknown command \"serve\"", restartIn: .seconds(4)))
        let p = HoardPicture(health: nil, runs: [], freshness: .serveLost("x"), serve: serve)
        let m = MenuContent(p, clock)
        #expect(m.headline == [NoticeLine(Mark(Symbols.stale, .attention), "allmyram serve stopped; starting it again",
                                          detail: "exit status 2: it exited before it was ready. It said: allmyram: unknown command \"serve\"")])
        #expect(!m.offersSettings)
    }

    @Test func aServeThatExitedSilentlyQuotesNothing() {
        let serve = ServeCondition(.exited(status: 2, reason: "it exited before it was ready", said: nil,
                                           restartIn: .seconds(4)))
        let m = MenuContent(HoardPicture(health: nil, runs: [], freshness: .serveLost("x"), serve: serve), clock)
        #expect(m.headline.map(\.detail) == ["exit status 2: it exited before it was ready"])
    }

    @Test func aServeThatCannotStartOffersSettings() {
        let p = HoardPicture(health: nil, runs: [], freshness: .waiting,
                             serve: ServeCondition(.failed("/x/allmyram is not an executable file")))
        let m = MenuContent(p, clock)
        #expect(m.headline.map(\.text) == ["allmyram serve could not be started"])
        // As wrong as Settings says it is.
        #expect(m.headline[0].mark == Mark(Symbols.wrong, .wrong))
        #expect(m.badge.state == .wrong)
        #expect(m.headline[0].detail == "/x/allmyram is not an executable file")
        #expect(m.offersSettings)
    }

    @Test func aChildThatCouldNotBeLaunchedOffersSettingsAndSaysItIsTriedAgain() {
        let serve = ServeCondition(.exited(status: -1, reason: "/x/allmyram could not be started: bad CPU type",
                                           said: nil, restartIn: .seconds(2)))
        let m = MenuContent(HoardPicture(health: nil, runs: [], freshness: .waiting, serve: serve), clock)
        #expect(m.headline.map(\.text) == ["allmyram serve could not be started"])
        #expect(m.headline[0].detail == "/x/allmyram could not be started: bad CPU type\nTrying again, 2s apart.")
        #expect(m.headline[0].mark == Mark(Symbols.wrong, .wrong))
        #expect(m.offersSettings)
        let o = HoardOverview(HoardPicture(health: nil, runs: [], freshness: .waiting, serve: serve), clock)
        #expect(o.serve == "allmyram serve could not be started; trying again")
    }

    @Test func aSinkLostAtStartIsOneLineNotTwo() {
        // GET /v1/hoard said the sink did not answer, and so did the stream.
        let h = Fixtures.health(verdict: "attention",
                                problems: [("attention", "alpha's certificate expires in 3 days"),
                                           ("attention", "the sink did not answer: no route to host")],
                                runners: [Fixtures.runner("alpha", state: nil, lastHeartbeat: nil, age: nil, hoardable: nil)],
                                sinkAnswered: false, sinkError: "no route to host")
        let s = HoardStore()
        _ = s.applyHealth(Fixtures.decode(Health.self, h), asked: s.beginHealth())
        s.apply(Fixtures.event("disconnected", #""error":"no route to host","sink":{"name":"collector","asked":true,"answered":false,"day_key_busy":false,"error":"no route to host"}"#))
        let m = MenuContent(HoardPicture(health: s.health, runs: [], freshness: s.freshness, serve: ready), clock)
        #expect(m.headline.map(\.text) == ["alpha's certificate expires in 3 days", "Not live: lost the sink"])
        #expect(m.badge.count == 2)
        // While the picture is live the sink's problem is the only line for it.
        let live = MenuContent(HoardPicture(health: s.health, runs: [], freshness: .live, serve: ready), clock)
        #expect(live.headline.map(\.text) == ["alpha's certificate expires in 3 days", "the sink did not answer: no route to host"])
        // A stream lost for another reason than the query leaves both said.
        s.apply(Fixtures.event("disconnected", #""error":"too many followers","sink":{"name":"collector","asked":true,"answered":false,"day_key_busy":false,"error":"too many followers"}"#))
        let both = MenuContent(HoardPicture(health: s.health, runs: [], freshness: s.freshness, serve: ready), clock)
        #expect(both.headline.map(\.text) == ["alpha's certificate expires in 3 days",
                                              "the sink did not answer: no route to host", "Not live: lost the sink"])
    }

    @Test func beforeAnyPictureANewServeIsStartingNotLost() {
        // HoardSession marks the store lost when a serve is ready, so a
        // later serve's picture is known to be old until its snapshot.
        let p = HoardPicture(health: nil, runs: [], freshness: .serveLost("waiting for the new serve's first snapshot"),
                             serve: ready)
        let m = MenuContent(p, clock)
        #expect(m.headline == [NoticeLine(Mark(Symbols.waiting, .attention), "Starting allmyram serve…")])
    }

    @Test func aLaptopWithNoSinkIsOnePlainLineAndNotCounted() {
        let noSink = Fixtures.decode(Health.self, Fixtures.health(verdict: "ok", problems: [], runners: []))
        let s = HoardStore()
        var h = noSink
        h.sink.status = Fixtures.decode(SinkStatus.self,
            #"{"asked":false,"answered":false,"day_key_busy":false,"skipped":"the laptop has no sink"}"#)
        _ = s.applyHealth(h, asked: s.beginHealth())
        s.apply(Fixtures.event("disconnected", #""error":"the laptop has no sink","sink":{"asked":false,"answered":false,"day_key_busy":false,"skipped":"the laptop has no sink"}"#))
        let p = HoardPicture(health: s.health, runs: [], freshness: s.freshness, serve: ready)
        let m = MenuContent(p, clock)
        let line = NoticeLine(Mark(Symbols.noSink, .neutral), "This laptop has no sink: showing its own runs only")
        #expect(m.headline == [line])
        #expect(m.badge.state == .allWell)
        #expect(m.badge.count == nil)
        #expect(Verdicts.lines(p).isEmpty)
        #expect(Verdicts.notLive(p) == nil)
        #expect(HoardOverview(p, clock).headline == [line])
        #expect(m.runnersHeading == "Runners")
        // The headline says why once; nothing below repeats it.
        // A run just sent is started, not known to run: none is said to.
        #expect(m.runningEmpty == "No run known to be running")
        #expect(HoardOverview(p, clock).sink == nil)
        // Nor a sink row from a Health held from before the sink was removed.
        let before = Fixtures.store(health: Fixtures.healthAllWell, runs: [])
        before.apply(Fixtures.event("disconnected", #""error":"the laptop has no sink","sink":{"asked":false,"answered":false,"day_key_busy":false,"skipped":"the laptop has no sink"}"#))
        #expect(HoardOverview(HoardPicture(health: before.health, runs: [], freshness: before.freshness, serve: ready), clock).sink == nil)
        // Its own shape.
        #expect(Symbols.all.filter { $0 == Symbols.noSink }.count == 1)
    }

    @Test func waitingForTheFirstPicture() {
        let p = HoardPicture(health: nil, runs: [], freshness: .waiting, serve: ready)
        #expect(MenuContent(p, clock).headline.map(\.text) == ["Waiting for the hoard's first picture"])
        let starting = HoardPicture(health: nil, runs: [], freshness: .waiting, serve: .starting)
        #expect(MenuContent(starting, clock).headline.map(\.text) == ["Starting allmyram serve…"])
    }

    @Test func runnersSayWhatEachIsDoing() {
        let m = MenuContent(picture(Fixtures.healthWrong, runs: Fixtures.runsWrong), clock)
        #expect(m.runners.map(\.name) == ["alpha", "bravo", "charlie"])
        #expect(m.runners[0].mark == Mark(Symbols.runnerUp, .ok))
        #expect(m.runners[0].activity == "2 running")
        #expect(m.runners[0].memory == "41 GiB hoardable")
        #expect(m.runners[1].mark == Mark(Symbols.runnerQuiet, .neutral))
        #expect(m.runners[1].activity == "asleep or off, last seen 14:02 UTC")
        #expect(m.runners[1].memory == nil)
        #expect(m.runners[2].mark == Mark(Symbols.runnerLost, .wrong))
        #expect(m.runners[2].activity == "lost, 1 run in flight when last seen 13:58 UTC")
    }

    @Test func theMemoryShownIsWhatIsLeftForNewJobs() {
        let busy = Fixtures.decode(RunnerHealth.self, Fixtures.runner("alpha", state: "up", hoardable: 54 << 30, available: 6 << 30))
        #expect(RunnerLine(busy, sinkAnswered: true, clock).memory == "6 GiB hoardable")
        let older = Fixtures.decode(RunnerHealth.self, Fixtures.runner("alpha", state: "up", hoardable: 54 << 30, available: .some(nil)))
        #expect(RunnerLine(older, sinkAnswered: true, clock).memory == nil)
    }

    @Test func anIdleRunnerAndOneTheSinkSaidNothingOf() {
        let r = Fixtures.decode(RunnerHealth.self, Fixtures.runner("charlie", state: "up", hoardable: 12 << 30))
        #expect(RunnerLine(r, sinkAnswered: true, clock).activity == "idle")
        let unheard = Fixtures.decode(RunnerHealth.self, Fixtures.runner("charlie", state: nil, lastHeartbeat: nil, age: nil, hoardable: nil))
        #expect(RunnerLine(unheard, sinkAnswered: false, clock).activity == "no word: the sink did not answer")
        #expect(RunnerLine(unheard, sinkAnswered: false, clock).mark.symbol == Symbols.runnerUnheard)
        // A young sink that answered but has not heard from it yet.
        #expect(RunnerLine(unheard, sinkAnswered: true, clock).activity == "not heard from yet")
    }

    @Test func runningNowIsTheLongestRunningFirstThenRunsFromElsewhere() {
        let m = MenuContent(picture(Fixtures.healthAllWell), clock)
        #expect(m.running.map(\.repo) == ["example", "toolkit", ""])
        #expect(m.running.map(\.command) == ["just check", "just test-linux", "sent from elsewhere"])
        #expect(m.running.map(\.duration) == ["12m", "2m", "–"])
        #expect(m.running.map(\.runner) == ["alpha", "alpha", "charlie"])
        #expect(m.running[2].elsewhere)
        #expect(m.running[2].words == "sent from elsewhere, running on charlie")
        #expect(m.runningEmpty == nil)
    }

    /// As the run list's Duration column says it; while the picture is not
    /// live, by when the run was last heard from.
    @Test func aRunPastItsUsualTimeSaysTheUsualTimeBesideItsDuration() {
        let m = MenuContent(picture(Fixtures.healthAllWell, runs: Fixtures.runsWithOneLong), clock)
        let long = m.running.first { $0.id == "k-e2e" }
        #expect(long?.duration == "36m")
        #expect(long?.usual == "(usually 2m)")
        #expect(long?.words == "example: just app-e2e, running on bravo, 36m (usually 2m)")
        #expect(m.running.filter { $0.id != "k-e2e" }.allSatisfy { $0.usual == nil })
        let s = Fixtures.store(health: Fixtures.healthAllWell, runs: Fixtures.runsWithOneLong)
        s.serveLost("gone")
        let stale = MenuContent(HoardPicture(health: s.health, runs: s.runs, freshness: s.freshness, serve: ready), clock)
        #expect(stale.running.first { $0.id == "k-e2e" }.map { "\($0.duration) \($0.usual ?? "")" } == "since 13:31 UTC (usually 2m)")
    }

    @Test func aRunOfUnknownFateSaysSinceWhen() {
        let m = MenuContent(picture(Fixtures.healthWrong, runs: Fixtures.runsWrong), clock)
        let unknown = m.running.first { $0.id == "k-build" }
        #expect(unknown?.duration == "since 13:58 UTC")
        #expect(unknown?.mark.symbol == Symbols.unknown)
    }

    @Test func nothingRunning() {
        let idle = Fixtures.health(verdict: "ok", problems: [], runners: [Fixtures.runner("alpha", state: "up")])
        let m = MenuContent(picture(idle, runs: [Fixtures.runPassed]), clock)
        #expect(m.running.isEmpty)
        #expect(m.runningEmpty == "Nothing running")
    }

    @Test func noRunningRunsKnownWhileRunnersListSomeSaysSo() {
        // The snapshot has come and lists active runs; their run events and
        // the run list have not.
        let m = MenuContent(picture(Fixtures.healthAllWell, runs: []), clock)
        #expect(m.running.isEmpty)
        #expect(m.runningEmpty == "Runs listed by runners, not known here yet")
        let h = Fixtures.health(verdict: "attention", problems: [("attention", "the sink did not answer: busy")],
                                runners: [Fixtures.runner("alpha", state: nil, lastHeartbeat: nil, age: nil, hoardable: nil)],
                                sinkAnswered: false, sinkError: "busy")
        #expect(MenuContent(picture(h, runs: []), clock).runningEmpty == "Not known: busy")
        let noSink = Fixtures.decode(Health.self, Fixtures.health(verdict: "ok", problems: [], runners: []))
        var p = picture(Fixtures.healthAllWell, runs: [])
        p.health = noSink
        p.health?.sink.status = Fixtures.decode(SinkStatus.self,
            #"{"asked":false,"answered":false,"day_key_busy":false,"skipped":"the laptop has no sink"}"#)
        #expect(MenuContent(p, clock).runningEmpty == "Not known: the laptop has no sink")
    }

    @Test func nothingRunningIsSaidOnlyOfALivePicture() {
        let idle = Fixtures.health(verdict: "ok", problems: [], runners: [Fixtures.runner("alpha", state: "up")])
        let s = Fixtures.store(health: idle, runs: [])
        s.apply(Fixtures.event("disconnected", #""error":"the sink did not answer within 10s""#))
        let lost = HoardPicture(health: s.health, runs: [], freshness: s.freshness, serve: ready)
        #expect(MenuContent(lost, clock).runningEmpty == "Not known: the sink did not answer within 10s")
        s.serveLost("gone")
        let stale = HoardPicture(health: s.health, runs: [], freshness: s.freshness, serve: ready)
        #expect(MenuContent(stale, clock).runningEmpty == "Nothing running when last known")
    }

    @Test func everySymbolExists() {
        for s in Symbols.all {
            #expect(NSImage(systemSymbolName: s, accessibilityDescription: nil) != nil, "no SF Symbol \(s)")
        }
    }
}
