// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import HoardKit

/// A notification's words for a `Notice`.
public struct NoticeContent: Sendable, Hashable {
    public var title: String
    public var body: String
    /// One per run or verdict, so a notification replaces an older one of
    /// the same thing rather than stacking.
    public var identifier: String
    /// Whether it plays the notification sound: not for a remark, as of a
    /// run past its usual time, only for an ending or a verdict.
    public var sound = true

    /// nil when there is nothing true to say: a run no longer past its
    /// usual time at the clock's now.
    public init?(_ notice: Notice, _ clock: ViewClock) {
        switch notice {
        case .runFailed(let run), .longRunEnded(let run):
            let state = RunPresentation.stateWords(run, clock)
            let what = "\(RunPresentation.repoTitle(run)) · \(RunPresentation.commandTitle(run))"
            title = state.prefix(1).uppercased() + state.dropFirst() + ": " + what
            var body = "On \(run.runner ?? "its runner")"
            if let d = RunPresentation.duration(run, clock) { body += ", after \(Format.duration(d))" }
            body += "."
            if let detail = run.end?.detail { body += " " + detail }
            self.body = body
            identifier = "run-\(run.id)"
        case .runOverdue(let run):
            // Titled as the other runs' notices; the body in the words of
            // `allmyram hoard`'s line for the same run.
            guard let sentence = RunPresentation.overdueSentence(run, clock) else { return nil }
            title = "Running: \(RunPresentation.repoTitle(run)) · \(RunPresentation.commandTitle(run))"
            body = sentence
            identifier = "run-\(run.id)"
            sound = false
        case .verdictChanged(let verdict, let problems):
            title = verdict == .wrong ? "Something is wrong in the hoard" : "The hoard needs attention"
            body = problems.map(\.text).joined(separator: "\n")
            identifier = "verdict"
        }
    }
}
