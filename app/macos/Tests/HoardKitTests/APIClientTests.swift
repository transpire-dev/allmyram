// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import Testing
@testable import HoardKit

/// Starts fakeserve on `scenario` and gives a client of it.
func startFake(_ scenario: Scenario) async throws -> (ServeProcess, APIClient, FakeControl) {
    let p = ServeProcess(try scenario.configuration())
    let updates = Collector(await p.start())
    let ready = try #require(readyOf(try await updates.wait(for: isReady).0))
    return (p, APIClient(ready: ready), FakeControl(ready: ready))
}

@Suite struct APIClientTests {
    static let noSink = #"{"asked":false,"answered":false,"day_key_busy":false,"skipped":"not asked (--no-sink)"}"#

    var scenario: Scenario {
        var sc = Scenario()
        sc.routes = [
            "GET /v1/hoard": (200, Fixture.health()),
            "GET /v1/runs": (200, Fixture.runList),
            "GET /v1/runs/k-ended": (200, #"{"run":\#(Fixture.endedRun),"sink":\#(Self.noSink)}"#),
            "GET /v1/runs/k-ended/output": (200, #"{"frames":[{"stream":"stdout","offset":6,"bytes":3,"time":1797343620123456789,"text":"ok\n","binary":false}],"more":false}"#),
            "POST /v1/runs/k-running/cancel": (200, #"{"cancelled":true}"#),
            "POST /v1/runs/k-stopping/cancel": (409, #"{"error":"the runner is still stopping the sandbox; try again"}"#),
            "GET /v1/runs/k-junk": (200, #"{"run":42}"#),
            "GET /v1/runs/k-faraway": (502, #"{"error":"the sink did not answer within 10s"}"#),
        ]
        return sc
    }

    @Test func asksEachEndpointWithTheTokenAndReadsItsAnswer() async throws {
        let (p, client, control) = try await startFake(scenario)
        defer { Task { await p.stop() } }

        let h = try await client.health()
        #expect(h.runners.count == 2)
        let list = try await client.runs(RunsQuery(since: "7d", repo: "/src/my C++ repo", runner: "alpha", state: .running, sink: false))
        #expect(list.runs.count == 3)
        let one = try await client.run("k-ended")
        #expect(one.run.id == "k-ended")
        let out = try await client.output("k-ended", from: OutputCursor(stdout: 6, stderr: 3))
        #expect(out.frames.first?.text == "ok\n")
        #expect(out.next(after: OutputCursor(stdout: 6, stderr: 3)) == OutputCursor(stdout: 9, stderr: 3))
        let cancelled = try await client.cancel("k-running")
        #expect(cancelled.cancelled)

        let asked = try await control.log().requests.filter { !$0.path.hasPrefix("/fake/") }
        #expect(asked.allSatisfy { $0.tokenOk })
        #expect(asked.map { "\($0.method) \($0.path)" } == [
            "GET /v1/hoard", "GET /v1/runs", "GET /v1/runs/k-ended", "GET /v1/runs/k-ended/output",
            "POST /v1/runs/k-running/cancel",
        ])
        #expect(asked[1].query == "since=7d&repo=/src/my%20C%2B%2B%20repo&runner=alpha&state=running&sink=0")
        #expect(asked[3].query == "stdout=6&stderr=3")
        #expect(asked[0].query == "")
    }

    @Test func givesServesWordsForARefusal() async throws {
        let (p, client, _) = try await startFake(scenario)
        defer { Task { await p.stop() } }
        await #expect(throws: APIError.status(409, "the runner is still stopping the sandbox; try again")) {
            try await client.cancel("k-stopping")
        }
        await #expect(throws: APIError.status(404, "no such path")) { try await client.run("k-nothing") }
        await #expect(throws: APIError.status(502, "the sink did not answer within 10s")) { try await client.run("k-faraway") }
    }

    /// serve's `day_key_problem` on an error says a new day key mends it,
    /// and which problem; the words alone never do.
    @Test func saysWhenADayKeyProblemStoppedTheAnswer() async throws {
        let (p, client, control) = try await startFake(scenario)
        defer { Task { await p.stop() } }
        try await control.route("GET /v1/runs/k-late/output", status: 502,
                                body: #"{"error":"the day key has expired","day_key_problem":"ended"}"#)
        await #expect(throws: APIError.dayKey(.ended, 502, "the day key has expired")) { try await client.output("k-late") }
        try await control.route("GET /v1/runs/k-new/output", status: 502,
                                body: #"{"error":"the laptop has no day key yet","day_key_problem":"missing"}"#)
        await #expect(throws: APIError.dayKey(.missing, 502, "the laptop has no day key yet")) { try await client.output("k-new") }
        try await control.route("GET /v1/runs/k-words/output", status: 502, body: #"{"error":"the day key has expired"}"#)
        await #expect(throws: APIError.status(502, "the day key has expired")) { try await client.output("k-words") }
        #expect(APIError.dayKey(.ended, 502, "the day key has expired").description == "serve answered 502: the day key has expired")
    }

    @Test func isRefusedWithAnotherToken() async throws {
        let (p, client, _) = try await startFake(scenario)
        defer { Task { await p.stop() } }
        var wrong = client.ready
        wrong.token = "not-the-token"
        await #expect(throws: APIError.status(401, "Unauthorized")) { try await APIClient(ready: wrong).health() }
    }

    @Test func saysWhenAnAnswerIsNotTheShapeAskedFor() async throws {
        let (p, client, _) = try await startFake(scenario)
        defer { Task { await p.stop() } }
        do {
            _ = try await client.run("k-junk")
            Issue.record("no error")
        } catch {
            guard case .badAnswer = error else { Issue.record("not badAnswer: \(error)"); return }
        }
    }

    @Test func givesARunsJSONAsServeWroteIt() async throws {
        let (p, client, control) = try await startFake(scenario)
        defer { Task { await p.stop() } }
        // Keys out of order, spaces, and numbers a Double would round or reword.
        let run = #"{"state":"ended", "key":"k-big","duration_seconds":487.50,"live":{"seen":"2026-12-15T13:00:00Z","age_seconds":0.4,"memory_bytes":9007199254740993,"cpu_seconds":1.0}}"#
        try await control.route("GET /v1/runs/k-big", status: 200, body: #"{"sink":\#(Self.noSink), "run" : \#(run)}"#)
        let bytes = try await client.runJSON("k-big")
        #expect(String(decoding: bytes, as: UTF8.self) == run)

        await #expect(throws: APIError.status(502, "the sink did not answer within 10s")) { try await client.runJSON("k-faraway") }
        do {
            _ = try await client.runJSON("k-junk")
            Issue.record("no error")
        } catch {
            guard case .badAnswer = error else { Issue.record("not badAnswer: \(error)"); return }
        }
    }

    @Test func saysWhenServeCannotBeReached() async throws {
        let (p, client, _) = try await startFake(scenario)
        await p.stop()
        do {
            _ = try await client.health()
            Issue.record("no error")
        } catch {
            guard case .transport = error else { Issue.record("not transport: \(error)"); return }
        }
    }

    @Test func outputWaitsLongerThanServeGivesTheSink() {
        // serve gives the sink's output query 30 s and then answers in its
        // own words; the request outlasts that so those words arrive.
        let c = APIClient(ready: Ready(listen: "127.0.0.1:4000", token: "t", version: "v"))
        #expect(c.outputRequest("k", from: OutputCursor()).timeoutInterval == 40)
    }

    @Test func theRunListWaitsLongerThanServeGivesTheSink() {
        // serve gives the run list's sink 30 s too.
        let c = APIClient(ready: Ready(listen: "127.0.0.1:4000", token: "t", version: "v"))
        #expect(c.runsRequest(RunsQuery()).timeoutInterval == 40)
    }

    @Test func keepsAnIdWithASlashOneSegment() {
        let c = APIClient(ready: Ready(listen: "127.0.0.1:4000", token: "t", version: "v"))
        #expect(c.url(scheme: "http", ["v1", "runs", "a/b c"]).absoluteString == "http://127.0.0.1:4000/v1/runs/a%2Fb%20c")
    }
}
