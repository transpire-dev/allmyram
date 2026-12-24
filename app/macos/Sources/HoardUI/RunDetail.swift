// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import HoardKit

/// A labelled figure in the detail pane.
public struct Field: Sendable, Hashable, Identifiable {
    public var label: String
    public var value: String
    /// Set in a fixed-width face: IDs, paths, commits, commands.
    public var code: Bool
    /// Kept to one line, cut in the middle, with the whole value in its
    /// tooltip: a key, which wrapped is hard to read and to compare.
    public var oneLine: Bool

    public var id: String { label }

    public init(_ label: String, _ value: String, code: Bool = false, oneLine: Bool = false) {
        self.label = label
        self.value = value
        self.code = code
        self.oneLine = oneLine
    }
}

public struct FieldGroup: Sendable, Hashable, Identifiable {
    public var title: String
    public var fields: [Field]
    public var id: String { title }
}

/// The selected run's details and usage, as the detail pane shows them.
public struct RunDetail: Sendable, Hashable {
    /// "example · go test ./..."
    public var title: String
    public var mark: Mark
    /// "failed, exit 1 on charlie after 11m"; "running on bravo, for 36m
    /// so far; it usually takes 2m" for a run past its usual time, when
    /// its row says so too.
    public var summary: String
    /// The runner's words about the ending, when it gave some.
    public var endDetail: String?
    public var groups: [FieldGroup]

    /// `live` false: the picture is not live, so a running run's duration
    /// is how long it had run when it was last heard from, as its row says.
    public init(_ run: Run, _ clock: ViewClock, live: Bool = true) {
        let repo = RunPresentation.repoTitle(run)
        let command = RunPresentation.commandTitle(run)
        title = repo.isEmpty ? command : "\(repo) · \(command)"
        mark = RunOutcome(run).mark
        var summary = RunPresentation.stateWords(run, clock)
        if let r = run.runner { summary += " on \(r)" }
        let shown = RunPresentation.shownDuration(run, clock, live: live)
        if let shown {
            let d = RunPresentation.durationTitle(shown)
            if run.state != .running {
                summary += ", after \(d)"
            } else {
                summary += shown.atLeast ? ", for \(d) when last heard from" : ", for \(d) so far"
            }
        }
        if shown != nil, let usual = RunPresentation.usualTitle(run, clock, live: live) {
            summary += "; it usually takes \(usual)"
        }
        self.summary = summary
        endDetail = run.end?.detail.map { $0 + (run.end!.detailTruncated ? " …" : "") }

        var groups: [FieldGroup] = []
        func time(_ t: APITime?) -> String? {
            t.map { "\(Format.clock($0.date, clock)) (\(Format.relative($0.date, clock)))" }
        }

        var runFields: [Field] = []
        if let r = run.runner { runFields.append(Field("Runner", r)) }
        if let id = run.runId { runFields.append(Field("Run ID", id, code: true)) }
        if let k = run.key { runFields.append(Field("Key", k, code: true, oneLine: true)) }
        if let t = time(run.submitted) { runFields.append(Field("Submitted", t)) }
        if let t = time(run.started) { runFields.append(Field("Started", t)) }
        if let t = time(run.ended) { runFields.append(Field("Ended", t)) }
        if let shown { runFields.append(Field("Duration", RunPresentation.durationTitle(shown))) }
        if let u = run.usualSeconds { runFields.append(Field("Usual time", Format.duration(u))) }
        groups.append(FieldGroup(title: "Run", fields: runFields))

        if let end = run.end {
            var f = [Field("Reason", end.reason), Field("Exit code", String(end.exitCode))]
            if let s = end.state { f.append(Field("Final state", s)) }
            f.append(Field("Told by", end.from == "sink" ? "the sink" : "this laptop, watching"))
            groups.append(FieldGroup(title: "Ending", fields: f))
            if let a = end.artifacts {
                var af: [Field] = []
                if let why = a.notKept {
                    af.append(Field("Not kept", why))
                } else {
                    let noun = a.files == 1 ? "file" : "files"
                    af.append(Field("Files", "\(a.files) \(noun), \(Format.bytes(a.bytes))"))
                    if let t = time(a.expires) { af.append(Field("Kept until", t)) }
                    if let n = a.skipped, n > 0 { af.append(Field("Left out", String(n))) }
                }
                groups.append(FieldGroup(title: "Artifacts", fields: af))
            }
        }

        // A memory, CPU figure, peak or used GiB·min of 0 was not measured
        // (a native macOS run measures no CPU, and no memory before its
        // first sample), so it is left out rather than shown as 0.
        if let live = run.live {
            var f: [Field] = []
            if live.memoryBytes > 0 { f.append(Field("Memory", Format.bytes(live.memoryBytes))) }
            if live.cpuSeconds > 0 { f.append(Field("CPU time", Format.duration(live.cpuSeconds))) }
            f.append(Field("Reading", time(live.seen) ?? "–"))
            groups.append(FieldGroup(title: run.state == .running ? "Now" : "When last seen", fields: f))
        }

        if let u = run.end?.usage {
            var f: [Field] = []
            if u.memoryPeakBytes > 0 { f.append(Field("Peak memory", Format.bytes(u.memoryPeakBytes))) }
            if u.cpuSeconds > 0 { f.append(Field("CPU time", Format.duration(u.cpuSeconds))) }
            if let d = u.discarded {
                f.append(Field("Peak in /tmp", Format.bytes(d.tmpPeakBytes)))
                f.append(Field("Peak written", Format.bytes(d.overlayPeakBytes)))
            }
            if let s = run.end?.sink {
                // The sink reckons the limit and the reservation from the
                // container's memory limit, which a VM does not have.
                let vm = run.submit?.target == Submit.macOS
                if !vm { f.append(Field("Memory limit", Format.bytes(s.memoryLimitBytes))) }
                if let used = s.usedGibMinutes, used > 0 { f.append(Field("Used", String(format: "%.1f GiB·min", used))) }
                if !vm { f.append(Field("Reserved", String(format: "%.1f GiB·min", s.reservedGibMinutes))) }
                if s.coreMinutes > 0 { f.append(Field("CPU", String(format: "%.1f core·min", s.coreMinutes))) }
            }
            if !f.isEmpty { groups.append(FieldGroup(title: "Usage", fields: f)) }
        }

        if let s = run.submit {
            var f = [Field("Command", RunPresentation.commandTitle(run), code: true),
                     Field("Repository", s.repoPath, code: true)]
            if let o = s.origin { f.append(Field("Origin", o, code: true)) }
            if let b = s.branch { f.append(Field("Branch", b, code: true)) }
            f.append(Field("Commit", s.snapshot, code: true))
            if s.target == Submit.macOS {
                // A VM has no image and no container limits: zeros there
                // mean "none", which the time limit alone describes.
                f.append(Field("Target", "macOS VM"))
                if let t = s.timeLimitSeconds { f.append(Field("Limits", Self.timeLimit(t))) }
            } else {
                f.append(Field("Image", s.image, code: true))
                if let svc = s.service { f.append(Field("Service", svc, code: true)) }
                f.append(Field("Limits", Self.limits(s)))
            }
            f.append(Field("Client", s.clientVersion))
            groups.append(FieldGroup(title: "Job", fields: f))
        } else if run.elsewhere {
            groups.append(FieldGroup(title: "Job", fields: [Field("Sent from", "another machine; its repo and command are not known here")]))
        }
        self.groups = groups
    }

    private static func limits(_ s: Submit) -> String {
        // To the millicore, as the limit was set: 0.01, 1.5, 4.
        var cpus = String(format: "%.3f", Double(s.limits.cpuMillis) / 1000)
        while cpus.hasSuffix("0") { cpus.removeLast() }
        if cpus.hasSuffix(".") { cpus.removeLast() }
        let cpu = "\(cpus) CPU\(cpus == "1" ? "" : "s")"
        var parts = [Format.bytes(s.limits.memoryBytes), cpu, "\(s.limits.pids) processes"]
        if let t = s.timeLimitSeconds { parts.append(timeLimit(t)) }
        if s.gpu { parts.append("GPU") }
        return parts.joined(separator: ", ")
    }

    private static func timeLimit(_ seconds: Int64) -> String { "\(Format.duration(Double(seconds))) at most" }
}
