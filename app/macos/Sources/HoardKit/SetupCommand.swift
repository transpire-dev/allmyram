// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation

/// What `allmyram setup-state` reports: whether this laptop is set up, and
/// what it trusts.
public struct SetupState: Decodable, Sendable, Equatable {
    public var setUp: Bool
    public var ownerFingerprint: String
    /// client.json's own value: empty means the agent at `$SSH_AUTH_SOCK`.
    public var ownerAgentSocket: String
    public var runners: [String]
    public var sinks: [String]

    public init(setUp: Bool, ownerFingerprint: String, ownerAgentSocket: String, runners: [String], sinks: [String]) {
        self.setUp = setUp
        self.ownerFingerprint = ownerFingerprint
        self.ownerAgentSocket = ownerAgentSocket
        self.runners = runners
        self.sinks = sinks
    }
}

/// What `allmyram init --json` reports.
public struct InitOutcome: Decodable, Sendable, Equatable {
    public var ownerFingerprint: String
    public var clientKeyFingerprint: String
    public var droppedRunners: [String]
    public var droppedSinks: [String]

    public init(ownerFingerprint: String, clientKeyFingerprint: String, droppedRunners: [String], droppedSinks: [String]) {
        self.ownerFingerprint = ownerFingerprint
        self.clientKeyFingerprint = clientKeyFingerprint
        self.droppedRunners = droppedRunners
        self.droppedSinks = droppedSinks
    }
}

/// Why `allmyram renew-day-key` failed.
public struct DayKeyRenewalFailure: Error, Sendable, Equatable, CustomStringConvertible {
    /// The CLI's last line on stderr, or why it did not finish.
    public var reason: String
    /// Whether client.json names the owner key's agent. When it names none
    /// the CLI asks the agent at `$SSH_AUTH_SOCK` in its environment, which
    /// for an app opened from the Finder is the one macOS gives every app,
    /// and may not be the agent that holds the owner key.
    public var setupNamesAgent: Bool

    public init(reason: String, setupNamesAgent: Bool) {
        self.reason = reason
        self.setupNamesAgent = setupNamesAgent
    }

    public var description: String { reason }
}

/// Asks the bundled `allmyram` whether the laptop is set up, sets it up, and
/// renews its day key.
/// Failures are `CLILinkError` with the last line the command wrote on stderr.
public enum SetupCommand {
    /// Runs `allmyram setup-state`. It reads files only, so ten seconds is
    /// plenty. `environment` nil runs it with this process's.
    public static func state(_ cli: URL, config: String?, environment: [String: String]? = nil) async throws -> SetupState {
        try await state(cli, config: config, timeout: .seconds(10), environment: environment)
    }

    /// Runs `allmyram init` for the owner key `ownerFingerprint`, held by the
    /// agent at `agentSocket`. The owner may be answering two prompts, so it
    /// is given five minutes.
    public static func initLaptop(_ cli: URL, config: String?, ownerFingerprint: String,
                                  agentSocket: String, newOwner: Bool,
                                  environment: [String: String]? = nil) async throws -> InitOutcome {
        try await initLaptop(cli, config: config, ownerFingerprint: ownerFingerprint,
                             agentSocket: agentSocket, newOwner: newOwner, timeout: .seconds(300),
                             environment: environment)
    }

    /// Runs `allmyram renew-day-key`: a new day key from the owner key now,
    /// whatever is left of the current one. The owner key's agent may ask
    /// the owner to approve, so it is given five minutes, as `init` is.
    /// `environment` nil runs it with this process's. A failure is a
    /// `DayKeyRenewalFailure`.
    public static func renewDayKey(_ cli: URL, config: String?, environment: [String: String]? = nil) async throws {
        try await renewDayKey(cli, config: config, timeout: .seconds(300), environment: environment)
    }

    static func renewDayKey(_ cli: URL, config: String?, timeout: Duration,
                            environment: [String: String]? = nil) async throws {
        do {
            try await LinkCommand.runForStatus(cli, command: "renew-day-key", arguments: configArguments(config),
                                               environment: environment, timeout: timeout)
        } catch let error as CLILinkError {
            // Read after the failure, from the files alone; a setup that
            // can't be read is taken to name its agent, so the CLI's own
            // reason is what the owner reads.
            let named = (try? await state(cli, config: config, timeout: .seconds(10), environment: environment))
                .map { !$0.ownerAgentSocket.isEmpty } ?? true
            throw DayKeyRenewalFailure(reason: error.description, setupNamesAgent: named)
        }
    }

    static func state(_ cli: URL, config: String?, timeout: Duration,
                      environment: [String: String]? = nil) async throws -> SetupState {
        try await LinkCommand.run(cli, command: "setup-state", arguments: configArguments(config),
                                  environment: environment, timeout: timeout) { (_: SetupState) in false }
    }

    static func initLaptop(_ cli: URL, config: String?, ownerFingerprint: String, agentSocket: String,
                           newOwner: Bool, timeout: Duration,
                           environment: [String: String]? = nil) async throws -> InitOutcome {
        var arguments = configArguments(config)
        arguments += ["--json", "--owner-key", ownerFingerprint, "--agent-socket", agentSocket]
        if newOwner { arguments.append("--new-owner") }
        return try await LinkCommand.run(cli, command: "init", arguments: arguments,
                                         environment: environment, timeout: timeout) { (_: InitOutcome) in false }
    }

    private static func configArguments(_ config: String?) -> [String] {
        config.map { ["--config", $0] } ?? []
    }
}
