// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation

/// Something the owner is told of with a notification.
public enum Notice: Hashable, Sendable {
    /// A run of this laptop's ended other than by passing or being
    /// cancelled.
    case runFailed(Run)
    /// A run of this laptop's ended after more than five minutes.
    case longRunEnded(Run)
    /// `serve`'s verdict changed to `attention` or `wrong`.
    case verdictChanged(Verdict, problems: [Problem])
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

    public init(notBefore: Date? = nil) {
        self.notBefore = notBefore
    }
}

/// When to tell the owner, as pure functions of an event and what came
/// before. Nothing for a short run that passed; each run at most once.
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
        if isFailure(end) { return .runFailed(run) }
        if let d = duration(of: run), d > longRunSeconds { return .longRunEnded(run) }
        return nil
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

    /// Every ending but `Completed` with exit code 0, and `Cancelled`, which
    /// the owner asked for.
    public static func isFailure(_ end: End) -> Bool {
        if end.reason == "Cancelled" { return false }
        return !(end.reason == "Completed" && end.exitCode == 0)
    }

    /// The run's `duration_seconds`, else its end minus its start.
    public static func duration(of run: Run) -> Double? {
        if let d = run.durationSeconds { return d }
        guard let start = run.started, let end = run.ended else { return nil }
        return Double(end.seconds - start.seconds) + Double(end.nanoseconds - start.nanoseconds) / 1e9
    }
}
