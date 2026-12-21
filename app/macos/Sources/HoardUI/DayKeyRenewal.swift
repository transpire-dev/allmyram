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

        public init(available: Bool, renewing: Bool, lines: [NoticeLine]) {
            self.available = available
            self.renewing = renewing
            self.lines = lines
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
    public private(set) var failure: String?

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
            lines = [NoticeLine(Mark(Symbols.wrong, .wrong), "The day key was not renewed", detail: failure)]
        }
        return Status(available: renew != nil, renewing: isRenewing, lines: lines)
    }

    /// Starts a renewal, for a button's action, and returns its task. Does
    /// nothing, and returns nil, while one runs or when Hoard can't run one.
    @discardableResult
    public func start() -> Task<Void, Never>? {
        guard let renew, !isRenewing else { return nil }
        // Taken now, so a second press in the same turn finds it.
        isRenewing = true
        failure = nil
        return Task { await self.run(renew) }
    }

    private func run(_ renew: @Sendable () async throws -> Void) async {
        do {
            try await renew()
            isRenewing = false
            onRenewed?()
        } catch {
            failure = (error as? CLILinkError)?.description ?? error.localizedDescription
            isRenewing = false
        }
    }

    /// Whether the day key has ended, or ends within `earlyRenewal` of
    /// `now`: when the menu offers a renewal. False when its end is unknown.
    public nonisolated static func isDue(_ dayKey: Cert, now: Date) -> Bool {
        guard let expires = dayKey.expires?.date else { return false }
        return expires.timeIntervalSince(now) < earlyRenewal
    }
}
