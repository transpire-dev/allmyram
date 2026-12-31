// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Darwin
import Foundation
import Testing
@testable import HoardKit

/// `allmyram setup-state` and `init`, run for real over a temporary config
/// and an agent serving a software key.
@Suite struct SetupCommandTests {
    @Test func aFreshLaptopIsNotSetUp() async throws {
        let place = try SetupPlace()
        let state = try await SetupCommand.state(place.cli, config: place.config, timeout: .seconds(60),
                                                 environment: place.environment)
        #expect(!state.setUp)
        #expect(state.runners == [])
        #expect(state.sinks == [])
    }

    @Test func initSetsTheLaptopUpAndAnotherInitNeedsNewOwner() async throws {
        let place = try SetupPlace()
        let key = SoftwareOwnerKey(prompts: false)
        let agent = OwnerKeyAgent(socket: place.socket, lock: place.lock, keys: { [key] })
        #expect(try agent.start())
        defer { agent.stop() }
        let fingerprint = SSHWire.fingerprint(key.publicKeyX963)

        let outcome = try await SetupCommand.initLaptop(
            place.cli, config: place.config, ownerFingerprint: fingerprint, agentSocket: place.socket.path,
            newOwner: false, timeout: .seconds(60), environment: place.environment)
        #expect(outcome.ownerFingerprint == fingerprint)
        #expect(outcome.clientKeyFingerprint.hasPrefix("SHA256:"))
        #expect(outcome.droppedRunners == [])
        #expect(outcome.droppedSinks == [])

        let state = try await SetupCommand.state(place.cli, config: place.config, timeout: .seconds(60),
                                                 environment: place.environment)
        #expect(state.setUp)
        #expect(state.ownerFingerprint == fingerprint)
        #expect(state.ownerAgentSocket == place.socket.path)

        do {
            _ = try await SetupCommand.initLaptop(
                place.cli, config: place.config, ownerFingerprint: fingerprint, agentSocket: place.socket.path,
                newOwner: false, timeout: .seconds(60), environment: place.environment)
            Issue.record("a second init without newOwner succeeded")
        } catch let error as CLILinkError {
            #expect(error.description.contains("already has an owner"), "\(error)")
        }

        let again = try await SetupCommand.initLaptop(
            place.cli, config: place.config, ownerFingerprint: fingerprint, agentSocket: place.socket.path,
            newOwner: true, timeout: .seconds(60), environment: place.environment)
        #expect(again.ownerFingerprint == fingerprint)
    }

    /// The CLI finds Hoard's agent where Hoard puts it: `init` with no key
    /// named uses the socket the CLI computes from HOME (laptopdir's
    /// HoardAgentSocket) and records it, and that is Hoard's own, even from
    /// a HOME with a trailing slash.
    @Test func theCLIFindsHoardsSocketWhereHoardPutsIt() async throws {
        let place = try SetupPlace()
        let host = OwnerKeyHost(directory: OwnerKeyHost.directory(home: place.dir.path), maker: SoftwareKeyMaker())
        try #require(host.startAgent() == .serving)
        defer { host.stop() }
        let key = try host.store.makeOwner(prompts: false)
        var environment = place.environment
        environment["HOME"] = place.dir.path + "/"
        // The CLI starts Hoard when nothing answers where it looks. Run from
        // inside an app bundle, it opens that bundle, so a CLI that looked in
        // the wrong place opens this empty one and fails, never Hoard.app.
        let helpers = place.dir.appendingPathComponent("Nothing.app/Contents/Helpers")
        try FileManager.default.createDirectory(at: helpers, withIntermediateDirectories: true)
        let cli = helpers.appendingPathComponent("allmyram")
        try FileManager.default.copyItem(at: place.cli, to: cli)

        let outcome: InitOutcome = try await LinkCommand.run(
            cli, command: "init", arguments: ["--config", place.config, "--json"],
            environment: environment, timeout: .seconds(60)) { (_: InitOutcome) in false }
        #expect(outcome.ownerFingerprint == SSHWire.fingerprint(key.publicKeyX963))
        let state = try await SetupCommand.state(place.cli, config: place.config, timeout: .seconds(60),
                                                 environment: environment)
        #expect(state.ownerAgentSocket == host.socket.path)
    }

    /// `renew-day-key` gets a new day key from the owner key whatever is
    /// left of the current one; with the owner key's agent gone, the CLI's
    /// own line is the error, and the setup names that agent.
    @Test func renewDayKeyReplacesTheDayKeyAndSaysWhyWhenItCannot() async throws {
        let place = try SetupPlace()
        let key = SoftwareOwnerKey(prompts: false)
        let agent = OwnerKeyAgent(socket: place.socket, lock: place.lock, keys: { [key] })
        #expect(try agent.start())
        defer { agent.stop() }
        _ = try await SetupCommand.initLaptop(
            place.cli, config: place.config, ownerFingerprint: SSHWire.fingerprint(key.publicKeyX963),
            agentSocket: place.socket.path, newOwner: false, timeout: .seconds(60), environment: place.environment)
        let dayCert = URL(fileURLWithPath: place.config).deletingLastPathComponent().appendingPathComponent("day-key-cert.pub")
        let before = try Data(contentsOf: dayCert)

        try await SetupCommand.renewDayKey(place.cli, config: place.config, timeout: .seconds(60),
                                           environment: place.environment)
        let after = try Data(contentsOf: dayCert)
        #expect(after != before, "the day key's certificate is unchanged")

        agent.stop()
        do {
            try await SetupCommand.renewDayKey(place.cli, config: place.config, timeout: .seconds(60),
                                               environment: place.environment)
            Issue.record("renew-day-key succeeded with the owner key's agent gone")
        } catch let error as DayKeyRenewalFailure {
            #expect(error.reason.hasPrefix("allmyram renew-day-key: "), "\(error)")
            #expect(error.reason.contains(place.socket.path), "\(error)")
            #expect(error.setupNamesAgent)
        }
        #expect(try Data(contentsOf: dayCert) == after, "a failed renewal changed the day key's certificate")
    }

    /// An owner key in the agent at `$SSH_AUTH_SOCK`, which client.json
    /// leaves unnamed, and the default config: the renewal reaches both
    /// through the environment it is given, as the app's own carries them.
    @Test func renewDayKeyReachesTheAgentAtSSHAuthSockWithTheDefaultConfig() async throws {
        let place = try SetupPlace()
        let key = SoftwareOwnerKey(prompts: false)
        let agent = OwnerKeyAgent(socket: place.socket, lock: place.lock, keys: { [key] })
        #expect(try agent.start())
        defer { agent.stop() }
        var environment = place.environment
        environment["SSH_AUTH_SOCK"] = place.socket.path
        let _: InitOutcome = try await LinkCommand.run(
            place.cli, command: "init", arguments: ["--json", "--owner-key", SSHWire.fingerprint(key.publicKeyX963)],
            environment: environment, timeout: .seconds(60)) { (_: InitOutcome) in false }
        let state = try await SetupCommand.state(place.cli, config: nil, timeout: waitLimit, environment: environment)
        #expect(state.setUp && state.ownerAgentSocket == "")
        let dayCert = place.dir.appendingPathComponent(".config/allmyram/day-key-cert.pub")
        let before = try Data(contentsOf: dayCert)

        try await SetupCommand.renewDayKey(place.cli, config: nil, timeout: .seconds(60), environment: environment)
        #expect(try Data(contentsOf: dayCert) != before, "the day key's certificate is unchanged")
    }

    /// A setup that names no agent leaves the CLI to the agent at
    /// `$SSH_AUTH_SOCK`, which for Hoard is whatever macOS gave it. When
    /// that one lacks the owner key the renewal fails, and says the setup
    /// names no agent, for Hoard's words; the day key is unchanged.
    @Test func renewDayKeyFromAnotherAgentSaysTheSetupNamesNone() async throws {
        let place = try SetupPlace()
        let key = SoftwareOwnerKey(prompts: false)
        let agent = OwnerKeyAgent(socket: place.socket, lock: place.lock, keys: { [key] })
        #expect(try agent.start())
        defer { agent.stop() }
        let other = SoftwareOwnerKey(prompts: false)
        let otherSocket = place.dir.appendingPathComponent("other.sock")
        let otherAgent = OwnerKeyAgent(socket: otherSocket, lock: place.dir.appendingPathComponent("other.lock"),
                                       keys: { [other] })
        #expect(try otherAgent.start())
        defer { otherAgent.stop() }
        var environment = place.environment
        environment["SSH_AUTH_SOCK"] = place.socket.path
        _ = try await SetupCommand.initLaptop(
            place.cli, config: place.config, ownerFingerprint: SSHWire.fingerprint(key.publicKeyX963),
            agentSocket: "", newOwner: false, timeout: .seconds(60), environment: environment)
        #expect(try await SetupCommand.state(place.cli, config: place.config, timeout: waitLimit, environment: environment).ownerAgentSocket == "")
        let dayCert = URL(fileURLWithPath: place.config).deletingLastPathComponent().appendingPathComponent("day-key-cert.pub")
        let before = try Data(contentsOf: dayCert)

        environment["SSH_AUTH_SOCK"] = otherSocket.path
        do {
            try await SetupCommand.renewDayKey(place.cli, config: place.config, timeout: .seconds(60), environment: environment)
            Issue.record("renew-day-key succeeded from an agent without the owner key")
        } catch let error as DayKeyRenewalFailure {
            #expect(!error.setupNamesAgent)
            #expect(error.reason.hasPrefix("allmyram renew-day-key: "), "\(error)")
        }
        #expect(try Data(contentsOf: dayCert) == before, "a failed renewal changed the day key's certificate")
    }

    @Test func timeoutsReadAsTheOwnerWouldSayThem() {
        #expect(LinkCommand.words(.seconds(300)) == "5 minutes")
        #expect(LinkCommand.words(.seconds(60)) == "1 minute")
        #expect(LinkCommand.words(.seconds(90)) == "90 seconds")
        #expect(LinkCommand.words(.seconds(10)) == "10 seconds")
        #expect(LinkCommand.words(.seconds(1)) == "1 second")
        #expect(LinkCommand.words(.milliseconds(500)) == "0.5 seconds")
    }

    @Test func aCommandOverItsTimeoutIsKilledAndSaysSo() async throws {
        let place = try SetupPlace()
        // An agent that takes connections and never answers: init waits on it.
        let fd = socket(AF_UNIX, SOCK_STREAM, 0)
        defer { close(fd) }
        var addr = sockaddr_un()
        addr.sun_family = sa_family_t(AF_UNIX)
        let path = place.socket.path
        withUnsafeMutableBytes(of: &addr.sun_path) { $0.copyBytes(from: Array(path.utf8) + [0]) }
        let bound = withUnsafePointer(to: &addr) {
            $0.withMemoryRebound(to: sockaddr.self, capacity: 1) { bind(fd, $0, socklen_t(MemoryLayout<sockaddr_un>.size)) }
        }
        #expect(bound == 0 && listen(fd, 4) == 0)

        do {
            _ = try await SetupCommand.initLaptop(
                place.cli, config: place.config, ownerFingerprint: "SHA256:AAAA", agentSocket: path,
                newOwner: false, timeout: .milliseconds(500), environment: place.environment)
            Issue.record("init finished")
        } catch let error as CLILinkError {
            #expect(error.description == "allmyram init did not finish within 0.5 seconds", "\(error)")
        }
    }
}

/// A short temporary directory standing in for HOME, holding the config and
/// the agent's socket and lock; unix socket paths are limited to 103 bytes.
private final class SetupPlace {
    let dir: URL
    let cli: URL
    var config: String { dir.appendingPathComponent("config/client.json").path }
    var socket: URL { dir.appendingPathComponent("agent.sock") }
    var lock: URL { dir.appendingPathComponent("agent.lock") }
    var environment: [String: String] { ["HOME": dir.path, "PATH": "/usr/bin:/bin", "TMPDIR": dir.path] }

    init() throws {
        cli = try GoBuild.allmyram
        var template = Array("/tmp/hoard-setup-XXXXXX".utf8CString)
        guard mkdtemp(&template) != nil else { throw POSIXError(POSIXErrorCode(rawValue: errno)!) }
        dir = URL(fileURLWithPath: String(decoding: template.prefix { $0 != 0 }.map { UInt8(bitPattern: $0) }, as: UTF8.self))
    }

    deinit { try? FileManager.default.removeItem(at: dir) }
}
