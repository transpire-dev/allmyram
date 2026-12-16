// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import Testing
@testable import HoardKit

/// allmyram, built from this checkout, when it has a `serve` command.
enum RealServe {
    /// False only when allmyram says it has no `serve` command; any other
    /// answer runs the test, so a broken `serve` fails it rather than
    /// skipping it. A build of allmyram that fails is an error.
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
        return !text.contains(#"unknown command "serve""#)
    }
}

@MainActor
@Suite struct RealServeTests {
    @Test(.enabled("allmyram built from this checkout has no serve command yet") {
        try RealServe.available()
    })
    func talksToARealServeOverATempConfig() async throws {
        // A config directory as allmyram wants it (0700) with an empty
        // client.json (0600) and an owner public key whose private half no
        // one has: no runner, no sink, no private keys, so nothing that
        // could ask for Touch ID.
        let home = Scenario().dir
        let configDir = home.appendingPathComponent(".config/allmyram")
        try FileManager.default.createDirectory(at: configDir, withIntermediateDirectories: true,
                                                attributes: [.posixPermissions: 0o700])
        let config = configDir.appendingPathComponent("client.json")
        try Data("{}\n".utf8).write(to: config)
        try FileManager.default.setAttributes([.posixPermissions: 0o600], ofItemAtPath: config.path)
        try Data("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIKgzxAzjXr7Zmmfx/KKvRnd/Ng6s+JQXhvT7kZUkJ0Ma\n".utf8)
            .write(to: configDir.appendingPathComponent("owner.pub"))
        let configuration = ServeConfiguration(
            executable: try GoBuild.allmyram, configPath: config.path,
            environment: ["HOME": home.path, "PATH": "/usr/bin:/bin", "TMPDIR": home.path])
        let session = HoardSession(configuration: configuration)
        session.start()
        var stopped = false
        defer { if !stopped { Task { await session.stop() } } }

        try await waitUntil("serve is ready") { session.client != nil }
        let client = try #require(session.client)
        #expect(client.ready.isUsable)

        let health = try await client.health()
        #expect(health.runners.isEmpty)
        // A laptop with no sink: not asked, and said why.
        let sink = health.sink.status
        #expect(sink.asked == false, "\(sink)")
        #expect(sink.answered == false)
        #expect(sink.skipped != nil, "\(sink)")
        #expect(health.verdict != nil)
        let list = try await client.runs(RunsQuery(sink: false))
        #expect(list.runs.isEmpty)
        #expect(list.sink.skipped != nil)
        // Each run endpoint answers 404 with serve's words for a run the
        // ledger does not have.
        func expect404(_ what: String, _ result: Result<Void, APIError>) {
            guard case .failure(.status(404, let words)) = result else {
                Issue.record("\(what): not a 404: \(result)")
                return
            }
            #expect(!words.isEmpty, "\(what) gives words")
        }
        do { _ = try await client.run("k-no-such-run"); expect404("run", .success(())) }
        catch { expect404("run", .failure(error)) }
        do { _ = try await client.output("k-no-such-run"); expect404("output", .success(())) }
        catch { expect404("output", .failure(error)) }
        do { _ = try await client.cancel("k-no-such-run"); expect404("cancel", .success(())) }
        catch { expect404("cancel", .failure(error)) }

        // The WebSocket opens; with no sink its first event is
        // disconnected, and the session's GET gives the store its Health.
        let events = Collector(client.events())
        try await events.wait { u in
            if case .event(.disconnected) = u { true } else { false }
        }
        try await waitUntil("the store holds a Health") { session.store.health != nil }

        let began = ContinuousClock.now
        await session.stop()
        stopped = true
        #expect(ContinuousClock.now - began < .seconds(2), "serve ends within 2 s of its input closing")
        await #expect(throws: APIError.self) { try await client.health() }
    }
}
