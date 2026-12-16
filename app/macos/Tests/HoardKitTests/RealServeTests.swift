// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import Testing
@testable import HoardKit

/// allmyram, built from this checkout, when it has a `serve` command.
enum RealServe {
    /// Whether `allmyram serve -h` describes serve's flags. A build of
    /// allmyram that fails is an error, not a skip.
    static func available() throws -> Bool {
        let p = Process()
        p.executableURL = try GoBuild.allmyram
        p.arguments = ["serve", "-h"]
        let out = Pipe()
        p.standardOutput = out
        p.standardError = out
        p.standardInput = FileHandle.nullDevice
        try p.run()
        let text = String(decoding: out.fileHandleForReading.readDataToEndOfFile(), as: UTF8.self)
        p.waitUntilExit()
        return text.contains("listen")
    }
}

@MainActor
@Suite struct RealServeTests {
    @Test(.enabled("allmyram built from this checkout has no serve command yet (allmyram serve -h does not describe --listen)") {
        try RealServe.available()
    })
    func talksToARealServeOverATempConfig() async throws {
        // A config directory with nothing in it: no client.json, no keys,
        // so no sink and nothing that could ask for Touch ID.
        let home = Scenario().dir
        let configDir = home.appendingPathComponent(".config/allmyram")
        try FileManager.default.createDirectory(at: configDir, withIntermediateDirectories: true)
        let configuration = ServeConfiguration(
            executable: try GoBuild.allmyram,
            configPath: configDir.appendingPathComponent("client.json").path,
            environment: ["HOME": home.path, "PATH": "/usr/bin:/bin", "TMPDIR": home.path])
        let session = HoardSession(configuration: configuration)
        session.start()

        try await waitUntil("serve is ready") { session.client != nil }
        let client = try #require(session.client)
        #expect(client.ready.listen.hasPrefix("127.0.0.1:"))

        let health = try await client.health()
        #expect(health.sink.status.asked == false)
        let list = try await client.runs(RunsQuery(sink: false))
        #expect(list.runs.isEmpty)
        #expect(list.sink.skipped != nil)
        do {
            _ = try await client.run("k-no-such-run")
            Issue.record("a run that is not in the ledger was found")
        } catch {
            #expect(error == .status(404, error.statusWords))
        }
        // With no sink the stream sends no snapshot; the session's GET
        // gives the store its Health.
        try await waitUntil("the store holds a Health") { session.store.health != nil }

        let began = ContinuousClock.now
        await session.stop()
        #expect(ContinuousClock.now - began < .seconds(2), "serve ends within 2 s of its input closing")
        await #expect(throws: APIError.self) { try await client.health() }
    }
}

extension APIError {
    var statusWords: String {
        if case .status(_, let words) = self { words } else { "" }
    }
}
