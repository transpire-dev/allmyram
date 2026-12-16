// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import HoardKit
import Observation

/// What the views need of the link to `serve`. `HoardSession` is the real
/// one; previews and tests give a fixed one.
@MainActor
public protocol ServeLink: AnyObject {
    var serve: ServeUpdate? { get }
    var client: APIClient? { get }
    var runsError: String? { get }
}

extension HoardSession: ServeLink {}

/// The app's view model: the store's picture and the state of `serve`, as
/// the menu, the window and Settings show them.
@MainActor
@Observable
public final class AppModel {
    public let store: HoardStore
    /// The link to `serve`; nil while `allmyram` is not found.
    public var link: (any ServeLink)?
    /// Where the app looked for `allmyram`, when it was not found.
    public var notFound: String?
    public let runs: RunsModel
    public let settings: SettingsModel
    /// Which tab the window shows.
    public var tab: WindowTab = .runs

    public enum WindowTab: String, Sendable, Hashable, CaseIterable {
        case runs = "Runs"
        case hoard = "Hoard"
    }

    /// `actions`, when given, stands in for the client of the running
    /// `serve`, as for previews and tests.
    public init(store: HoardStore, settings: SettingsModel, actions: (@MainActor () -> (any RunActions)?)? = nil) {
        self.store = store
        self.settings = settings
        // The closure reads self later, once init is done.
        weak var me: AppModel?
        self.runs = RunsModel(store: store, actions: actions ?? { me?.link?.client })
        me = self
    }

    public var serve: ServeCondition {
        if let searched = notFound { return .notFound(searched: searched) }
        guard let link else { return .notStarted }
        return ServeCondition(link.serve)
    }

    public var picture: HoardPicture {
        HoardPicture(health: store.health, runs: store.runs, freshness: store.freshness, serve: serve)
    }

    public var badge: StatusBadge { Verdicts.badge(picture) }

    public func menu(_ clock: ViewClock) -> MenuContent { MenuContent(picture, clock) }

    public func overview(_ clock: ViewClock) -> HoardOverview { HoardOverview(picture, clock) }

    public var runsWarnings: [String] { runs.warnings(runsError: link?.runsError) }

    /// Said above the runs while the picture is not live, as the menu says
    /// it, or that the laptop has no sink; nil while it is live.
    public var runsNotice: NoticeLine? { Verdicts.notLive(picture) ?? Verdicts.note(picture) }

    /// Whether the runs are followed live, so a running run's time grows.
    public var runsLive: Bool { picture.isLive }

    /// A click on a run in the menu: the window opens on it.
    public func show(run id: String) {
        tab = .runs
        runs.clearFilters()
        runs.select(id)
    }
}
