// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation

/// Runs one of the `allmyram link-…` commands that print a JSON state.
enum LinkCommand {
    /// Runs `<cli> <command> <arguments>` and decodes its stdout as State.
    /// An exit of 1 with a state to read gives that state when `failed`
    /// says it records the failure; anything else but a state with exit 0
    /// throws, with the last line the command wrote on stderr. A command
    /// still running after `timeout` is killed. `environment` is the
    /// child's, nil for this process's.
    static func run<State: Decodable>(_ cli: URL, command: String, arguments: [String],
                                      environment: [String: String]?, timeout: Duration,
                                      failed: (State) -> Bool) async throws -> State {
        let p = Process()
        p.executableURL = cli
        p.arguments = [command] + arguments
        if let environment { p.environment = environment }
        let output = Pipe()
        let errors = Pipe()
        p.standardInput = FileHandle.nullDevice
        p.standardOutput = output
        p.standardError = errors
        let (exits, exited) = AsyncStream<Int32>.makeStream()
        p.terminationHandler = { p in
            exited.yield(p.terminationStatus)
            exited.finish()
        }
        do {
            try p.run()
        } catch {
            throw CLILinkError("\(cli.path) could not be run: \(error.localizedDescription)")
        }
        // Not ours to read: the child's ends.
        try? output.fileHandleForWriting.close()
        try? errors.fileHandleForWriting.close()

        let pid = p.processIdentifier
        let stopper = Task<Bool, Never> {
            do { try await Task.sleep(for: timeout) } catch { return false }
            kill(pid, SIGKILL)
            return true
        }
        async let out = readAll(output.fileHandleForReading)
        async let err = readAll(errors.fileHandleForReading)
        var status: Int32 = -1
        var exitedInTime = false
        for await s in exits { status = s; exitedInTime = true }
        // The loop also ends when this task is cancelled, as when Settings
        // closes; the child may still be running then, and the pipes are
        // read to their end below, so its deadline must stand.
        if exitedInTime { stopper.cancel() }
        let (stdout, stderr) = await (out, err)
        if await stopper.value {
            throw CLILinkError("allmyram \(command) did not finish within \(timeout)")
        }

        let state = try? HoardJSON.decode(State.self, from: stdout)
        if let state, status == 0 || (status == 1 && failed(state)) {
            return state
        }
        let said = String(decoding: stderr, as: UTF8.self)
            .split(whereSeparator: \.isNewline)
            .map { $0.trimmingCharacters(in: .whitespaces) }
            .last { !$0.isEmpty }
        if let said { throw CLILinkError(said) }
        if status == 0 {
            throw CLILinkError("allmyram \(command) wrote what Hoard cannot read: \(String(decoding: stdout.prefix(200), as: UTF8.self))")
        }
        throw CLILinkError("allmyram \(command) exited with status \(status)")
    }

    /// Everything a pipe gives until it ends, read on a dispatch thread so
    /// no thread of the shared pool blocks in read(2).
    private static func readAll(_ handle: FileHandle) async -> Data {
        await withCheckedContinuation { c in
            DispatchQueue.global().async { c.resume(returning: handle.readDataToEndOfFile()) }
        }
    }
}
