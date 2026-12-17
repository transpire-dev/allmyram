// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

/// How a mark is coloured. Colour is extra: every mark also has its own
/// symbol shape, and words beside it.
public enum Tone: Sendable, Hashable {
    case ok, attention, wrong
    /// Nothing to judge: a sleeping runner, a run that was cancelled.
    case neutral
    /// Something going on: a run running.
    case active
}

/// An SF Symbol and its tone.
public struct Mark: Sendable, Hashable {
    public var symbol: String
    public var tone: Tone

    public init(_ symbol: String, _ tone: Tone) {
        self.symbol = symbol
        self.tone = tone
    }
}

/// Every symbol the app draws, in one place, so each state has a shape of
/// its own and a test can check that each exists.
public enum Symbols {
    // The hoard as a whole, and a problem's level.
    public static let allWell = "checkmark.circle"
    public static let attention = "exclamationmark.triangle"
    public static let wrong = "xmark.octagon"
    // Why the picture is not live.
    public static let stale = "clock.badge.exclamationmark"
    public static let waiting = "hourglass"
    public static let notFound = "questionmark.folder"
    // Runners.
    public static let runnerUp = "checkmark.circle"
    public static let runnerQuiet = "moon.zzz"
    public static let runnerLost = "xmark.octagon"
    public static let runnerUnheard = "questionmark.circle"
    // Runs.
    public static let running = "play.circle"
    public static let unknown = "questionmark.diamond"
    public static let started = "circle.dashed"
    public static let noReply = "envelope.badge"
    public static let passed = "checkmark.circle"
    public static let failed = "xmark.circle"
    public static let cancelled = "slash.circle"
    public static let ended = "stop.circle"
    // The sink and certificates.
    public static let sink = "tray.full"
    /// A laptop with no sink: its own runs only.
    public static let noSink = "laptopcomputer"
    public static let certificate = "checkmark.seal"
    // The detail pane's buttons.
    public static let json = "curlybraces"
    public static let copy = "doc.on.doc"
    public static let save = "square.and.arrow.down"
    public static let openWindow = "macwindow"
    public static let find = "magnifyingglass"
    public static let inspector = "sidebar.trailing"

    public static let all = [allWell, attention, wrong, stale, waiting, notFound, runnerUp, runnerQuiet,
                             runnerLost, runnerUnheard, running, unknown, started, noReply, passed, failed,
                             cancelled, ended, sink, noSink, certificate, json, copy, save, openWindow, find,
                             inspector]
}
