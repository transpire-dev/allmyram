// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import HoardFixtures
import HoardKit
import Testing

/// The scenario the docs' screenshots are taken from answers as serve does.
@Test func theScreenshotScenarioDecodesAsServesAnswers() throws {
    let scenario = try #require(try JSONSerialization.jsonObject(with: Fixtures.scenario()) as? [String: Any])
    let routes = try #require(scenario["routes"] as? [String: [String: Any]])
    func answer<T: Decodable>(_ type: T.Type, _ route: String) throws -> T {
        let body = try #require(routes[route]?["body"])
        return try HoardJSON.decode(type, from: JSONSerialization.data(withJSONObject: body))
    }
    #expect(try answer(Health.self, "GET /v1/hoard").runners.count == 3)
    #expect(try answer(RunList.self, "GET /v1/runs").runs.count == Fixtures.runsAllWell.count)
    let failed = try answer(OutputAnswer.self, "GET /v1/runs/k-fail/output")
    #expect(failed.frames.count == 5 && !failed.more)
    #expect(try !answer(OutputAnswer.self, "GET /v1/runs/k-check/output").frames.isEmpty)
    let events = try #require(scenario["events"] as? [String])
    _ = try HoardJSON.decode(Event.self, from: Data(try #require(events.first).utf8))
}
