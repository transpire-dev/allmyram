// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Darwin
import Foundation
import os
import Synchronization

/// An ssh-agent (draft-miller-ssh-agent) on a unix socket that serves only
/// the owner keys `keys` returns. It answers a listing (11) and a signature
/// (13); every other request gets a failure (5), as do both of those when
/// `keys` throws: an empty list would read as a lost key.
///
/// Each connection has its own thread, because a signature can wait minutes
/// on the owner's answer to a macOS prompt; a waiting signature must not stop
/// the listener or other connections.
///
/// An `flock` on `lock`, held while listening, tells a second Hoard that a
/// live agent owns the socket, and tells this one that a socket file nobody
/// holds the lock for is left over from a Hoard that is gone.
public final class OwnerKeyAgent: Sendable {
    /// macOS keeps a unix socket's path in 104 bytes, its terminator included.
    public struct SocketPathTooLong: Error, CustomStringConvertible {
        public let path: String
        public var description: String {
            "the agent socket's path is \(path.utf8.count) bytes, over macOS's limit of 103: \(path)"
        }
    }

    /// Something other than a socket is at the socket's path; the agent
    /// leaves it alone rather than delete what it didn't make.
    public struct SocketPathTaken: Error, CustomStringConvertible {
        public let path: String
        public var description: String { "something other than a socket is at the agent's socket path: \(path)" }
    }

    /// The longest request body the agent reads; a longer one closes the connection.
    static let maxMessage = 262_144
    static let comment = "allmyram owner key"

    enum MessageType {
        static let failure: UInt8 = 5
        static let requestIdentities: UInt8 = 11
        static let identitiesAnswer: UInt8 = 12
        static let signRequest: UInt8 = 13
        static let signResponse: UInt8 = 14
    }

    private static let wakeToStop: UInt8 = 1
    private static let wakeAsBroken: UInt8 = 2

    private static let log = Logger(subsystem: "org.allmyram.hoard", category: "agent")

    private let socket: URL
    private let lock: URL
    private let keys: @Sendable () throws -> [any OwnerKeySigner]

    private struct Listening {
        let listener: Int32
        let lockFD: Int32
        /// Written to by `stop()` to end the accept loop's poll: `Self.wakeToStop`,
        /// or `Self.wakeAsBroken` from a test standing in for a failed listener.
        let wakeRead: Int32
        let wakeWrite: Int32
        let acceptEnded: DispatchSemaphore
    }

    private struct State {
        var listening: Listening?
        /// A broken listener's, while its accept thread releases it; stop()
        /// waits for that rather than return with the lock still held.
        var releasing: Listening?
        /// Open connections; each one's thread closes it and removes it here.
        var connections: Set<Int32> = []
    }

    private let state = Mutex(State())

    public init(socket: URL, lock: URL, keys: @escaping @Sendable () throws -> [any OwnerKeySigner]) {
        self.socket = socket
        self.lock = lock
        self.keys = keys
    }

    /// Takes the lock and listens. Returns false, touching nothing, when
    /// another agent holds the lock.
    public func start() throws -> Bool {
        let path = socket.path
        var address = sockaddr_un()
        guard path.utf8.count < MemoryLayout.size(ofValue: address.sun_path) else {
            throw SocketPathTooLong(path: path)
        }
        address.sun_family = sa_family_t(AF_UNIX)
        withUnsafeMutableBytes(of: &address.sun_path) { $0.copyBytes(from: Array(path.utf8)) }

        return try state.withLock { state in
            if state.listening != nil { return true }

            let lockFD = open(lock.path, O_RDWR | O_CREAT | O_CLOEXEC, 0o600)
            guard lockFD >= 0 else { throw Self.posixError() }
            guard flock(lockFD, LOCK_EX | LOCK_NB) == 0 else {
                let error = errno
                close(lockFD)
                if error == EWOULDBLOCK { return false }
                throw Self.posixError(error)
            }

            // Holding the lock means a socket here is a dead agent's.
            var existing = Darwin.stat()
            if lstat(path, &existing) == 0 {
                guard existing.st_mode & S_IFMT == S_IFSOCK else {
                    Self.dropLock(lockFD)
                    throw SocketPathTaken(path: path)
                }
                unlink(path)
            }
            let listener = Darwin.socket(AF_UNIX, SOCK_STREAM, 0)
            var pipeFDs: [Int32] = [-1, -1]
            var bound: Int32 = -1
            func undo() {
                for fd in [listener] + pipeFDs where fd >= 0 { close(fd) }
                if bound == 0 { unlink(path) }
                Self.dropLock(lockFD)
            }
            guard listener >= 0 else {
                let error = errno
                undo()
                throw Self.posixError(error)
            }
            _ = fcntl(listener, F_SETFD, FD_CLOEXEC)
            bound = withUnsafePointer(to: &address) {
                $0.withMemoryRebound(to: sockaddr.self, capacity: 1) {
                    bind(listener, $0, socklen_t(MemoryLayout<sockaddr_un>.size))
                }
            }
            guard bound == 0, chmod(path, 0o600) == 0, listen(listener, 16) == 0, pipe(&pipeFDs) == 0 else {
                let error = errno
                undo()
                throw Self.posixError(error)
            }
            for fd in pipeFDs { _ = fcntl(fd, F_SETFD, FD_CLOEXEC) }

            let listening = Listening(
                listener: listener, lockFD: lockFD, wakeRead: pipeFDs[0], wakeWrite: pipeFDs[1],
                acceptEnded: DispatchSemaphore(value: 0))
            state.listening = listening
            let thread = Thread { [self] in
                if let failure = acceptLoop(listening) {
                    endBrokenListening(listening, failure)
                }
                listening.acceptEnded.signal()
            }
            thread.name = "Hoard agent listener"
            thread.start()
            return true
        }
    }

    /// Closes the listener and every connection, a signature waiting on a
    /// prompt included, removes the socket and drops the lock. When a broken
    /// listener is already releasing all that, waits for it to finish, so a
    /// start() straight after finds the lock free.
    public func stop() {
        enum Found { case listening(Listening), releasing(Listening), none }
        let found = state.withLock { state -> Found in
            if let listening = state.listening {
                state.listening = nil
                return .listening(listening)
            }
            return state.releasing.map { .releasing($0) } ?? .none
        }
        let listening: Listening
        switch found {
        case .none:
            return
        case .releasing(let releasing):
            AcceptLoopEnd(ended: releasing.acceptEnded).wait()
            return
        case .listening(let claimed):
            listening = claimed
        }

        var wake = Self.wakeToStop
        _ = write(listening.wakeWrite, &wake, 1)
        AcceptLoopEnd(ended: listening.acceptEnded).wait()
        release(listening)
    }

    /// The end of one accept loop, for a test to wait on.
    struct AcceptLoopEnd: Sendable {
        let ended: DispatchSemaphore

        /// Whether the loop ended, and anything it released was released, by `timeout`.
        @discardableResult
        func wait(timeout: DispatchTime = .distantFuture) -> Bool {
            guard ended.wait(timeout: timeout) == .success else { return false }
            // Put the signal back for anyone else waiting on this loop, stop() included.
            ended.signal()
            return true
        }
    }

    /// Ends the accept loop as a failed listener would, which a test can't
    /// provoke for real: macOS's poll doesn't wake for a listening socket
    /// shut down under it, and running out of file descriptors would take
    /// the test process with it. The write is under the mutex so the pipe
    /// is still this listening's, not closed by a stop() in between.
    func breakListeningForTesting() -> AcceptLoopEnd? {
        state.withLock { state in
            guard let listening = state.listening else { return nil }
            var wake = Self.wakeAsBroken
            _ = write(listening.wakeWrite, &wake, 1)
            return AcceptLoopEnd(ended: listening.acceptEnded)
        }
    }

    /// The lock's descriptor while listening, so a test can hold a copy of it
    /// as a process being spawned would.
    func lockDescriptorForTesting() -> Int32? {
        state.withLock { $0.listening?.lockFD }
    }

    /// Called by a broken listener's release once it has claimed the
    /// listening and before it releases anything, so a test can hold it there.
    let beforeBrokenReleaseForTesting = Mutex<(@Sendable () -> Void)?>(nil)

    /// Releases what `stop()` would when the listener fails on its own, so a
    /// socket nobody answers doesn't hold the lock against the next Hoard.
    /// A `stop()` that got here first does the release itself.
    private func endBrokenListening(_ listening: Listening, _ failure: String) {
        let ours = state.withLock { state in
            guard state.listening?.acceptEnded === listening.acceptEnded else { return false }
            state.listening = nil
            state.releasing = listening
            return true
        }
        guard ours else { return }
        beforeBrokenReleaseForTesting.withLock { $0 }?()
        Self.log.error("The owner key agent stopped listening: \(failure, privacy: .public)")
        release(listening)
        // Only this listening's record: a newer one may have broken since the lock was dropped.
        state.withLock { state in
            if state.releasing?.acceptEnded === listening.acceptEnded { state.releasing = nil }
        }
    }

    private func release(_ listening: Listening) {
        // A connection's thread may be inside a signer that won't return until
        // the owner answers; shutting its socket down ends the client's wait
        // now, and the thread closes the socket when the signer returns. This
        // comes before the lock is dropped, so a restarted listener's
        // connections can't be among those shut down.
        state.withLock { state in
            for fd in state.connections { shutdown(fd, SHUT_RDWR) }
        }
        close(listening.listener)
        close(listening.wakeRead)
        close(listening.wakeWrite)
        unlink(socket.path)
        Self.dropLock(listening.lockFD)
    }

    /// Unlocks before closing. A close alone frees the lock only when no other
    /// descriptor shares the open file, and a process being spawned holds a
    /// copy of every open file of ours, the lock's included, until its exec
    /// closes the close-on-exec ones. A start() right after stop() would lose
    /// to that copy and take a live agent to be holding the lock.
    private static func dropLock(_ lockFD: Int32) {
        flock(lockFD, LOCK_UN)
        close(lockFD)
    }

    /// Accepts connections until `stop()` wakes it, returning nil, or the
    /// listener fails, returning why.
    private func acceptLoop(_ listening: Listening) -> String? {
        var fds = [
            pollfd(fd: listening.listener, events: Int16(POLLIN), revents: 0),
            pollfd(fd: listening.wakeRead, events: Int16(POLLIN), revents: 0),
        ]
        while true {
            guard poll(&fds, 2, -1) >= 0 else {
                let error = errno
                if error == EINTR { continue }
                return "poll failed: \(String(cString: strerror(error)))"
            }
            if fds[1].revents != 0 {
                var wake: UInt8 = 0
                _ = Darwin.read(listening.wakeRead, &wake, 1)
                return wake == Self.wakeAsBroken ? "broken by a test" : nil
            }
            if fds[0].revents & Int16(POLLERR | POLLHUP | POLLNVAL) != 0 {
                return "the listening socket reported an error (poll revents \(fds[0].revents))"
            }
            guard fds[0].revents & Int16(POLLIN) != 0 else { continue }
            let connection = accept(listening.listener, nil, nil)
            guard connection >= 0 else {
                let error = errno
                switch error {
                case EINTR, ECONNABORTED:
                    continue
                case EMFILE, ENFILE, ENOBUFS, ENOMEM:
                    // The listener stays readable while the connection waits,
                    // so retrying at once would spin. Wait a little, or until
                    // the wake pipe has something for the loop's next poll.
                    var wake = [pollfd(fd: listening.wakeRead, events: Int16(POLLIN), revents: 0)]
                    _ = poll(&wake, 1, 100)
                    continue
                default:
                    return "accept failed: \(String(cString: strerror(error)))"
                }
            }
            _ = fcntl(connection, F_SETFD, FD_CLOEXEC)
            // A client that hangs up mid-answer must not kill Hoard with SIGPIPE.
            var on: Int32 = 1
            setsockopt(connection, SOL_SOCKET, SO_NOSIGPIPE, &on, socklen_t(MemoryLayout<Int32>.size))
            state.withLock { _ = $0.connections.insert(connection) }
            let thread = Thread { [self] in
                serve(connection)
                state.withLock { _ = $0.connections.remove(connection) }
                close(connection)
            }
            thread.name = "Hoard agent connection"
            thread.start()
        }
    }

    /// Answers requests until the client closes, sends a request it can't
    /// frame, or `stop()` shuts the connection down.
    private func serve(_ connection: Int32) {
        while let header = Self.read(connection, count: 4) {
            let length = header.reduce(0) { $0 << 8 | Int($1) }
            guard length <= Self.maxMessage, let body = Self.read(connection, count: length) else { return }
            let reply = answer(body, from: connection)
            var framed = SSHWire.string(reply)
            let written = framed.withUnsafeMutableBytes { Self.writeAll(connection, $0) }
            guard written else { return }
        }
    }

    /// The reply to `request`, which came on `connection`; nil for none,
    /// as in a test.
    func answer(_ request: Data, from connection: Int32? = nil) -> Data {
        switch request.first {
        case MessageType.requestIdentities:
            guard let held = heldKeys() else { return Data([MessageType.failure]) }
            var reply = Data([MessageType.identitiesAnswer])
            var count = UInt32(held.count).bigEndian
            reply += Data(bytes: &count, count: 4)
            for key in held {
                reply += SSHWire.string(SSHWire.publicKeyBlob(key.publicKeyX963))
                reply += SSHWire.string(Self.comment)
            }
            return reply
        case MessageType.signRequest:
            return sign(request.dropFirst(), from: connection) ?? Data([MessageType.failure])
        default:
            return Data([MessageType.failure])
        }
    }

    /// The keys, or nil, logged, when `keys` throws.
    private func heldKeys() -> [any OwnerKeySigner]? {
        do { return try keys() } catch {
            Self.log.error("Hoard could not use the owner key: \(String(describing: error), privacy: .public)")
            return nil
        }
    }

    /// The sign response, or nil for a malformed request, keys that can't
    /// be used, a key the agent doesn't hold, or a signature the signer
    /// refused (a cancelled prompt).
    private func sign(_ body: Data, from connection: Int32?) -> Data? {
        var reader = WireReader(body)
        guard let blob = reader.string(), let data = reader.string(), reader.uint32() != nil, reader.isAtEnd
        else { return nil }
        // The flags only choose RSA hashes, which a P-256 key has no use for.
        guard let key = heldKeys()?.first(where: { SSHWire.publicKeyBlob($0.publicKeyX963) == blob }) else { return nil }
        let reason = SigningRequest.reason(for: data, timeZone: .current)
        let cancel = SignatureCancel()
        let stopWatching = connection.map { Self.cancelOnHangUp($0, cancel) }
        defer { stopWatching?() }
        guard let rawRS = try? key.signature(for: data, reason: reason, cancel: cancel) else { return nil }
        return Data([MessageType.signResponse]) + SSHWire.string(SSHWire.signatureBlob(rawRS: rawRS))
    }

    /// Watches `connection` while a signature waits on the owner, and
    /// cancels it if the client hangs up (Ctrl-C, a kill) or `stop()` shuts
    /// the connection down: macOS's dialog must not stay up to sign for
    /// nobody. Returns the function that ends the watch, which waits for the
    /// watching thread, so it never looks at the descriptor once it is closed.
    private static func cancelOnHangUp(_ connection: Int32, _ cancel: SignatureCancel) -> () -> Void {
        let done = Mutex(false)
        let ended = DispatchSemaphore(value: 0)
        let thread = Thread {
            defer { ended.signal() }
            var fds = [pollfd(fd: connection, events: Int16(POLLIN), revents: 0)]
            while !done.withLock({ $0 }) {
                fds[0].revents = 0
                guard poll(&fds, 1, 50) > 0 else { continue }
                if fds[0].revents & Int16(POLLHUP | POLLERR | POLLNVAL) != 0 {
                    cancel.cancel()
                    return
                }
                var byte: UInt8 = 0
                let peeked = recv(connection, &byte, 1, MSG_PEEK | MSG_DONTWAIT)
                if peeked == 0 {
                    cancel.cancel()  // the client closed its end
                    return
                }
                // Another request waits behind this one: the client is there.
                if peeked > 0 { return }
                if errno != EAGAIN && errno != EINTR {
                    cancel.cancel()
                    return
                }
            }
        }
        thread.name = "Hoard agent hang-up watch"
        thread.start()
        return {
            done.withLock { $0 = true }
            ended.wait()
        }
    }

    /// Exactly `count` bytes, or nil if the connection ends first.
    private static func read(_ fd: Int32, count: Int) -> Data? {
        var bytes = Data(count: count)
        var got = 0
        while got < count {
            let n = bytes.withUnsafeMutableBytes { Darwin.read(fd, $0.baseAddress! + got, count - got) }
            if n < 0, errno == EINTR { continue }
            if n <= 0 { return nil }
            got += n
        }
        return bytes
    }

    private static func writeAll(_ fd: Int32, _ bytes: UnsafeMutableRawBufferPointer) -> Bool {
        var sent = 0
        while sent < bytes.count {
            let n = Darwin.write(fd, bytes.baseAddress! + sent, bytes.count - sent)
            if n < 0, errno == EINTR { continue }
            if n <= 0 { return false }
            sent += n
        }
        return true
    }

    private static func posixError(_ code: Int32 = errno) -> POSIXError {
        POSIXError(POSIXErrorCode(rawValue: code) ?? .EIO)
    }
}
