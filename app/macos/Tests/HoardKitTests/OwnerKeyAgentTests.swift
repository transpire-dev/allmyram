// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import CryptoKit
import Darwin
import Foundation
import Synchronization
import Testing
@testable import HoardKit

/// The ssh-agent Hoard serves the owner key through, checked with OpenSSH's
/// own tools and with raw agent messages.
@Suite struct OwnerKeyAgentTests {
    @Test func sshAddListsTheKey() throws {
        let place = try AgentPlace()
        let key = SoftwareOwnerKey(prompts: false)
        let agent = place.agent([key])
        #expect(try agent.start())
        defer { agent.stop() }

        let run = try place.run("/usr/bin/ssh-add", ["-l"])
        #expect(run.status == 0)
        #expect(run.output.contains(SSHWire.fingerprint(key.publicKeyX963)))
        #expect(run.output.contains("allmyram owner key"))
    }

    @Test func sshKeygenSignsAndVerifies() throws {
        let place = try AgentPlace()
        let key = SoftwareOwnerKey(prompts: false)
        let agent = place.agent([key])
        #expect(try agent.start())
        defer { agent.stop() }

        let line = "ecdsa-sha2-nistp256 \(SSHWire.publicKeyBlob(key.publicKeyX963).base64EncodedString())"
        let pub = place.dir.appendingPathComponent("owner.pub")
        try "\(line) owner\n".write(to: pub, atomically: true, encoding: .utf8)
        let allowed = place.dir.appendingPathComponent("allowed")
        try "owner@test \(line)\n".write(to: allowed, atomically: true, encoding: .utf8)
        let message = place.dir.appendingPathComponent("message")
        try Data("sign me".utf8).write(to: message)

        let sign = try place.run("/usr/bin/ssh-keygen", ["-Y", "sign", "-q", "-f", pub.path, "-n", "test", message.path])
        #expect(sign.status == 0, "\(sign.output)")
        let verify = try place.run(
            "/usr/bin/ssh-keygen",
            ["-Y", "verify", "-f", allowed.path, "-I", "owner@test", "-n", "test", "-s", message.path + ".sig"],
            input: message)
        #expect(verify.status == 0, "\(verify.output)")
    }

    @Test func noKeysListsNone() throws {
        let place = try AgentPlace()
        let agent = place.agent([])
        #expect(try agent.start())
        defer { agent.stop() }

        let run = try place.run("/usr/bin/ssh-add", ["-l"])
        #expect(run.status == 1)
        #expect(run.output.contains("The agent has no identities."))
    }

    @Test func twoKeysDuringReplacement() throws {
        let place = try AgentPlace()
        let old = SoftwareOwnerKey(prompts: false)
        let new = SoftwareOwnerKey(prompts: false)
        let agent = place.agent([old, new])
        #expect(try agent.start())
        defer { agent.stop() }

        let run = try place.run("/usr/bin/ssh-add", ["-l"])
        #expect(run.status == 0)
        #expect(run.output.contains(SSHWire.fingerprint(old.publicKeyX963)))
        #expect(run.output.contains(SSHWire.fingerprint(new.publicKeyX963)))

        let client = try AgentClient(place.socket)
        for key in [old, new] {
            let data = Data("allmyram-test\0".utf8)
            let reply = try #require(try client.ask(signRequest(key, data)))
            #expect(reply.first == 14)
            #expect(try verifies(reply, key: key, data: data))
        }
    }

    @Test func otherRequestsFail() throws {
        let place = try AgentPlace()
        let agent = place.agent([SoftwareOwnerKey(prompts: false)])
        #expect(try agent.start())
        defer { agent.stop() }

        let client = try AgentClient(place.socket)
        let addIdentity = Data([17]) + SSHWire.string("ecdsa-sha2-nistp256")
        #expect(try client.ask(addIdentity) == Data([5]))
        let stranger = SoftwareOwnerKey(prompts: false)
        #expect(try client.ask(signRequest(stranger, Data("x".utf8))) == Data([5]))
        // A sign request too short to hold its fields.
        #expect(try client.ask(Data([13, 0, 0])) == Data([5]))
    }

    @Test func oversizedAndTruncatedRequests() throws {
        let place = try AgentPlace()
        let agent = place.agent([SoftwareOwnerKey(prompts: false)])
        #expect(try agent.start())
        defer { agent.stop() }

        let oversized = try AgentClient(place.socket)
        oversized.write(Data([0x7f, 0xff, 0xff, 0xff]))
        #expect(oversized.readToEnd() == Data())

        let truncated = try AgentClient(place.socket)
        truncated.write(Data([0, 0, 0, 10, 11, 0, 0, 0, 0]))
        truncated.closeWriting()
        #expect(truncated.readToEnd() == Data())

        let run = try place.run("/usr/bin/ssh-add", ["-l"])
        #expect(run.status == 0)
    }

    @Test func refusedSignatureIsFailure() throws {
        let place = try AgentPlace()
        let key = RefusingKey()
        let agent = place.agent([key])
        #expect(try agent.start())
        defer { agent.stop() }

        let client = try AgentClient(place.socket)
        #expect(try client.ask(signRequest(key, Data("x".utf8))) == Data([5]))
    }

    @Test func keysThatCanNotBeUsedFailListingAndSigning() throws {
        let place = try AgentPlace()
        let key = SoftwareOwnerKey(prompts: false)
        let agent = OwnerKeyAgent(socket: place.socket, lock: place.lock,
                                  keys: { throw OwnerKeyStoreTests.RefusingToLoad.locked })
        #expect(try agent.start())
        defer { agent.stop() }

        let client = try AgentClient(place.socket)
        #expect(try client.ask(Data([11])) == Data([5]))
        #expect(try client.ask(signRequest(key, Data("x".utf8))) == Data([5]))
    }

    /// A client that hangs up while its signature waits on the owner
    /// cancels it, which takes macOS's dialog down.
    @Test func aClientThatHangsUpCancelsItsSignature() throws {
        let place = try AgentPlace()
        let key = BlockingKey()
        defer { key.release() }
        let agent = place.agent([key])
        #expect(try agent.start())
        defer { agent.stop() }

        let client = try AgentClient(place.socket, timeout: 1)
        client.write(framed(signRequest(key, Data("x".utf8))))
        try #require(key.waitUntilAsked())
        shutdown(client.fd, SHUT_RDWR)  // as a client killed mid-wait
        #expect(key.waitUntilCancelled())

        // The agent still answers others.
        let run = try place.run("/usr/bin/ssh-add", ["-l"])
        #expect(run.status == 0)
    }

    @Test func aSignatureThatEndsIsNotCancelled() throws {
        let place = try AgentPlace()
        let key = CancelRecordingKey()
        let agent = place.agent([key])
        #expect(try agent.start())
        defer { agent.stop() }
        let client = try AgentClient(place.socket)
        let reply = try #require(try client.ask(signRequest(key, Data("x".utf8))))
        #expect(reply.first == 14)
        // The client hangs up after its answer: that cancels nothing, since
        // the signature it asked for is done.
        shutdown(client.fd, SHUT_RDWR)
        Thread.sleep(forTimeInterval: 0.3)
        #expect(!key.wasCancelled)
    }

    @Test func stopEndsAWaitingSignature() throws {
        let place = try AgentPlace()
        let key = BlockingKey()
        defer { key.release() }
        let agent = place.agent([key])
        #expect(try agent.start())
        defer { agent.stop() }

        // The read gives up at the wait limit, and then returns nil, not the
        // empty end that stop gives.
        let client = try AgentClient(place.socket, timeout: Int(waitLimit.components.seconds))
        client.write(framed(signRequest(key, Data("x".utf8))))
        try #require(key.waitUntilAsked())
        let stopped = ContinuousClock.now
        agent.stop()
        #expect(client.readToEnd() == Data())
        #expect(ContinuousClock.now - stopped < waitLimit)
        #expect(!FileManager.default.fileExists(atPath: place.socket.path))
    }

    @Test func secondAgentLeavesTheFirst() throws {
        let place = try AgentPlace()
        let first = place.agent([SoftwareOwnerKey(prompts: false)])
        #expect(try first.start())
        defer { first.stop() }

        let second = place.agent([])
        #expect(try second.start() == false)
        second.stop()

        let run = try place.run("/usr/bin/ssh-add", ["-l"])
        #expect(run.status == 0)
    }

    @Test func leftoverSocketIsReplaced() throws {
        let place = try AgentPlace()
        try place.leaveStaleSocket()
        #expect(FileManager.default.fileExists(atPath: place.socket.path))

        let agent = place.agent([SoftwareOwnerKey(prompts: false)])
        #expect(try agent.start())
        defer { agent.stop() }

        let run = try place.run("/usr/bin/ssh-add", ["-l"])
        #expect(run.status == 0)
    }

    @Test func aFileAtTheSocketPathIsLeftAlone() throws {
        let place = try AgentPlace()
        try Data("not a socket".utf8).write(to: place.socket)

        let agent = place.agent([])
        #expect(throws: OwnerKeyAgent.SocketPathTaken.self) { try agent.start() }
        #expect(try Data(contentsOf: place.socket) == Data("not a socket".utf8))
        // The failed start leaves the lock free for the next one.
        try FileManager.default.removeItem(at: place.socket)
        let next = place.agent([])
        #expect(try next.start())
        next.stop()
    }

    @Test func listingWhileSigningWaits() throws {
        let place = try AgentPlace()
        let key = BlockingKey()
        defer { key.release() }
        let agent = place.agent([key])
        #expect(try agent.start())
        defer { agent.stop() }

        let signer = try AgentClient(place.socket)
        signer.write(framed(signRequest(key, Data("x".utf8))))
        try #require(key.waitUntilAsked())

        // A raw listing first, whose read has a deadline: if a waiting
        // signature held up listings, ssh-add would hang the suite.
        let lister = try AgentClient(place.socket)
        try #require(try lister.ask(Data([11]))?.first == 12)

        let run = try place.run("/usr/bin/ssh-add", ["-l"])
        #expect(run.status == 0)
        #expect(run.output.contains(SSHWire.fingerprint(key.publicKeyX963)))
    }

    @Test func tooLongASocketPathFails() throws {
        let place = try AgentPlace()
        let long = place.dir.appendingPathComponent(String(repeating: "s", count: 110))
        let agent = OwnerKeyAgent(socket: long, lock: place.lock, keys: { [] })
        #expect(throws: OwnerKeyAgent.SocketPathTooLong.self) { try agent.start() }
        // The failed start leaves the lock free for the next one.
        let next = place.agent([])
        #expect(try next.start())
        next.stop()
    }

    @Test func aBrokenListenerReleasesTheSocketAndLock() throws {
        let place = try AgentPlace()
        let agent = place.agent([])
        #expect(try agent.start())
        defer { agent.stop() }

        let ended = try #require(agent.breakListeningForTesting())
        try #require(ended.wait(timeout: .now() + 60))

        #expect(!FileManager.default.fileExists(atPath: place.socket.path))
        let next = place.agent([])
        #expect(try next.start())
        next.stop()
    }

    @Test func stopWaitsForABrokenListenersRelease() throws {
        let place = try AgentPlace()
        let agent = place.agent([])
        #expect(try agent.start())

        // Hold the broken listener's release at the point where it has
        // claimed the listening, as a stop() arriving then would find it.
        let claimed = DispatchSemaphore(value: 0)
        let go = DispatchSemaphore(value: 0)
        defer { go.signal() }
        agent.beforeBrokenReleaseForTesting.withLock {
            $0 = {
                claimed.signal()
                go.wait()
            }
        }
        _ = try #require(agent.breakListeningForTesting())
        try #require(claimed.wait(timeout: .now() + 60) == .success)

        let stopped = DispatchSemaphore(value: 0)
        Thread {
            agent.stop()
            stopped.signal()
        }.start()
        // stop() must not return while the release it found is still going.
        #expect(stopped.wait(timeout: .now() + .milliseconds(200)) == .timedOut)
        go.signal()
        try #require(stopped.wait(timeout: .now() + 60) == .success)

        #expect(!FileManager.default.fileExists(atPath: place.socket.path))
        let next = place.agent([])
        #expect(try next.start())
        next.stop()
    }

    /// A process being spawned holds a copy of the lock's open file until its
    /// exec; a duplicate descriptor held across stop() stands in for it.
    @Test func aCopyOfTheLockDescriptorDoesNotHoldTheLock() throws {
        let place = try AgentPlace()
        let agent = place.agent([])
        #expect(try agent.start())
        defer { agent.stop() }
        let copy = dup(try #require(agent.lockDescriptorForTesting()))
        try #require(copy >= 0)
        defer { close(copy) }
        agent.stop()

        let next = place.agent([])
        #expect(try next.start())
        next.stop()
    }

    /// Hoard stops and restarts its agent when a key is made or replaced,
    /// while it may be spawning allmyram. A process being spawned briefly
    /// shares every open file of Hoard's, the lock's included, so the lock
    /// must be free the moment stop() returns, whatever is being spawned.
    @Test func restartWhileSpawning() throws {
        let place = try AgentPlace()
        let spawning = Spawning()
        defer { spawning.end() }

        var refused = 0
        for _ in 0..<200 {
            let agent = place.agent([])
            if try !agent.start() { refused += 1 }
            agent.stop()
        }
        #expect(refused == 0)
        #expect(spawning.count > 0)
    }

    /// The deadline the other tests rely on to fail rather than hang when the
    /// agent stops answering.
    @Test func aSilentAgentTimesOutTheTool() throws {
        let place = try AgentPlace()
        let fd = try place.listenWithoutAnswering()
        defer { close(fd) }
        #expect(throws: ToolTimedOut.self) {
            try place.run("/usr/bin/ssh-add", ["-l"], deadline: .milliseconds(500))
        }
    }

    @Test func helperAddressRefusesALongPath() {
        #expect(throws: POSIXError.self) { try unixAddress(String(repeating: "s", count: 104)) }
    }
}

// MARK: - Helpers

/// Spawns /usr/bin/true over and over on its own thread until `end()`.
private final class Spawning: Sendable {
    private let running = Atomic<Bool>(true)
    private let spawned = Atomic<Int>(0)
    private let ended = DispatchSemaphore(value: 0)

    var count: Int { spawned.load(ordering: .relaxed) }

    init() {
        Thread { [self] in
            while running.load(ordering: .relaxed) {
                let p = Process()
                p.executableURL = URL(fileURLWithPath: "/usr/bin/true")
                guard (try? p.run()) != nil else { break }
                p.waitUntilExit()
                spawned.add(1, ordering: .relaxed)
            }
            ended.signal()
        }.start()
    }

    func end() {
        running.store(false, ordering: .relaxed)
        ended.wait()
    }
}

private struct ToolTimedOut: Error, CustomStringConvertible {
    let tool: String
    var description: String { "\(tool) did not finish before its deadline" }
}

/// A short temp directory for the socket and lock: macOS caps a unix
/// socket's path at 104 bytes, which NSTemporaryDirectory's path eats.
private final class AgentPlace {
    let dir: URL
    var socket: URL { dir.appendingPathComponent("agent.sock") }
    var lock: URL { dir.appendingPathComponent("agent.lock") }

    init() throws {
        var template = Array("/tmp/hoard-agent-XXXXXX".utf8CString)
        guard mkdtemp(&template) != nil else { throw POSIXError(POSIXErrorCode(rawValue: errno)!) }
        dir = URL(fileURLWithPath: String(decoding: template.prefix { $0 != 0 }.map { UInt8(bitPattern: $0) }, as: UTF8.self))
    }

    deinit { try? FileManager.default.removeItem(at: dir) }

    func agent(_ keys: [any OwnerKeySigner]) -> OwnerKeyAgent {
        OwnerKeyAgent(socket: socket, lock: lock, keys: { keys })
    }

    /// A socket file nobody listens on, as a crashed Hoard leaves it.
    func leaveStaleSocket() throws {
        close(try bound())
    }

    /// A socket that takes connections and never answers them; the caller closes it.
    func listenWithoutAnswering() throws -> Int32 {
        let fd = try bound()
        guard listen(fd, 4) == 0 else {
            close(fd)
            throw POSIXError(POSIXErrorCode(rawValue: errno)!)
        }
        return fd
    }

    private func bound() throws -> Int32 {
        let fd = socket_unix()
        var address = try unixAddress(socket.path)
        let bound = withUnsafePointer(to: &address) {
            $0.withMemoryRebound(to: sockaddr.self, capacity: 1) {
                bind(fd, $0, socklen_t(MemoryLayout<sockaddr_un>.size))
            }
        }
        guard bound == 0 else {
            close(fd)
            throw POSIXError(POSIXErrorCode(rawValue: errno)!)
        }
        return fd
    }

    /// Runs an OpenSSH tool against the agent; stdout and stderr together.
    /// OpenSSH has no deadline of its own for an agent that doesn't answer,
    /// so a tool still running at `deadline` is killed and the test fails.
    /// The tools print a few lines, well under a pipe's buffer, so reading
    /// after the exit can't block them.
    func run(_ tool: String, _ arguments: [String], input: URL? = nil, deadline: Duration = waitLimit)
        throws -> (status: Int32, output: String)
    {
        let p = Process()
        p.executableURL = URL(fileURLWithPath: tool)
        p.arguments = arguments
        p.environment = ["SSH_AUTH_SOCK": socket.path, "HOME": dir.path, "PATH": "/usr/bin:/bin"]
        let out = Pipe()
        p.standardOutput = out
        p.standardError = out
        p.standardInput = try input.map { try FileHandle(forReadingFrom: $0) } ?? FileHandle.nullDevice
        let exited = DispatchSemaphore(value: 0)
        p.terminationHandler = { _ in exited.signal() }
        try p.run()
        let (seconds, attoseconds) = deadline.components
        let nanoseconds = Int(seconds) * 1_000_000_000 + Int(attoseconds / 1_000_000_000)
        if exited.wait(timeout: .now() + .nanoseconds(nanoseconds)) == .timedOut {
            // SIGKILL, which a stopped child can't leave pending as it can SIGTERM.
            kill(p.processIdentifier, SIGKILL)
            exited.wait()
            throw ToolTimedOut(tool: tool)
        }
        let text = String(decoding: out.fileHandleForReading.readDataToEndOfFile(), as: UTF8.self)
        return (p.terminationStatus, text)
    }
}

private func socket_unix() -> Int32 {
    let fd = socket(AF_UNIX, SOCK_STREAM, 0)
    var on: Int32 = 1
    setsockopt(fd, SOL_SOCKET, SO_NOSIGPIPE, &on, socklen_t(MemoryLayout<Int32>.size))
    return fd
}

private func unixAddress(_ path: String) throws -> sockaddr_un {
    var address = sockaddr_un()
    let bytes = Array(path.utf8)
    guard bytes.count < MemoryLayout.size(ofValue: address.sun_path) else { throw POSIXError(.ENAMETOOLONG) }
    address.sun_family = sa_family_t(AF_UNIX)
    withUnsafeMutableBytes(of: &address.sun_path) { $0.copyBytes(from: bytes) }
    return address
}

/// One raw connection to the agent.
private final class AgentClient {
    let fd: Int32

    init(_ socket: URL, timeout: Int = 10) throws {
        var address = try unixAddress(socket.path)
        fd = socket_unix()
        // A bounded read, so a test that the agent fails ends instead of hanging.
        var limit = timeval(tv_sec: timeout, tv_usec: 0)
        setsockopt(fd, SOL_SOCKET, SO_RCVTIMEO, &limit, socklen_t(MemoryLayout<timeval>.size))
        let connected = withUnsafePointer(to: &address) {
            $0.withMemoryRebound(to: sockaddr.self, capacity: 1) {
                connect(fd, $0, socklen_t(MemoryLayout<sockaddr_un>.size))
            }
        }
        guard connected == 0 else {
            close(fd)
            throw POSIXError(POSIXErrorCode(rawValue: errno)!)
        }
    }

    deinit { close(fd) }

    func write(_ data: Data) {
        _ = data.withUnsafeBytes { Darwin.write(fd, $0.baseAddress, $0.count) }
    }

    func closeWriting() { shutdown(fd, SHUT_WR) }

    /// Everything until the agent closes, or nil if the read timed out.
    func readToEnd() -> Data? {
        var all = Data()
        var buffer = [UInt8](repeating: 0, count: 4096)
        while true {
            let n = read(fd, &buffer, buffer.count)
            if n == 0 { return all }
            if n < 0 { return nil }
            all.append(contentsOf: buffer[..<n])
        }
    }

    /// Sends one message and returns the reply's body, or nil if the agent
    /// closed or didn't answer.
    func ask(_ body: Data) throws -> Data? {
        write(framed(body))
        guard let header = readExactly(4) else { return nil }
        let length = header.reduce(0) { $0 << 8 | Int($1) }
        return readExactly(length)
    }

    private func readExactly(_ count: Int) -> Data? {
        var got = Data()
        var buffer = [UInt8](repeating: 0, count: 4096)
        while got.count < count {
            let n = read(fd, &buffer, min(buffer.count, count - got.count))
            if n <= 0 { return nil }
            got.append(contentsOf: buffer[..<n])
        }
        return got
    }
}

private func framed(_ body: Data) -> Data {
    var length = UInt32(body.count).bigEndian
    return Data(bytes: &length, count: 4) + body
}

private func signRequest(_ key: any OwnerKeySigner, _ data: Data) -> Data {
    Data([13]) + SSHWire.string(SSHWire.publicKeyBlob(key.publicKeyX963)) + SSHWire.string(data)
        + Data([0, 0, 0, 0])
}

/// Checks a sign response's ssh signature blob against the key with ssh-keygen's
/// counterpart in CryptoKit.
private func verifies(_ reply: Data, key: any OwnerKeySigner, data: Data) throws -> Bool {
    var response = WireReader(reply.dropFirst())
    guard let blob = response.string(), response.isAtEnd else { return false }
    var signatureBlob = WireReader(blob)
    guard signatureBlob.string() == Data("ecdsa-sha2-nistp256".utf8), let inner = signatureBlob.string()
    else { return false }
    var scalars = WireReader(inner)
    guard let r = scalars.string(), let s = scalars.string() else { return false }
    func scalar(_ mpint: Data) -> Data {
        let trimmed = mpint.drop { $0 == 0 }
        return Data(repeating: 0, count: 32 - trimmed.count) + trimmed
    }
    let signature = try P256.Signing.ECDSASignature(rawRepresentation: scalar(r) + scalar(s))
    return try P256.Signing.PublicKey(x963Representation: key.publicKeyX963).isValidSignature(signature, for: data)
}

private struct Refused: Error {}

/// A key whose owner cancels every prompt.
private struct RefusingKey: OwnerKeySigner {
    let inner = SoftwareOwnerKey(prompts: true)
    var publicKeyX963: Data { inner.publicKeyX963 }
    var prompts: Bool { true }
    func signature(for data: Data, reason: String, cancel: SignatureCancel) throws -> Data { throw Refused() }
}

/// A key whose prompt waits until the test releases it.
/// Signs at once, and records whether the agent ever cancelled a signature.
private final class CancelRecordingKey: OwnerKeySigner {
    let inner = SoftwareOwnerKey(prompts: false)
    private let cancelled = Mutex(false)

    var publicKeyX963: Data { inner.publicKeyX963 }
    var prompts: Bool { false }
    var wasCancelled: Bool { cancelled.withLock { $0 } }

    func signature(for data: Data, reason: String, cancel: SignatureCancel) throws -> Data {
        cancel.onCancel { self.cancelled.withLock { $0 = true } }
        return try inner.signature(for: data, reason: reason, cancel: cancel)
    }
}

private final class BlockingKey: OwnerKeySigner {
    let inner = SoftwareOwnerKey(prompts: true)
    private let asked = DispatchSemaphore(value: 0)
    private let answered = DispatchSemaphore(value: 0)

    var publicKeyX963: Data { inner.publicKeyX963 }
    var prompts: Bool { true }

    private let cancelled = DispatchSemaphore(value: 0)

    func signature(for data: Data, reason: String, cancel: SignatureCancel) throws -> Data {
        // A cancelled prompt ends as one the owner cancelled.
        cancel.onCancel { [answered, cancelled] in
            cancelled.signal()
            answered.signal()
        }
        asked.signal()
        answered.wait()
        throw Refused()
    }

    /// False if the agent never called the signer.
    func waitUntilAsked() -> Bool { asked.wait(timeout: .now() + 60) == .success }
    /// False if the agent never cancelled the signature.
    func waitUntilCancelled() -> Bool { cancelled.wait(timeout: .now() + 60) == .success }
    func release() { answered.signal() }
}
