// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import HoardKit
import SwiftUI

/// The Runs tab: filters, the list, and the selected run's detail.
public struct RunsView: View {
    @Bindable var runs: RunsModel
    let warnings: [String]
    /// Why the picture is not live; nil while it is, or when the day key
    /// line says why.
    let notice: NoticeLine?
    /// What is wrong with the day key, if anything: the line Renew Day Key
    /// goes beside.
    let dayKeyLine: NoticeLine?
    /// Renew Day Key beside the day key line, when Hoard can run it.
    let renewal: DayKeyRenewal.Status?
    let renewDayKey: () -> Void
    let live: Bool
    let fixedClock: ViewClock?
    @Binding var inspectorShown: Bool

    /// `clock` nil draws for the moment, again as `ClockTicks` says;
    /// previews give a fixed one.
    public init(runs: RunsModel, warnings: [String], notice: NoticeLine?, dayKeyLine: NoticeLine? = nil,
                renewal: DayKeyRenewal.Status? = nil, renewDayKey: @escaping () -> Void = {},
                live: Bool, clock: ViewClock?, inspectorShown: Binding<Bool>) {
        self.runs = runs
        self.warnings = warnings
        self.notice = notice
        self.dayKeyLine = dayKeyLine
        self.renewal = renewal
        self.renewDayKey = renewDayKey
        self.live = live
        self.fixedClock = clock
        self._inspectorShown = inspectorShown
    }

    public var body: some View {
        Ticking(fixedClock, every: runs.tickInterval(live: live)) { clock in
            table(clock)
        }
        .frame(minWidth: 560, maxWidth: .infinity, maxHeight: .infinity)
        .inspector(isPresented: $inspectorShown) {
            GeometryReader { pane in
                Ticking(fixedClock, every: runs.tickInterval(live: live)) { clock in
                    RunDetailView(run: runs.selectedRun, detail: runs.detail, clock: clock, live: live)
                }
                .frame(width: pane.size.width, height: pane.size.height)
            }
            .inspectorColumnWidth(min: 360, ideal: 440, max: 700)
        }
    }

    private func table(_ clock: ViewClock) -> some View {
        GeometryReader { pane in
            VStack(spacing: 0) {
                RunFilters(runs: runs, clock: fixedClock)
                if let notice {
                    NoticeRow(notice)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .padding(.horizontal, 12)
                        .padding(.bottom, 8)
                }
                if let dayKeyLine {
                    HStack(alignment: .firstTextBaseline) {
                        NoticeRow(dayKeyLine)
                        Spacer(minLength: 16)
                        if let renewal {
                            Button("Renew Day Key", action: renewDayKey)
                                .controlSize(.small)
                                .disabled(!renewal.canRenew)
                                .accessibilityIdentifier("renewDayKeyRuns")
                        }
                    }
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .padding(.horizontal, 12)
                    .padding(.bottom, 8)
                }
                ForEach(renewal?.lines ?? []) { line in
                    NoticeRow(line)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .padding(.horizontal, 12)
                        .padding(.bottom, 8)
                }
                ForEach(warnings, id: \.self) { w in
                    NoticeRow(NoticeLine(Mark(Symbols.attention, .attention), w))
                        .font(.callout)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .padding(.horizontal, 12)
                        .padding(.bottom, 6)
                }
                RunsTable(rows: runs.rows(clock, live: live), selection: Binding(get: { runs.selection }, set: { runs.select($0) }))
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
                    .overlay {
                        if let empty = runs.emptyText {
                            Text(empty).foregroundStyle(.secondary)
                        }
                    }
            }
            .frame(width: pane.size.width, height: pane.size.height)
        }
    }
}

/// The pop-ups that narrow the list, and how many runs are left.
struct RunFilters: View {
    @Bindable var runs: RunsModel
    /// nil draws for the moment; previews give a fixed one.
    var clock: ViewClock? = nil

    var body: some View {
        // The bar whose end says most that fits: the count with how long
        // the sink took, or "Waiting for the sink… 4s"; else the count, or
        // the seconds alone beside the spinner. Judged on the whole bar, so
        // the end never takes room the pop-ups need. The pop-ups are
        // judged at their narrowest, and widen into what is left.
        ViewThatFits(in: .horizontal) {
            bar(.full)
            bar(.plain)
            bar(.short)
        }
    }

    private func bar(_ form: RunCount.Form) -> some View {
        HStack(spacing: 10) {
            // Its choices say what it is, so it shows no label, leaving
            // the narrowest pane room for the other three.
            Picker("Since", selection: $runs.since) {
                ForEach(RunsSince.allCases) { Text($0.title).tag($0) }
            }
            .labelsHidden()
            .fixedSize()
            .accessibilityIdentifier("runsSince")
            // "Repo", as the list's column names it, so all four fit the
            // narrowest pane.
            Picker("Repo", selection: $runs.repo) {
                Text("All").tag(String?.none)
                Divider()
                ForEach(runs.repoChoices) { Text($0.title).tag(Optional($0.value)) }
            }
            .frame(minWidth: 92, idealWidth: 92, maxWidth: 220)
            .accessibilityIdentifier("runsRepo")
            Picker("Runner", selection: $runs.runner) {
                Text("All").tag(String?.none)
                Divider()
                ForEach(runs.runnerChoices) { Text($0.title).tag(Optional($0.value)) }
            }
            .frame(minWidth: 95, idealWidth: 95, maxWidth: 200)
            Picker("State", selection: $runs.outcome) {
                Text("All").tag(RunOutcome?.none)
                Divider()
                // Words only: a pop-up menu draws a symbol small enough to
                // blur on a display that is not Retina.
                ForEach(runs.outcomeChoices) { o in
                    Text(o.title).tag(Optional(o))
                }
            }
            .frame(minWidth: 90, idealWidth: 90, maxWidth: 180)
            // The pop-ups take their full width before this takes any.
            Spacer(minLength: 0).layoutPriority(-1)
            RunCount(runs: runs, clock: clock, form: form)
        }
        .padding(.horizontal, 12)
        .padding(.vertical, 10)
    }
}

/// The count at the end of the filter bar, or a spinner and how long the
/// sink's figures have been awaited. While they are, it is drawn again
/// from `waitShownAfter` into the wait, then each second.
struct RunCount: View {
    enum Form {
        /// The count with the sink's time, or "Waiting for the sink… 4s".
        case full
        /// The count alone, or "Waiting for the sink… 4s".
        case plain
        /// The count alone, or the seconds alone.
        case short
    }

    let runs: RunsModel
    let clock: ViewClock?
    let form: Form

    var body: some View {
        if let clock {
            line(runs.countLine(clock.now))
        } else if let since = runs.sinkAwaitedSince {
            TimelineView(.periodic(from: since.addingTimeInterval(RunsModel.waitShownAfter), by: 1)) { context in
                line(runs.countLine(context.date))
            }
        } else {
            line(runs.countLine(Date()))
        }
    }

    private func line(_ l: RunCountLine) -> some View {
        HStack(spacing: 5) {
            if l.waiting {
                ProgressView().controlSize(.mini).accessibilityHidden(true)
            }
            // The tooltip says the sink's time in any form. The text stays
            // a static text, whose label is what it shows, or while waiting
            // one that does not change each second.
            Text(text(l)).fixedSize()
                .accessibilityLabel(Text(l.accessibilityLabel ?? text(l)))
                .accessibilityValue(Text(l.accessibilityValue ?? ""))
                .accessibilityIdentifier("runsCount")
        }
        .foregroundStyle(.secondary)
        .monospacedDigit()
        .lineLimit(1)
        .help(l.help ?? "")
    }

    private func text(_ l: RunCountLine) -> String {
        switch form {
        case .full: l.withTime ?? l.text
        case .plain: l.text
        case .short: l.short ?? l.text
        }
    }
}

struct RunsTable: View {
    let rows: [RunRow]
    @Binding var selection: String?

    var body: some View {
        Table(rows, selection: $selection) {
            TableColumn("When") { r in
                Text(r.when).monospacedDigit().help(r.when)
            }
            // Wide enough at most for "2026-12-31 23:54 UTC+9".
            .width(118)
            TableColumn("Repo") { r in
                Text(r.repo)
                    .italic(r.elsewhere)
                    .foregroundStyle(r.elsewhere ? .secondary : .primary)
                    .help(r.repoPath ?? "")
            }
            .width(min: 64, ideal: 78, max: 260)
            TableColumn("Command") { r in
                Text(r.command)
                    .italic(r.elsewhere)
                    .foregroundStyle(r.elsewhere ? .secondary : .primary)
                    .truncationMode(.middle)
                    .help(r.command)
            }
            .width(min: 96, ideal: 120)
            TableColumn("Runner") { r in Text(r.runner) }
                .width(min: 52, ideal: 60, max: 200)
            TableColumn("State") { r in
                HStack(spacing: 5) {
                    MarkImage(r.mark)
                    Text(r.state)
                }
                .help(r.state)
            }
            .width(min: 96, ideal: 120, max: 280)
            TableColumn("Duration") { r in
                Group {
                    if let usual = r.usual {
                        Text(r.elapsed) + Text(" " + usual).foregroundStyle(.secondary)
                    } else {
                        Text(r.elapsed)
                    }
                }
                .monospacedDigit().frame(maxWidth: .infinity, alignment: .trailing)
                .help(r.duration)
            }
            // Wide enough for "36m (usually 2m)", a run past its usual
            // time, and "since 13:55 UTC", while not live. A Table gives a
            // column less than its ideal width when the others' ideals
            // fill the pane, so the minimum is what holds it. Longer text,
            // as "1h04m (usually 12m)", is cut short; its tooltip has it
            // whole.
            .width(min: 116, ideal: 116, max: 160)
            TableColumn("Peak memory") { r in
                Text(r.memory).monospacedDigit().frame(maxWidth: .infinity, alignment: .trailing)
            }
            .width(84)
        }
        .tableStyle(.inset(alternatesRowBackgrounds: true))
    }
}

/// The selected run: its details and usage, its output in pages, and
/// Cancel while it may run.
public struct RunDetailView: View {
    let run: Run?
    let detail: RunDetailModel?
    let clock: ViewClock
    /// Whether the picture is live: see `RunDetail`.
    let live: Bool
    @State private var confirmingCancel = false

    public init(run: Run?, detail: RunDetailModel?, clock: ViewClock, live: Bool = true) {
        self.run = run
        self.detail = detail
        self.clock = clock
        self.live = live
    }

    public var body: some View {
        if let run, let detail {
            content(run, detail, RunDetail(run, clock, live: live))
                // The run ID and whether it is from elsewhere too: a run
                // selected before its output could be asked for gets its
                // first page once it can be.
                .task(id: "\(detail.runID) \(run.runId ?? "") \(run.elsewhere)") { await detail.loadFirstPage(for: run) }
                // Started again as the run's state changes; cancelled as
                // another run is selected or the pane goes.
                .task(id: "\(detail.runID) \(run.runId ?? "") \(run.elsewhere) \(run.state)") { await detail.follow(run) }
        } else {
            Text("Select a run to see its details and output.")
                .foregroundStyle(.secondary)
                .frame(maxWidth: .infinity, maxHeight: .infinity)
        }
    }

    private func content(_ run: Run, _ detail: RunDetailModel, _ d: RunDetail) -> some View {
        let cancel = detail.cancelControls(for: run)
        return VStack(alignment: .leading, spacing: 0) {
            header(run, detail, d, cancel)
                .padding(16)
            Divider()
            ScrollView {
                fields(d)
                    .padding(16)
                    .frame(maxWidth: .infinity, alignment: .leading)
            }
            .frame(maxHeight: 260)
            Divider()
            OutputSection(run: run, detail: detail, inWindow: false)
                .padding(16)
                .frame(maxHeight: .infinity, alignment: .top)
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .confirmationDialog(detail.cancelQuestion(for: run), isPresented: $confirmingCancel) {
            Button("Cancel Run", role: .destructive) { Task { await detail.cancel(run) } }
            Button("Keep Running", role: .cancel) {}
        } message: {
            Text("The runner stops the job and its sandbox.")
        }
    }

    private func header(_ run: Run, _ detail: RunDetailModel, _ d: RunDetail, _ cancel: CancelControls) -> some View {
        VStack(alignment: .leading, spacing: 10) {
            HStack(alignment: .top, spacing: 10) {
                MarkImage(d.mark, size: 22)
                VStack(alignment: .leading, spacing: 3) {
                    Text(d.title)
                        .font(.title3.weight(.semibold))
                        .textSelection(.enabled)
                        .fixedSize(horizontal: false, vertical: true)
                    Text(d.summary).foregroundStyle(.secondary)
                }
                Spacer(minLength: 0)
                ActionButton(detail.copyJSONControls(for: run), iconOnly: true) {
                    // A click queued before the button was disabled takes
                    // no ticket, which would void the copy under way.
                    guard detail.copyJSONControls(for: run).enabled else { return }
                    let ticket = Clipboard.ticket()
                    if let text = await detail.runJSON(for: run) { Clipboard.put(text, ticket) }
                }
                if cancel.shows {
                    Button(cancel.title, role: .destructive) { confirmingCancel = true }
                        .disabled(!cancel.enabled)
                }
            }
            if let n = detail.jsonNotice {
                NoticeRow(n)
                    .font(.callout)
                    .textSelection(.enabled)
            }
            if let n = cancel.notice {
                NoticeRow(n)
                    .font(.callout)
                    .textSelection(.enabled)
            }
            if let e = d.endDetail {
                Text(e)
                    .textSelection(.enabled)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
    }

    private func fields(_ d: RunDetail) -> some View {
        VStack(alignment: .leading, spacing: 14) {
            ForEach(d.groups) { g in
                VStack(alignment: .leading, spacing: 6) {
                    Text(g.title).font(.headline)
                    Grid(alignment: .leadingFirstTextBaseline, horizontalSpacing: 12, verticalSpacing: 4) {
                        ForEach(g.fields) { f in
                            GridRow {
                                Text(f.label)
                                    .foregroundStyle(.secondary)
                                    .frame(minWidth: 96, alignment: .trailing)
                                    .gridColumnAlignment(.trailing)
                                value(f)
                            }
                        }
                    }
                }
            }
        }
    }
}

extension RunDetailView {
    @ViewBuilder
    fileprivate func value(_ f: Field) -> some View {
        let text = Text(f.value)
            .font(f.code ? .system(.body, design: .monospaced) : .body)
            .textSelection(.enabled)
        if f.oneLine {
            text.lineLimit(1).truncationMode(.middle).help(f.value)
        } else {
            text.fixedSize(horizontal: false, vertical: true)
        }
    }
}
