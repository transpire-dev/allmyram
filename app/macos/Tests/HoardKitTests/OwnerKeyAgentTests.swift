// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import CryptoKit
import Darwin
import Foundation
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

    @Test func stopEndsAWaitingSignature() throws {
        let place = try AgentPlace()
        let key = BlockingKey()
        defer { key.release() }
        let agent = place.agent([key])
        #expect(try agent.start())
        defer { agent.stop() }

        let client = try AgentClient(place.socket, timeout: 1)
        client.write(framed(signRequest(key, Data("x".utf8))))
        try #require(key.waitUntilAsked())
        let stopped = ContinuousClock.now
        agent.stop()
        #expect(client.readToEnd() == Data())
        #expect(ContinuousClock.now - stopped < .seconds(1))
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
        #expect(place.lockIsFree())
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

        try #require(agent.breakListeningForTesting(timeout: .now() + 10))

        #expect(!FileManager.default.fileExists(atPath: place.socket.path))
        #expect(place.lockIsFree())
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

    /// Whether the lock can be taken within a few seconds. The wait is a
    /// blocking flock, not a single try: a child process another test is
    /// spawning at that moment briefly shares every open file, the agent's
    /// lock included, until its exec closes them, so a single try can lose.
    func lockIsFree() -> Bool {
        let path = lock.path
        let taken = DispatchSemaphore(value: 0)
        Thread {
            let fd = open(path, O_RDWR | O_CLOEXEC)
            guard fd >= 0 else { return }
            if flock(fd, LOCK_EX) == 0 { taken.signal() }
            close(fd)
        }.start()
        return taken.wait(timeout: .now() + 5) == .success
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
    func run(_ tool: String, _ arguments: [String], input: URL? = nil, deadline: Duration = .seconds(10))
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
            p.terminate()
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
    var rest = reply.dropFirst()
    func string() -> Data? {
        guard rest.count >= 4 else { return nil }
        let length = rest.prefix(4).reduce(0) { $0 << 8 | Int($1) }
        rest = rest.dropFirst(4)
        guard rest.count >= length else { return nil }
        defer { rest = rest.dropFirst(length) }
        return Data(rest.prefix(length))
    }
    guard let blob = string() else { return false }
    rest = blob[...]
    guard string() == Data("ecdsa-sha2-nistp256".utf8), let inner = string() else { return false }
    rest = inner[...]
    guard let r = string(), let s = string() else { return false }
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
    func signature(for data: Data, reason: String) throws -> Data { throw Refused() }
}

/// A key whose prompt waits until the test releases it.
private final class BlockingKey: OwnerKeySigner {
    let inner = SoftwareOwnerKey(prompts: true)
    private let asked = DispatchSemaphore(value: 0)
    private let answered = DispatchSemaphore(value: 0)

    var publicKeyX963: Data { inner.publicKeyX963 }
    var prompts: Bool { true }

    func signature(for data: Data, reason: String) throws -> Data {
        asked.signal()
        answered.wait()
        throw Refused()
    }

    /// False if the agent never called the signer.
    func waitUntilAsked() -> Bool { asked.wait(timeout: .now() + 10) == .success }
    func release() { answered.signal() }
}
