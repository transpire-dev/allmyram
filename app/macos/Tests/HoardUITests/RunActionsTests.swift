// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import HoardFixtures
import HoardKit
import Testing
@testable import HoardUI

/// Waits, yielding, until `ready` holds; fails the test after many tries.
@MainActor
@discardableResult
func settle(_ ready: () -> Bool, sourceLocation: SourceLocation = #_sourceLocation) async -> Bool {
    for _ in 0..<1000 where !ready() { await Task.yield() }
    #expect(ready(), "never settled", sourceLocation: sourceLocation)
    return ready()
}

/// Copy as JSON and Copy Output in the detail pane.
@MainActor
@Suite struct CopyTests {
    func run(_ json: String) -> Run { Fixtures.decode(Run.self, json) }
    var firstPage: OutputAnswer { Fixtures.decode(OutputAnswer.self, Fixtures.outputFirstPage) }

    @Test func copyAsJSONGivesTheRunAsServeWroteItIndented() async {
        let api = FixedActions(runJSONBody: #"{"state":"ended","key":"k-fail","duration_seconds":487.50,"end":{"exit_code":1}}"#)
        let m = RunDetailModel(runID: "k-fail", actions: { api })
        let failed = run(Fixtures.runFailed)
        let text = await m.runJSON(for: failed)
        #expect(api.askedJSON == ["k-fail"])
        #expect(text == """
        {
          "state": "ended",
          "key": "k-fail",
          "duration_seconds": 487.50,
          "end": {
            "exit_code": 1
          }
        }
        """)
        let c = m.copyJSONControls(for: failed)
        #expect(c == ActionControls(title: "Copy as JSON", symbol: Symbols.json, enabled: true,
                                    help: "Copy this run's details as JSON, as allmyram serve gives them."))
        #expect(m.jsonNotice == nil)
    }

    @Test func copyAsJSONIsDisabledWhileServeIsAsked() async {
        let gate = Gate()
        let api = FixedActions(runJSONBody: #"{"key":"k-fail"}"#)
        // Only the first request waits: a second click that asked again
        // would be answered at once and fail the checks below.
        api.gate = gate
        api.gateCount = 1
        let m = RunDetailModel(runID: "k-fail", actions: { api })
        let failed = run(Fixtures.runFailed)
        let asking = Task { await m.runJSON(for: failed) }
        // The first request holds the gate's one place before the second
        // click, so a second request could only be answered at once.
        guard await settle({ gate.waiting == 1 }) else {
            gate.open()
            return
        }
        #expect(!m.copyJSONControls(for: failed).enabled)
        // A second click while the first is under way asks nothing more.
        #expect(await m.runJSON(for: failed) == nil)
        gate.open()
        #expect(await asking.value == "{\n  \"key\": \"k-fail\"\n}")
        #expect(api.askedJSON.count == 1)
        #expect(m.copyJSONControls(for: failed).enabled)
    }

    @Test func aFailedCopyAsJSONShowsServesWordsUntilTheNextTry() async {
        let api = FixedActions()
        let m = RunDetailModel(runID: "k-fail", actions: { api })
        let failed = run(Fixtures.runFailed)
        #expect(await m.runJSON(for: failed) == nil)
        #expect(m.jsonNotice == NoticeLine(Mark(Symbols.wrong, .wrong),
                                           "Could not copy the JSON: run \"k-fail\": no such run in this laptop's ledger"))
        #expect(m.copyJSONControls(for: failed).enabled)
        api.runJSONBody = "{}"
        #expect(await m.runJSON(for: failed) == "{}")
        #expect(m.jsonNotice == nil)
    }

    @Test func withNoServeTheJSONCannotBeRead() async {
        let m = RunDetailModel(runID: "k-fail", actions: { nil })
        #expect(await m.runJSON(for: run(Fixtures.runFailed)) == nil)
        #expect(m.jsonNotice?.text == "Could not copy the JSON: allmyram serve is not running, so it cannot be asked for the run.")
    }

    @Test func aRunFromElsewhereIsCopiedAsHoardHoldsItWithSortedKeys() async {
        let api = FixedActions(runJSONBody: "{}")
        let m = RunDetailModel(runID: "r-00000000000000e1", actions: { api })
        let e = run(Fixtures.runElsewhere)
        let text = await m.runJSON(for: e)
        #expect(api.askedJSON.isEmpty)
        #expect(text == """
        {
          "elsewhere": true,
          "live": {
            "age_seconds": 1,
            "cpu_seconds": 610,
            "memory_bytes": 2147483648,
            "seen": "2026-12-15T14:06:59.000000000Z"
          },
          "run_id": "r-00000000000000e1",
          "runner": "charlie",
          "state": "running"
        }
        """)
        #expect(m.copyJSONControls(for: e).help
            == "Copy this run's details as JSON. It was sent from another machine, so allmyram serve cannot give it: this is what Hoard holds, with its keys sorted.")
    }

    @Test func copyOutputGivesTheLoadedOutputInOrderWithoutLabels() async {
        let m = RunDetailModel(runID: "k-fail", actions: { nil })
        #expect(m.copyOutputControls == ActionControls(
            title: "Copy Output", symbol: Symbols.copy, enabled: false,
            help: "Copy the output loaded here, as plain text. Save Output reads all of it."))
        m.take(firstPage)
        #expect(m.copyOutputControls.enabled)
        #expect(m.loadedOutput == """
        go: downloading github.com/example/assert v1.4.0
        go: downloading golang.org/x/sync v0.12.0
        ok  \texample.org/team/example/internal/config\t0.412s
        ok  \texample.org/team/example/internal/store\t3.207s
        --- FAIL: TestReplayAfterRestart (12.04s)
            replay_test.go:88: got 41 entries, want 42
            replay_test.go:91: last entry: key k-17 missing
        FAIL\texample.org/team/example/internal/replay\t14.551s

        """)
    }

    @Test func theFirstPageIsReadEvenIfTheViewThatAskedGoes() async {
        let gate = Gate()
        let api = FixedActions(pages: [firstPage])
        api.gate = gate
        api.failsWhenCancelled = true
        let m = RunDetailModel(runID: "k-fail", actions: { api })
        let failed = run(Fixtures.runFailed)
        // The pane's task, cancelled as another run is selected, while the
        // run's window still shows this output.
        let pane = Task { await m.loadFirstPage(for: failed) }
        await settle { m.loading }
        pane.cancel()
        gate.open()
        await pane.value
        await settle { !m.loading }
        #expect(m.outputError == nil)
        #expect(m.blocks.count == 3)
    }

    @Test func openInWindowIsForRunsWithOutputToAskFor() {
        let m = RunDetailModel(runID: "k-fail", actions: { nil })
        #expect(m.openWindowControls == ActionControls(
            title: "Open in Window", symbol: Symbols.openWindow, enabled: true,
            help: "Open this run's output in a window of its own."))
        #expect(RunDetailModel.asksForOutput(run(Fixtures.runFailed)))
        #expect(!RunDetailModel.asksForOutput(run(Fixtures.runElsewhere)))
        #expect(!RunDetailModel.asksForOutput(run(Fixtures.runNoReply)))
    }

    @Test func findIsForOutputLoaded() {
        let m = RunDetailModel(runID: "k-fail", actions: { nil })
        #expect(m.findControls == ActionControls(
            title: "Find", symbol: Symbols.find, enabled: false, help: "Find in the output (⌘F)"))
        #expect(Symbols.all.contains(Symbols.find))
        m.take(firstPage)
        #expect(m.findControls.enabled)
    }

    @Test func theKeyIsShownOnOneLine() {
        let d = RunDetail(run(Fixtures.runFailed), Fixtures.clock)
        let fields = d.groups[0].fields
        #expect(fields.first { $0.label == "Key" }?.oneLine == true)
        #expect(fields.filter(\.oneLine).map(\.label) == ["Key"])
    }
}

/// Save Output: all the sink has, read page by page, written as one file.
@MainActor
@Suite struct SaveOutputTests {
    func run(_ json: String) -> Run { Fixtures.decode(Run.self, json) }
    func page(_ json: String) -> OutputAnswer { Fixtures.decode(OutputAnswer.self, json) }
    var firstPage: OutputAnswer { page(Fixtures.outputFirstPage) }
    var secondPage: OutputAnswer { page(Fixtures.outputSecondPage) }

    func scratch() throws -> URL {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("hoard-save-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        return dir
    }

    @Test func everyPageIsReadAndWrittenAsTheJobWroteIt() async throws {
        let dir = try scratch()
        defer { try? FileManager.default.removeItem(at: dir) }
        // Escapes stay: the file has the job's bytes, not the pane's text.
        let colour = page(#"{"frames":[{"stream":"stderr","offset":141,"bytes":9,"time":1,"text":"\u001b[31mx\u001b[0m"}],"more":false}"#)
        let api = FixedActions(pages: [firstPage, page(Fixtures.outputSecondPage.replacingOccurrences(of: #""more":false"#, with: #""more":true"#)), colour])
        let m = RunDetailModel(runID: "k-fail", actions: { api })
        let url = dir.appendingPathComponent("out.log")
        await m.save.save(to: url, for: run(Fixtures.runFailed))
        #expect(api.asked == [OutputCursor(), OutputCursor(stdout: 250, stderr: 141), OutputCursor(stdout: 304, stderr: 141)])
        let written = try String(contentsOf: url, encoding: .utf8)
        #expect(written == firstPage.frames.map(\.text).joined() + secondPage.frames.map(\.text).joined() + "\u{1B}[31mx\u{1B}[0m")
        #expect(m.save.notice == NoticeLine(Mark(Symbols.passed, .ok), "Saved the output to out.log."))
        #expect(m.save.progress == nil)
    }

    @Test(.timeLimit(.minutes(1))) func readingShowsHowMuchIsReadAndCanBeCancelled() async throws {
        let dir = try scratch()
        defer { try? FileManager.default.removeItem(at: dir) }
        let gate = Gate()
        let api = FixedActions(pages: [firstPage, secondPage])
        api.gate = gate
        api.gateFrom = 1
        let m = RunDetailModel(runID: "k-fail", actions: { api })
        let failed = run(Fixtures.runFailed)
        let url = dir.appendingPathComponent("out.log")
        let saving = Task { await m.save.save(to: url, for: failed) }
        await settle { m.save.progress == "Reading the output: 1 page, 391 B" }
        #expect(!m.save.controls(for: failed).enabled)
        m.save.cancel()
        gate.open()
        await saving.value
        // Cancelled before the second page was taken, whenever it came.
        #expect(api.asked.count == 2)
        #expect(!FileManager.default.fileExists(atPath: url.path))
        #expect(m.save.progress == nil)
        #expect(m.save.notice == nil)
        #expect(m.save.controls(for: failed).enabled)
    }

    @Test func aFailurePartWayWritesNothingAndShowsServesWords() async throws {
        let dir = try scratch()
        defer { try? FileManager.default.removeItem(at: dir) }
        let url = dir.appendingPathComponent("out.log")
        try Data("older".utf8).write(to: url)
        // One page with more to come, then no answer: the fake's 404.
        let m = RunDetailModel(runID: "k-fail", actions: { FixedActions(pages: [self.firstPage]) })
        await m.save.save(to: url, for: run(Fixtures.runFailed))
        #expect(try String(contentsOf: url, encoding: .utf8) == "older")
        #expect(m.save.notice == NoticeLine(Mark(Symbols.wrong, .wrong), "Could not save the output: run \"k-fail\": no output"))
    }

    @Test func aPageThatSaysMoreButMovesNowhereStopsTheRead() async throws {
        let dir = try scratch()
        defer { try? FileManager.default.removeItem(at: dir) }
        let url = dir.appendingPathComponent("out.log")
        let stuck = page(#"{"frames":[],"more":true}"#)
        let api = FixedActions(pages: [stuck, stuck, stuck])
        let m = RunDetailModel(runID: "k-fail", actions: { api })
        await m.save.save(to: url, for: run(Fixtures.runFailed))
        #expect(api.asked.count == 1)
        #expect(!FileManager.default.fileExists(atPath: url.path))
        #expect(m.save.notice?.text == "Could not save the output: serve said more output remains but gave none past where the last page ended.")
    }

    @Test func aSaveUnderWayIsShownAgainWhenItsRunIsSelectedAgain() async {
        let gate = Gate()
        let api = FixedActions(pages: [firstPage, secondPage])
        api.gate = gate
        api.gateFrom = 1
        let runs = RunsModel(store: Fixtures.store(health: Fixtures.healthAllWell, runs: Fixtures.runsAllWell), actions: { api })
        runs.select("k-fail")
        let first = runs.detail!
        let saving = Task { await first.save.save(to: URL(fileURLWithPath: "/nonexistent/out.log"), for: self.run(Fixtures.runFailed)) }
        await settle { first.save.progress != nil }
        runs.select("k-pass")
        runs.select("k-fail")
        #expect(runs.detail === first)
        first.save.cancel()
        gate.open()
        await saving.value
        // Once the save is over, the run gets a fresh detail as before.
        runs.select("k-pass")
        runs.select("k-fail")
        #expect(runs.detail !== first)
    }

    @Test func onceWritingTheSaveCannotBeCancelled() async throws {
        let dir = try scratch()
        defer { try? FileManager.default.removeItem(at: dir) }
        let url = dir.appendingPathComponent("out.log")
        let gate = Gate()
        let m = RunDetailModel(runID: "k-fail", actions: { FixedActions(pages: [self.secondPage]) })
        m.save.write = { data, url in
            await gate.wait()
            try data.write(to: url)
        }
        let saving = Task { await m.save.save(to: url, for: self.run(Fixtures.runFailed)) }
        guard await settle({ gate.waiting == 1 }) else {
            gate.open()
            return
        }
        #expect(m.save.progress == "Writing out.log…")
        #expect(!m.save.canCancel)
        #expect(!m.save.controls(for: run(Fixtures.runFailed)).enabled)
        m.save.cancel()
        #expect(m.save.progress == "Writing out.log…")
        gate.open()
        await saving.value
        #expect(m.save.notice?.text == "Saved the output to out.log.")
    }

    @Test func aSaveUnderWayOutlivesItsClosedWindow() async {
        let gate = Gate()
        let api = FixedActions(pages: [firstPage, secondPage])
        api.gate = gate
        api.gateFrom = 1
        let m = AppModel(store: Fixtures.store(health: Fixtures.healthAllWell, runs: Fixtures.runsAllWell),
                         settings: SettingsModel(path: "", environmentPATH: nil, home: "/nonexistent"), actions: { api })
        let w = m.runWindow("k-fail")
        let saving = Task { await w.detail.save.save(to: URL(fileURLWithPath: "/nonexistent/out.log"), for: self.run(Fixtures.runFailed)) }
        guard await settle({ w.detail.save.progress != nil }) else {
            gate.open()
            return
        }
        m.closeRunWindow("k-fail")
        m.runs.select("k-fail")
        #expect(m.runs.detail === w.detail)
        w.detail.save.cancel()
        gate.open()
        await saving.value
    }

    @Test func aRunWithNoOutputToAskForIsNotRead() async {
        let api = FixedActions(pages: [firstPage])
        let m = RunDetailModel(runID: "r-00000000000000e1", actions: { api })
        await m.save.save(to: URL(fileURLWithPath: "/nonexistent/out.log"), for: run(Fixtures.runElsewhere))
        #expect(api.asked.isEmpty)
        #expect(m.save.state == .idle)
    }

    @Test func withNoServeNothingIsSaved() async throws {
        let dir = try scratch()
        defer { try? FileManager.default.removeItem(at: dir) }
        let url = dir.appendingPathComponent("out.log")
        let m = RunDetailModel(runID: "k-fail", actions: { nil })
        await m.save.save(to: url, for: run(Fixtures.runFailed))
        #expect(!FileManager.default.fileExists(atPath: url.path))
        #expect(m.save.notice?.text == "Could not save the output: allmyram serve is not running, so the output cannot be read.")
    }

    @Test func theButtonIsForRunsWithOutputToAskFor() {
        let m = RunDetailModel(runID: "k", actions: { nil })
        #expect(m.save.controls(for: run(Fixtures.runFailed)) == ActionControls(
            title: "Save Output…", symbol: Symbols.save, enabled: true,
            help: "Save all the output the sink has for this run as a text file, reading every page."))
        #expect(!m.save.controls(for: run(Fixtures.runElsewhere)).enabled)
        #expect(!m.save.controls(for: run(Fixtures.runNoReply)).enabled)
    }

    @Test func theFileIsNamedForTheRepoAndTheRunID() {
        #expect(OutputSave.defaultName(for: run(Fixtures.runFailed)) == "example-r-00000000000000f1.log")
        #expect(OutputSave.defaultName(for: run(Fixtures.runElsewhere)) == "run-r-00000000000000e1.log")
    }
}

/// A run's own output window.
@MainActor
@Suite struct RunWindowTests {
    func appModel(_ store: HoardStore) -> AppModel {
        AppModel(store: store, settings: SettingsModel(path: "", environmentPATH: nil, home: "/nonexistent"), actions: { nil })
    }

    @Test func oneModelPerRunSharingThePanesOutputWhenItShowsThatRun() {
        let m = appModel(Fixtures.store(health: Fixtures.healthAllWell, runs: Fixtures.runsAllWell))
        m.runs.select("k-fail")
        let w = m.runWindow("k-fail")
        #expect(w.detail === m.runs.detail)
        #expect(m.runWindow("k-fail") === w)
        let other = m.runWindow("k-pass")
        #expect(other !== w)
        #expect(other.detail.runID == "k-pass")
        // Selecting the run later shows the window's output in the pane.
        m.runs.select("k-pass")
        #expect(m.runs.detail === other.detail)
        // A closed window's model goes; asked again, it is new.
        m.closeRunWindow("k-pass")
        #expect(m.runWindow("k-pass") !== other)
    }

    @Test func theWindowFollowsTheRunAndKeepsItOnceItLeavesTheList() {
        let store = Fixtures.store(health: Fixtures.healthAllWell, runs: Fixtures.runsAllWell)
        let m = appModel(store)
        let w = m.runWindow("r-00000000000000e1")
        #expect(w.run?.state == .running)
        #expect(w.title(Fixtures.clock) == "sent from elsewhere")
        // A list without the run from elsewhere drops it from the store.
        store.beginRunList()
        store.applyRunList(Fixtures.decode(RunList.self, Fixtures.runList([Fixtures.runFailed])))
        #expect(!store.runs.contains { $0.id == "r-00000000000000e1" })
        #expect(w.run?.runId == "r-00000000000000e1")
        #expect(w.note == "This run is no longer in Hoard's list; this is how it was when last seen.")
    }

    @Test func theWindowFollowsARunFirstSeenByItsRunIDOnceItsKeyArrives() {
        let unkeyed = #"{"run_id":"r-00000000000000d1","runner":"alpha","state":"running","live":{"seen":"\#(Fixtures.t("14:06"))","age_seconds":1,"memory_bytes":1024,"cpu_seconds":1}}"#
        let keyed = #"{"key":"k-late","run_id":"r-00000000000000d1","runner":"alpha","state":"running","live":{"seen":"\#(Fixtures.t("14:07"))","age_seconds":1,"memory_bytes":2048,"cpu_seconds":2}}"#
        let store = Fixtures.store(health: Fixtures.healthAllWell, runs: [unkeyed])
        let m = appModel(store)
        let w = m.runWindow("r-00000000000000d1")
        #expect(w.run?.key == nil)
        store.beginRunList()
        store.applyRunList(Fixtures.decode(RunList.self, Fixtures.runList([keyed])))
        #expect(w.run?.key == "k-late")
        #expect(w.note == nil)
    }

    @Test func aRunHoardNeverHeldSaysSo() {
        let m = appModel(Fixtures.store(health: Fixtures.healthAllWell, runs: []))
        let w = m.runWindow("k-gone")
        #expect(w.run == nil)
        #expect(w.title(Fixtures.clock) == "Run k-gone")
        #expect(w.note == "Hoard has no run k-gone in its list.")
    }
}
