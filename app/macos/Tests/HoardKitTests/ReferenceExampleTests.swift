// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import Testing
@testable import HoardKit

/// The JSON examples of the reference pages, which Go's tests pin byte for
/// byte to what serve and watch write (internal/serve/reference_test.go,
/// internal/hoard/reference_test.go), each read into the Swift type that
/// takes that shape. So what Go writes is what the app reads.
@Suite struct ReferenceExampleTests {
    /// docs/reference, from app/macos.
    static let reference = GoBuild.packageDir
        .deletingLastPathComponent().deletingLastPathComponent()
        .appendingPathComponent("docs/reference")

    /// The contents of each fenced ```json block of a page.
    static func blocks(_ page: String) throws -> [String] {
        let text = try String(contentsOf: reference.appendingPathComponent(page), encoding: .utf8)
        let fence = /(?ms)^[ \t]*```json[ \t]*\n(.*?)\n[ \t]*```/
        return text.matches(of: fence).map { String($0.output.1).trimmingCharacters(in: .whitespacesAndNewlines) }
    }

    @Test func everyServeAPIExampleDecodes() throws {
        let examples = try Self.blocks("serve-api.md")
        #expect(!examples.isEmpty)
        var seen: Set<String> = []
        for example in examples {
            let data = Data(example.utf8)
            let keys = try #require(try JSONSerialization.jsonObject(with: data) as? [String: Any],
                                    "example \(example) is not a JSON object")
            let name: String
            do {
                // As the Go test tells them apart.
                switch true {
                case keys["listen"] != nil:
                    name = "Ready"; _ = try HoardJSON.decode(Ready.self, from: data)
                case keys["error"] != nil && keys["type"] == nil:
                    name = "ErrorBody"; _ = try HoardJSON.decode(ErrorBody.self, from: data)
                case keys["cancelled"] != nil:
                    name = "CancelAnswer"; _ = try HoardJSON.decode(CancelAnswer.self, from: data)
                case keys["frames"] != nil:
                    name = "OutputAnswer"; _ = try HoardJSON.decode(OutputAnswer.self, from: data)
                case keys["run"] != nil && keys["type"] == nil:
                    name = "RunAnswer"; try Self.expectIdentity(HoardJSON.decode(RunAnswer.self, from: data).run, example)
                case keys["runs"] != nil:
                    name = "RunList"; for r in try HoardJSON.decode(RunList.self, from: data).runs { try Self.expectIdentity(r, example) }
                case keys["verdict"] != nil:
                    name = "Health"; _ = try HoardJSON.decode(Health.self, from: data)
                case keys["type"] != nil:
                    name = "Event"
                    let e = try Event(json: data)
                    try Self.expectKnown(e, example)
                    // serve's own disconnected may lack a sink; one saying
                    // the laptop has none carries it, as watch's does.
                    if case .disconnected(_, SinkStatus.noSinkWords, nil) = e { throw MissingSink() }
                default:
                    Issue.record("example \(example) is no shape serve sends")
                    continue
                }
            } catch {
                Issue.record("example \(example) does not decode: \(error)")
                continue
            }
            seen.insert(name)
        }
        #expect(seen == ["Ready", "ErrorBody", "CancelAnswer", "OutputAnswer", "RunAnswer", "RunList", "Health", "Event"])
    }

    /// The reference's macOS run reaches the app with its target; its Linux
    /// runs, like runs recorded before targets were, have none.
    @Test func aRunsTargetDecodes() throws {
        let runs = try Self.blocks("serve-api.md").compactMap { example -> Run? in
            let data = Data(example.utf8)
            guard let keys = try JSONSerialization.jsonObject(with: data) as? [String: Any],
                  keys["run"] != nil, keys["type"] == nil else { return nil }
            return try HoardJSON.decode(RunAnswer.self, from: data).run
        }
        #expect(runs.map { $0.submit?.target } == [nil, "macos"])
    }

    @Test func everyHoardJSONEventExampleDecodes() throws {
        let lines = try Self.blocks("hoard-json.md").flatMap { $0.split(separator: "\n").map(String.init) }
        var types: Set<String> = []
        for line in lines {
            do {
                let e = try Event(json: Data(line.utf8))
                try Self.expectKnown(e, line)
                // watch's disconnected always says the sink's status.
                if case .disconnected(_, _, nil) = e { throw MissingSink() }
                types.insert(Self.typeName(e))
            } catch {
                Issue.record("example \(line) does not decode as an Event: \(error)")
            }
        }
        #expect(types == ["snapshot", "runner", "run", "disconnected", "connected"])
    }

    struct UnknownEvent: Error { let type: String }
    struct MissingSink: Error {}

    /// An event of a type this reader does not know decodes too, as
    /// `.unknown`; an example must be one it knows, and a run in it must
    /// have an identity.
    static func expectKnown(_ e: Event, _ example: String) throws {
        if case .unknown(let type) = e { throw UnknownEvent(type: type) }
        if case .run(_, let r) = e { try expectIdentity(r, example) }
    }

    struct NoIdentity: Error {}

    /// A run the store can hold: one with a key or a run ID.
    static func expectIdentity(_ r: Run, _ example: String) throws {
        if r.id.isEmpty { throw NoIdentity() }
    }

    static func typeName(_ e: Event) -> String {
        switch e {
        case .snapshot: "snapshot"
        case .runner: "runner"
        case .run: "run"
        case .disconnected: "disconnected"
        case .connected: "connected"
        case .unknown(let t): t
        }
    }
}
