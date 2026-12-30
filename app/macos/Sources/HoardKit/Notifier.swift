// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation

/// Something the owner is told of with a notification.
public enum Notice: Hashable, Sendable {
    /// A run of this laptop's ended other than by passing, being cancelled
    /// or being stopped as unused.
    case runFailed(Run)
    /// A run of this laptop's ended after more than five minutes, other
    /// than by being stopped as unused.
    case longRunEnded(Run)
    /// `serve`'s verdict changed to `attention` or `wrong`.
    case verdictChanged(Verdict, problems: [Problem])
    /// A run of this laptop's that Hoard was showing has run well past the
    /// time it usually takes (`Run.isOverdue(at:)`). For information: it
    /// says what is so and asks nothing.
    case runOverdue(Run)
}

/// What the notifier remembers between events.
public struct NotifierState: Hashable, Sendable {
    /// The keys of runs whose ending has been decided on, told of or not.
    public var settledKeys: Set<String> = []
    /// The last verdict seen; nil before the first.
    public var verdict: Verdict?
    /// Endings before this time are not told of: they happened before the
    /// session began, and are shown in the run list only. Nil for none.
    public var notBefore: Date?
    /// The keys of runs told of as past their usual time, or settled
    /// without it, as one already past it when first seen.
    public var overdueKeys: Set<String> = []
    /// The keys of runs seen with an `overdue_at` this session.
    public var seenKeys: Set<String> = []

    public init(notBefore: Date? = nil) {
        self.notBefore = notBefore
    }
}

/// When to tell the owner, as pure functions of an event and what came
/// before. Nothing for a short run that passed, or for a run stopped as
/// unused; each run at most once.
public enum Notifier {
    /// A run that took longer than this many seconds is told of when it ends.
    public static let longRunSeconds: Double = 300

    /// The notice for a `run` event, following rule 5 of "Rules for a
    /// viewer": the first event for a `key` whose state is `ended` and that
    /// carries an `end` decides, and no later event for that key.
    ///
    /// An ending whose `ended` is before `state.notBefore` is settled and
    /// not told of. `HoardStore` also passes here a run a list ends that it
    /// held unended, as when the stream was down when it ended.
    public static func notice(forRun run: Run, state: inout NotifierState) -> Notice? {
        guard let key = run.key, run.state == .ended, let end = run.end else { return nil }
        guard state.settledKeys.insert(key).inserted else { return nil }
        if let cutoff = state.notBefore, let ended = run.ended, isBefore(ended, cutoff) { return nil }
        // The runner stopped it as the run asked, once nothing used it.
        if end.reason == "Idle" { return nil }
        if isFailure(end) { return .runFailed(run) }
        if let d = duration(of: run), d > longRunSeconds { return .longRunEnded(run) }
        return nil
    }

    /// The notice for a run held at `now` that has run past its usual
    /// time: once for each run, and only while `current`, which is that
    /// the stream is live and the sink has said the run is running since
    /// the stream was last lost, so the row is not one held from before an
    /// outage that the run may have ended in.
    ///
    /// Call with every run held, after each change and when `overdue_at`
    /// comes. A run already past its `overdue_at` at the first call that
    /// holds it with one, as when Hoard starts, a list brings it, or its
    /// usual time arrives mid-run, is settled and not told of: that is
    /// history, and its row says it. After that an `overdue_at` that moves
    /// is judged at `now`; still told of once.
    public static func notice(overdue run: Run, at now: Date, current: Bool, state: inout NotifierState) -> Notice? {
        guard let key = run.key, let due = run.overdueAt else { return nil }
        let firstSight = state.seenKeys.insert(key).inserted
        guard !state.overdueKeys.contains(key) else { return nil }
        if firstSight, isBefore(due, now) {
            state.overdueKeys.insert(key)
            return nil
        }
        guard current, run.isOverdue(at: now) else { return nil }
        state.overdueKeys.insert(key)
        return .runOverdue(run)
    }

    /// How long, in seconds, word that a run runs stays fresh: two of a
    /// runner's 30-second heartbeats (runner.DefaultHeartbeatInterval), as
    /// a runner is up for that long after one (hoard.QuietAfter). A
    /// notice due when no word is fresh waits for the next heartbeat.
    public static let heardRunningFor: TimeInterval = 60

    /// When a run held may next be told of as past its usual time: just
    /// after the earliest `overdue_at` to come of a running run not yet
    /// settled. A Date cannot hold the nanoseconds, so a millisecond after.
    public static func nextOverdue(_ runs: [Run], after now: Date, state: NotifierState) -> Date? {
        runs.compactMap { r -> Date? in
            guard r.state == .running, !r.elsewhere, let key = r.key, !state.overdueKeys.contains(key),
                  let due = r.overdueAt, !isBefore(due, now) else { return nil }
            return due.date.addingTimeInterval(0.001)
        }.min()
    }

    /// The notice for a `Health`, from a snapshot or `GET /v1/hoard`: a
    /// change of verdict to `attention` or `wrong`. The first verdict seen
    /// is not a change. A `Health` with no verdict, from an older `serve`,
    /// changes nothing.
    public static func notice(forHealth health: Health, state: inout NotifierState) -> Notice? {
        guard let new = health.verdict else { return nil }
        let old = state.verdict
        state.verdict = new
        guard let old, old != new, new == .attention || new == .wrong else { return nil }
        var problems = health.problems ?? []
        let sink = health.sink.status
        if sink.shouldWarn, let problem = sink.dayKeyProblem, let i = problems.lastIndex(where: { $0.level == .attention }) {
            // serve lists the sink not answering last of all, in words that
            // send the owner to a terminal; Hoard renews the day key itself.
            problems[i].text = dayKeyProblemText(problem)
        }
        return .verdictChanged(new, problems: problems)
    }

    /// What a notice says in place of serve's words when the sink could not
    /// be asked because of the day key.
    public static func dayKeyProblemText(_ problem: DayKeyProblem) -> String {
        "\(problem.words), so the sink could not be asked; Hoard's window says how to renew it"
    }

    /// Whether `time` is before `cutoff`, by `time`'s exact nanoseconds: a
    /// Date of today cannot hold them, and rounding would let an ending a
    /// nanosecond before the cutoff through.
    static func isBefore(_ time: APITime, _ cutoff: Date) -> Bool {
        let t = cutoff.timeIntervalSince1970
        let seconds = t.rounded(.down)
        // Up, so a cutoff between two nanoseconds is after the first.
        let nanoseconds = min(Int64(((t - seconds) * 1e9).rounded(.up)), 999_999_999)
        return (time.seconds, Int64(time.nanoseconds)) < (Int64(seconds), nanoseconds)
    }

    /// Every ending but `Completed` with exit code 0; `Cancelled`, which the
    /// owner asked for; and `Idle`, a serving run stopped because nothing
    /// used a forward for its idle length.
    public static func isFailure(_ end: End) -> Bool {
        if end.reason == "Cancelled" || end.reason == "Idle" { return false }
        return !(end.reason == "Completed" && end.exitCode == 0)
    }

    /// The run's `duration_seconds`, else its end minus its start.
    public static func duration(of run: Run) -> Double? {
        if let d = run.durationSeconds { return d }
        guard let start = run.started, let end = run.ended else { return nil }
        return Double(end.seconds - start.seconds) + Double(end.nanoseconds - start.nanoseconds) / 1e9
    }
}
