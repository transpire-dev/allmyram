// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import HoardKit

/// What the app knows of `allmyram serve` itself.
public enum ServeCondition: Sendable, Hashable {
    /// `allmyram` was not found; `searched` names where the app looked.
    case notFound(searched: String)
    /// Hoard runs from a temporary location, so serve is not started.
    case translocated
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
    /// The executable was found but could not be launched, as when it is
    /// for another CPU; it is tried again after `retryIn`, and Settings is
    /// where to point at another.
    case launchFailed(String, retryIn: Duration)

    /// From what `HoardSession` last saw.
    public init(_ update: ServeUpdate?) {
        switch update {
        case nil: self = .notStarted
        case .starting?: self = .starting
        case .ready(let r)?: self = .ready(version: r.version)
        case .exited(-1, let reason, _, let retryIn)?:
            // ServeProcess's status for a child that could not be launched
            // at all. ServeProcess tries it again with backoff, as when it
            // exits; the path is likely wrong, so Settings is offered.
            self = .launchFailed(reason, retryIn: retryIn)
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

    /// What stopped serve from asking the sink at the laptop's day key, so
    /// that a renewal mends it: as the stream's loss says, or else as its
    /// Health does. The stream's loss is newer than the Health, so it
    /// decides, also when it doesn't say why. Only serve's
    /// `day_key_problem` says so, never its words, which are for a
    /// terminal.
    public var dayKeyProblem: DayKeyProblem? {
        if case .sinkLost(_, let sink) = freshness { return sink?.dayKeyProblem }
        guard let st = health?.sink.status, st.shouldWarn else { return nil }
        return st.dayKeyProblem
    }

    /// Whether serve is ready and its stream says the laptop has no sink:
    /// nothing is lost, there is only the laptop's own ledger to show.
    public var hasNoSink: Bool {
        guard case .ready = serve, case .sinkLost(_, let sink?) = freshness else { return false }
        return sink.laptopHasNoSink
    }
}

/// One line saying what is wrong, or that all is well.
public struct NoticeLine: Sendable, Hashable, Identifiable {
    public var mark: Mark
    public var text: String
    /// A second line, smaller: why, or what to do. Set only by the
    /// initialisers, so it always agrees with `detailCommands`.
    public private(set) var detail: String?
    /// The detail when it holds commands, which are shown as code; `detail`
    /// is then its plain text.
    public private(set) var detailCommands: CodeText?

    public var id: String { text + (detail ?? "") }

    public init(_ mark: Mark, _ text: String, detail: String? = nil) {
        self.mark = mark
        self.text = text
        self.detail = detail
    }

    public init(_ mark: Mark, _ text: String, commands: CodeText) {
        self.init(mark, text, detail: commands.plain)
        detailCommands = commands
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

    /// Why Hoard starts nothing from a temporary location, and what to do.
    static let moveHoard = "macOS is running Hoard from a temporary location, because it was opened from Downloads or a disk image. Quit Hoard, move it to Applications, then open it from there."

    /// The lines saying what is wrong; empty when nothing is. `clock` says
    /// when an ended day key ended; `dayKeyDetail` false leaves that to the
    /// screen's own day key row; `hoardRenews` false says how to renew the
    /// day key without Hoard, which has no `allmyram` of its own to run.
    public static func lines(_ p: HoardPicture, _ clock: ViewClock = ViewClock(),
                             dayKeyDetail: Bool = true, hoardRenews: Bool = true) -> [NoticeLine] {
        var problems = p.health?.problems ?? []
        let dayKey = dayKeyLine(p, clock, detail: dayKeyDetail, hoardRenews: hoardRenews)
        // serve lists the sink not answering last of all, as hoard-json.md
        // says, and only when it was asked and did not answer.
        let sinkProblem = problems.lastIndex(where: { $0.level == .attention })
        var keptDayKeyProblem: Int?
        if let st = p.health?.sink.status, st.shouldWarn, let i = sinkProblem {
            if let problem = st.dayKeyProblem {
                if dayKey != nil {
                    // The day key's line says it, in Hoard's words.
                    problems.remove(at: i)
                } else {
                    // A newer cause is why the picture is not live, or it
                    // is live again; this Health's still holds. serve's
                    // words send the owner to a terminal.
                    problems[i].text = "\(problem.words), so the sink could not be asked"
                    keptDayKeyProblem = i
                }
            } else if case .sinkLost(_, let lost?) = p.freshness, st.error == lost.error {
                // "Not live: lost the sink" says it already, for the same
                // failure.
                problems.remove(at: i)
            }
        }
        var lines = problems.map { problem in
            NoticeLine(problem.level == .wrong ? Mark(Symbols.wrong, .wrong) : Mark(Symbols.attention, .attention),
                       problem.text)
        }
        if let i = keptDayKeyProblem, !hoardRenews {
            // Nothing in Hoard offers the renewal, so the line says how.
            lines[i] = NoticeLine(lines[i].mark, lines[i].text, commands: renewAtATerminal())
        }
        if let why = dayKey ?? notLive(p) { lines.append(why) }
        return lines
    }

    /// The menu's and the window's first lines: what is wrong, and that the
    /// laptop has no sink; "All well" when neither. `clock`,
    /// `dayKeyDetail` and `hoardRenews` are as for `lines`.
    public static func headline(_ p: HoardPicture, _ clock: ViewClock = ViewClock(),
                                dayKeyDetail: Bool = true, hoardRenews: Bool = true) -> [NoticeLine] {
        let all = lines(p, clock, dayKeyDetail: dayKeyDetail, hoardRenews: hoardRenews) + [note(p)].compactMap { $0 }
        return all.isEmpty ? [NoticeLine(Mark(Symbols.allWell, .ok), "All well")] : all
    }

    /// Why the picture is not live when it is the laptop's day key, in
    /// Hoard's own words: with when it ended and what that means unless
    /// `detail` is false, and how to renew it at a terminal when
    /// `hoardRenews` is false, since nothing in Hoard then can. nil for any
    /// other reason, and while serve itself is not ready or was lost, which
    /// `notLive` says first.
    public static func dayKeyLine(_ p: HoardPicture, _ clock: ViewClock = ViewClock(),
                                  detail: Bool = true, hoardRenews: Bool = true) -> NoticeLine? {
        guard case .ready = p.serve, let problem = p.dayKeyProblem else { return nil }
        switch p.freshness {
        case .waiting, .sinkLost: break
        case .live, .serveLost: return nil
        }
        let text = "Not live: " + problem.words
        guard detail || !hoardRenews else { return NoticeLine(Mark(Symbols.wrong, .wrong), text) }
        var when = ""
        if problem == .ended, let ended = p.health?.laptop.dayKey.expires {
            when = "It ended at \(Format.clock(ended.date, clock)). "
        }
        let until = problem == .missing ? "Until it has one" : "Until it is renewed"
        let means = when + until + " Hoard can't reach the sink, so what it shows is not live and lacks the sink's figures."
        guard !hoardRenews else { return NoticeLine(Mark(Symbols.wrong, .wrong), text, detail: means) }
        return NoticeLine(Mark(Symbols.wrong, .wrong), text, commands: renewAtATerminal(means))
    }

    /// `said`, if anything, then how to renew the day key at a terminal, for
    /// a Hoard with no `allmyram` of its own to run.
    static func renewAtATerminal(_ said: String = "") -> CodeText {
        CodeText([.words((said.isEmpty ? "" : said + " ") + "Renew it by running "),
                  .command("allmyram renew-day-key"), .words(" in a terminal.")])
    }

    /// A plain line, not counted as a thing wrong: the laptop has no sink,
    /// so only its own runs are known.
    public static func note(_ p: HoardPicture) -> NoticeLine? {
        p.hasNoSink ? NoticeLine(Mark(Symbols.noSink, .neutral), "This laptop has no sink: showing its own runs only") : nil
    }

    /// Why the picture is not live, or nil when it is, or when the laptop
    /// has no sink and so nothing to follow. `clock` and `hoardRenews` are
    /// as for `lines`.
    public static func notLive(_ p: HoardPicture, _ clock: ViewClock = ViewClock(),
                               hoardRenews: Bool = true) -> NoticeLine? {
        if let dayKey = dayKeyLine(p, clock, hoardRenews: hoardRenews) { return dayKey }
        switch p.serve {
        case .notFound(let searched):
            return NoticeLine(Mark(Symbols.notFound, .attention), "allmyram was not found",
                              detail: lookedIn(searched) + "\nSet where it is in Settings.")
        case .translocated:
            return NoticeLine(Mark(Symbols.attention, .attention), "Move Hoard to Applications", detail: moveHoard)
        case .failed(let why):
            return NoticeLine(Mark(Symbols.wrong, .wrong), "allmyram serve could not be started", detail: why)
        case .launchFailed(let why, let retryIn):
            let seconds = Double(retryIn.components.seconds) + Double(retryIn.components.attoseconds) / 1e18
            return NoticeLine(Mark(Symbols.wrong, .wrong), "allmyram serve could not be started",
                              detail: "\(why)\nTrying again, \(Format.duration(seconds)) apart.")
        case .notStarted, .starting:
            return starting
        case .restarting(let reason, let said):
            let detail = said.map { "\(reason). It said: \($0)" } ?? reason
            return NoticeLine(Mark(Symbols.stale, .attention), "allmyram serve stopped; starting it again", detail: detail)
        case .ready:
            switch p.freshness {
            case .live: return nil
            case .waiting:
                return NoticeLine(Mark(Symbols.waiting, .attention), "Waiting for the hoard's first picture")
            case .sinkLost(let error, _):
                if p.hasNoSink { return nil }
                return NoticeLine(Mark(Symbols.stale, .attention), "Not live: lost the sink", detail: error)
            case .serveLost(let reason):
                // With no picture held, nothing was lost: HoardSession marks
                // the store lost as each serve is ready, the first too.
                if p.health == nil { return starting }
                return NoticeLine(Mark(Symbols.stale, .attention), "Not live: lost allmyram serve", detail: reason)
            }
        }
    }

    private static let starting = NoticeLine(Mark(Symbols.waiting, .attention), "Starting allmyram serve…")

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
