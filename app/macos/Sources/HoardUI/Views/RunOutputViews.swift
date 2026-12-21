// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import AppKit
import HoardKit
import SwiftUI
import UniformTypeIdentifiers

/// A run's Output: its paging button, Find, Copy, Save and, in the pane,
/// Open in Window; a save's progress; and the output, filling the rest.
struct OutputSection: View {
    let run: Run
    let detail: RunDetailModel
    /// In the run's own window: the buttons have room for their words,
    /// and there is no window to open.
    let inWindow: Bool
    @Environment(\.openWindow) private var openWindow

    var body: some View {
        let output = detail.outputControls(for: run)
        let save = detail.save
        VStack(alignment: .leading, spacing: 8) {
            HStack(spacing: 8) {
                Text("Output").font(.headline)
                Spacer(minLength: 0)
                if output.shows {
                    Button(output.title) { Task { await detail.loadOutput(for: run) } }
                        .disabled(!output.enabled)
                }
                if RunDetailModel.asksForOutput(run) {
                    ActionButton(detail.findControls, iconOnly: !inWindow) {
                        OutputFinder.perform(.showFindInterface, in: NSApp.keyWindow)
                    }
                    ActionButton(detail.copyOutputControls, iconOnly: !inWindow) { Clipboard.put(detail.loadedOutput) }
                    ActionButton(save.controls(for: run), iconOnly: !inWindow) {
                        SavePanel.ask(name: OutputSave.defaultName(for: run)) { url in
                            Task { await save.save(to: url, for: run) }
                        }
                    }
                    if !inWindow {
                        ActionButton(detail.openWindowControls, iconOnly: true) {
                            openWindow(id: RunWindowModel.sceneID, value: detail.runID)
                        }
                    }
                }
            }
            if let p = save.progress {
                HStack(spacing: 8) {
                    ProgressView().controlSize(.small)
                    Text(p).monospacedDigit()
                    Spacer(minLength: 0)
                    if save.canCancel {
                        Button("Cancel") { save.cancel() }
                    }
                }
                .font(.callout)
            }
            if let n = save.notice {
                NoticeRow(n)
                    .font(.callout)
                    .textSelection(.enabled)
            }
            if let note = output.note {
                Text(note.attributed)
                    .foregroundStyle(.secondary)
                    .textSelection(.enabled)
                    .fixedSize(horizontal: false, vertical: true)
            }
            if !detail.blocks.isEmpty {
                OutputTextView(blocks: detail.blocks, source: detail.runID)
                    .clipShape(RoundedRectangle(cornerRadius: 6))
                    .background(RoundedRectangle(cornerRadius: 6).fill(Color(nsColor: .textBackgroundColor)))
                    .overlay(RoundedRectangle(cornerRadius: 6).stroke(Color(nsColor: .separatorColor)))
            } else {
                Spacer(minLength: 0)
            }
        }
    }
}

/// A run's own window: its title line and state, then its output.
public struct RunWindowView: View {
    let model: RunWindowModel
    let fixedClock: ViewClock?

    /// `clock` nil draws for the moment, again as `ClockTicks` says;
    /// previews give a fixed one.
    public init(model: RunWindowModel, clock: ViewClock? = nil) {
        self.model = model
        self.fixedClock = clock
    }

    public var body: some View {
        Ticking(fixedClock, every: ClockTicks.interval(model.run.map { [$0] } ?? [], live: model.live)) { clock in
            content(clock)
        }
    }

    private func content(_ clock: ViewClock) -> some View {
        let detail = model.detail
        return Group {
            if let run = model.run {
                let d = RunDetail(run, clock, live: model.live)
                VStack(alignment: .leading, spacing: 0) {
                    VStack(alignment: .leading, spacing: 8) {
                        HStack(alignment: .top, spacing: 10) {
                            MarkImage(d.mark, size: 22)
                            VStack(alignment: .leading, spacing: 3) {
                                // At most three lines, so a long inline
                                // script leaves room for the output.
                                Text(d.title)
                                    .font(.title3.weight(.semibold))
                                    .textSelection(.enabled)
                                    .lineLimit(3)
                                    .help(d.title)
                                Text(d.summary).foregroundStyle(.secondary)
                            }
                            Spacer(minLength: 0)
                        }
                        if let note = model.note {
                            NoticeRow(NoticeLine(Mark(Symbols.stale, .attention), note))
                                .font(.callout)
                        }
                    }
                    .padding(16)
                    Divider()
                    OutputSection(run: run, detail: detail, inWindow: true)
                        .padding(16)
                }
                .task(id: "\(detail.runID) \(run.runId ?? "") \(run.elsewhere)") { await detail.loadFirstPage(for: run) }
                .task(id: "\(detail.runID) \(run.runId ?? "") \(run.elsewhere) \(run.state)") { await detail.follow(run) }
            } else {
                Text(model.note ?? "")
                    .foregroundStyle(.secondary)
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
            }
        }
        .frame(minWidth: 480, minHeight: 320)
        .navigationTitle(model.title(clock))
    }
}

/// The panel that asks where to save a run's output.
@MainActor
enum SavePanel {
    static func ask(name: String, then save: @escaping @MainActor (URL) -> Void) {
        let panel = NSSavePanel()
        panel.nameFieldStringValue = name
        panel.allowedContentTypes = [.log]
        panel.allowsOtherFileTypes = true
        panel.canCreateDirectories = true
        panel.begin { answer in
            guard answer == .OK, let url = panel.url else { return }
            MainActor.assumeIsolated { save(url) }
        }
    }
}
