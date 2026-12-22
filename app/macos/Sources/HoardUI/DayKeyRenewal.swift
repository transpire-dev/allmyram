// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import HoardKit
import Observation

/// Renewing the laptop's day key from Hoard: the Hoard tab's Renew Day Key
/// button, the menu's item while the day key ends soon, and the Runs tab's
/// once it has ended. It runs `allmyram renew-day-key` through the closure
/// it is given, only when the owner presses one of those; nothing renews by
/// itself.
@MainActor
@Observable
public final class DayKeyRenewal {
    /// What the views show of the renewal, as a value the menu's, the Hoard
    /// tab's and the Runs tab's contents hold.
    public struct Status: Sendable, Hashable {
        /// Hoard has an `allmyram` to run.
        public var available: Bool
        public var renewing: Bool
        /// Under the controls: waiting for the owner key, or why the last
        /// renewal failed; empty otherwise.
        public var lines: [NoticeLine]
        /// The last renewal worked, and no other has started since: the
        /// Hoard tab's button says so to VoiceOver and to the UI test, which
        /// can't always see a renewal that quick start and end.
        public var renewed: Bool

        public init(available: Bool, renewing: Bool, lines: [NoticeLine], renewed: Bool = false) {
            self.available = available
            self.renewing = renewing
            self.lines = lines
            self.renewed = renewed
        }

        public static let unavailable = Status(available: false, renewing: false, lines: [])

        public var canRenew: Bool { available && !renewing }
    }

    /// How little of the day key's life must be left for the menu to offer a
    /// renewal: owner.EarlyRenewal in internal/owner/laptop.go, under which
    /// the CLI renews early when run at a terminal.
    public nonisolated static let earlyRenewal: TimeInterval = 8 * 3600

    @ObservationIgnored private let renew: (@Sendable () async throws -> Void)?

    /// Called after a renewal that worked. serve's picture still holds the
    /// old day key's end, so the app starts serve again.
    @ObservationIgnored public var onRenewed: (@MainActor () -> Void)?

    public private(set) var isRenewing = false
    /// Why the last renewal failed; nil once another starts or one works.
    public private(set) var failure: DayKeyRenewalFailure?
    /// The last renewal worked; false once another starts.
    public private(set) var renewed = false

    /// `renew` runs `allmyram renew-day-key`; nil when Hoard has no
    /// `allmyram` to run, so nothing offers a renewal.
    public init(renew: (@Sendable () async throws -> Void)?) {
        self.renew = renew
    }

    public var status: Status {
        var lines: [NoticeLine] = []
        if isRenewing {
            // Whichever agent holds the owner key, it may ask the owner first.
            lines = [NoticeLine(Mark(Symbols.waiting, .neutral), "Waiting for the owner key to approve a new day key…")]
        } else if let failure {
            lines = [Self.notRenewed(failure)]
        }
        return Status(available: renew != nil, renewing: isRenewing, lines: lines, renewed: renewed)
    }

    /// Starts a renewal, for a button's action, and returns its task. Does
    /// nothing, and returns nil, while one runs or when Hoard can't run one.
    @discardableResult
    public func start() -> Task<Void, Never>? {
        guard let renew, !isRenewing else { return nil }
        // Taken now, so a second press in the same turn finds it.
        isRenewing = true
        failure = nil
        renewed = false
        return Task { await self.run(renew) }
    }

    private func run(_ renew: @Sendable () async throws -> Void) async {
        do {
            try await renew()
            isRenewing = false
            renewed = true
            onRenewed?()
        } catch {
            failure = error as? DayKeyRenewalFailure
                ?? DayKeyRenewalFailure(reason: (error as? CLILinkError)?.description ?? error.localizedDescription,
                                        setupNamesAgent: true)
            isRenewing = false
        }
    }

    /// Why the renewal failed: the CLI's reason when the laptop's setup
    /// names the owner key's agent. When it names none, the CLI asked the
    /// agent in Hoard's environment, which macOS gives every app it opens
    /// and which may not hold the owner key; the CLI's reason would then
    /// suggest the key is lost. Hoard can't know which agent holds it, so
    /// the owner is sent to the terminal where that agent is set; the
    /// CLI's reason follows, as plain words, since the failure may have
    /// been something else, such as a declined approval or a timeout.
    static func notRenewed(_ failure: DayKeyRenewalFailure) -> NoticeLine {
        let text = "The day key was not renewed"
        guard !failure.setupNamesAgent else { return NoticeLine(Mark(Symbols.wrong, .wrong), text, detail: failure.reason) }
        return NoticeLine(Mark(Symbols.wrong, .wrong), text, commands: CodeText([
            .words("This laptop's setup names no ssh-agent for the owner key, so Hoard's renewal uses the one macOS "
                + "gave it, which may not hold the key. If the reason below is about the agent or the key, run "),
            .command("allmyram renew-day-key"),
            .words(" in a terminal whose "), .command("SSH_AUTH_SOCK"),
            .words(" is the agent that holds the owner key.\n"),
            .words(failure.reason),
        ]))
    }

    /// Whether the day key has ended, or ends within `earlyRenewal` of
    /// `now`: when the menu offers a renewal. False when its end is unknown.
    public nonisolated static func isDue(_ dayKey: Cert, now: Date) -> Bool {
        guard let expires = dayKey.expires?.date else { return false }
        return expires.timeIntervalSince(now) < earlyRenewal
    }
}
