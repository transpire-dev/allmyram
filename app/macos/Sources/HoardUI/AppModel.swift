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
    /// Why serve could not give the sink's list, the ledger's on show.
    var runsSinkError: String? { get }
    /// When the run list's sink figures began to be awaited; nil while
    /// they are not.
    var runsSinkAwaitedSince: Date? { get }
    /// How long the sink took to answer the last run list, in seconds.
    var runsSinkTook: TimeInterval? { get }
    /// Reads the run list again, over the store's range.
    func refreshRuns() async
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
    /// Whether the app runs from a temporary location, so nothing is started.
    public var translocated = false
    public let runs: RunsModel
    public let settings: SettingsModel
    /// Settings' command-line tool section.
    public let commandLineTool: CommandLineToolModel
    /// Settings' agent skill section.
    public let agentSkill: AgentSkillModel
    /// The owner key: the setup screen and Settings' Owner Key section.
    public let ownerKey: OwnerKeyModel
    /// Renew Day Key, in the Hoard tab, the menu and the Runs tab.
    public let dayKeyRenewal: DayKeyRenewal
    /// Which tab the window shows.
    public var tab: WindowTab = .runs
    /// Whether the Runs tab's detail inspector is shown.
    public var inspectorShown = true

    public enum WindowTab: String, Sendable, Hashable, CaseIterable {
        case runs = "Runs"
        case hoard = "Hoard"
    }

    /// `actions`, when given, stands in for the client of the running
    /// `serve`, as for previews and tests. With no `commandLineTool` or
    /// `agentSkill` that section is not shown; with no `ownerKey` the owner
    /// key can't be read or made; with no `dayKeyRenewal` nothing offers to
    /// renew the day key. The Runs tab's range is remembered in
    /// `runsDefaults`; with none it is not remembered.
    public init(store: HoardStore, settings: SettingsModel, commandLineTool: CommandLineToolModel? = nil,
                agentSkill: AgentSkillModel? = nil, ownerKey: OwnerKeyModel? = nil,
                dayKeyRenewal: DayKeyRenewal? = nil, runsDefaults: (any SettingsDefaults)? = nil,
                actions: (@MainActor () -> (any RunActions)?)? = nil) {
        self.dayKeyRenewal = dayKeyRenewal ?? DayKeyRenewal(renew: nil)
        self.store = store
        self.settings = settings
        self.commandLineTool = commandLineTool ?? CommandLineToolModel(available: false, home: "") { _, _ in
            throw CLILinkError("no allmyram inside Hoard")
        }
        self.agentSkill = agentSkill ?? AgentSkillModel(available: false, home: "") { _ in
            throw CLILinkError("no allmyram inside Hoard")
        }
        self.ownerKey = ownerKey ?? OwnerKeyModel(store: nil, agentSocket: "", state: {
            throw CLILinkError("no allmyram inside Hoard")
        }, initLaptop: { _, _ in
            throw CLILinkError("no allmyram inside Hoard")
        })
        // The closure reads self later, once init is done.
        weak var me: AppModel?
        self.runs = RunsModel(store: store, hoardRenewsDayKey: self.dayKeyRenewal.status.available,
                              defaults: runsDefaults, reread: { await me?.link?.refreshRuns() },
                              sinkWait: {
                                  SinkWait(since: me?.link?.runsSinkAwaitedSince, took: me?.link?.runsSinkTook,
                                           failed: me?.link?.runsSinkError != nil)
                              },
                              actions: actions ?? { me?.link?.client })
        me = self
        runs.openDetail = { me?.runWindows[$0]?.detail }
    }

    /// The model of each run's open window, by the run's ID.
    @ObservationIgnored private var runWindows: [String: RunWindowModel] = [:]

    /// The model for a run's window: the same each time while the window
    /// is open, so asking again shows what it has. It shares the pane's
    /// output when the pane shows that run.
    public func runWindow(_ id: String) -> RunWindowModel {
        if let w = runWindows[id] { return w }
        let detail = runs.detail?.runID == id ? runs.detail! : runs.newDetail(id)
        let w = RunWindowModel(runID: id, detail: detail, store: store) { [weak self] in self?.runsLive ?? false }
        runWindows[id] = w
        return w
    }

    /// The run's window closed.
    public func closeRunWindow(_ id: String) {
        if let w = runWindows[id] { runs.keepWhileSaving(w.detail) }
        runWindows[id] = nil
    }

    public var serve: ServeCondition {
        if translocated { return .translocated }
        if let searched = notFound { return .notFound(searched: searched) }
        guard let link else { return .notStarted }
        return ServeCondition(link.serve)
    }

    public var picture: HoardPicture {
        HoardPicture(health: store.health, runs: store.runs, freshness: store.freshness, serve: serve)
    }

    public var badge: StatusBadge { Verdicts.badge(picture) }

    public func menu(_ clock: ViewClock) -> MenuContent { MenuContent(picture, clock, renewal: dayKeyRenewal.status) }

    public func overview(_ clock: ViewClock) -> HoardOverview {
        HoardOverview(picture, clock, renewal: dayKeyRenewal.status)
    }

    public var runsWarnings: [String] { runs.warnings(runsError: link?.runsError, runsSinkError: link?.runsSinkError) }

    /// Said above the runs while the picture is not live, as the menu says
    /// it, or that the laptop has no sink; nil while it is live, and when
    /// the reason is the day key, which `runsDayKeyLine` says.
    public func runsNotice(_ clock: ViewClock) -> NoticeLine? {
        if Verdicts.dayKeyLine(picture, clock) != nil { return nil }
        return Verdicts.notLive(picture, clock) ?? Verdicts.note(picture)
    }

    /// The Runs tab's one line saying what is wrong with the day key, the
    /// line Renew Day Key goes beside: why the picture is not live, or else
    /// why the run list lacks the sink's figures, as while serve is lost or
    /// the stream outlives the day key. nil when neither is the day key.
    /// `clock` says when an ended day key ended.
    public func runsDayKeyLine(_ clock: ViewClock) -> NoticeLine? {
        let hoardRenews = dayKeyRenewal.status.available
        if let line = Verdicts.dayKeyLine(picture, clock, hoardRenews: hoardRenews) { return line }
        guard let s = store.runsSink, s.shouldWarn, let problem = s.dayKeyProblem else { return nil }
        let text = "Without the sink's figures: \(problem.words)."
        guard !hoardRenews else { return NoticeLine(Mark(Symbols.attention, .attention), text) }
        return NoticeLine(Mark(Symbols.attention, .attention), text, commands: Verdicts.renewAtATerminal())
    }

    /// Renew Day Key beside `runsDayKeyLine`, while there is one and Hoard
    /// can run a renewal; nil otherwise.
    public var runsRenewal: DayKeyRenewal.Status? {
        let status = dayKeyRenewal.status
        guard status.available, runsDayKeyLine(ViewClock()) != nil else { return nil }
        return status
    }

    /// Whether the runs are followed live, so a running run's time grows.
    public var runsLive: Bool { picture.isLive }

    /// A click on a run in the menu: the window opens on it.
    public func show(run id: String) {
        tab = .runs
        inspectorShown = true
        runs.clearFilters()
        runs.select(id)
    }
}
