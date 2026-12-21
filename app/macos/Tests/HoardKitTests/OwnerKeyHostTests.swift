// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Darwin
import Foundation
import Synchronization
import Testing
@testable import HoardKit

/// Hoard's launch for the owner key: the private directory, the agent, and
/// settling a leftover candidate.
@Suite struct OwnerKeyHostTests {
    @Test func theDirectoryIsWhereTheCLILooksForTheSocket() {
        // internal/laptopdir HoardAgentSocket: home + "/Library/Application Support/Hoard/agent.sock".
        let host = OwnerKeyHost(directory: OwnerKeyHost.directory(home: "/Users/someone"), maker: SoftwareKeyMaker())
        #expect(host.socket.path == "/Users/someone/Library/Application Support/Hoard/agent.sock")
        #expect(host.directory.path == "/Users/someone/Library/Application Support/Hoard")
    }

    @Test func startMakesThePrivateDirectoryAndServesTheStoresKeys() async throws {
        let place = try HostPlace()
        let host = place.host()
        let launched = await launch(host, state: { Self.notSetUp })
        defer { host.stop() }
        #expect(launched.started == .serving)
        #expect(launched.store === host.store)
        #expect(try place.mode(place.hoard) == 0o700)

        // The agent reads the store each time: a key made after it started is served.
        #expect(try place.listKeys(host).contains("The agent has no identities."))
        let key = try host.store.makeOwner(prompts: false)
        #expect(try place.listKeys(host).contains(SSHWire.fingerprint(key.publicKeyX963)))
    }

    /// A key file there that won't load (the enclave refuses while the Mac
    /// is locked) makes the agent fail the listing: an empty list would
    /// tell allmyram the key is lost.
    @Test func aKeyThatWontLoadFailsTheListing() async throws {
        let place = try HostPlace()
        _ = try place.host().store.makeOwner(prompts: false)
        let host = OwnerKeyHost(directory: place.hoard, maker: OwnerKeyStoreTests.RefusingToLoad())
        #expect(await launch(host, state: { Self.notSetUp }).started == .serving)
        defer { host.stop() }
        let listed = try place.listKeys(host)
        #expect(listed.contains("error fetching identities"), "\(listed)")
        #expect(!listed.contains("The agent has no identities."))
    }

    @Test func startMakesAnOpenDirectoryPrivate() async throws {
        let place = try HostPlace()
        try FileManager.default.createDirectory(at: place.hoard, withIntermediateDirectories: true,
                                                attributes: [.posixPermissions: 0o755])
        let host = place.host()
        #expect(await launch(host, state: { Self.notSetUp }).started == .serving)
        host.stop()
        #expect(try place.mode(place.hoard) == 0o700)
    }

    @Test func aCandidateTheLaptopTrustsIsPromoted() async throws {
        let place = try HostPlace()
        let host = place.host()
        _ = try host.store.makeOwner(prompts: false)
        let candidate = try host.store.makeCandidate(prompts: false)
        let fp = SSHWire.fingerprint(candidate.publicKeyX963)
        #expect(await launch(host, state: { Self.setUp(owner: fp) }).started == .serving)
        host.stop()
        #expect(host.store.candidate == nil)
        #expect(host.store.owner.map { SSHWire.fingerprint($0.publicKeyX963) } == fp)
    }

    @Test func aCandidateTheLaptopDoesNotTrustIsDiscarded() async throws {
        let place = try HostPlace()
        let host = place.host()
        let owner = try host.store.makeOwner(prompts: false)
        let ownerFP = SSHWire.fingerprint(owner.publicKeyX963)
        _ = try host.store.makeCandidate(prompts: false)
        #expect(await launch(host, state: { Self.setUp(owner: ownerFP) }).started == .serving)
        host.stop()
        #expect(host.store.candidate == nil)
        #expect(host.store.owner.map { SSHWire.fingerprint($0.publicKeyX963) } == ownerFP)
    }

    @Test func aCandidateOnALaptopNotSetUpIsDiscarded() async throws {
        let place = try HostPlace()
        let host = place.host()
        _ = try host.store.makeCandidate(prompts: false)
        #expect(await launch(host, state: { Self.notSetUp }).started == .serving)
        host.stop()
        #expect(host.store.candidate == nil)
    }

    @Test func whenTheLaptopCannotBeReadTheCandidateStays() async throws {
        let place = try HostPlace()
        let host = place.host()
        _ = try host.store.makeCandidate(prompts: false)
        #expect(await launch(host, state: { throw CLILinkError("allmyram setup-state: no") }).started == .serving)
        host.stop()
        #expect(host.store.candidate != nil)
    }

    @Test func asSecondHoardItTouchesNothing() async throws {
        let place = try HostPlace()
        let first = place.host()
        #expect(await launch(first, state: { Self.notSetUp }).started == .serving)
        defer { first.stop() }

        let second = place.host()
        _ = try second.store.makeCandidate(prompts: false)
        let asked = Mutex(false)
        let launched = await launch(second, state: {
            asked.withLock { $0 = true }
            return Self.notSetUp
        })
        #expect(launched.started == .anotherHoard)
        #expect(launched.store == nil)
        #expect(!asked.withLock { $0 })
        #expect(second.store.candidate != nil)
    }

    @Test func stopReleasesTheAgentForTheNextHoard() async throws {
        let place = try HostPlace()
        let first = place.host()
        #expect(await launch(first, state: { Self.notSetUp }).started == .serving)
        first.stop()
        let second = place.host()
        #expect(await launch(second, state: { Self.notSetUp }).started == .serving)
        second.stop()
    }

    @Test func anAgentThatCannotStartSaysWhy() async throws {
        let place = try HostPlace()
        let long = place.hoard.appendingPathComponent(String(repeating: "x", count: 120), isDirectory: true)
        let host = OwnerKeyHost(directory: long, maker: SoftwareKeyMaker())
        let asked = Mutex(false)
        let launched = await launch(host, state: {
            asked.withLock { $0 = true }
            return Self.notSetUp
        })
        #expect(launched.store == nil)
        guard case .failed(let why) = launched.started else {
            Issue.record("expected a failure, got \(launched.started)")
            return
        }
        #expect(why.contains("over macOS's limit"))
        #expect(!asked.withLock { $0 })
    }

    // MARK: where the key is kept

    @Test func asShippedTheKeyIsInTheHomeAndTheEnclave() {
        let place = OwnerKeyPlace.forApp(environment: [:], home: "/Users/someone", bundledCLI: URL(fileURLWithPath: "/bin/sh"))
        #expect(place.directory.path == "/Users/someone/Library/Application Support/Hoard")
        #expect(place.socket.path == "/Users/someone/Library/Application Support/Hoard/agent.sock")
        #expect(place.maker is EnclaveKeyMaker)
        #expect(place.setupCLI?.path == "/bin/sh")
        #expect(place.config == nil)
        #expect(place.environment == nil)
    }

    @Test func aTranslocatedOrMissingCLISetsNothingUp() {
        let moved = URL(fileURLWithPath: "/private/var/folders/x/AppTranslocation/ABC/d/Hoard.app/Contents/Helpers/allmyram")
        #expect(OwnerKeyPlace.standard(home: "/Users/someone", bundledCLI: moved).setupCLI == nil)
        #expect(OwnerKeyPlace.standard(home: "/Users/someone", bundledCLI: nil).setupCLI == nil)
    }

    #if DEBUG
    @Test func aScratchRootHoldsEverything() throws {
        let place = try HostPlace()
        let chosen = OwnerKeyPlace.forApp(environment: ["HOARD_E2E_ROOT": place.dir.path, "HOARD_E2E_SETUP_CLI": "/bin/sh"],
                                          home: "/Users/someone", bundledCLI: nil)
        #expect(chosen.directory.path == place.dir.path + "/Hoard")
        #expect(chosen.socket.path == place.dir.path + "/Hoard/agent.sock")
        #expect(chosen.maker is SoftwareKeyMaker)
        #expect(chosen.setupCLI?.path == "/bin/sh")
        #expect(chosen.config == place.dir.path + "/client.json")
        #expect(chosen.environment?["HOME"] == place.dir.path)
    }

    @Test func aScratchRootPrefersTheBundledCLI() throws {
        let place = try HostPlace()
        let chosen = try OwnerKeyPlace.scratch(root: place.dir.path, setupCLI: "/bin/sh",
                                               bundledCLI: URL(fileURLWithPath: "/bin/ls"))
        #expect(chosen.setupCLI?.path == "/bin/ls")
    }

    @Test func aScratchRootMustBeAnAbsoluteDirectory() throws {
        let place = try HostPlace()
        #expect(throws: OwnerKeyPlace.ScratchRootError.self) {
            try OwnerKeyPlace.scratch(root: "relative/root", setupCLI: nil, bundledCLI: nil)
        }
        #expect(throws: OwnerKeyPlace.ScratchRootError.self) {
            try OwnerKeyPlace.scratch(root: place.dir.path + "/missing", setupCLI: nil, bundledCLI: nil)
        }
        #expect(throws: OwnerKeyPlace.ScratchRootError.self) {
            try OwnerKeyPlace.scratch(root: place.dir.path, setupCLI: place.dir.path + "/nothing", bundledCLI: nil)
        }
    }
    #else
    /// A release build has no scratch root: the variables change nothing.
    @Test func aReleaseBuildIgnoresTheScratchRoot() throws {
        let place = try HostPlace()
        let chosen = OwnerKeyPlace.forApp(environment: ["HOARD_E2E_ROOT": place.dir.path, "HOARD_E2E_SETUP_CLI": "/bin/sh"],
                                          home: "/Users/someone", bundledCLI: nil)
        #expect(chosen.directory.path == "/Users/someone/Library/Application Support/Hoard")
        #expect(chosen.maker is EnclaveKeyMaker)
        #expect(chosen.setupCLI == nil)
        #expect(chosen.config == nil)
    }
    #endif

    /// The app's launch, waiting for the leftover to be settled.
    func launch(_ host: OwnerKeyHost, state: @escaping @Sendable () async throws -> SetupState) async -> OwnerKeyHost.Launch {
        let launched = host.launch(state: state)
        await launched.settled.value
        return launched
    }

    static let notSetUp = SetupState(setUp: false, ownerFingerprint: "", ownerAgentSocket: "", runners: [], sinks: [])

    static func setUp(owner: String) -> SetupState {
        SetupState(setUp: true, ownerFingerprint: owner, ownerAgentSocket: "", runners: [], sinks: [])
    }
}

/// A short temporary directory: macOS caps a unix socket's path at 104
/// bytes, which NSTemporaryDirectory's path eats. Hoard's directory inside
/// it is not made, so the host makes it.
private final class HostPlace {
    let dir: URL
    var hoard: URL { dir.appendingPathComponent("Hoard", isDirectory: true) }

    init() throws {
        var template = Array("/tmp/hoard-host-XXXXXX".utf8CString)
        guard mkdtemp(&template) != nil else { throw POSIXError(POSIXErrorCode(rawValue: errno)!) }
        dir = URL(fileURLWithPath: String(decoding: template.prefix { $0 != 0 }.map { UInt8(bitPattern: $0) }, as: UTF8.self))
    }

    deinit { try? FileManager.default.removeItem(at: dir) }

    func host() -> OwnerKeyHost { OwnerKeyHost(directory: hoard, maker: SoftwareKeyMaker()) }

    func mode(_ url: URL) throws -> Int {
        (try FileManager.default.attributesOfItem(atPath: url.path)[.posixPermissions] as! NSNumber).intValue
    }

    /// `ssh-add -l` against the host's agent: its output, either stream.
    func listKeys(_ host: OwnerKeyHost) throws -> String {
        let p = Process()
        p.executableURL = URL(fileURLWithPath: "/usr/bin/ssh-add")
        p.arguments = ["-l"]
        p.environment = ["SSH_AUTH_SOCK": host.socket.path, "PATH": "/usr/bin:/bin"]
        let out = Pipe()
        p.standardOutput = out
        p.standardError = out
        try p.run()
        let data = out.fileHandleForReading.readDataToEndOfFile()
        p.waitUntilExit()
        return String(decoding: data, as: UTF8.self)
    }
}
