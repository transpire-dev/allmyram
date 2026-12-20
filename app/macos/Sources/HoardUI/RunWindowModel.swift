// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import HoardKit
import Observation

/// A run's own window: the run as the store has it now, or as it was when
/// last seen once it leaves the list, and its output and Save.
@MainActor
@Observable
public final class RunWindowModel {
    public let runID: String
    public let detail: RunDetailModel
    @ObservationIgnored private let store: HoardStore
    /// The run as last seen in the store.
    @ObservationIgnored private var held: Run?
    @ObservationIgnored private let isLive: @MainActor () -> Bool

    /// `live` says whether the picture is live, as `AppModel.runsLive`.
    init(runID: String, detail: RunDetailModel, store: HoardStore, live: @escaping @MainActor () -> Bool = { true }) {
        self.runID = runID
        self.detail = detail
        self.store = store
        self.isLive = live
        held = store.runs.first { $0.id == runID }
    }

    /// Whether the picture is live: see `RunDetail`.
    public var live: Bool { isLive() }

    private var current: Run? {
        if let r = store.runs.first(where: { $0.id == runID }) { return r }
        // A run first seen by its run ID alone, from a heartbeat, is held
        // under its key once the ledger gives it.
        let runId = held?.runId ?? runID
        return store.runs.first { $0.runId == runId }
    }

    /// The run, live while the store holds it.
    public var run: Run? {
        if let r = current {
            held = r
            return r
        }
        return held
    }

    /// The window's title: the run's, as the detail pane heads it.
    public func title(_ clock: ViewClock) -> String {
        run.map { RunDetail($0, clock).title } ?? "Run \(runID)"
    }

    /// Said above the output when the run is not in the list.
    public var note: String? {
        if current != nil { return nil }
        if held != nil { return "This run is no longer in Hoard's list; this is how it was when last seen." }
        return "Hoard has no run \(runID) in its list."
    }
}

extension RunWindowModel {
    /// The scene the app opens a run's window in, keyed by the run's ID.
    public static let sceneID = "run"
}
