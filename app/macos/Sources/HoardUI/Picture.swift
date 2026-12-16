// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import HoardKit

/// What the app knows of `allmyram serve` itself.
public enum ServeCondition: Sendable, Hashable {
    /// `allmyram` was not found; `searched` names where the app looked.
    case notFound(searched: String)
    /// Not started yet.
    case notStarted
    case starting
    case ready(version: String)
    /// It stopped and is being started again. `said` is that child's last
    /// line on stderr, which says why when `allmyram` has no `serve`.
    case restarting(reason: String, said: String?)
    /// It cannot be started; it is not tried again until the settings
    /// change.
    case failed(String)

    /// From what `HoardSession` last saw.
    public init(_ update: ServeUpdate?) {
        switch update {
        case nil: self = .notStarted
        case .starting?: self = .starting
        case .ready(let r)?: self = .ready(version: r.version)
        case .exited(-1, let reason, _, _)?:
            // ServeProcess's status for a child that could not be launched
            // at all: the path is wrong, so Settings is where to fix it.
            self = .failed(reason)
        case .exited(let status, let reason, let said, _)?:
            self = .restarting(reason: "exit status \(status): \(reason)", said: said)
        case .failed(let why)?: self = .failed(why)
        case .warning?: self = .starting
        }
    }
}

/// Everything the views are drawn from, in one value: the store's picture
/// of the hoard and the state of `serve`.
public struct HoardPicture: Sendable, Hashable {
    public var health: Health?
    /// Newest first, as the store holds them.
    public var runs: [Run]
    public var freshness: Freshness
    public var serve: ServeCondition

    public init(health: Health?, runs: [Run], freshness: Freshness, serve: ServeCondition) {
        self.health = health
        self.runs = runs
        self.freshness = freshness
        self.serve = serve
    }

    /// The newest time the picture holds: the snapshot's, or later, as
    /// runner and run events after it move the picture on. What a picture
    /// that is not live is as of.
    public var newestNews: APITime? {
        var times: [APITime] = health.map { [$0.time] } ?? []
        times += (health?.runners ?? []).compactMap(\.lastHeartbeat)
        for r in runs {
            times += [r.submitted, r.started, r.ended, r.live?.seen].compactMap { $0 }
        }
        return times.max()
    }

    /// Whether the picture is live: serve is ready and its stream is up.
    public var isLive: Bool {
        guard case .ready = serve else { return false }
        return freshness == .live
    }
}

/// One line saying what is wrong, or that all is well.
public struct NoticeLine: Sendable, Hashable, Identifiable {
    public var mark: Mark
    public var text: String
    /// A second line, smaller: why, or what to do.
    public var detail: String?

    public var id: String { text + (detail ?? "") }

    public init(_ mark: Mark, _ text: String, detail: String? = nil) {
        self.mark = mark
        self.text = text
        self.detail = detail
    }
}

/// The hoard in one of three states, as the menu bar item shows it.
public enum HoardState: Sendable, Hashable {
    case allWell, needsAttention, wrong
}

/// The menu bar item: a symbol whose shape is the state, and the number of
/// things wrong when there are any.
public struct StatusBadge: Sendable, Hashable {
    public var state: HoardState
    public var mark: Mark
    /// nil when all is well.
    public var count: Int?
    /// The badge in words, for VoiceOver and the tooltip.
    public var words: String
}

/// What is wrong, worst first: `serve`'s problems, then why the picture is
/// not live. The menu's first lines, the badge's count, and the Hoard
/// window's head all come from here.
public enum Verdicts {
    /// Where the app looks for allmyram, a path to a line so none is
    /// broken.
    public static let searchedPlaces = "the PATH, then in\n~/.local/bin\n/usr/local/bin\n/opt/homebrew/bin"

    /// The directories a search went through, from its PATH-style list,
    /// in order, a line each so none is broken.
    public static func lookedIn(_ searched: String) -> String {
        (["Looked in"] + searched.split(separator: ":").map(String.init)).joined(separator: "\n")
    }

    /// The lines saying what is wrong; empty when nothing is.
    public static func lines(_ p: HoardPicture) -> [NoticeLine] {
        var lines = (p.health?.problems ?? []).map { problem in
            NoticeLine(problem.level == .wrong ? Mark(Symbols.wrong, .wrong) : Mark(Symbols.attention, .attention),
                       problem.text)
        }
        if let why = notLive(p) { lines.append(why) }
        return lines
    }

    /// Why the picture is not live, or nil when it is.
    public static func notLive(_ p: HoardPicture) -> NoticeLine? {
        switch p.serve {
        case .notFound(let searched):
            return NoticeLine(Mark(Symbols.notFound, .attention), "allmyram was not found",
                              detail: lookedIn(searched) + "\nSet where it is in Settings.")
        case .failed(let why):
            return NoticeLine(Mark(Symbols.wrong, .wrong), "allmyram serve could not be started", detail: why)
        case .notStarted, .starting:
            return NoticeLine(Mark(Symbols.waiting, .attention), "Starting allmyram serve…")
        case .restarting(let reason, let said):
            let detail = said.map { "\(reason). It said: \($0)" } ?? reason
            return NoticeLine(Mark(Symbols.stale, .attention), "allmyram serve stopped; starting it again", detail: detail)
        case .ready:
            switch p.freshness {
            case .live: return nil
            case .waiting:
                return NoticeLine(Mark(Symbols.waiting, .attention), "Waiting for the hoard's first picture")
            case .sinkLost(let error, _):
                return NoticeLine(Mark(Symbols.stale, .attention), "Not live: lost the sink", detail: error)
            case .serveLost(let reason):
                return NoticeLine(Mark(Symbols.stale, .attention), "Not live: lost allmyram serve", detail: reason)
            }
        }
    }

    public static func badge(_ p: HoardPicture) -> StatusBadge {
        let lines = lines(p)
        let wrong = p.health?.verdict == .wrong || lines.contains { $0.mark.tone == .wrong }
        let n = lines.count
        let things = n == 1 ? "1 thing" : "\(n) things"
        if wrong {
            return StatusBadge(state: .wrong, mark: Mark(Symbols.wrong, .wrong), count: n,
                               words: "Hoard: something is wrong, \(things) to see")
        }
        if n > 0 || p.health?.verdict == .attention {
            return StatusBadge(state: .needsAttention, mark: Mark(Symbols.attention, .attention), count: max(n, 1),
                               words: "Hoard: needs attention, \(things) to see")
        }
        return StatusBadge(state: .allWell, mark: Mark(Symbols.allWell, .ok), count: nil, words: "Hoard: all well")
    }
}
