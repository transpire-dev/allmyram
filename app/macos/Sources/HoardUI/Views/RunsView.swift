// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import HoardKit
import SwiftUI

/// The Runs tab: filters, the list, and the selected run's detail.
public struct RunsView: View {
    @Bindable var runs: RunsModel
    let warnings: [String]
    /// Why the picture is not live; nil while it is.
    let notice: NoticeLine?
    let live: Bool
    let fixedClock: ViewClock?

    /// `clock` nil draws for the moment each change of the runs redraws
    /// this view; previews give a fixed one.
    public init(runs: RunsModel, warnings: [String], notice: NoticeLine?, live: Bool, clock: ViewClock?) {
        self.runs = runs
        self.warnings = warnings
        self.notice = notice
        self.live = live
        self.fixedClock = clock
    }

    public var body: some View {
        let clock = fixedClock ?? ViewClock()
        return HSplitView {
            VStack(spacing: 0) {
                filters
                if let notice {
                    NoticeRow(notice)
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
                    .overlay {
                        if let empty = runs.emptyText {
                            Text(empty).foregroundStyle(.secondary)
                        }
                    }
            }
            .frame(minWidth: 800, maxWidth: .infinity)

            RunDetailView(run: runs.selectedRun, detail: runs.detail, clock: clock)
                .frame(width: 420)
                .frame(maxHeight: .infinity)
        }
    }

    private var filters: some View {
        HStack(spacing: 14) {
            Picker("Repository", selection: $runs.repo) {
                Text("All").tag(String?.none)
                Divider()
                ForEach(runs.repoChoices) { Text($0.title).tag(Optional($0.value)) }
            }
            .frame(width: 220)
            Picker("Runner", selection: $runs.runner) {
                Text("All").tag(String?.none)
                Divider()
                ForEach(runs.runnerChoices) { Text($0.title).tag(Optional($0.value)) }
            }
            .frame(width: 200)
            Picker("State", selection: $runs.outcome) {
                Text("All").tag(RunOutcome?.none)
                Divider()
                // Words only: a pop-up menu draws a symbol small enough to
                // blur on a display that is not Retina.
                ForEach(runs.outcomeChoices) { o in
                    Text(o.title).tag(Optional(o))
                }
            }
            .frame(width: 180)
            Spacer(minLength: 0)
            Text(runs.countText)
                .foregroundStyle(.secondary)
                .monospacedDigit()
                .lineLimit(1)
                .fixedSize()
        }
        .padding(.horizontal, 12)
        .padding(.vertical, 10)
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
            // Wide enough at most for "2026-12-31 23:54 GMT+9".
            .width(120)
            TableColumn("Repo") { r in
                Text(r.repo)
                    .italic(r.elsewhere)
                    .foregroundStyle(r.elsewhere ? .secondary : .primary)
                    .help(r.repoPath ?? "")
            }
            .width(96)
            TableColumn("Command") { r in
                Text(r.command)
                    .italic(r.elsewhere)
                    .foregroundStyle(r.elsewhere ? .secondary : .primary)
                    .truncationMode(.middle)
                    .help(r.command)
            }
            .width(min: 96, ideal: 130)
            TableColumn("Runner") { r in Text(r.runner) }
                .width(84)
            TableColumn("State") { r in
                HStack(spacing: 5) {
                    MarkImage(r.mark)
                    Text(r.state)
                }
                .help(r.state)
            }
            .width(134)
            TableColumn("Duration") { r in
                Text(r.duration).monospacedDigit().frame(maxWidth: .infinity, alignment: .trailing)
                    .help(r.duration)
            }
            // "since 13:55 UTC", while not live, is cut short at the
            // window's default width; its tooltip has it whole.
            .width(70)
            TableColumn("Peak memory") { r in
                Text(r.memory).monospacedDigit().frame(maxWidth: .infinity, alignment: .trailing)
            }
            .width(88)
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
    @State private var confirmingCancel = false

    public init(run: Run?, detail: RunDetailModel?, clock: ViewClock) {
        self.run = run
        self.detail = detail
        self.clock = clock
    }

    public var body: some View {
        if let run, let detail {
            content(run, detail, RunDetail(run, clock))
                // The run ID and whether it is from elsewhere too: a run
                // selected before its output could be asked for gets its
                // first page once it can be.
                .task(id: "\(detail.runID) \(run.runId ?? "") \(run.elsewhere)") { await detail.loadFirstPage(for: run) }
        } else {
            Text("Select a run to see its details and output.")
                .foregroundStyle(.secondary)
                .frame(maxWidth: .infinity, maxHeight: .infinity)
        }
    }

    private func content(_ run: Run, _ detail: RunDetailModel, _ d: RunDetail) -> some View {
        let cancel = detail.cancelControls(for: run)
        let output = detail.outputControls(for: run)
        return VStack(alignment: .leading, spacing: 0) {
            header(run, detail, d, cancel)
                .padding(16)
            Divider()
            VSplitView {
                ScrollView {
                    fields(d)
                        .padding(16)
                        .frame(maxWidth: .infinity, alignment: .leading)
                }
                .frame(minHeight: 120, idealHeight: 260)

                VStack(alignment: .leading, spacing: 8) {
                    HStack {
                        Text("Output").font(.headline)
                        Spacer()
                        if output.shows {
                            Button(output.title) { Task { await detail.loadOutput(for: run) } }
                                .disabled(!output.enabled)
                        }
                        ActionButton(detail.copyOutputControls, iconOnly: true) { Clipboard.put(detail.loadedOutput) }
                    }
                    if let note = output.note {
                        Text(note)
                            .foregroundStyle(.secondary)
                            .textSelection(.enabled)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                    if !detail.blocks.isEmpty {
                        ScrollView {
                            OutputView(blocks: detail.blocks)
                        }
                        .background(RoundedRectangle(cornerRadius: 6).fill(Color(nsColor: .textBackgroundColor)))
                        .overlay(RoundedRectangle(cornerRadius: 6).stroke(Color(nsColor: .separatorColor)))
                    } else {
                        Spacer(minLength: 0)
                    }
                }
                .padding(16)
                .frame(minHeight: 160, idealHeight: 300, maxHeight: .infinity)
            }
        }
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
                    // serve may take a while; anything copied meanwhile,
                    // here or in another app, is the owner's latest wish.
                    let asked = Clipboard.changeCount
                    if let text = await detail.runJSON(for: run), Clipboard.changeCount == asked { Clipboard.put(text) }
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

/// A run's output: stdout as it is, stderr marked with a bar and a label,
/// so the two differ by more than colour.
struct OutputView: View {
    let blocks: [OutputBlock]

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            ForEach(blocks) { b in
                HStack(alignment: .top, spacing: 6) {
                    Rectangle()
                        .fill(b.stderr ? Color.orange : Color.clear)
                        .frame(width: 3)
                    VStack(alignment: .leading, spacing: 1) {
                        if b.stderr {
                            Text("stderr")
                                .font(.caption2.weight(.semibold))
                                .foregroundStyle(.orange)
                        }
                        Text(b.shown)
                            .font(.system(size: 11, design: .monospaced))
                            .textSelection(.enabled)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                }
                .padding(.vertical, 2)
            }
        }
        .padding(8)
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}
