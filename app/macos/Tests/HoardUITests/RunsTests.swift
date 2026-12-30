// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import AppKit
import Foundation
import HoardFixtures
import HoardKit
import SwiftUI
import Testing
@testable import HoardUI

@MainActor
@Suite struct RunsTests {
    let clock = Fixtures.clock
    let store = Fixtures.store(health: Fixtures.healthAllWell, runs: Fixtures.runsAllWell)

    func model(_ actions: FixedActions? = nil) -> RunsModel {
        RunsModel(store: store, actions: { actions })
    }

    func run(_ json: String) -> Run { Fixtures.decode(Run.self, json) }

    @Test func rowsAreNewestFirstWithEveryColumn() {
        let rows = model().rows(clock)
        // A run from elsewhere is placed by when it was last seen.
        #expect(rows.map(\.id) == ["r-00000000000000e1", "k-test", "k-check", "k-fail", "k-pass", "k-bench", "k-oom", "k-lint"])
        let check = rows[2]
        #expect(check.when == "13:54 UTC")
        #expect(check.repo == "example")
        #expect(check.repoPath == "/src/example")
        #expect(check.command == "just check")
        #expect(check.runner == "alpha")
        #expect(check.state == "running")
        #expect(check.mark == Mark(Symbols.running, .active))
        #expect(check.duration == "12m")
        #expect(check.memory == "3.2 GiB now")
    }

    @Test func endedRowsSayHowTheyEnded() {
        let rows = Dictionary(uniqueKeysWithValues: model().rows(clock).map { ($0.id, $0) })
        #expect(rows["k-fail"]?.state == "failed, exit 1")
        #expect(rows["k-fail"]?.mark == Mark(Symbols.failed, .wrong))
        #expect(rows["k-fail"]?.duration == "11m")
        #expect(rows["k-fail"]?.memory == "6.4 GiB")
        #expect(rows["k-pass"]?.state == "passed")
        #expect(rows["k-pass"]?.mark == Mark(Symbols.passed, .ok))
        #expect(rows["k-bench"]?.state == "cancelled")
        #expect(rows["k-bench"]?.command == "just bench --count 10")
        #expect(rows["k-oom"]?.state == "out of memory, exit 137")
        #expect(rows["k-lint"]?.state == "no reply")
        #expect(rows["k-lint"]?.duration == "–")
        #expect(rows["k-lint"]?.memory == "–")
        let elsewhere = rows["r-00000000000000e1"]
        // Said once, in the command column; placed by when it was seen.
        #expect(elsewhere?.repo == "")
        #expect(elsewhere?.command == "sent from elsewhere")
        #expect(elsewhere?.when == "seen 14:06 UTC")
        #expect(elsewhere?.elsewhere == true)
        #expect(elsewhere?.memory == "2 GiB now")
    }

    /// A memory of 0, live or peak, was not measured: a native macOS run
    /// before its first sample, or a peak of 0 from an older serve.
    @Test func aMemoryOfZeroIsNoFigure() {
        var running = run(Fixtures.runRunningCheck)
        running.live?.memoryBytes = 0
        #expect(RunPresentation.memoryTitle(running) == "–")
        var ended = run(Fixtures.runFailed)
        ended.peakMemoryBytes = 0
        #expect(RunPresentation.memoryTitle(ended) == "–")
        let fields = RunDetail(running, clock).groups.first { $0.title == "Now" }?.fields.map(\.label)
        #expect(fields == ["CPU time", "Reading"])
    }

    @Test func everyEndingHasWords() {
        func words(_ reason: String, _ code: Int) -> String {
            var r = run(Fixtures.runFailed)
            r.end?.reason = reason
            r.end?.exitCode = code
            return RunPresentation.stateWords(r, clock)
        }
        #expect(words("Completed", 0) == "passed")
        #expect(words("Completed", 2) == "failed, exit 2")
        #expect(words("TimedOut", -1) == "timed out")
        #expect(words("DiskFull", -1) == "disk full")
        #expect(words("RunnerRestarted", -1) == "runner restarted")
        #expect(words("StartFailed", -1) == "could not start")
        #expect(words("Refused", -1) == "refused by the runner")
        #expect(words("SomethingNew", -1) == "SomethingNew")
    }

    @Test func aRunStoppedAsUnusedIsNeitherFailedNorCancelled() {
        var r = run(Fixtures.runFailed)
        r.end?.reason = "Idle"
        r.end?.exitCode = -1
        r.end?.detail = "nothing used a forward for 30m"
        #expect(RunPresentation.stateWords(r, clock) == "stopped: unused")
        let row = RunRow(r, clock)
        #expect(row.state == "stopped: unused")
        #expect(row.mark == Mark(Symbols.ended, .neutral))
        #expect(![RunOutcome.failed, .cancelled, .passed].contains(RunOutcome(r)))
        let detail = RunDetail(r, clock)
        #expect(detail.mark == row.mark)
        #expect(detail.summary.hasPrefix("stopped: unused on "))
        #expect(detail.endDetail == "nothing used a forward for 30m")
    }

    @Test func theRepoNameComesFromTheOriginElseThePath() {
        var r = run(Fixtures.runPassed)
        r.submit?.origin = "https://example.org/team/shop-front.git"
        #expect(RunPresentation.repo(r) == "shop-front")
        r.submit?.origin = nil
        #expect(RunPresentation.repo(r) == "webshop")
    }

    @Test func originsAreReadAsTheCommandLineReadsThem() {
        #expect(RunPresentation.originPath("https://example.org/team/a::b.git") == "/team/a::b.git")
        #expect(RunPresentation.originPath("helper::https://example.org/team/x.git") == "/team/x.git")
        #expect(RunPresentation.originPath("git@example.org:team/x.git") == "team/x.git")
        #expect(RunPresentation.originPath("[::1]:team/x.git") == "team/x.git")
        #expect(RunPresentation.originPath("/src/x") == "/src/x")
        var r = run(Fixtures.runPassed)
        r.submit?.origin = "https://example.org/team/a::b.git"
        #expect(RunPresentation.repo(r) == "a::b")
    }

    @Test func aKeylessRunWithNoSubmitIsNotFromElsewhere() {
        // As `attach` alone records one: no submit, not elsewhere.
        let s = HoardStore()
        s.beginRunList()
        s.applyRunList(Fixtures.decode(RunList.self, Fixtures.runList([Fixtures.runPassed,
            #"{"run_id":"r-00000000000000d1","runner":"alpha","state":"ended","ended":"2026-12-15T12:00:00.000000000Z","end":{"reason":"Completed","exit_code":0,"from":"client"}}"#])))
        let m = RunsModel(store: s, actions: { nil })
        #expect(m.repoChoices.map(\.title) == ["webshop"])
        #expect(m.rows(clock).count == 2)
        m.repo = RunsModel.elsewhere
        #expect(m.rows(clock).isEmpty)
    }

    @Test func cpuLimitsKeepTheirMillicores() {
        func limits(_ millis: Int64) -> String? {
            var r = run(Fixtures.runPassed)
            r.submit?.limits.cpuMillis = millis
            return RunDetail(r, clock).groups.last?.fields.first { $0.label == "Limits" }?.value
        }
        #expect(limits(10) == "8 GiB, 0.01 CPUs, 1024 processes, 1h00m at most")
        #expect(limits(1500)?.contains("1.5 CPUs") == true)
        #expect(limits(1000)?.contains("1 CPU,") == true)
    }

    @Test func aTruncatedCommandIsMarkedInTheJobToo() {
        var r = run(Fixtures.runPassed)
        r.submit?.commandTruncated = true
        let job = RunDetail(r, clock).groups.last?.fields.first { $0.label == "Command" }
        #expect(job?.value == "npm test …")
    }

    @Test func filtersNarrowTheListAndTheCountSaysSo() {
        let m = model()
        #expect(m.countText == "8 runs")
        m.repo = "example"
        #expect(m.rows(clock).map(\.id) == ["k-check", "k-fail", "k-bench", "k-lint"])
        m.runner = "alpha"
        #expect(m.rows(clock).map(\.id) == ["k-check"])
        #expect(m.countText == "1 of 8 runs")
        m.clearFilters()
        m.outcome = .failed
        #expect(m.rows(clock).map(\.id) == ["k-fail", "k-oom"])
        m.outcome = nil
        m.repo = RunsModel.elsewhere
        #expect(m.rows(clock).map(\.id) == ["r-00000000000000e1"])
    }

    @Test(arguments: [
        SinkWait.idle,
        // The sink awaited for 75s, the longest the bar says it at its widest.
        SinkWait(since: Fixtures.clock.now.addingTimeInterval(-75)),
        // After a slow sink, its time beside the count when there is room.
        SinkWait(took: 75),
    ])
    func theFiltersFitTheNarrowestPane(_ wait: SinkWait) {
        let m = RunsModel(store: store, sinkWait: { wait }, actions: { nil })
        m.repo = "example" // the count is then at its longest
        let narrowest = CGSize(width: 560, height: 60)
        let host = NSHostingController(rootView: RunFilters(runs: m, clock: clock))
        #expect(host.sizeThatFits(in: narrowest).width <= narrowest.width)
    }

    // MARK: waiting for the sink

    func waiting(_ state: SinkWait) -> RunsModel {
        RunsModel(store: store, sinkWait: { state }, actions: { nil })
    }

    func awaitedFor(_ seconds: TimeInterval) -> RunCountLine {
        waiting(SinkWait(since: clock.now.addingTimeInterval(-seconds))).countLine(clock.now)
    }

    @Test func aQuickSinkShowsNoWait() {
        #expect(RunsModel.waitShownAfter == 0.4)
        #expect(awaitedFor(0.3) == RunCountLine(text: "8 runs"))
        #expect(awaitedFor(0.41) == RunCountLine(text: "Waiting for the sink…", waiting: true, short: "",
                                                  help: "The sink's figures, and runs from other laptops, follow.",
                                                  accessibilityLabel: "Waiting for the sink's figures",
                                                  accessibilityValue: "0s"))
    }

    @Test func theWaitCountsItsSecondsUp() {
        #expect(awaitedFor(0.9).text == "Waiting for the sink…")
        #expect(awaitedFor(1).text == "Waiting for the sink… 1s")
        #expect(awaitedFor(9.8).text == "Waiting for the sink… 9s")
        #expect(awaitedFor(59.9).text == "Waiting for the sink… 59s")
        #expect(awaitedFor(60).text == "Waiting for the sink… 1m00s")
        #expect(awaitedFor(75).text == "Waiting for the sink… 1m15s")
        // Where the bar has no room for the words, the seconds alone.
        #expect(awaitedFor(75).short == "1m15s")
        // Its label stays the same each second, so VoiceOver is not told
        // of every tick.
        #expect(awaitedFor(9.8).accessibilityLabel == awaitedFor(75).accessibilityLabel)
        // and its value says how long, whatever the bar's width shows.
        #expect(awaitedFor(9.8).accessibilityValue == "9s")
        #expect(awaitedFor(75).accessibilityValue == "1m15s")
    }

    @Test func aSlowSinkSaysHowLongItTookUntilTheNextWait() {
        func after(_ seconds: TimeInterval) -> RunCountLine { waiting(SinkWait(took: seconds)).countLine(clock.now) }
        #expect(after(0.4) == RunCountLine(text: "8 runs"))
        #expect(after(0.99) == RunCountLine(text: "8 runs"))
        #expect(after(1) == RunCountLine(text: "8 runs", withTime: "8 runs · sink took 1.0s", help: "The sink took 1.0s to answer",
                                         accessibilityValue: "sink took 1.0s"))
        #expect(after(9.8) == RunCountLine(text: "8 runs", withTime: "8 runs · sink took 9.8s", help: "The sink took 9.8s to answer",
                                           accessibilityValue: "sink took 9.8s"))
        #expect(after(59.9).help == "The sink took 59.9s to answer")
        #expect(after(75).help == "The sink took 1m15s to answer")
        // A new wait puts the time away.
        #expect(waiting(SinkWait(since: clock.now)).countLine(clock.now) == RunCountLine(text: "8 runs"))
    }

    @Test func theLinkSaysWhatIsAwaited() {
        // The app's model reads the session it links to now: a session
        // replaced while the sink is awaited leaves nothing waiting.
        let app = AppModel(store: store, settings: SettingsModel(path: "", environmentPATH: nil, home: "/nonexistent"))
        let old = FixedLink.ready
        old.runsSinkAwaitedSince = clock.now.addingTimeInterval(-5)
        app.link = old
        #expect(app.runs.countLine(clock.now).text == "Waiting for the sink… 5s")
        app.link = FixedLink.ready
        #expect(app.runs.countLine(clock.now) == RunCountLine(text: "8 runs"))
        let slow = FixedLink.ready
        slow.runsSinkTook = 9.8
        app.link = slow
        #expect(app.runs.countLine(clock.now).withTime == "8 runs · sink took 9.8s")
        // A list that failed leaves no time, and the warning says why.
        let failed = FixedLink.ready
        failed.runsError = "serve did not answer"
        app.link = failed
        #expect(app.runs.countLine(clock.now) == RunCountLine(text: "8 runs"))
        #expect(app.runsWarnings == ["The run list could not be read: serve did not answer"])
        // The sink's list failing at serve leaves the ledger's on show,
        // and says so.
        let sinkFailed = FixedLink.ready
        sinkFailed.runsSinkError = "serve answered 502: serve broke"
        app.link = sinkFailed
        #expect(app.runsWarnings == ["The sink's figures could not be read: serve answered 502: serve broke. Only this laptop's ledger was read."])
    }

    @Test func anEmptyLedgerListSaysOnlyWhatTheLedgerKnows() throws {
        // Until the sink has answered for the range, a run from another
        // laptop may yet come: the empty list speaks of the ledger alone.
        let none = HoardStore()
        // Before the stream's first event the sink has not been asked.
        let before = RunsModel(store: none, actions: { nil })
        let waiting = RunsModel(store: none, sinkWait: { SinkWait(since: Fixtures.clock.now) }, actions: { nil })
        #expect(waiting.emptyText == "Run list not read yet")
        none.applyRunList(Fixtures.decode(RunList.self, Fixtures.ledgerRunList([])), asked: none.beginRunList(sink: false))
        #expect(before.emptyText == "No runs in this laptop's ledger for the last 24 hours.")
        #expect(before.countText == "0 runs so far")
        // While the sink is awaited.
        #expect(waiting.emptyText == "No runs in this laptop's ledger for the last 24 hours.")
        #expect(waiting.countLine(clock.now.addingTimeInterval(0.3)).text == "0 runs so far")
        #expect(waiting.countLine(clock.now.addingTimeInterval(2)).text == "Waiting for the sink… 2s")
        // The sink's answer confirms there are none.
        none.applyRunList(Fixtures.decode(RunList.self, Fixtures.runList([])), asked: none.beginRunList())
        #expect(waiting.emptyText == "No runs in the last 24 hours.")
        #expect(before.countText == "0 runs")
        // A sink that did not answer confirms nothing.
        none.applyRunList(Fixtures.decode(RunList.self, Fixtures.runList([], sinkAnswered: false)), asked: none.beginRunList())
        #expect(waiting.emptyText == "No runs in this laptop's ledger for the last 24 hours.")
        // Nothing more comes from it until the list is read again, when
        // the sink is awaited once more.
        #expect(before.countText == "0 runs")
        #expect(waiting.countText == "0 runs so far")
        // A laptop with no sink has only its ledger.
        let alone = HoardStore()
        let m = RunsModel(store: alone, actions: { nil })
        alone.applyRunList(Fixtures.decode(RunList.self, Fixtures.ledgerRunList([], noSink: true)), asked: alone.beginRunList(sink: false))
        #expect(m.emptyText == "No runs in the last 24 hours.")
        #expect(m.countText == "0 runs")
        // A sink added since: the same range's ledger list names it, and
        // the list waits for it.
        alone.applyRunList(Fixtures.decode(RunList.self, Fixtures.ledgerRunList([])), asked: alone.beginRunList(sink: false))
        #expect(m.emptyText == "No runs in this laptop's ledger for the last 24 hours.")
        m.since = .all
        alone.applyRunList(Fixtures.decode(RunList.self, Fixtures.ledgerRunList([])), asked: alone.beginRunList(sink: false))
        #expect(m.emptyText == "No runs in this laptop's ledger yet.")
    }

    @Test func anEmptyListOfALedgerNotReadWholeSaysSo() throws {
        let s = HoardStore()
        let m = RunsModel(store: s, actions: { nil })
        s.applyRunList(Fixtures.decode(RunList.self, #"{"runs":[],"ledger":{"skipped_lines":0,"unread_files":["2026-W51.jsonl.zst"]},"sink":{"asked":false,"answered":false,"day_key_busy":false,"skipped":"the laptop has no sink"}}"#),
                       asked: s.beginRunList(sink: false))
        #expect(m.emptyText == "No runs could be read from this laptop's ledger for the last 24 hours.")
        // A line skipped may have been a run.
        s.applyRunList(Fixtures.decode(RunList.self, #"{"runs":[],"ledger":{"skipped_lines":1,"unread_files":[]},"sink":{"asked":false,"answered":false,"day_key_busy":false,"skipped":"the laptop has no sink"}}"#),
                       asked: s.beginRunList(sink: false))
        #expect(m.emptyText == "No runs could be read from this laptop's ledger for the last 24 hours.")
    }

    @Test func aSinkListThatFailedLeavesNoSoFar() throws {
        // serve failed the sink's request: nothing more comes.
        let s = HoardStore()
        let m = RunsModel(store: s, sinkWait: { SinkWait(failed: true) }, actions: { nil })
        s.applyRunList(Fixtures.decode(RunList.self, Fixtures.ledgerRunList([Fixtures.runPassed])), asked: s.beginRunList(sink: false))
        #expect(m.countText == "1 run")
    }

    @Test func aCountWithRunsFromElsewhereHeldSaysSoFar() throws {
        // Runs from elsewhere the sink gave stay through the ledger's list
        // of another range: the count is not the ledger's alone.
        let s = Fixtures.store(health: Fixtures.healthAllWell, runs: [Fixtures.runPassed, Fixtures.runElsewhere])
        let m = RunsModel(store: s, actions: { nil })
        m.since = .week
        s.applyRunList(Fixtures.decode(RunList.self, Fixtures.ledgerRunList([Fixtures.runPassed])), asked: s.beginRunList(sink: false))
        #expect(m.countText == "2 runs so far")
    }

    @Test func filterChoicesComeFromTheRunsAndTheHoard() {
        let m = model()
        #expect(m.repoChoices.map(\.title) == ["example", "toolkit", "webshop", "sent from elsewhere"])
        #expect(m.runnerChoices.map(\.value) == ["alpha", "bravo", "charlie"])
        #expect(m.outcomeChoices.map(\.title) == ["running", "unknown", "started", "no reply", "passed", "failed", "cancelled"])
    }

    @Test func anEmptyListSaysWhy() {
        let m = model()
        #expect(m.emptyText == nil)
        m.runner = "bravo"
        m.outcome = .running
        #expect(m.emptyText == "No run matches these filters.")
        // Before a list was read, nothing is known to be missing.
        let unread = HoardStore()
        let empty = RunsModel(store: unread, actions: { nil })
        #expect(empty.emptyText == "Run list not read yet")
        #expect(empty.countText == "")
        // A run the stream gave before the list, filtered out, is no reason
        // to say none matches.
        unread.apply(Fixtures.event("run", #""run":\#(Fixtures.runRunningCheck)"#))
        empty.outcome = .failed
        #expect(empty.emptyText == "Run list not read yet")
        #expect(empty.countText == "")
        unread.beginRunList()
        unread.applyRunList(Fixtures.decode(RunList.self, Fixtures.runList([])))
        #expect(empty.emptyText == "No run matches these filters.")
        let none = HoardStore()
        none.beginRunList()
        none.applyRunList(Fixtures.decode(RunList.self, Fixtures.runList([])))
        #expect(RunsModel(store: none, actions: { nil }).emptyText == "No runs in the last 24 hours.")
    }

    // MARK: the range

    @Test func theRangeIsTheLastDayUnlessChosen() {
        let m = RunsModel(store: store, defaults: MemoryDefaults(), actions: { nil })
        #expect(m.since == .day)
        #expect(store.runsSince == "24h")
        #expect(RunsModel(store: HoardStore(), actions: { nil }).since == .day)
    }

    @Test func eachRangeHasItsQueryAndTitle() {
        #expect(RunsSince.allCases == [.day, .week, .month, .all])
        #expect(RunsSince.allCases.map(\.query) == ["24h", "7d", "30d", "all"])
        #expect(RunsSince.allCases.map(\.title) == ["Last 24 hours", "Last 7 days", "Last 30 days", "All"])
    }

    @Test func choosingARangeAsksForItsListAtOnce() async {
        var rereads: [String?] = []
        let m = RunsModel(store: store, reread: { [store] in rereads.append(store.runsSince) }, actions: { nil })
        m.since = .week
        await m.reading?.value
        #expect(store.runsSince == "7d")
        #expect(rereads == ["7d"])
        // The same range again asks for nothing.
        m.since = .week
        await m.reading?.value
        #expect(rereads == ["7d"])
        m.since = .all
        await m.reading?.value
        #expect(rereads == ["7d", "all"])
    }

    @Test func theRangeIsRememberedAcrossLaunches() {
        let d = MemoryDefaults()
        let first = RunsModel(store: HoardStore(), defaults: d, actions: { nil })
        first.since = .month
        #expect(d.string(forKey: RunsModel.sinceKey) == "30d")
        let store = HoardStore()
        let next = RunsModel(store: store, defaults: d, actions: { nil })
        #expect(next.since == .month)
        #expect(store.runsSince == "30d")
        // A value no range has is the default.
        d.set("1y", forKey: RunsModel.sinceKey)
        #expect(RunsModel(store: HoardStore(), defaults: d, actions: { nil }).since == .day)
    }

    @Test func aNarrowerRangeShowsFewerRunsAndAWiderMore() async {
        let store = HoardStore()
        let m = RunsModel(store: store, reread: { [store] in
            // serve's answer to the range asked: the week has one more run.
            let runs = store.runsSince == "24h" ? [Fixtures.runFailed] : [Fixtures.runFailed, Fixtures.runPassed]
            store.applyRunList(Fixtures.decode(RunList.self, Fixtures.runList(runs)))
        }, actions: { nil })
        store.applyRunList(Fixtures.decode(RunList.self, Fixtures.runList([Fixtures.runFailed])))
        #expect(m.countText == "1 run")
        m.since = .week
        await m.reading?.value
        #expect(m.countText == "2 runs")
        m.since = .day
        await m.reading?.value
        #expect(m.countText == "1 run")
    }

    @Test func theAppReadsTheListAgainFromServeWhenTheRangeChanges() async {
        let link = FixedLink.ready
        let app = AppModel(store: store, settings: SettingsModel(path: "", environmentPATH: nil, home: "/nonexistent"))
        app.link = link
        app.runs.since = .all
        await app.runs.reading?.value
        #expect(link.refreshes == 1)
        #expect(store.runsSince == "all")
    }

    @Test func aFilterChosenStaysAChoiceWhenTheRangeHasNoneOfItsRuns() {
        let store = HoardStore()
        store.applyRunList(Fixtures.decode(RunList.self, Fixtures.runList([Fixtures.runPassed])))
        let m = RunsModel(store: store, actions: { nil })
        m.repo = "example"
        m.runner = "delta"
        #expect(m.repoChoices.map(\.value).contains("example"))
        #expect(m.runnerChoices.map(\.value).contains("delta"))
        m.repo = RunsModel.elsewhere
        #expect(m.repoChoices.last?.title == "sent from elsewhere")
    }

    @Test func anEmptyListSaysNothingOfARangeNotYetRead() async {
        let none = HoardStore()
        none.applyRunList(Fixtures.decode(RunList.self, Fixtures.runList([])))
        let m = RunsModel(store: none, actions: { nil })
        #expect(m.emptyText == "No runs in the last 24 hours.")
        m.since = .all
        #expect(m.emptyText == "Run list not read yet")
        none.applyRunList(Fixtures.decode(RunList.self, Fixtures.runList([])))
        #expect(m.emptyText == "No runs yet.")
    }

    @Test func aListNotReadForANewRangeSaysWhichRangeIsShown() async {
        let store = HoardStore()
        let link = FixedLink.ready
        let m = RunsModel(store: store, reread: {}, actions: { nil })
        m.since = .week
        store.applyRunList(Fixtures.decode(RunList.self, Fixtures.runList([Fixtures.runFailed, Fixtures.runPassed])))
        #expect(m.warnings(runsError: nil).isEmpty)
        // The day's list fails: the week's runs stay on show, and the
        // warnings say so.
        m.since = .day
        await m.reading?.value
        link.runsError = "serve did not answer"
        #expect(m.warnings(runsError: link.runsError) == [
            "The run list could not be read: serve did not answer",
            "The last list read is of the last 7 days, not the last 24 hours.",
        ])
        #expect(m.countText == "2 runs")
        // While the new list is on its way, nothing is said of it.
        #expect(m.warnings(runsError: nil).isEmpty)
        m.since = .all
        store.applyRunList(Fixtures.decode(RunList.self, Fixtures.runList([Fixtures.runPassed])))
        m.since = .month
        #expect(m.warnings(runsError: "x").last == "The last list read is of all runs, not the last 30 days.")
    }

    @Test func aFilterThatMatchesNothingSaysNothingOfARangeNotYetRead() {
        let store = HoardStore()
        store.applyRunList(Fixtures.decode(RunList.self, Fixtures.runList([Fixtures.runPassed])))
        let m = RunsModel(store: store, actions: { nil })
        m.outcome = .failed
        #expect(m.emptyText == "No run matches these filters.")
        m.since = .all
        #expect(m.emptyText == "Run list not read yet")
    }

    @Test func anEmptyListNamesItsRange() {
        let none = HoardStore()
        none.applyRunList(Fixtures.decode(RunList.self, Fixtures.runList([])))
        let m = RunsModel(store: none, actions: { nil })
        let said = RunsSince.allCases.map { since in
            m.since = since
            none.applyRunList(Fixtures.decode(RunList.self, Fixtures.runList([])))
            return m.emptyText
        }
        #expect(said == ["No runs in the last 24 hours.", "No runs in the last 7 days.",
                         "No runs in the last 30 days.", "No runs yet."])
    }

    @Test func runningRowsSayHowLongAtTheLastReadingWhileThePictureIsNotLive() {
        let later = ViewClock(now: clock.now.addingTimeInterval(720), timeZone: clock.timeZone)
        let live = Dictionary(uniqueKeysWithValues: model().rows(later, live: true).map { ($0.id, $0) })
        #expect(live["k-check"]?.duration == "24m")
        let stale = Dictionary(uniqueKeysWithValues: model().rows(later, live: false).map { ($0.id, $0) })
        // Started 13:55, last heard from at 14:06:59: at least that long.
        #expect(stale["k-check"]?.duration == "11m+")
        // Ended runs keep their duration.
        #expect(stale["k-fail"]?.duration == "11m")
    }

    @Test func theRunsTabSaysWhenThePictureIsNotLive() {
        let m = AppModel(store: Fixtures.store(health: Fixtures.healthAllWell, runs: Fixtures.runsAllWell),
                         settings: SettingsModel(path: "", environmentPATH: nil, home: "/nonexistent"), actions: { nil })
        m.link = FixedLink.ready
        #expect(m.runsNotice(Fixtures.clock) == nil)
        #expect(m.runsLive)
        m.store.serveLost("the event stream closed")
        #expect(m.runsNotice(Fixtures.clock) == NoticeLine(Mark(Symbols.stale, .attention), "Not live: lost allmyram serve",
                                           detail: "the event stream closed"))
        #expect(m.runsNotice(Fixtures.clock) == Verdicts.notLive(m.picture))
        #expect(!m.runsLive)
        m.store.apply(Fixtures.event("disconnected", #""error":"the laptop has no sink","sink":{"asked":false,"answered":false,"day_key_busy":false,"skipped":"the laptop has no sink"}"#))
        #expect(m.runsNotice(Fixtures.clock)?.text == "This laptop has no sink: showing its own runs only")
    }

    @Test func warningsSayWhatTheListMayLack() {
        let s = HoardStore()
        s.beginRunList()
        s.applyRunList(Fixtures.decode(RunList.self, #"""
        {"runs":[],"ledger":{"skipped_lines":2,"unread_files":["2026-W50.jsonl.zst"]},
         "sink":{"name":"collector","asked":true,"answered":false,"day_key_busy":true,
                 "error":"the day key is in use by another allmyram process, which may be waiting for you to approve a signature"}}
        """#))
        let m = RunsModel(store: s, actions: { nil })
        #expect(m.warnings(runsError: nil) == [
            "2 lines of the ledger could not be read.",
            "Ledger files not read to the end: 2026-W50.jsonl.zst.",
            "Without the sink's figures: the day key is in use by another allmyram process, which may be waiting for you to approve a signature.",
        ])
        #expect(model().warnings(runsError: "serve answered 500: boom") == ["The run list could not be read: serve answered 500: boom"])
    }

    @Test func selectingARunGivesItAFreshDetail() {
        let m = model()
        #expect(m.detail == nil)
        m.select("k-fail")
        #expect(m.selectedRun?.key == "k-fail")
        let first = m.detail
        #expect(first?.runID == "k-fail")
        m.select("k-fail")
        #expect(m.detail === first)
        m.select("k-pass")
        #expect(m.detail !== first)
        m.select(nil)
        #expect(m.detail == nil)
        #expect(m.selectedRun == nil)
    }

    @Test func detailsShowKeptArtifacts() {
        let d = RunDetail(run(#"""
        {"run_id":"r-1","state":"ended","ended":"2026-12-15T13:10:00.000000000Z",
         "end":{"reason":"Exited","exit_code":0,"from":"client",
         "artifacts":{"files":3,"bytes":1024,"skipped":2,"expires":"2026-12-16T13:10:00.000000000Z"}}}
        """#), clock)
        #expect(d.groups.map(\.title).contains("Artifacts"))
        let g = d.groups.first { $0.title == "Artifacts" }
        let f = Dictionary(uniqueKeysWithValues: (g?.fields ?? []).map { ($0.label, $0.value) })
        #expect(f["Files"] == "3 files, 1 KiB")
        #expect(f["Kept until"]?.hasPrefix("Dec 16 13:10 UTC") == true)
        #expect(f["Left out"] == "2")
        #expect(f["Not kept"] == nil)
        let titles = d.groups.map(\.title)
        #expect(titles.firstIndex(of: "Artifacts") == titles.firstIndex(of: "Ending")! + 1)
    }

    @Test func detailsShowOneFileAndNothingLeftOut() {
        let d = RunDetail(run(#"""
        {"run_id":"r-1","state":"ended","end":{"reason":"Exited","exit_code":0,"from":"client",
         "artifacts":{"files":1,"bytes":10,"expires":"2026-12-16T13:10:00.000000000Z"}}}
        """#), clock)
        let g = d.groups.first { $0.title == "Artifacts" }
        #expect(g?.fields.first { $0.label == "Files" }?.value == "1 file, 10 B")
        #expect(g?.fields.contains { $0.label == "Left out" } == false)
    }

    @Test func detailsShowWhyArtifactsWereNotKept() {
        let d = RunDetail(run(#"""
        {"run_id":"r-1","state":"ended","end":{"reason":"Exited","exit_code":0,"from":"client",
         "artifacts":{"files":0,"bytes":0,"not_kept":"artifacts over 1 GiB, not kept"}}}
        """#), clock)
        let g = d.groups.first { $0.title == "Artifacts" }
        #expect(g?.fields.map(\.label) == ["Not kept"])
        #expect(g?.fields.first?.value == "artifacts over 1 GiB, not kept")
    }

    @Test func detailsOfAnOlderRunHaveNoArtifacts() {
        let d = RunDetail(run(Fixtures.runFailed), clock)
        #expect(!d.groups.map(\.title).contains("Artifacts"))
    }

    @Test func detailsOfAFailedRun() {
        let d = RunDetail(run(Fixtures.runFailed), clock)
        #expect(d.title == "example · go test ./...")
        #expect(d.summary == "failed, exit 1 on charlie, after 11m")
        #expect(d.mark == Mark(Symbols.failed, .wrong))
        #expect(d.groups.map(\.title) == ["Run", "Ending", "Usage", "Job"])
        let usage = Dictionary(uniqueKeysWithValues: d.groups[2].fields.map { ($0.label, $0.value) })
        #expect(usage["Peak memory"] == "6.4 GiB")
        #expect(usage["CPU time"] == "40m")
        #expect(usage["Reserved"] == "88.0 GiB·min")
        #expect(usage["CPU"] == "36.2 core·min")
        let job = Dictionary(uniqueKeysWithValues: d.groups[3].fields.map { ($0.label, $0.value) })
        #expect(job["Limits"] == "8 GiB, 4 CPUs, 1024 processes, 1h00m at most")
        #expect(job["Commit"] == "9fceb02d0ae598e95dc970b74767f19372d61af8")
        let runFields = Dictionary(uniqueKeysWithValues: d.groups[0].fields.map { ($0.label, $0.value) })
        #expect(runFields["Started"] == "13:20 UTC (47m ago)")
        #expect(runFields["Told by"] == nil)
        #expect(d.groups[1].fields.last?.value == "the sink")
    }

    /// A macOS VM has no image and no container limits: the job says what
    /// it ran in, and its time limit alone.
    @Test func detailsOfAMacOSRun() {
        func job(_ timeLimit: String) -> [String: String] {
            let d = RunDetail(run(#"""
            {"run_id":"r-1","runner":"macbook","state":"ended","submit":{"target":"macos","repo_path":"/src/example",
             "repo_key":"rk","snapshot":"9fceb02","image":"","command":["swift","test"],
             "limits":{"memory_bytes":0,"cpu_millis":0,"pids":0}\#(timeLimit),"client_version":"v0.1.0"}}
            """#), clock)
            return Dictionary(uniqueKeysWithValues: (d.groups.last?.fields ?? []).map { ($0.label, $0.value) })
        }
        let timed = job(#","time_limit_seconds":900"#)
        #expect(timed["Target"] == "macOS VM")
        #expect(timed["Image"] == nil)
        #expect(timed["Limits"] == "15m at most")
        let untimed = job("")
        #expect(untimed["Target"] == "macOS VM")
        #expect(untimed["Limits"] == nil)
        #expect(untimed["Command"] == "swift test")
    }

    /// The sink's memory limit and reservation come from the container
    /// limit a VM does not have: a macOS run's usage leaves them out.
    @Test func aMacOSRunsUsageHasNoContainerReservation() {
        let d = RunDetail(run(#"""
        {"run_id":"r-1","runner":"macbook","state":"ended","submit":{"target":"macos","repo_path":"/src/example",
         "repo_key":"rk","snapshot":"9fceb02","image":"","command":["swift","test"],
         "limits":{"memory_bytes":0,"cpu_millis":0,"pids":0},"client_version":"v0.1.0"},
         "end":{"reason":"Completed","exit_code":0,"from":"sink","usage":{"memory_peak_bytes":1048576,"cpu_seconds":30},
                "sink":{"memory_limit_bytes":0,"used_gib_minutes":0.1,"reserved_gib_minutes":0,"core_minutes":0.5}}}
        """#), clock)
        let usage = d.groups.first { $0.title == "Usage" }?.fields.map(\.label)
        #expect(usage == ["Peak memory", "CPU time", "Used", "CPU"])
        let linux = RunDetail(run(Fixtures.runFailed), clock).groups.first { $0.title == "Usage" }?.fields.map(\.label)
        #expect(linux?.contains("Memory limit") == true)
        #expect(linux?.contains("Reserved") == true)
    }

    /// A native macOS run measures memory and no CPU: a figure of 0 was not
    /// measured, so the detail leaves it out rather than show 0s or 0 B.
    @Test func aRunsUsageLeavesOutWhatWasNotMeasured() {
        func usage(_ end: String, live: String = "") -> [FieldGroup] {
            RunDetail(run(#"""
            {"run_id":"r-1","runner":"macbook","state":"ended","submit":{"target":"macos","repo_path":"/src/example",
             "repo_key":"rk","snapshot":"9fceb02","image":"","command":["swift","test"],
             "limits":{"memory_bytes":0,"cpu_millis":0,"pids":0},"client_version":"v0.1.0"},
             "end":\#(end)\#(live)}
            """#), clock).groups
        }
        let native = usage(#"""
        {"reason":"Completed","exit_code":0,"from":"sink","usage":{"memory_peak_bytes":1048576,"cpu_seconds":0},
         "sink":{"memory_limit_bytes":0,"used_gib_minutes":0.1,"reserved_gib_minutes":0,"core_minutes":0}}
        """#)
        #expect(native.first { $0.title == "Usage" }?.fields.map(\.label) == ["Peak memory", "Used"])
        let unmeasured = usage(#"{"reason":"Completed","exit_code":0,"from":"client","usage":{"memory_peak_bytes":0,"cpu_seconds":0}}"#)
        #expect(!unmeasured.map(\.title).contains("Usage"))
        // A job that ended before its first sample: the sink records 0 for
        // usage it does not know.
        let unsampled = usage(#"""
        {"reason":"Completed","exit_code":0,"from":"sink","usage":{"memory_peak_bytes":0,"cpu_seconds":0},
         "sink":{"memory_limit_bytes":0,"used_gib_minutes":0,"reserved_gib_minutes":0,"core_minutes":0}}
        """#)
        #expect(!unsampled.map(\.title).contains("Usage"))
        let reading = usage(#"{"reason":"Completed","exit_code":0,"from":"client"}"#,
                            live: #","live":{"seen":"2026-12-24T13:00:00Z","age_seconds":1,"memory_bytes":1048576,"cpu_seconds":0}"#)
        #expect(reading.first { $0.title == "When last seen" }?.fields.map(\.label) == ["Memory", "Reading"])
    }

    /// A Linux run, and one recorded before targets were, show their image
    /// and limits and no target.
    @Test func detailsOfALinuxRunHaveNoTarget() {
        let job = Dictionary(uniqueKeysWithValues: RunDetail(run(Fixtures.runFailed), clock).groups.last!.fields.map { ($0.label, $0.value) })
        #expect(job["Target"] == nil)
        #expect(job["Image"] != nil)
    }

    /// With the feed lost, a running run's detail stops counting at when it
    /// was last heard from, as its row does, however late the clock.
    @Test func detailsOfARunningRunWhileThePictureIsNotLive() {
        let later = ViewClock(now: clock.now.addingTimeInterval(3600), timeZone: clock.timeZone)
        let r = run(Fixtures.runRunningCheck)
        let stale = RunDetail(r, later, live: false)
        #expect(stale.summary == "running on alpha, for 11m+ when last heard from")
        #expect(stale.groups[0].fields.first { $0.label == "Duration" }?.value == "11m+")
        #expect(RunRow(r, later, live: false).duration == "11m+")
        let live = RunDetail(r, later)
        #expect(live.summary == "running on alpha, for 1h12m so far")
        #expect(live.groups[0].fields.first { $0.label == "Duration" }?.value == "1h12m")
    }

    // MARK: a run past its usual time

    /// The fixture's run past its usual time: started 13:31, usually 2m
    /// (124.5s), past it from 13:38:04.
    var long: Run { run(Fixtures.runRunningLong) }

    func at(_ hhmmss: String) -> ViewClock {
        ViewClock(now: Fixtures.decode(APITime.self, "\"\(Fixtures.t(hhmmss))\"").date, timeZone: clock.timeZone)
    }

    @Test func aRowSaysTheUsualTimeOnceTheClockPassesOverdueAt() {
        // The row turns over with the clock alone: no new run is given.
        #expect(RunRow(long, at("13:38:04")).duration == "7m")
        #expect(RunRow(long, at("13:38:05")).duration == "7m (usually 2m)")
        #expect(RunRow(long, clock).duration == "36m (usually 2m)")
        // The column sets the usual time apart, in secondary text.
        #expect(RunRow(long, clock).elapsed == "36m")
        #expect(RunRow(long, clock).usual == "(usually 2m)")
        #expect(RunRow(long, at("13:35")).usual == nil)
        #expect(RunRow(long, clock).state == "running")
        #expect(RunRow(long, clock).mark == Mark(Symbols.running, .active))
        let rows = Dictionary(uniqueKeysWithValues: RunsModel(store: Fixtures.store(health: Fixtures.healthAllWell, runs: Fixtures.runsWithOneLong),
                                                              actions: { nil }).rows(clock).map { ($0.id, $0) })
        #expect(rows["k-e2e"]?.duration == "36m (usually 2m)")
        // Runs with no usual time are as they were.
        #expect(rows["k-check"]?.duration == "12m")
    }

    @Test func onlyARunningRunIsMarkedWhateverItCarries() {
        for state in ["started", "unknown", "no_reply"] {
            var r = long
            r.state = RunState(rawValue: state)
            #expect(!RunRow(r, clock).duration.contains("usually"), "\(state)")
            #expect(!RunDetail(r, clock).summary.contains("usually"), "\(state)")
        }
        var elsewhere = long
        elsewhere.elsewhere = true
        #expect(RunRow(elsewhere, clock).duration == "36m")
    }

    @Test func detailsOfARunPastItsUsualTime() {
        let d = RunDetail(long, clock)
        #expect(d.summary == "running on bravo, for 36m so far; it usually takes 2m")
        #expect(d.mark == Mark(Symbols.running, .active))
        let fields = Dictionary(uniqueKeysWithValues: d.groups[0].fields.map { ($0.label, $0.value) })
        #expect(fields["Duration"] == "36m")
        #expect(fields["Usual time"] == "2m")
        // Before overdue_at: the usual time in the fields, not the summary.
        let early = RunDetail(long, at("13:35"))
        #expect(early.summary == "running on bravo, for 4m so far")
        #expect(early.groups[0].fields.first { $0.label == "Usual time" }?.value == "2m")
    }

    /// While the picture is not live, a run is marked by when it was last
    /// heard from, the moment its duration is of.
    @Test func aRunPastItsUsualTimeWhileThePictureIsNotLive() {
        let later = ViewClock(now: clock.now.addingTimeInterval(3600), timeZone: clock.timeZone)
        #expect(RunRow(long, later, live: false).duration == "35m+ (usually 2m)")
        #expect(RunDetail(long, later, live: false).summary
            == "running on bravo, for 35m+ when last heard from; it usually takes 2m")
        var heardEarly = long
        heardEarly.live?.seen = Fixtures.decode(APITime.self, "\"\(Fixtures.t("13:35"))\"")
        #expect(RunRow(heardEarly, later, live: false).duration == "4m+")
        // Judged by the reading's own time, to the nanosecond: overdue_at
        // is 13:38:04 whole.
        heardEarly.live?.seen = Fixtures.decode(APITime.self, #""2026-12-15T13:38:04.000000001Z""#)
        #expect(RunRow(heardEarly, later, live: false).duration == "7m+ (usually 2m)")
        heardEarly.live?.seen = Fixtures.decode(APITime.self, #""2026-12-15T13:38:04.000000000Z""#)
        #expect(RunRow(heardEarly, later, live: false).duration == "7m+")
    }

    @Test func anEndedRunShowsItsUsualTimeInItsDetailsOnly() {
        let ended = run(#"""
        {"key":"k-e2e","run_id":"r-00000000000000a3","runner":"bravo","state":"ended",
         "submitted":"\#(Fixtures.t("13:30:58"))","started":"\#(Fixtures.t("13:31"))","ended":"\#(Fixtures.t("14:07"))",
         "submit":\#(Fixtures.submit(repo: "example", command: ["just", "app-e2e"])),
         "end":\#(Fixtures.end(reason: "Completed", exitCode: 0, peak: 1, cpu: 1)),
         "duration_seconds":2160,"usual_seconds":124.5}
        """#)
        #expect(RunRow(ended, clock).duration == "36m")
        let d = RunDetail(ended, clock)
        #expect(d.summary == "passed on bravo, after 36m")
        #expect(d.groups[0].fields.first { $0.label == "Usual time" }?.value == "2m")
    }

    @Test func noWordShownCallsItAWarning() throws {
        let notice = try #require(NoticeContent(.runOverdue(long), clock))
        let shown = [RunRow(long, clock).duration, RunDetail(long, clock).summary, notice.title, notice.body]
        for text in shown {
            for word in ["overdue", "warning", "attention", "slow"] {
                #expect(!text.lowercased().contains(word), "\(text)")
            }
        }
        #expect(RunDetail(long, clock).mark == RunOutcome.running.mark)
    }

    @Test func detailsOfARunningRunAndOneFromElsewhere() {
        let d = RunDetail(run(Fixtures.runRunningCheck), clock)
        #expect(d.summary == "running on alpha, for 12m so far")
        #expect(d.groups.map(\.title) == ["Run", "Now", "Job"])
        let e = RunDetail(run(Fixtures.runElsewhere), clock)
        #expect(e.title == "sent from elsewhere")
        #expect(e.groups.last?.fields.first?.label == "Sent from")
    }
}

@MainActor
@Suite struct RunDetailModelTests {
    func run(_ json: String) -> Run { Fixtures.decode(Run.self, json) }
    var firstPage: OutputAnswer { Fixtures.decode(OutputAnswer.self, Fixtures.outputFirstPage) }
    var secondPage: OutputAnswer { Fixtures.decode(OutputAnswer.self, Fixtures.outputSecondPage) }

    @Test func aRunFromElsewhereHasNoOutputOrCancel() async {
        let api = FixedActions(pages: [firstPage])
        let m = RunDetailModel(runID: "r-00000000000000e1", actions: { api })
        let e = run(Fixtures.runElsewhere)
        await m.loadFirstPage(for: e)
        await m.loadOutput(for: e)
        #expect(api.asked.isEmpty)
        #expect(m.outputControls(for: e) == OutputControls(
            shows: false, title: "", enabled: false,
            note: "Output and cancel are only available on the machine that sent this run."))
        #expect(m.cancelControls(for: e).shows == false)
        await m.cancel(e)
        #expect(api.cancelled.isEmpty)
    }

    @Test func outputIsReadInPagesFromWhereTheLastEnded() async {
        let api = FixedActions(pages: [firstPage, secondPage])
        let m = RunDetailModel(runID: "k-fail", actions: { api })
        let failed = run(Fixtures.runFailed)
        #expect(m.outputControls(for: failed).shows == false)

        await m.loadOutput(for: failed)
        #expect(api.asked == [OutputCursor()])
        // stdout, stderr, stdout: three blocks, the first two frames joined.
        #expect(m.blocks.map(\.stderr) == [false, true, false])
        #expect(m.blocks[0].text.hasPrefix("go: downloading"))
        #expect(m.blocks[0].text.hasSuffix("3.207s\n"))
        #expect(m.outputControls(for: failed) == OutputControls(shows: true, title: "Load more", enabled: true, note: nil))

        await m.loadOutput(for: failed)
        #expect(api.asked.last == OutputCursor(stdout: 250, stderr: 141))
        #expect(m.blocks.count == 3)
        #expect(m.blocks[2].text.hasSuffix("FAIL\n"))
        // Late frames may still reach the sink after the ending.
        #expect(m.outputControls(for: failed).title == "Load newer output")
    }

    @Test func aRunningRunOffersNewerOutputOnceReadToTheEnd() async {
        let api = FixedActions(pages: [secondPage])
        let m = RunDetailModel(runID: "k-check", actions: { api })
        await m.loadOutput(for: run(Fixtures.runRunningCheck))
        #expect(m.outputControls(for: run(Fixtures.runRunningCheck)).title == "Load newer output")
    }

    @Test func aFailedReadAfterOutputWasReadCanBeTriedAgainFromTheSameCursor() async {
        let api = FixedActions(pages: [secondPage])
        let m = RunDetailModel(runID: "k-check", actions: { api })
        let r = run(Fixtures.runRunningCheck)
        await m.loadOutput(for: r)
        await m.loadOutput(for: r)
        let c = m.outputControls(for: r)
        #expect(c.title == "Try again")
        #expect(c.note == "run \"k-check\": no output")
        // The failed read asked from where the first page ended, as a retry will.
        #expect(api.asked.count == 2)
        #expect(api.asked.last == m.cursor)
    }

    @Test func aReadThatFailsShowsServesWordsAndOffersToTryAgain() async {
        let api = FixedActions(pages: [])
        let m = RunDetailModel(runID: "k-fail", actions: { api })
        await m.loadOutput(for: run(Fixtures.runFailed))
        let c = m.outputControls(for: run(Fixtures.runFailed))
        #expect(c.note == "run \"k-fail\": no output")
        #expect(c.title == "Try again")
    }

    @Test func aRunThatPrintedNothingSaysSo() async {
        let api = FixedActions(pages: [Fixtures.decode(OutputAnswer.self, #"{"frames":[],"more":false}"#)])
        let m = RunDetailModel(runID: "k-pass", actions: { api })
        await m.loadOutput(for: run(Fixtures.runPassed))
        #expect(m.outputControls(for: run(Fixtures.runPassed)).note == "The run printed nothing.")
    }

    @Test func aRunWithNoRunIDHasNoOutputToAskFor() {
        let m = RunDetailModel(runID: "k-lint", actions: { nil })
        let c = m.outputControls(for: run(Fixtures.runNoReply))
        #expect(!c.shows)
        #expect(c.note == "No output: the runner's answer never arrived, so this laptop does not know the run's ID.")
    }

    @Test func withNoServeTheOutputCannotBeRead() async {
        let m = RunDetailModel(runID: "k-fail", actions: { nil })
        await m.loadOutput(for: run(Fixtures.runFailed))
        #expect(m.outputError == "allmyram serve is not running, so the output cannot be read.")
    }

    @Test func terminalEscapesAreTakenOut() {
        let m = RunDetailModel(runID: "k", actions: { nil })
        // JSON escapes: ESC, BEL, CR.
        m.take(Fixtures.decode(OutputAnswer.self, #"""
        {"frames":[{"stream":"stdout","offset":0,"bytes":1,"time":1797343620000000000,
          "text":"\u001b[1;31mFAIL\u001b[0m\r\n\u001b]0;title\u0007done\n"}],"more":false}
        """#))
        #expect(m.blocks.map(\.text) == ["FAIL\ndone\n"])
    }

    /// Makes pages of frames that follow on: each frame's offset is where
    /// its stream's last one ended, unless a gap is given.
    final class Frames {
        private var next: [String: Int] = [:]

        /// A page of frames, each (stream, text), or (stream, text, gap
        /// bytes before it, binary).
        func page(_ frames: [(String, String)]) -> OutputAnswer {
            page(frames.map { ($0.0, $0.1, 0, false) })
        }

        func page(_ frames: [(String, String, Int, Bool)]) -> OutputAnswer {
            let json = frames.map { stream, text, gap, binary in
                let offset = next[stream, default: 0] + gap
                let bytes = text.utf8.count
                next[stream] = offset + bytes
                let quoted = String(data: try! JSONEncoder().encode(text), encoding: .utf8)!
                return #"{"stream":"\#(stream)","offset":\#(offset),"bytes":\#(bytes),"time":1797343620000000000,"text":\#(quoted),"binary":\#(binary)}"#
            }
            return Fixtures.decode(OutputAnswer.self, #"{"frames":[\#(json.joined(separator: ","))],"more":false}"#)
        }
    }

    @Test func anEscapeSplitAcrossFramesIsTakenOut() {
        let m = RunDetailModel(runID: "k", actions: { nil })
        let f = Frames()
        m.take(f.page([("stdout", "\u{1B}[3")]))
        m.take(f.page([("stdout", "1mred")]))
        #expect(m.blocks.map(\.text) == ["red"])
    }

    @Test func aCarriageReturnSplitFromItsNewlineIsTakenOut() {
        let m = RunDetailModel(runID: "k", actions: { nil })
        m.take(Frames().page([("stdout", "one\r"), ("stdout", "\ntwo\n")]))
        #expect(m.blocks.map(\.text) == ["one\ntwo\n"])
    }

    @Test func eachStreamKeepsItsOwnUnfinishedEscape() {
        let m = RunDetailModel(runID: "k", actions: { nil })
        let f = Frames()
        m.take(f.page([("stdout", "a\u{1B}[3"), ("stderr", "warn\u{1B}]0;ti"), ("stdout", "1mb\n")]))
        m.take(f.page([("stderr", "tle\u{07}ing\n")]))
        #expect(m.blocks.map(\.stderr) == [false, true, false, true])
        #expect(m.blocks.map(\.text) == ["a", "warn", "b\n", "ing\n"])
    }

    @Test func aTitleIsHeldWhole() {
        // Cut in its ESC \\ ending, and after a carriage return inside it.
        let m = RunDetailModel(runID: "k", actions: { nil })
        let f = Frames()
        m.take(f.page([("stdout", "a\u{1B}]0;title\u{1B}"), ("stdout", "\\b"),
                       ("stdout", "\u{1B}]0;ti\r"), ("stdout", "tle\u{07}c\n")]))
        #expect(m.blocks.map(\.text) == ["abc\n"])
    }

    @Test func aHeldEscapeIsDroppedAtAGapOrABinaryFrame() {
        let m = RunDetailModel(runID: "k", actions: { nil })
        let f = Frames()
        // Bytes the sink did not keep come between: FAIL is not its end.
        m.take(f.page([("stdout", "\u{1B}[3", 0, false), ("stdout", "FAIL\n", 10, false)]))
        #expect(m.blocks.map(\.text) == ["FAIL\n"])
        m.take(f.page([("stdout", "\u{1B}[3", 0, false), ("stdout", "\\xff\\xfe", 0, true)]))
        #expect(m.blocks.map(\.text) == ["FAIL\n\\xff\\xfe"])
    }

    @Test func tabStopsAndNewlinesCarryAcrossFramesAndPages() {
        let m = RunDetailModel(runID: "k", actions: { nil })
        func page(_ texts: [String]) -> OutputAnswer {
            let frames = texts.map { #"{"stream":"stdout","offset":0,"bytes":1,"time":1797343620000000000,"text":\#(String(data: try! JSONEncoder().encode($0), encoding: .utf8)!)}"# }
            return Fixtures.decode(OutputAnswer.self, #"{"frames":[\#(frames.joined(separator: ","))],"more":false}"#)
        }
        m.take(page(["abc", "\tx\n"]))
        #expect(m.blocks.map(\.shown) == ["abc     x"])
        m.take(page(["y\n"]))
        #expect(m.blocks.map(\.shown) == ["abc     x\ny"])
        #expect(m.blocks.map(\.text) == ["abc\tx\ny\n"])
    }

    @Test func tabsAreSetToEightColumnStopsAndABlocksLastNewlineIsNotShown() {
        let m = RunDetailModel(runID: "k", actions: { nil })
        m.take(Fixtures.decode(OutputAnswer.self, #"""
        {"frames":[{"stream":"stdout","offset":0,"bytes":1,"time":1797343620000000000,"text":"ok  \tpkg\t0.4s\n"},
                   {"stream":"stdout","offset":1,"bytes":1,"time":1797343620000000000,"text":"FAIL\tpkg/x\t1.0s\n"},
                   {"stream":"stderr","offset":0,"bytes":1,"time":1797343620000000000,"text":"oops\n\n"}],"more":false}
        """#))
        #expect(m.blocks.map(\.shown) == ["ok      pkg     0.4s\nFAIL    pkg/x   1.0s", "oops\n"])
    }

    @Test func cancelIsOfferedWhileTheRunMayRunAsTheCommandLineAllows() {
        let m = RunDetailModel(runID: "k", actions: { nil })
        var started = run(Fixtures.runRunningCheck)
        started.state = .started
        started.live = nil
        // charlie's run of unknown fate is this laptop's own.
        for r in [run(Fixtures.runRunningCheck), started, run(Fixtures.runUnknown)] {
            #expect(m.cancelControls(for: r).shows, "\(r.state)")
            #expect(m.cancelControls(for: r).enabled, "\(r.state)")
        }
        for json in [Fixtures.runFailed, Fixtures.runPassed, Fixtures.runNoReply, Fixtures.runElsewhere] {
            #expect(!m.cancelControls(for: run(json)).shows)
        }
        // A run with no key is not known to be this laptop's, even when a
        // ledger read only in part could not mark it from elsewhere.
        var keyless = run(Fixtures.runUnknown)
        keyless.key = nil
        #expect(!m.cancelControls(for: keyless).shows)
        #expect(m.cancelQuestion(for: run(Fixtures.runRunningCheck)) == "Cancel just check on alpha?")
    }

    @Test func aStartedOrUnknownRunCanBeCancelled() async {
        let api = FixedActions()
        var started = run(Fixtures.runRunningCheck)
        started.state = .started
        await RunDetailModel(runID: "k-check", actions: { api }).cancel(started)
        let unknown = run(Fixtures.runUnknown)
        await RunDetailModel(runID: unknown.id, actions: { api }).cancel(unknown)
        #expect(api.cancelled == ["k-check", unknown.id])
    }

    @Test func cancelIsOfferedAgainOnceALaterEventShowsTheRunNotEnded() async {
        let api = FixedActions()
        let m = RunDetailModel(runID: "k-check", actions: { api })
        let before = run(Fixtures.runRunningCheck)
        await m.cancel(before)
        #expect(!m.cancelControls(for: before).enabled)
        // The same reading again, as a list read after a reconnect gives
        // it with a fresh age: no news.
        var same = before
        same.live?.ageSeconds += 30
        same.durationSeconds = (same.durationSeconds ?? 0) + 30
        #expect(!m.cancelControls(for: same).enabled)
        // The runner's next heartbeat: still running.
        var after = before
        after.live?.seen = try! APITime(parsing: "2026-12-15T14:07:30Z")
        let c = m.cancelControls(for: after)
        #expect(c.shows && c.enabled)
        #expect(c.notice == NoticeLine(Mark(Symbols.attention, .attention),
                                       "A cancel was sent, and the run has not ended yet."))
        await m.cancel(after)
        #expect(api.cancelled == ["k-check", "k-check"])
    }

    @Test func aCancelThatWorksSaysItWasSent() async {
        let api = FixedActions()
        let m = RunDetailModel(runID: "k-check", actions: { api })
        await m.cancel(run(Fixtures.runRunningCheck))
        #expect(api.cancelled == ["k-check"])
        let c = m.cancelControls(for: run(Fixtures.runRunningCheck))
        #expect(!c.enabled)
        #expect(c.notice == NoticeLine(Mark(Symbols.waiting, .neutral),
                                       "Cancel sent; waiting for the runner to say how the run ended."))
    }

    @Test func theCancelMessageGoesOnceTheRunHasEnded() async {
        let api = FixedActions()
        let m = RunDetailModel(runID: "k-check", actions: { api })
        await m.cancel(run(Fixtures.runRunningCheck))
        var ended = run(Fixtures.runCancelled)
        ended.key = "k-check"
        #expect(m.cancelControls(for: ended) == CancelControls(shows: false, title: "Cancel Run…", enabled: false, notice: nil))
    }

    @Test func aCancelThatFailsShowsServesWords() async {
        let words = "runner \"alpha\": run r-00000000000000a1 is not stopped yet: the warden could not stop it, and the runner keeps trying (details in the runner's log)"
        let api = FixedActions(cancelError: .status(409, words))
        let m = RunDetailModel(runID: "k-check", actions: { api })
        await m.cancel(run(Fixtures.runRunningCheck))
        let c = m.cancelControls(for: run(Fixtures.runRunningCheck))
        #expect(c.enabled)
        #expect(c.notice == NoticeLine(Mark(Symbols.wrong, .wrong), "Could not cancel: " + words))

        let unreachable = FixedActions(cancelError: .transport("connection refused"))
        let m2 = RunDetailModel(runID: "k-check", actions: { unreachable })
        await m2.cancel(run(Fixtures.runRunningCheck))
        #expect(m2.cancelControls(for: run(Fixtures.runRunningCheck)).notice?.text == "Could not cancel: serve could not be reached: connection refused")
    }

    @Test func selectingARunKeepsTableRowsVisible() {
        _ = NSApplication.shared
        let manyRuns = (0..<80).map { i in
            Fixtures.runPassed.replacingOccurrences(of: #""key":"k-pass""#, with: #""key":"k-pass-\#(i)""#)
        }
        let s = Fixtures.store(health: Fixtures.healthAllWell, runs: Fixtures.runsAllWell + manyRuns)
        let app = AppModel(store: s, settings: SettingsModel(path: "", environmentPATH: nil, home: "/nonexistent"),
                           actions: { FixedActions(pages: [Fixtures.longOutput(bytes: 120_000)]) })
        app.link = FixedLink.ready
        let controller = NSHostingController(rootView: HoardWindow(model: app))
        controller.sizingOptions = [.minSize, .intrinsicContentSize]
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 1280, height: 760),
                              styleMask: [.titled, .closable, .miniaturizable, .resizable, .fullSizeContentView],
                              backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.toolbarStyle = .unified
        window.contentViewController = controller
        window.setContentSize(NSSize(width: 1280, height: 760))
        func pump() {
            for _ in 0..<5 {
                window.contentView?.superview?.layoutSubtreeIfNeeded()
                RunLoop.current.run(until: Date().addingTimeInterval(0.05))
            }
        }
        func findTable(_ v: NSView) -> NSTableView? {
            if let t = v as? NSTableView { return t }
            for sub in v.subviews { if let found = findTable(sub) { return found } }
            return nil
        }
        func findSplit(_ v: NSView) -> NSSplitView? {
            if let sp = v as? NSSplitView { return sp }
            for sub in v.subviews { if let found = findSplit(sub) { return found } }
            return nil
        }
        pump()
        let before = findTable(controller.view)
        let beforeRows = before?.numberOfRows ?? -1
        app.runs.select("k-fail")
        app.runs.detail?.take(Fixtures.longOutput(bytes: 120_000))
        pump()
        let after = findTable(controller.view)
        let afterRows = after?.numberOfRows ?? -1
        let splitHeight = findSplit(controller.view)?.frame.height ?? 0
        window.close()
        // Take the view out of the window: its timeline and the output
        // follow would otherwise go on, in a closed window, through the
        // tests after this one.
        window.contentViewController = nil
        #expect(beforeRows == 88)
        #expect(afterRows == 88)
        #expect(splitHeight > 0 && splitHeight <= 800, "splitHeight=\(splitHeight)")
    }
}

/// Following a running run's output: read again each interval while it may
/// run, and once more a little after it ends, for frames that reach the
/// sink after the ending.
@MainActor
@Suite struct FollowOutputTests {
    func run(_ json: String) -> Run { Fixtures.decode(Run.self, json) }
    var firstPage: OutputAnswer { Fixtures.decode(OutputAnswer.self, Fixtures.outputFirstPage) }
    var secondPage: OutputAnswer { Fixtures.decode(OutputAnswer.self, Fixtures.outputSecondPage) }
    var nothingNew: OutputAnswer { Fixtures.decode(OutputAnswer.self, #"{"frames":[],"more":false}"#) }
    var running: Run { run(Fixtures.runRunningCheck) }
    var ended: Run {
        var r = running
        r.state = .ended
        return r
    }

    /// The pauses asked for; the one after `stopAfter` throws, as a sleep
    /// does when the view that follows goes away.
    final class Pauses {
        var asked: [Duration] = []
        let stopAfter: Int
        init(stopAfter: Int = .max) { self.stopAfter = stopAfter }
        func pause(_ d: Duration) throws {
            asked.append(d)
            if asked.count > stopAfter { throw CancellationError() }
        }
    }

    @Test func aRunningRunIsReadFromTheLatestCursorEachInterval() async {
        let api = FixedActions(pages: [secondPage, nothingNew])
        let m = RunDetailModel(runID: "k-check", actions: { api })
        m.take(firstPage)
        let after = m.cursor
        let pauses = Pauses(stopAfter: 2)
        await m.follow(running, pause: pauses.pause)
        #expect(pauses.asked == [RunDetailModel.followInterval, RunDetailModel.followInterval, RunDetailModel.followInterval])
        // The empty page leaves the cursor where the second page ended.
        #expect(api.asked == [after, m.cursor])
        #expect(after != m.cursor)
        #expect(m.blocks.last?.text.hasSuffix("FAIL\n") == true)
        #expect(m.outputError == nil)
    }

    @Test func aRunFollowedToItsEndIsReadOnceMoreAfterAWait() async {
        let api = FixedActions(pages: [secondPage])
        let m = RunDetailModel(runID: "k-check", actions: { api })
        m.take(firstPage)
        let cursor = m.cursor
        // The view's task for the running run ends as the state changes.
        await m.follow(running, pause: Pauses(stopAfter: 0).pause)
        #expect(api.asked.isEmpty)
        let pauses = Pauses()
        await m.follow(ended, pause: pauses.pause)
        #expect(pauses.asked == [RunDetailModel.trailingWait])
        #expect(api.asked == [cursor])
        #expect(m.blocks.last?.text.hasSuffix("FAIL\n") == true)
        // Once: the next follow of the ended run reads nothing.
        await m.follow(ended, pause: pauses.pause)
        #expect(api.asked.count == 1)
        #expect(pauses.asked.count == 1)
    }

    /// More than a page can be left when the run ends: the trailing read
    /// goes on until the sink says there is no more.
    @Test func theTrailingReadReadsEveryPageLeft() async {
        let api = FixedActions(pages: [firstPage, secondPage])
        let m = RunDetailModel(runID: "k-check", actions: { api })
        await m.follow(running, pause: Pauses(stopAfter: 0).pause)
        let pauses = Pauses()
        await m.follow(ended, pause: pauses.pause)
        #expect(pauses.asked == [RunDetailModel.trailingWait])
        #expect(api.asked.count == 2)
        #expect(!m.more)
        #expect(m.blocks.last?.text.hasSuffix("FAIL\n") == true)
    }

    /// A read under way when the trailing wait ends, as Load newer
    /// output's, began before the last frames came: the trailing read
    /// waits for it, then reads on from where it ended.
    @Test func theTrailingReadWaitsForAReadUnderWay() async {
        let gate = Gate()
        let api = FixedActions(pages: [firstPage, secondPage])
        api.gate = gate
        api.gateCount = 1
        let m = RunDetailModel(runID: "k-check", actions: { api })
        await m.follow(running, pause: Pauses(stopAfter: 0).pause)
        let r = running
        let button = Task { await m.loadOutput(for: r) }
        await settle { m.loading }
        let e = ended
        let trailing = Task { await m.follow(e, pause: { _ in }) }
        await settle { gate.waiting == 1 }
        for _ in 0..<20 { await Task.yield() }
        gate.open()
        await button.value
        await trailing.value
        #expect(api.asked.count == 2)
        #expect(m.blocks.last?.text.hasSuffix("FAIL\n") == true)
    }

    /// A Try again under way as the trailing wait ends, after a failed
    /// read: once it reads, the trailing read reads the pages left.
    @Test func theTrailingReadGoesOnAfterATryAgainUnderWay() async {
        let api = FixedActions(pages: [])
        let m = RunDetailModel(runID: "k-check", actions: { api })
        await m.follow(running, pause: Pauses(stopAfter: 1).pause)
        #expect(m.outputError != nil)
        let gate = Gate()
        api.pages = [firstPage, secondPage]
        api.gate = gate
        api.gateFrom = 1
        api.gateCount = 1
        let r = running
        let tryAgain = Task { await m.loadOutput(for: r) }
        await settle { gate.waiting == 1 }
        let e = ended
        let trailing = Task { await m.follow(e, pause: { _ in }) }
        for _ in 0..<20 { await Task.yield() }
        gate.open()
        await tryAgain.value
        await trailing.value
        #expect(api.asked.count == 3)
        #expect(!m.more)
        #expect(m.outputError == nil)
    }

    /// A follow whose view went just as its pause ended reads nothing.
    @Test func aFollowCancelledAsItsPauseEndsReadsNothing() async {
        let api = FixedActions(pages: [secondPage])
        let m = RunDetailModel(runID: "k-check", actions: { api })
        let r = running
        // The first pause cancels and returns; a second throws, so a follow
        // that went on would end rather than hang the test.
        let follow = Task { await m.follow(r, pause: { _ in
            try Task.checkCancellation()
            withUnsafeCurrentTask { $0?.cancel() }
        }) }
        await follow.value
        #expect(api.asked.isEmpty)
    }

    /// A failed read is not repeated each interval, as when the laptop has
    /// no sink; once Try again reads, following goes on.
    @Test func aFailedReadStopsTheReadsUntilOneSucceeds() async {
        let api = FixedActions(pages: [])
        let m = RunDetailModel(runID: "k-check", actions: { api })
        await m.follow(running, pause: Pauses(stopAfter: 3).pause)
        #expect(api.asked.count == 1)
        #expect(m.outputError != nil)
        api.pages = [firstPage, secondPage]
        await m.loadOutput(for: running)
        await m.follow(running, pause: Pauses(stopAfter: 1).pause)
        #expect(api.asked.count == 3)
        #expect(m.outputError == nil)
    }

    /// Pauses that end only when the test says.
    @MainActor final class Ticker {
        private var waiting: [CheckedContinuation<Void, any Error>] = []
        var count: Int { waiting.count }
        func pause(_: Duration) async throws {
            try await withCheckedThrowingContinuation { waiting.append($0) }
        }
        /// Ends the pause that began first.
        func tickOne() { waiting.removeFirst().resume() }
        func stop() { let w = waiting; waiting = []; w.forEach { $0.resume(throwing: CancellationError()) } }
    }

    /// The pane and the run's window share one model: following it from
    /// both reads once each interval, not twice, however their pauses fall.
    @Test func twoViewsFollowingOneRunReadOnceEachInterval() async {
        let api = FixedActions(pages: [firstPage, secondPage])
        let m = RunDetailModel(runID: "k-check", actions: { api })
        let ticker = Ticker()
        let r = running
        let pane = Task { await m.follow(r, pause: ticker.pause) }
        await settle { ticker.count == 1 }
        let window = Task { await m.follow(r, pause: ticker.pause) }
        await settle { ticker.count == 2 }
        for interval in 1...2 {
            // The pane's pause ends and it reads; then the window's.
            ticker.tickOne()
            await settle { ticker.count == 2 && !m.loading }
            ticker.tickOne()
            await settle { ticker.count == 2 && !m.loading }
            #expect(api.asked.count == interval)
        }
        ticker.stop()
        await pane.value
        await window.value
    }

    @Test func aRunThatHadEndedIsNotFollowed() async {
        let api = FixedActions(pages: [secondPage])
        let m = RunDetailModel(runID: "k-fail", actions: { api })
        let pauses = Pauses()
        await m.follow(run(Fixtures.runFailed), pause: pauses.pause)
        await m.follow(run(Fixtures.runElsewhere), pause: pauses.pause)
        await m.follow(run(Fixtures.runNoReply), pause: pauses.pause)
        #expect(pauses.asked.isEmpty)
        #expect(api.asked.isEmpty)
    }

    @Test func theTrailingReadIsSkippedWhenTheViewGoesFirst() async {
        let api = FixedActions(pages: [secondPage])
        let m = RunDetailModel(runID: "k-check", actions: { api })
        await m.follow(running, pause: Pauses(stopAfter: 0).pause)
        await m.follow(ended, pause: Pauses(stopAfter: 0).pause)
        #expect(api.asked.isEmpty)
    }

    @Test func aReadUnderWayIsNotCutShortWhenTheViewGoes() async {
        let gate = Gate()
        let api = FixedActions(pages: [secondPage])
        api.gate = gate
        api.failsWhenCancelled = true
        let m = RunDetailModel(runID: "k-check", actions: { api })
        m.take(firstPage)
        let r = running
        let follow = Task { await m.follow(r, pause: { _ in try Task.checkCancellation() }) }
        await settle { m.loading }
        follow.cancel()
        gate.open()
        await follow.value
        await settle { !m.loading }
        #expect(m.outputError == nil)
        #expect(m.blocks.last?.text.hasSuffix("FAIL\n") == true)
    }
}
