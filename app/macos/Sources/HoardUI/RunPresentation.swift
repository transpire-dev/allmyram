// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import HoardKit

/// How a run turned out, as the owner tells runs apart: the API's five
/// states, with `ended` split by its ending.
public enum RunOutcome: String, Sendable, Hashable, CaseIterable, Identifiable {
    case running, unknown, started, noReply, passed, failed, cancelled
    /// A serving run stopped because nothing used a forward.
    case unused
    /// Ended with no ending known.
    case ended

    public var id: String { rawValue }

    public init(_ run: Run) {
        switch run.state {
        case .running: self = .running
        case .unknown: self = .unknown
        case .started: self = .started
        case .noReply: self = .noReply
        case .ended:
            guard let end = run.end else { self = .ended; return }
            if end.reason == "Cancelled" {
                self = .cancelled
            } else if end.reason == "Idle" {
                self = .unused
            } else {
                self = Notifier.isFailure(end) ? .failed : .passed
            }
        default: self = .ended
        }
    }

    /// The word for a filter: "running", "no reply".
    public var title: String {
        switch self {
        case .noReply: "no reply"
        default: rawValue
        }
    }

    public var mark: Mark {
        switch self {
        case .running: Mark(Symbols.running, .active)
        case .unknown: Mark(Symbols.unknown, .attention)
        case .started: Mark(Symbols.started, .neutral)
        case .noReply: Mark(Symbols.noReply, .attention)
        case .passed: Mark(Symbols.passed, .ok)
        case .failed: Mark(Symbols.failed, .wrong)
        case .cancelled: Mark(Symbols.cancelled, .neutral)
        case .unused, .ended: Mark(Symbols.ended, .neutral)
        }
    }
}

/// What the views show of one run.
public enum RunPresentation {
    /// The repository's name, as the command line's REPO: the last element
    /// of the origin's path without `.git`, so every clone shows the same
    /// name; else the last element of its path on this laptop. nil for a
    /// run from elsewhere, or one with no submit.
    public static func repo(_ run: Run) -> String? {
        guard let s = run.submit else { return nil }
        if let origin = s.origin {
            let name = lastElement(originPath(origin))
            let bare = name.hasSuffix(".git") ? String(name.dropLast(4)) : name
            if !bare.isEmpty { return bare }
        }
        let base = lastElement(s.repoPath)
        return base.isEmpty ? nil : base
    }

    /// The repo column: its name; empty for a run sent from another
    /// machine, whose command column says so.
    public static func repoTitle(_ run: Run) -> String {
        repo(run) ?? (run.elsewhere ? "" : "–")
    }

    /// The command column: the command, or "sent from elsewhere".
    public static func commandTitle(_ run: Run) -> String {
        if let s = run.submit { return Format.command(s.command) + (s.commandTruncated ? " …" : "") }
        return run.elsewhere ? "sent from elsewhere" : "–"
    }

    /// The state in words: "running", "unknown since 13:58", "no reply",
    /// "passed", "failed, exit 1", "out of memory, exit 137", "timed out".
    public static func stateWords(_ run: Run, _ clock: ViewClock) -> String {
        switch RunOutcome(run) {
        case .unknown:
            guard let seen = run.live?.seen else { return "unknown" }
            return "unknown since \(Format.clock(seen.date, clock))"
        case .passed: return "passed"
        case .cancelled: return "cancelled"
        case .unused: return "stopped: unused"
        case .failed: return endingWords(run.end!)
        case .ended: return "ended"
        case let o: return o.title
        }
    }

    /// A failed ending in words.
    static func endingWords(_ end: End) -> String {
        switch end.reason {
        case "Completed", "Error": "failed, exit \(end.exitCode)"
        case "OOMKilled": "out of memory, exit \(end.exitCode)"
        case "TimedOut": "timed out"
        case "DiskFull": "disk full"
        case "RunnerRestarted": "runner restarted"
        case "StartFailed": "could not start"
        case "Refused": "refused by the runner"
        default: end.reason
        }
    }

    /// How long it ran: for a running run, from its start to now; else the
    /// API's `duration_seconds`. nil when not known.
    public static func duration(_ run: Run, _ clock: ViewClock) -> Double? {
        if run.state == .running, let started = run.started {
            return max(0, clock.now.timeIntervalSince(started.date))
        }
        return run.durationSeconds
    }

    /// The duration a view shows: as `duration` while the picture is
    /// `live`. While it is not, a running run's is how long it had run when
    /// it was last heard from, which it has run at least (`atLeast`); nil
    /// when that is not known.
    public static func shownDuration(_ run: Run, _ clock: ViewClock, live: Bool) -> (seconds: Double, atLeast: Bool)? {
        guard !live, run.state == .running else { return duration(run, clock).map { ($0, false) } }
        guard let started = run.started, let seen = run.live?.seen else { return nil }
        return (seen.date.timeIntervalSince(started.date), true)
    }

    /// A shown duration as the views write it: "11m", or "11m+" for one it
    /// has run at least.
    public static func durationTitle(_ shown: (seconds: Double, atLeast: Bool)) -> String {
        Format.duration(shown.seconds) + (shown.atLeast ? "+" : "")
    }

    public static func durationTitle(_ run: Run, _ clock: ViewClock) -> String {
        duration(run, clock).map(Format.duration) ?? "–"
    }

    /// The usual time beside a shown duration: "2m", for a run that was
    /// past its usual time at the moment the duration is of, now while the
    /// picture is `live`, else when the run was last heard from; nil
    /// otherwise.
    public static func usualTitle(_ run: Run, _ clock: ViewClock, live: Bool) -> String? {
        guard let usual = run.usualSeconds else { return nil }
        let past = live ? run.isOverdue(at: clock.now) : run.live.map { run.isOverdue(at: $0.seen) } ?? false
        return past ? Format.duration(usual) : nil
    }

    /// What `allmyram hoard` says of a run past its usual time:
    /// "r-0000000000000064 on alpha has run 36m; it usually takes 2m". nil
    /// for a run that is not past it at the clock's now.
    public static func overdueSentence(_ run: Run, _ clock: ViewClock) -> String? {
        guard run.isOverdue(at: clock.now), let usual = run.usualSeconds, let ran = duration(run, clock) else { return nil }
        let name = run.runId ?? commandTitle(run)
        return "\(name) on \(run.runner ?? "its runner") has run \(Format.duration(ran)); it usually takes \(Format.duration(usual))"
    }

    /// The memory column: an ended run's peak; a running or unknown run's
    /// memory at its last reading, marked "now" or "last". A memory of 0
    /// was not measured, as a native macOS run's before its first sample.
    public static func memoryTitle(_ run: Run) -> String {
        if let peak = run.peakMemoryBytes, peak > 0 { return Format.bytes(peak) }
        if let live = run.live, live.memoryBytes > 0 {
            return Format.bytes(live.memoryBytes) + (run.state == .running ? " now" : " last")
        }
        return "–"
    }

    /// When the run began, as the command line's WHEN: its earliest time;
    /// "seen 14:06 UTC" for a run, as from elsewhere, known only from when
    /// it was last seen.
    public static func whenTitle(_ run: Run, _ clock: ViewClock) -> String {
        if let t = [run.submitted, run.started, run.ended].compactMap({ $0 }).min() {
            return Format.clock(t.date, clock)
        }
        return run.live.map { "seen \(Format.clock($0.seen.date, clock))" } ?? "–"
    }

    // The repository path in a git origin, without its transport or host,
    // as the command line's originPath reads it (cmd/allmyram/runs.go):
    // team/x.git from https://example.org/team/x.git,
    // git@example.org:team/x.git or helper::https://example.org/team/x.git.
    static func originPath(_ origin: String) -> String {
        var o = origin
        if let r = o.range(of: "::"), o[..<r.lowerBound].wholeMatch(of: /[A-Za-z0-9][A-Za-z0-9+.\-]*/) != nil {
            o = String(o[r.upperBound...])
        }
        if o.prefixMatch(of: /[A-Za-z][A-Za-z0-9+.\-]*:\/\//) != nil {
            return URLComponents(string: o)?.path ?? ""
        }
        // scp-like, [user@]host:path, has its ":" before any "/"; a host in
        // brackets may hold ":" itself. Anything else is a local path.
        var hostStart = o.startIndex
        if !o.hasPrefix("["), let at = o.firstIndex(of: "@"), let colon = o.firstIndex(of: ":"), at < colon {
            hostStart = o.index(after: at)
        }
        var searchFrom = o.startIndex
        if o[hostStart...].hasPrefix("["), let close = o[hostStart...].range(of: "]:") {
            searchFrom = close.lowerBound
        }
        if let colon = o[searchFrom...].firstIndex(of: ":"), !o[..<colon].contains("/") {
            return String(o[o.index(after: colon)...])
        }
        return o
    }

    private static func lastElement(_ path: String) -> String {
        path.split(separator: "/").last.map(String.init) ?? ""
    }
}

/// One row of the runs list.
public struct RunRow: Sendable, Hashable, Identifiable {
    public var id: String
    public var when: String
    public var repo: String
    /// The repository's path on this laptop, for a tooltip.
    public var repoPath: String?
    public var command: String
    public var runner: String
    public var mark: Mark
    public var state: String
    /// The duration column whole: "36m", or "36m (usually 2m)" for a run
    /// past its usual time, as the command line's TIME column says it.
    public var duration: String
    /// Its two parts: "36m", and "(usually 2m)" or nil, which the column
    /// sets in secondary text.
    public var elapsed: String
    public var usual: String?
    public var memory: String
    /// A run sent from another machine: its repo and command are not known.
    public var elsewhere: Bool

    /// `live` false: the picture is not live, so a running run's duration
    /// is how long it had run when it was last heard from, as "11m+".
    public init(_ run: Run, _ clock: ViewClock, live: Bool = true) {
        id = run.id
        when = RunPresentation.whenTitle(run, clock)
        repo = RunPresentation.repoTitle(run)
        repoPath = run.submit?.repoPath
        command = RunPresentation.commandTitle(run)
        runner = run.runner ?? "–"
        mark = RunOutcome(run).mark
        state = RunPresentation.stateWords(run, clock)
        let elapsed = RunPresentation.shownDuration(run, clock, live: live).map(RunPresentation.durationTitle) ?? "–"
        let usual = elapsed == "–" ? nil : RunPresentation.usualTitle(run, clock, live: live).map { "(usually \($0))" }
        self.elapsed = elapsed
        self.usual = usual
        duration = usual.map { "\(elapsed) \($0)" } ?? elapsed
        memory = RunPresentation.memoryTitle(run)
        elsewhere = run.elsewhere
    }
}
