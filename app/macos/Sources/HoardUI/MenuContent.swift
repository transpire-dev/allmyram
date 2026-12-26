// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import HoardKit

/// A runner's line in the menu: "alpha  2 running  41 GiB hoardable".
public struct RunnerLine: Sendable, Hashable, Identifiable {
    public var name: String
    public var mark: Mark
    /// What it is doing: "idle", "2 running", "asleep or off, last seen 14:02".
    public var activity: String
    /// "41 GiB hoardable": the memory left for new jobs, while it is up
    /// and says.
    public var memory: String?

    public var id: String { name }
    /// Drawn quieter: a runner asleep, or one the sink said nothing of.
    public var dimmed: Bool { mark.tone == .neutral }

    /// `sinkAnswered`: whether the sink answered for the picture this
    /// runner is part of; a runner with no state is then one the sink has
    /// not heard from yet. `live`: whether the picture is live; when it is
    /// not, an up runner is said in the past and drawn quieter.
    public init(_ r: RunnerHealth, sinkAnswered: Bool, live: Bool = true, _ clock: ViewClock) {
        name = r.name
        let lastSeen = r.lastHeartbeat.map { "last seen \(Format.clock($0.date, clock))" } ?? "not seen in 7 days"
        let n = r.activeRuns.count
        let runs = n == 1 ? "1 run" : "\(n) runs"
        memory = nil
        switch r.state {
        case .up? where live:
            mark = Mark(Symbols.runnerUp, .ok)
            activity = n == 0 ? "idle" : "\(n) running"
            memory = r.availableForJobsBytes.map { "\(Format.bytes($0)) hoardable" }
        case .up?:
            mark = Mark(Symbols.runnerUp, .neutral)
            activity = n == 0 ? "was idle" : "had \(n) running"
            memory = r.availableForJobsBytes.map { "\(Format.bytes($0)) hoardable" }
        case .quiet?:
            mark = Mark(Symbols.runnerQuiet, .neutral)
            activity = "asleep or off, \(lastSeen)"
        case .lost?:
            mark = Mark(Symbols.runnerLost, .wrong)
            activity = "lost, \(runs) in flight when \(lastSeen)"
        case nil:
            mark = Mark(Symbols.runnerUnheard, .neutral)
            activity = sinkAnswered ? "not heard from yet" : "no word: the sink did not answer"
        case let s?:
            mark = Mark(Symbols.runnerUnheard, .neutral)
            activity = s.rawValue
        }
    }
}

/// A line of the menu's "Running now".
public struct RunningLine: Sendable, Hashable, Identifiable {
    public var id: String
    public var mark: Mark
    public var repo: String
    public var command: String
    /// "12m"; "since 13:58" for a run on a runner gone quiet.
    public var duration: String
    /// "(usually 2m)" beside the duration of a run past its usual time,
    /// as the run list's Duration column says it; nil otherwise.
    public var usual: String?
    public var runner: String
    public var elsewhere: Bool
    /// The whole line in words, for VoiceOver and the tooltip.
    public var words: String
}

/// The menu, as section 5 of the app's design draws it: what is wrong,
/// the runners, what is running now.
public struct MenuContent: Sendable, Hashable {
    public var badge: StatusBadge
    /// "Runners"; "Runners, as of 14:07 UTC" when the picture is not live.
    public var runnersHeading: String
    /// "Running now", with the same as-of.
    public var runningHeading: String
    /// What is wrong, worst first; "All well" when nothing is.
    public var headline: [NoticeLine]
    /// Whether to offer the button that opens Settings.
    public var offersSettings: Bool
    /// Whether to offer Renew Day Key: the day key has ended or ends within
    /// `DayKeyRenewal.earlyRenewal`, and Hoard can run a renewal.
    public var offersDayKeyRenewal: Bool
    /// Renew Day Key is offered and no renewal is running.
    public var canRenewDayKey: Bool
    /// What the renewal says, under the item while it is offered.
    public var renewalLines: [NoticeLine]
    public var runners: [RunnerLine]
    /// Said in place of the runners when there are none to show.
    public var runnersEmpty: String?
    public var running: [RunningLine]
    /// Said in place of the running runs when there are none.
    public var runningEmpty: String?

    public init(_ p: HoardPicture, _ clock: ViewClock, renewal: DayKeyRenewal.Status = .unavailable) {
        badge = Verdicts.badge(p)
        headline = Verdicts.headline(p, clock, hoardRenews: renewal.available)
        switch p.serve {
        case .notFound, .failed, .launchFailed: offersSettings = true
        default: offersSettings = false
        }
        let due = p.dayKeyProblem != nil || p.health.map { DayKeyRenewal.isDue($0.laptop.dayKey, now: clock.now) } ?? false
        offersDayKeyRenewal = renewal.available && due
        canRenewDayKey = offersDayKeyRenewal && renewal.canRenew
        renewalLines = offersDayKeyRenewal ? renewal.lines : []

        let live = p.isLive
        // A laptop with no sink has nothing to follow, so nothing is old.
        let asOf = live || p.hasNoSink || p.health == nil ? "" : p.newestNews.map { ", as of \(Format.clock($0.date, clock))" } ?? ""
        runnersHeading = "Runners" + asOf
        runningHeading = "Running now" + asOf

        let answered = p.health?.sink.status.answered ?? false
        runners = (p.health?.runners ?? []).map { RunnerLine($0, sinkAnswered: answered, live: live, clock) }
        if p.health == nil {
            runnersEmpty = "Nothing known of the runners yet"
        } else if runners.isEmpty {
            runnersEmpty = "No runners: this laptop has invited none"
        }

        running = Self.runningNow(p.runs, live: live, clock)
        if running.isEmpty {
            if p.hasNoSink {
                // The headline says why. The ledger alone knows a run sent
                // as started, never as running.
                runningEmpty = "No run known to be running"
            } else if case .sinkLost(let error, let sink) = p.freshness {
                // The held health still says the sink answered, as it did then.
                let why = sink.flatMap { $0.asked ? $0.error : $0.skipped } ?? error
                // The headline says what is wrong with the day key;
                // serve's words send the owner to a terminal.
                runningEmpty = sink?.dayKeyProblem != nil ? "Not known" : "Not known: \(why)"
            } else if let h = p.health {
                if h.sink.status.shouldWarn && h.sink.status.dayKeyProblem != nil {
                    runningEmpty = "Not known"
                } else if !h.sink.status.answered {
                    let st = h.sink.status
                    runningEmpty = "Not known: " + ((st.asked ? st.error : st.skipped) ?? "the sink did not answer")
                } else if h.runners.contains(where: { $0.state == .up && !$0.activeRuns.isEmpty }) {
                    // The snapshot lists runs whose run events have not come.
                    runningEmpty = "Runs listed by runners, not known here yet"
                } else if live {
                    runningEmpty = "Nothing running"
                } else {
                    runningEmpty = "Nothing running when last known"
                }
            } else {
                runningEmpty = "Not known yet"
            }
        }
    }

    /// Runs running or of unknown fate, the longest-running first; runs
    /// from elsewhere, whose start is not known, last. While the picture is
    /// not live, a run says since when it runs, not a time that grows.
    static func runningNow(_ runs: [Run], live: Bool, _ clock: ViewClock) -> [RunningLine] {
        let shown = runs.filter { $0.state == .running || $0.state == .unknown }
        let ordered = shown.sorted { a, b in
            switch (a.started, b.started) {
            case let (x?, y?): return x < y
            case (_?, nil): return true
            case (nil, _?): return false
            case (nil, nil): return a.id < b.id
            }
        }
        return ordered.map { r in
            let duration: String
            if r.state == .unknown {
                duration = r.live.map { "since \(Format.clock($0.seen.date, clock))" } ?? "unknown"
            } else if !live {
                duration = r.started.map { "since \(Format.clock($0.date, clock))" } ?? "–"
            } else {
                duration = RunPresentation.durationTitle(r, clock)
            }
            let repo = RunPresentation.repoTitle(r)
            let command = RunPresentation.commandTitle(r)
            let runner = r.runner ?? "–"
            let state = RunPresentation.stateWords(r, clock)
            let what = repo.isEmpty ? command : "\(repo): \(command)"
            let usual = duration == "–" ? nil : RunPresentation.usualTitle(r, clock, live: live).map { "(usually \($0))" }
            let shown = ([duration] + (usual.map { [$0] } ?? [])).joined(separator: " ")
            return RunningLine(id: r.id, mark: RunOutcome(r).mark, repo: repo, command: command,
                               duration: duration, usual: usual, runner: runner, elsewhere: r.elsewhere,
                               words: "\(what), \(state) on \(runner)" + (duration == "–" ? "" : ", \(shown)"))
        }
    }
}
