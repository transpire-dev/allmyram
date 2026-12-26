// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import HoardKit

/// A certificate or key, with when it ends.
public struct CertLine: Sendable, Hashable {
    public var mark: Mark
    public var words: String

    /// A host certificate is marked by the thresholds of `hoard`'s
    /// verdict (internal/hoard/verdict.go): ended is wrong, within
    /// `soon` of its end, inclusive, needs attention. "Soon" is measured
    /// from `asOf`, the Health's time, as serve measures it, so the mark
    /// agrees with the verdict above it until the next Health; nil for now.
    /// Ended is measured from now: an ended certificate is shown so. The
    /// laptop's day key and client certificate last a day by design, so
    /// only an ended one is marked. serve's problems are not read for this:
    /// their text is for a person, never to be parsed.
    public init(_ c: Cert, host: Bool, asOf: Date? = nil, _ clock: ViewClock) {
        words = Format.cert(c, clock)
        guard c.daysLeft != nil, let expires = c.expires?.date else {
            mark = Mark(Symbols.certificate, .neutral)
            return
        }
        if expires <= clock.now {
            mark = Mark(Symbols.wrong, .wrong)
        } else if host && expires.timeIntervalSince(asOf ?? clock.now) <= Self.soon {
            mark = Mark(Symbols.attention, .attention)
        } else {
            mark = Mark(Symbols.certificate, .ok)
        }
    }

    /// hoard.CertWarning.
    static let soon: TimeInterval = 7 * 24 * 3600
}

/// A runner's row in the Hoard window, with the figures `hoard` shows.
public struct RunnerRow: Sendable, Hashable, Identifiable {
    public var name: String
    public var mark: Mark
    /// "up", "asleep or off", "lost", "no word from the sink".
    public var state: String
    /// "40s ago, at 14:06"; "–" when none in 7 days.
    public var lastHeartbeat: String
    public var hoardable: String
    /// "2 running", "none"; "unknown since 13:58" for a runner not up.
    public var activeRuns: String
    public var cert: CertLine

    public var id: String { name }

    /// `asOf`: the Health's time, as for `CertLine`.
    public init(_ r: RunnerHealth, sinkAnswered: Bool, asOf: Date? = nil, _ clock: ViewClock) {
        name = r.name
        let line = RunnerLine(r, sinkAnswered: sinkAnswered, clock)
        mark = line.mark
        switch r.state {
        case .up?: state = "up"
        case .quiet?: state = "asleep or off"
        case .lost?: state = "lost"
        case nil: state = sinkAnswered ? "not heard from yet" : "no word from the sink"
        case let s?: state = s.rawValue
        }
        lastHeartbeat = r.lastHeartbeat.map { "\(Format.relative($0.date, clock)), at \(Format.clock($0.date, clock))" } ?? "–"
        // Only an up runner's figure is now; a quiet or lost one's is old.
        hoardable = r.state == .up ? r.availableForJobsBytes.map(Format.bytes) ?? "–" : "–"
        let n = r.activeRuns.count
        if r.state == .up || r.state == nil {
            activeRuns = n == 0 ? "none" : "\(n) running"
        } else if n == 0 {
            activeRuns = "none"
        } else {
            let since = r.lastHeartbeat.map { " since \(Format.clock($0.date, clock))" } ?? ""
            activeRuns = "\(n) unknown\(since)"
        }
        cert = CertLine(r.hostCert, host: true, asOf: asOf, clock)
    }
}

/// The sink's row.
public struct SinkRow: Sendable, Hashable {
    public var name: String
    public var mark: Mark
    /// "answered", or why not, in the API's words.
    public var words: String
    public var cert: CertLine
}

/// The Hoard window: every runner, the sink, the laptop's own key and
/// certificate, and what is wrong.
public struct HoardOverview: Sendable, Hashable {
    /// What is wrong, as the menu's first lines; empty when all is well.
    public var problems: [NoticeLine]
    /// What is wrong; "All well" when nothing is.
    public var headline: [NoticeLine]
    /// "Live, as of 14:07" or "Not live: …, as of 14:07".
    public var asOf: String
    public var runners: [RunnerRow]
    /// Said in place of the runners when there are none to show.
    public var runnersEmpty: String?
    public var sink: SinkRow?
    public var dayKey: CertLine?
    public var clientCert: CertLine?
    /// Renew Day Key on the day key's row, and what the renewal says.
    public var renewal: DayKeyRenewal.Status
    /// "allmyram serve v0.1.0", or what it is doing.
    public var serve: String
    /// Hoard's own version, then serve's line: what a report of a problem
    /// should quote.
    public var versions: String { [app, serve].compactMap { $0 }.joined(separator: " · ") }
    private let app: String?

    public init(_ p: HoardPicture, _ clock: ViewClock, app: String? = AppVersion.current,
                renewal: DayKeyRenewal.Status = .unavailable) {
        self.app = app
        self.renewal = renewal
        problems = Verdicts.lines(p, clock, hoardRenews: renewal.available)
        // The day key's row below says when it ended, beside Renew Day Key.
        headline = Verdicts.headline(p, clock, dayKeyDetail: false, hoardRenews: renewal.available)
        let live = p.isLive
        if p.health != nil, let t = p.newestNews {
            asOf = (live ? "Live, as of " : "Not live; as of ") + Format.clock(t.date, clock)
        } else {
            asOf = "No picture yet"
        }
        let answered = p.health?.sink.status.answered ?? false
        runners = (p.health?.runners ?? []).map { RunnerRow($0, sinkAnswered: answered, asOf: p.health?.time.date, clock) }
        if p.health == nil {
            runnersEmpty = "Nothing known of the runners yet."
        } else if runners.isEmpty {
            runnersEmpty = "This laptop has invited no runners."
        }
        // A laptop with no sink: the headline says so, and there is no row.
        if let s = p.health?.sink, !s.status.laptopHasNoSink, !p.hasNoSink {
            let st = s.status
            let words: String
            let mark: Mark
            if p.dayKeyProblem != nil || (st.asked && st.dayKeyProblem != nil) {
                // The head of the tab says why, and the day key's row offers
                // the renewal; serve's words send the owner to a terminal.
                // A Health from before the stream was lost to it still says
                // the sink answered.
                (words, mark) = ("could not be asked", Mark(Symbols.attention, .attention))
            } else if st.answered {
                (words, mark) = ("answered", Mark(Symbols.runnerUp, .ok))
            } else if st.asked {
                (words, mark) = (st.error ?? "did not answer", Mark(Symbols.attention, .attention))
            } else {
                (words, mark) = (st.skipped ?? "not asked", Mark(Symbols.sink, .neutral))
            }
            sink = SinkRow(name: st.name ?? "no sink", mark: mark, words: words,
                           cert: CertLine(s.hostCert, host: true, asOf: p.health?.time.date, clock))
        }
        dayKey = p.health.map { CertLine($0.laptop.dayKey, host: false, clock) }
        clientCert = p.health.map { CertLine($0.laptop.clientCert, host: false, clock) }
        switch p.serve {
        case .ready(let v): serve = "allmyram serve \(v)"
        case .notFound: serve = "allmyram not found"
        case .translocated: serve = "allmyram serve not started: Hoard must be moved to Applications"
        case .notStarted, .starting: serve = "allmyram serve starting"
        case .restarting: serve = "allmyram serve stopped; starting it again"
        case .failed: serve = "allmyram serve could not be started"
        case .launchFailed: serve = "allmyram serve could not be started; trying again"
        }
    }
}
