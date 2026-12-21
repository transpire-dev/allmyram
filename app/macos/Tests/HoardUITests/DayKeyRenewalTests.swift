// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import HoardFixtures
import HoardKit
import Synchronization
import Testing
@testable import HoardUI

/// Renewing the day key from Hoard: the model's state and words, with a
/// stand-in for `allmyram renew-day-key`, and what the Hoard tab, the menu
/// and the Runs tab say when the day key has ended.
@MainActor
@Suite struct DayKeyRenewalTests {
    let clock = Fixtures.clock
    let ready = ServeCondition.ready(version: "v0.9.0")

    /// Stands in for `allmyram renew-day-key`: counts its runs, waits at
    /// `gate` when one is given, then fails with `error` or succeeds.
    final class FakeRenew: Sendable {
        let calls = Mutex(0)
        let error: String?
        let gate: Gate?

        init(error: String? = nil, gate: Gate? = nil) {
            self.error = error
            self.gate = gate
        }

        var count: Int { calls.withLock { $0 } }

        func run() async throws {
            calls.withLock { $0 += 1 }
            await gate?.wait()
            if let error { throw CLILinkError(error) }
        }
    }

    func model(_ fake: FakeRenew) -> DayKeyRenewal {
        DayKeyRenewal(renew: { try await fake.run() })
    }

    static let waiting = NoticeLine(Mark(Symbols.waiting, .neutral), "Waiting for the owner key to approve a new day key…")

    // MARK: the model

    @Test func idleItOffersARenewalAndSaysNothing() {
        let m = model(FakeRenew())
        #expect(m.status == DayKeyRenewal.Status(available: true, renewing: false, lines: []))
        #expect(m.status.canRenew)
    }

    @Test func withNoAllmyramInsideHoardItOffersNothingAndRunsNothing() {
        let m = DayKeyRenewal(renew: nil)
        #expect(m.status == .unavailable)
        #expect(!m.status.canRenew)
        #expect(m.start() == nil)
    }

    @Test func whileItRunsItSaysItIsWaitingForTheOwnerKeyAndASecondPressDoesNothing() async {
        let gate = Gate()
        let fake = FakeRenew(gate: gate)
        let m = model(fake)
        var renewed = 0
        m.onRenewed = { renewed += 1 }
        let task = m.start()
        #expect(task != nil)
        #expect(m.status == DayKeyRenewal.Status(available: true, renewing: true, lines: [Self.waiting]))
        #expect(!m.status.canRenew)
        #expect(m.start() == nil)
        while gate.waiting == 0 { await Task.yield() }
        gate.open()
        await task?.value
        #expect(fake.count == 1)
        #expect(renewed == 1)
        #expect(m.status == DayKeyRenewal.Status(available: true, renewing: false, lines: []))
    }

    @Test func aFailureSaysTheDayKeyWasNotRenewedWithTheCLIsReasonUntilTheNextAttempt() async {
        let reason = "allmyram renew-day-key: the owner key's agent refused to sign"
        let m = model(FakeRenew(error: reason))
        var renewed = 0
        m.onRenewed = { renewed += 1 }
        await m.start()?.value
        #expect(renewed == 0)
        let failed = [NoticeLine(Mark(Symbols.wrong, .wrong), "The day key was not renewed", detail: reason)]
        #expect(m.status.lines == failed)
        #expect(m.status.canRenew)

        // The next attempt drops the failure while it runs.
        let retry = m.start()
        #expect(m.status.lines == [Self.waiting])
        await retry?.value
        #expect(m.status.lines == failed, "the stand-in fails again, so the failure is back")
    }

    @Test func aTimeoutReadsInMinutes() async {
        let m = model(FakeRenew(error: "allmyram renew-day-key did not finish within 5 minutes"))
        await m.start()?.value
        #expect(m.status.lines.first?.detail == "allmyram renew-day-key did not finish within 5 minutes")
    }

    /// The CLI renews early at a terminal with under owner.EarlyRenewal
    /// left; the menu offers it in the same window, and once it has ended.
    @Test func itIsDueWithinEightHoursOfTheEndAndAfter() {
        let now = clock.now
        func cert(_ seconds: TimeInterval) -> Cert {
            Fixtures.decode(Cert.self, Fixtures.cert(APITime(nanosecondsSinceEpoch: (Fixtures.now.seconds + Int64(seconds)) * 1_000_000_000).text, daysLeft: 0))
        }
        #expect(DayKeyRenewal.isDue(cert(-60), now: now))
        #expect(DayKeyRenewal.isDue(cert(8 * 3600 - 1), now: now))
        #expect(!DayKeyRenewal.isDue(cert(8 * 3600), now: now))
        #expect(!DayKeyRenewal.isDue(cert(20 * 3600), now: now))
        #expect(!DayKeyRenewal.isDue(Fixtures.decode(Cert.self, Fixtures.cert(nil, daysLeft: nil)), now: now))
    }

    // MARK: the menu

    func picture(_ s: HoardStore) -> HoardPicture {
        HoardPicture(health: s.health, runs: s.runs, freshness: s.freshness, serve: ready)
    }

    @Test func theMenuOffersARenewalOnlyWithinEightHoursOfTheDayKeysEnd() {
        let available = DayKeyRenewal.Status(available: true, renewing: false, lines: [])
        let soon = picture(Fixtures.store(health: Fixtures.healthDayKeyEndsSoon, runs: Fixtures.runsAllWell))
        #expect(MenuContent(soon, clock, renewal: available).offersDayKeyRenewal)
        #expect(!MenuContent(soon, clock, renewal: .unavailable).offersDayKeyRenewal)
        let later = picture(Fixtures.store(health: Fixtures.healthAllWell, runs: Fixtures.runsAllWell))
        #expect(!MenuContent(later, clock, renewal: available).offersDayKeyRenewal)
        #expect(MenuContent(picture(Fixtures.storeDayKeyEnded()), clock, renewal: available).offersDayKeyRenewal)
    }

    @Test func theMenuShowsTheRenewalsLinesWhereItOffersIt() {
        let soon = picture(Fixtures.store(health: Fixtures.healthDayKeyEndsSoon, runs: Fixtures.runsAllWell))
        let failed = [NoticeLine(Mark(Symbols.wrong, .wrong), "The day key was not renewed", detail: "allmyram renew-day-key: refused")]
        let m = MenuContent(soon, clock, renewal: DayKeyRenewal.Status(available: true, renewing: false, lines: failed))
        #expect(m.renewalLines == failed)
        let renewing = MenuContent(soon, clock, renewal: DayKeyRenewal.Status(available: true, renewing: true, lines: [Self.waiting]))
        #expect(renewing.renewalLines == [Self.waiting])
        #expect(!renewing.canRenewDayKey)
        let later = picture(Fixtures.store(health: Fixtures.healthAllWell, runs: Fixtures.runsAllWell))
        #expect(MenuContent(later, clock, renewal: DayKeyRenewal.Status(available: true, renewing: false, lines: failed)).renewalLines == [])
    }

    // MARK: an ended day key, everywhere

    static let ended = NoticeLine(Mark(Symbols.wrong, .wrong), "Not live: the day key has ended",
                                  detail: "It ended at 09:00 UTC. Until it is renewed Hoard can't reach the sink, "
                                      + "so what it shows is not live and lacks the sink's figures.")

    /// Nothing Hoard shows for an ended day key sends the owner to a terminal.
    func expectNoTerminal(_ lines: [NoticeLine], sourceLocation: SourceLocation = #_sourceLocation) {
        for l in lines {
            let words = l.text + " " + (l.detail ?? "")
            #expect(!words.contains("terminal") && !words.contains("`") && !words.contains("renew-day-key"),
                    "\(words)", sourceLocation: sourceLocation)
        }
    }

    @Test func theMenuSaysOnceThatTheDayKeyHasEndedAndOffersTheRenewal() {
        let m = MenuContent(picture(Fixtures.storeDayKeyEnded()), clock,
                            renewal: DayKeyRenewal.Status(available: true, renewing: false, lines: []))
        #expect(m.headline == [Self.ended])
        #expect(m.badge.state == .wrong)
        #expect(m.badge.count == 1)
        #expect(m.offersDayKeyRenewal)
        expectNoTerminal(m.headline)
    }

    @Test func theHoardTabSaysItAtTheHeadAndLeavesTheWhenToTheDayKeysRow() {
        let o = HoardOverview(picture(Fixtures.storeDayKeyEnded()), clock, app: nil,
                              renewal: DayKeyRenewal.Status(available: true, renewing: false, lines: []))
        #expect(o.headline == [NoticeLine(Mark(Symbols.wrong, .wrong), "Not live: the day key has ended")])
        #expect(o.dayKey?.words == "ended 09:00 UTC")
        #expect(o.dayKey?.mark == Mark(Symbols.wrong, .wrong))
        #expect(o.renewal.canRenew)
        #expect(o.sink?.words == "could not be asked")
        expectNoTerminal(o.headline)
    }

    @Test func theHoardTabOffersTheRenewalWheneverHoardCanRun() {
        let s = Fixtures.store(health: Fixtures.healthAllWell, runs: Fixtures.runsAllWell)
        let o = HoardOverview(picture(s), clock, app: nil, renewal: DayKeyRenewal.Status(available: true, renewing: false, lines: []))
        #expect(o.renewal.available)
        #expect(!HoardOverview(picture(s), clock, app: nil).renewal.available)
    }

    func app(_ store: HoardStore, renewal: DayKeyRenewal) -> AppModel {
        let m = AppModel(store: store, settings: SettingsModel(path: "", environmentPATH: nil, home: "/nonexistent"),
                         dayKeyRenewal: renewal, actions: { nil })
        m.link = FixedLink.ready
        return m
    }

    @Test func theRunsTabSaysItOnceWithTheRenewalAndNoTerminal() {
        let m = app(Fixtures.storeDayKeyEnded(), renewal: model(FakeRenew()))
        #expect(m.runsNotice(clock) == Self.ended)
        #expect(m.runsWarnings == [])
        #expect(m.runsRenewal == DayKeyRenewal.Status(available: true, renewing: false, lines: []))
        expectNoTerminal([m.runsNotice(clock)].compactMap { $0 })
    }

    @Test func theRunsTabOffersNoRenewalWhenHoardCannotRunOne() {
        let m = app(Fixtures.storeDayKeyEnded(), renewal: DayKeyRenewal(renew: nil))
        #expect(m.runsNotice(clock) == Self.ended)
        #expect(m.runsRenewal == nil)
    }

    /// Any other reason the sink was lost reads as before.
    @Test func anotherCauseKeepsBothRunsTabNoticesAsTheyWere() {
        let s = Fixtures.store(health: Fixtures.healthAllWell, runs: Fixtures.runsAllWell)
        s.apply(Fixtures.event("disconnected", #""error":"the sink did not answer within 10s","sink":{"name":"collector","asked":true,"answered":false,"day_key_busy":false,"error":"the sink did not answer within 10s"}"#))
        s.beginRunList()
        s.applyRunList(Fixtures.decode(RunList.self, #"{"runs":[],"ledger":{"skipped_lines":0,"unread_files":[]},"sink":{"name":"collector","asked":true,"answered":false,"day_key_busy":false,"error":"the sink did not answer within 10s"}}"#))
        let m = app(s, renewal: model(FakeRenew()))
        #expect(m.runsNotice(clock) == NoticeLine(Mark(Symbols.stale, .attention), "Not live: lost the sink",
                                                  detail: "the sink did not answer within 10s"))
        #expect(m.runsWarnings == ["Without the sink's figures: the sink did not answer within 10s."])
        #expect(m.runsRenewal == nil)
    }

    /// The words alone decide nothing: a status without day_key_ended is
    /// shown as serve said it.
    @Test func theSentenceAloneIsNotTakenForAnEndedDayKey() {
        let s = Fixtures.store(health: Fixtures.healthAllWell, runs: Fixtures.runsAllWell)
        let e = Fixtures.dayKeyEndedError
        s.apply(Fixtures.event("disconnected", #""error":"\#(e)","sink":{"name":"collector","asked":true,"answered":false,"day_key_busy":false,"error":"\#(e)"}"#))
        let m = app(s, renewal: model(FakeRenew()))
        #expect(m.runsNotice(clock)?.text == "Not live: lost the sink")
    }

    /// A run's output, JSON or cancel that serve could not get because the
    /// day key ended says so in Hoard's words; any other refusal keeps
    /// serve's.
    @Test func aRunsDetailSaysTheDayKeyHasEndedInHoardsWords() {
        let words = RunDetailModel.words(APIError.dayKeyEnded(502, Fixtures.dayKeyEndedError))
        #expect(words == "The day key has ended, so Hoard can't reach the sink or the runner. "
            + "Renew it with Renew Day Key, on the Hoard tab or in the menu.")
        expectNoTerminal([NoticeLine(Mark(Symbols.wrong, .wrong), words)])
        #expect(RunDetailModel.words(APIError.status(502, "the sink did not answer within 10s")) == "the sink did not answer within 10s")
    }

    /// A live picture whose sink is then lost to the ended day key: the
    /// menu's Running now and the Hoard tab's sink row say nothing of a
    /// terminal, and the sink row no longer says it answered.
    @Test func aLivePictureLostToTheEndedDayKeySaysItOnceEverywhere() {
        let s = Fixtures.store(health: Fixtures.healthAllWell, runs: [Fixtures.runPassed])
        let e = Fixtures.dayKeyEndedError
        s.apply(Fixtures.event("disconnected", #""error":"\#(e)","sink":{"name":"collector","asked":true,"answered":false,"day_key_busy":false,"day_key_ended":true,"error":"\#(e)"}"#))
        let p = picture(s)
        let m = MenuContent(p, clock, renewal: DayKeyRenewal.Status(available: true, renewing: false, lines: []))
        #expect(m.headline.map(\.text) == ["Not live: the day key has ended"])
        #expect(m.runningEmpty == "Not known")
        let o = HoardOverview(p, clock, app: nil)
        #expect(o.sink?.words == "could not be asked")
        #expect(o.sink?.mark == Mark(Symbols.attention, .attention))
        #expect(o.sink?.cert.words == "29 days left, ends 2027-01-14 00:00 UTC")
    }

    @Test func theMenusRunningNowSaysNothingOfATerminalWhenItOpensOnAnEndedDayKey() {
        let m = MenuContent(picture(Fixtures.storeDayKeyEnded()), clock)
        #expect(m.runningEmpty == "Not known")
    }

    /// The newest word from serve decides: once the stream is lost to
    /// another cause, an older Health's ended day key no longer speaks.
    @Test func aLaterLossToAnotherCauseIsNotBlamedOnTheDayKey() {
        let s = Fixtures.storeDayKeyEnded()
        s.apply(Fixtures.event("disconnected", #""error":"no route to host","sink":{"name":"collector","asked":true,"answered":false,"day_key_busy":false,"error":"no route to host"}"#))
        let p = picture(s)
        #expect(!p.dayKeyEnded)
        #expect(Verdicts.notLive(p, clock)?.text == "Not live: lost the sink")
        let m = MenuContent(p, clock, renewal: DayKeyRenewal.Status(available: true, renewing: false, lines: []))
        #expect(m.headline.map(\.text) == ["Not live: lost the sink"])
        expectNoTerminal(m.headline)
    }

    /// With serve lost, the Runs tab says so; the run list's sink, lost to
    /// the ended day key, is said in Hoard's words under it.
    @Test func withServeLostTheRunListsEndedDayKeyIsSaidInHoardsWords() {
        let s = Fixtures.storeDayKeyEnded()
        s.serveLost("the event stream closed")
        let m = app(s, renewal: model(FakeRenew()))
        #expect(m.runsNotice(clock)?.text == "Not live: lost allmyram serve")
        #expect(m.runsWarnings == ["Without the sink's figures: the day key has ended."])
    }

    @Test func aRenewalStartedFromTheRunsTabShowsItsStateThere() async {
        let renewal = model(FakeRenew(error: "allmyram renew-day-key: refused"))
        let m = app(Fixtures.storeDayKeyEnded(), renewal: renewal)
        await renewal.start()?.value
        #expect(m.runsRenewal?.lines == [NoticeLine(Mark(Symbols.wrong, .wrong), "The day key was not renewed",
                                                    detail: "allmyram renew-day-key: refused")])
    }
}
