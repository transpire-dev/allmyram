// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import HoardFixtures
import HoardKit
import Testing
@testable import HoardUI

/// Waits, yielding, until `ready` holds; fails the test after many tries.
@MainActor
func settle(_ ready: () -> Bool, sourceLocation: SourceLocation = #_sourceLocation) async {
    for _ in 0..<1000 where !ready() { await Task.yield() }
    // Not #require: a caller holding a gate still opens it after this.
    #expect(ready(), "never settled", sourceLocation: sourceLocation)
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
        api.gate = gate
        let m = RunDetailModel(runID: "k-fail", actions: { api })
        let failed = run(Fixtures.runFailed)
        let asking = Task { await m.runJSON(for: failed) }
        await settle { !m.copyJSONControls(for: failed).enabled }
        // A second click while the first is under way asks nothing more.
        // It runs beside the first, and is counted before the gate opens,
        // so a second request fails the count rather than waiting forever.
        let again = Task { await m.runJSON(for: failed) }
        for _ in 0..<20 { await Task.yield() }
        #expect(api.askedJSON.count == 1)
        gate.open()
        #expect(await again.value == nil)
        #expect(await asking.value == "{\n  \"key\": \"k-fail\"\n}")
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

    @Test func theKeyIsShownOnOneLine() {
        let d = RunDetail(run(Fixtures.runFailed), Fixtures.clock)
        let fields = d.groups[0].fields
        #expect(fields.first { $0.label == "Key" }?.oneLine == true)
        #expect(fields.filter(\.oneLine).map(\.label) == ["Key"])
    }
}
