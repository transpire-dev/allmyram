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
        // Renewed shows until the next attempt starts, for a UI test that
        // can't see a renewal too quick to watch.
        #expect(m.status == DayKeyRenewal.Status(available: true, renewing: false, lines: [], renewed: true))
        let again = m.start()
        #expect(!m.status.renewed)
        await again?.value
        #expect(m.status.renewed)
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

    /// A setup that names no agent for the owner key leaves the CLI to the
    /// agent macOS gave Hoard. When that renewal fails, the owner reads
    /// Hoard's words, with the terminal command as code, then the CLI's
    /// reason, which may be something else: a declined approval, a
    /// timeout, a file Hoard can't use.
    @Test func aFailureWithNoAgentNamedSendsTheOwnerToTheAgentsTerminal() async {
        let cli = "allmyram renew-day-key: the ssh-agent does not hold the owner key. If it is lost, make a new key and run `allmyram init --new-owner --owner-key SHA256:...`"
        let m = DayKeyRenewal(renew: { throw DayKeyRenewalFailure(reason: cli, setupNamesAgent: false) })
        await m.start()?.value
        let line = NoticeLine(Mark(Symbols.wrong, .wrong), "The day key was not renewed", commands: CodeText([
            .words("This laptop's setup names no ssh-agent for the owner key, so Hoard's renewal uses the one macOS "
                + "gave it, which may not hold the key. If the reason below is about the agent or the key, run "),
            .command("allmyram renew-day-key"),
            .words(" in a terminal whose "), .command("SSH_AUTH_SOCK"),
            .words(" is the agent that holds the owner key.\n"),
            .words(cli),
        ]))
        #expect(m.status.lines == [line])
        #expect(!m.status.renewed)
        // The CLI's reason follows as plain words, as it gave it: its
        // backticks are kept, never read as code.
        #expect(m.status.lines.first?.detailCommands?.parts.last == .words(cli))
    }

    /// A setup that names the agent: the CLI's reason, as it said it.
    @Test func aFailureWithTheAgentNamedSaysTheCLIsReason() async {
        let reason = "allmyram renew-day-key: reach the ssh-agent at /tmp/agent.sock: no such file or directory"
        let m = DayKeyRenewal(renew: { throw DayKeyRenewalFailure(reason: reason, setupNamesAgent: true) })
        await m.start()?.value
        #expect(m.status.lines == [NoticeLine(Mark(Symbols.wrong, .wrong), "The day key was not renewed", detail: reason)])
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
        #expect(m.runsNotice(clock) == nil)
        #expect(m.runsDayKeyLine(clock) == Self.ended)
        #expect(m.runsWarnings == [])
        #expect(m.runsRenewal == DayKeyRenewal.Status(available: true, renewing: false, lines: []))
        expectNoTerminal([m.runsDayKeyLine(clock)].compactMap { $0 })
    }

    /// `said`, then how to renew it at a terminal, for a Hoard with no
    /// allmyram inside.
    static func renewAtATerminal(_ said: String) -> CodeText {
        CodeText([.words(said + " Renew it by running "), .command("allmyram renew-day-key"), .words(" in a terminal.")])
    }

    /// With no allmyram inside Hoard nothing offers Renew Day Key, so the
    /// Runs tab and the menu name the command that renews it.
    @Test func withNoAllmyramInsideHoardTheCommandIsNamed() {
        let m = app(Fixtures.storeDayKeyEnded(), renewal: DayKeyRenewal(renew: nil))
        let said = NoticeLine(Mark(Symbols.wrong, .wrong), "Not live: the day key has ended", commands: Self.renewAtATerminal(Self.ended.detail!))
        #expect(m.runsDayKeyLine(clock) == said)
        #expect(m.runsRenewal == nil)
        #expect(MenuContent(picture(Fixtures.storeDayKeyEnded()), clock, renewal: .unavailable).headline == [said])
        // The Hoard tab's day key row has no button, so its head says it all.
        #expect(HoardOverview(picture(Fixtures.storeDayKeyEnded()), clock, app: nil).headline == [said])
        // The run list's sink, with serve lost.
        let lost = Fixtures.storeDayKeyEnded()
        lost.serveLost("the event stream closed")
        #expect(app(lost, renewal: DayKeyRenewal(renew: nil)).runsDayKeyLine(clock)
            == NoticeLine(Mark(Symbols.attention, .attention), "Without the sink's figures: the day key has ended.",
                          commands: CodeText([.words("Renew it by running "), .command("allmyram renew-day-key"),
                                              .words(" in a terminal.")])))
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
        #expect(m.runsDayKeyLine(clock) == nil)
        #expect(m.runsRenewal == nil)
    }

    /// The words alone decide nothing: a status without day_key_problem is
    /// shown as serve said it.
    @Test func theSentenceAloneIsNotTakenForAnEndedDayKey() {
        let s = Fixtures.store(health: Fixtures.healthAllWell, runs: Fixtures.runsAllWell)
        let e = Fixtures.dayKeyEndedError
        s.apply(Fixtures.event("disconnected", #""error":"\#(e)","sink":{"name":"collector","asked":true,"answered":false,"day_key_busy":false,"error":"\#(e)"}"#))
        let m = app(s, renewal: model(FakeRenew()))
        #expect(m.runsNotice(clock)?.text == "Not live: lost the sink")
        #expect(m.runsDayKeyLine(clock) == nil)
    }

    /// A run's output, JSON or cancel that serve could not get because of
    /// the day key says so in Hoard's words; any other refusal keeps
    /// serve's. With no allmyram inside Hoard, the command is named.
    @Test func aRunsDetailSaysWhatIsWrongWithTheDayKeyInHoardsWords() {
        let words = RunDetailModel.words(APIError.dayKey(.ended, 502, Fixtures.dayKeyEndedError))
        #expect(words == CodeText([.words("The day key has ended, so Hoard can't reach the sink or the runner. "
            + "Renew it with Renew Day Key, on the Hoard tab or in the menu.")]))
        expectNoTerminal([NoticeLine(Mark(Symbols.wrong, .wrong), words.plain)])
        #expect(RunDetailModel.words(APIError.dayKey(.missing, 502, "the laptop has no day key yet")).plain
            .hasPrefix("This laptop has no day key yet, so Hoard can't reach the sink or the runner."))
        #expect(RunDetailModel.words(APIError.status(502, "the sink did not answer within 10s")) == "the sink did not answer within 10s")
        #expect(RunDetailModel.words(APIError.dayKey(.ended, 502, Fixtures.dayKeyEndedError), hoardRenews: false)
            == Self.renewAtATerminal("The day key has ended, so Hoard can't reach the sink or the runner."))
    }

    /// A cancel refused for the day key, with no allmyram inside Hoard: the
    /// command under the lead, as code.
    @Test func aRefusalNamingTheCommandShowsItAsCode() {
        let why = RunDetailModel.words(APIError.dayKey(.ended, 502, Fixtures.dayKeyEndedError), hoardRenews: false)
        #expect(RunDetailModel.failure("Could not cancel", why) == NoticeLine(Mark(Symbols.wrong, .wrong), "Could not cancel", commands: why))
        #expect(RunDetailModel.failure("Could not cancel", "refused") == NoticeLine(Mark(Symbols.wrong, .wrong), "Could not cancel: refused"))
    }

    /// The app model tells a run's details whether Hoard renews the day
    /// key: with no allmyram inside it, a refused cancel names the command.
    @Test func aRunsDetailKnowsWhetherHoardRenewsTheDayKey() async {
        for renews in [true, false] {
            let api = FixedActions(cancelError: .dayKey(.ended, 502, Fixtures.dayKeyEndedError))
            let m = AppModel(store: Fixtures.store(health: Fixtures.healthAllWell, runs: [Fixtures.runRunningCheck]),
                             settings: SettingsModel(path: "", environmentPATH: nil, home: "/nonexistent"),
                             dayKeyRenewal: renews ? model(FakeRenew()) : DayKeyRenewal(renew: nil), actions: { api })
            let run = Fixtures.decode(Run.self, Fixtures.runRunningCheck)
            m.runs.select(run.key)
            await m.runs.detail?.cancel(run)
            let notice = m.runs.detail?.cancelControls(for: run).notice
            #expect(notice != nil && (notice?.detailCommands != nil) == !renews, "renews: \(renews), \(String(describing: notice))")
        }
    }

    /// A live picture whose sink is then lost to the ended day key: the
    /// menu's Running now and the Hoard tab's sink row say nothing of a
    /// terminal, and the sink row no longer says it answered.
    @Test func aLivePictureLostToTheEndedDayKeySaysItOnceEverywhere() {
        let s = Fixtures.store(health: Fixtures.healthAllWell, runs: [Fixtures.runPassed])
        let e = Fixtures.dayKeyEndedError
        s.apply(Fixtures.event("disconnected", #""error":"\#(e)","sink":{"name":"collector","asked":true,"answered":false,"day_key_busy":false,"day_key_problem":"ended","error":"\#(e)"}"#))
        let p = picture(s)
        let m = MenuContent(p, clock, renewal: DayKeyRenewal.Status(available: true, renewing: false, lines: []))
        #expect(m.headline.map(\.text) == ["Not live: the day key has ended"])
        #expect(m.runningEmpty == "Not known")
        let o = HoardOverview(p, clock, app: nil)
        #expect(o.sink?.words == "could not be asked")
        #expect(o.sink?.mark == Mark(Symbols.attention, .attention))
        #expect(o.sink?.cert.words == "29 days left, ends 2027-01-14 00:00 UTC")
    }

    /// No day key yet, or one whose files can't be used: each in Hoard's
    /// words, and the menu offers the renewal that mends it.
    @Test func aMissingOrBrokenDayKeyIsSaidInHoardsWordsAndOffersTheRenewal() {
        for (problem, text, until) in [("missing", "Not live: this laptop has no day key yet", "Until it has one"),
                                       ("broken", "Not live: the day key can't be used", "Until it is renewed")] {
            let s = Fixtures.store(health: Fixtures.healthAllWell, runs: [Fixtures.runPassed])
            s.apply(Fixtures.event("disconnected", #""error":"the laptop's words","sink":{"name":"collector","asked":true,"answered":false,"day_key_busy":false,"day_key_problem":"\#(problem)","error":"the laptop's words"}"#))
            let m = MenuContent(picture(s), clock, renewal: DayKeyRenewal.Status(available: true, renewing: false, lines: []))
            #expect(m.headline == [NoticeLine(Mark(Symbols.wrong, .wrong), text,
                                              detail: until + " Hoard can't reach the sink, so what it shows is not live and lacks the sink's figures.")])
            #expect(m.offersDayKeyRenewal)
            let runs = app(s, renewal: model(FakeRenew()))
            #expect(runs.runsDayKeyLine(clock)?.text == text)
            #expect(runs.runsNotice(clock) == nil)
            #expect(runs.runsRenewal != nil)
        }
    }

    @Test func theMenusRunningNowSaysNothingOfATerminalWhenItOpensOnAnEndedDayKey() {
        let m = MenuContent(picture(Fixtures.storeDayKeyEnded()), clock)
        #expect(m.runningEmpty == "Not known")
    }

    /// The newest word from serve decides: once the stream is lost to
    /// another cause, the older Health's ended day key is one of its
    /// problems, in Hoard's words, and not why the picture is not live.
    @Test func aLaterLossToAnotherCauseIsNotBlamedOnTheDayKey() {
        let s = Fixtures.storeDayKeyEnded()
        s.apply(Fixtures.event("disconnected", #""error":"no route to host","sink":{"name":"collector","asked":true,"answered":false,"day_key_busy":false,"error":"no route to host"}"#))
        let p = picture(s)
        #expect(p.dayKeyProblem == nil)
        #expect(Verdicts.notLive(p, clock)?.text == "Not live: lost the sink")
        let m = MenuContent(p, clock, renewal: DayKeyRenewal.Status(available: true, renewing: false, lines: []))
        #expect(m.headline.map(\.text) == ["the day key has ended, so the sink could not be asked", "Not live: lost the sink"])
        expectNoTerminal(m.headline)
    }

    /// A loss that says no sink status, as serve's own after a restart,
    /// is newer than the Health too: the day key is not blamed for it.
    @Test func aLossWithNoSinkStatusIsNotBlamedOnTheDayKey() {
        let s = Fixtures.storeDayKeyEnded()
        s.apply(Fixtures.event("disconnected", #""error":"client.json cannot be read""#))
        let p = picture(s)
        #expect(p.dayKeyProblem == nil)
        #expect(Verdicts.notLive(p, clock) == NoticeLine(Mark(Symbols.stale, .attention), "Not live: lost the sink",
                                                         detail: "client.json cannot be read"))
        let m = MenuContent(p, clock, renewal: DayKeyRenewal.Status(available: true, renewing: false, lines: []))
        #expect(m.headline.map(\.text) == ["the day key has ended, so the sink could not be asked", "Not live: lost the sink"])
        let runs = app(s, renewal: model(FakeRenew()))
        #expect(runs.runsNotice(clock)?.text == "Not live: lost the sink")
        // The run list, read before, still lacks the sink's figures for it.
        #expect(runs.runsDayKeyLine(clock)?.text == "Without the sink's figures: the day key has ended.")
    }

    /// A Health whose sink the day key stopped is never dropped without a
    /// line saying so: while the picture is live, or serve is lost, its
    /// problem stays, in Hoard's words, and the head never says all is well.
    @Test func aDayKeyProblemIsNeverDroppedWithoutALineSayingIt() {
        let live = Fixtures.store(health: Fixtures.healthDayKeyEnded, runs: Fixtures.runsAllWell)
        #expect(picture(live).isLive)
        let liveLines = Verdicts.headline(picture(live), clock)
        #expect(liveLines.map(\.text) == ["the day key has ended, so the sink could not be asked"])
        expectNoTerminal(liveLines)

        let lost = Fixtures.storeDayKeyEnded()
        lost.serveLost("the event stream closed")
        let p = HoardPicture(health: lost.health, runs: lost.runs, freshness: lost.freshness, serve: ready)
        #expect(Verdicts.headline(p, clock).map(\.text) == ["the day key has ended, so the sink could not be asked",
                                                              "Not live: lost allmyram serve"])
    }

    /// The kept line names the command when Hoard has no allmyram of its
    /// own, so there is no Renew Day Key to press.
    @Test func aKeptDayKeyProblemNamesTheCommandWhenHoardCannotRenew() {
        let live = Fixtures.store(health: Fixtures.healthDayKeyEnded, runs: Fixtures.runsAllWell)
        #expect(Verdicts.lines(picture(live), clock, hoardRenews: false)
            == [NoticeLine(Mark(Symbols.attention, .attention), "the day key has ended, so the sink could not be asked",
                           commands: CodeText([.words("Renew it by running "), .command("allmyram renew-day-key"),
                                               .words(" in a terminal.")]))])
    }

    /// With serve lost, the Runs tab says so; the run list's sink, not
    /// asked for the ended day key, is the line Renew Day Key goes beside.
    @Test func withServeLostTheRunListsEndedDayKeyIsSaidWithTheRenewal() {
        let s = Fixtures.storeDayKeyEnded()
        s.serveLost("the event stream closed")
        let m = app(s, renewal: model(FakeRenew()))
        #expect(m.runsNotice(clock)?.text == "Not live: lost allmyram serve")
        #expect(m.runsDayKeyLine(clock) == NoticeLine(Mark(Symbols.attention, .attention), "Without the sink's figures: the day key has ended."))
        #expect(m.runsWarnings == [])
        #expect(m.runsRenewal == DayKeyRenewal.Status(available: true, renewing: false, lines: []))
    }

    /// A stream that stays up across the day key's end, as an established
    /// connection does, while a later run list could not ask the sink: the
    /// Runs tab says so once, with Renew Day Key.
    @Test func aLiveStreamWithARunListStoppedByTheDayKeyOffersTheRenewal() {
        let s = Fixtures.store(health: Fixtures.healthAllWell, runs: Fixtures.runsAllWell)
        s.beginRunList()
        s.applyRunList(Fixtures.decode(RunList.self, Fixtures.runListDayKeyEnded([])))
        let m = app(s, renewal: model(FakeRenew()))
        #expect(m.runsLive)
        #expect(m.runsNotice(clock) == nil)
        #expect(m.runsDayKeyLine(clock) == NoticeLine(Mark(Symbols.attention, .attention), "Without the sink's figures: the day key has ended."))
        #expect(m.runsWarnings == [])
        #expect(m.runsRenewal != nil)
    }

    @Test func aRenewalStartedFromTheRunsTabShowsItsStateThere() async {
        let renewal = model(FakeRenew(error: "allmyram renew-day-key: refused"))
        let m = app(Fixtures.storeDayKeyEnded(), renewal: renewal)
        await renewal.start()?.value
        #expect(m.runsRenewal?.lines == [NoticeLine(Mark(Symbols.wrong, .wrong), "The day key was not renewed",
                                                    detail: "allmyram renew-day-key: refused")])
    }
}
