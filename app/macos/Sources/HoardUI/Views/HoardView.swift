// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import AppKit
import SwiftUI

/// The Hoard tab: what is wrong, each runner, the sink, the laptop's keys.
public struct HoardView: View {
    let overview: HoardOverview
    let renewDayKey: () -> Void

    /// `renewDayKey` is Renew Day Key's action.
    public init(_ overview: HoardOverview, renewDayKey: @escaping () -> Void = {}) {
        self.overview = overview
        self.renewDayKey = renewDayKey
    }

    public var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 18) {
                VStack(alignment: .leading, spacing: 8) {
                    ForEach(overview.headline) { NoticeRow($0) }
                }
                .font(.body)

                box("Runners", trailing: overview.asOf) {
                    if let empty = overview.runnersEmpty {
                        Text(empty).foregroundStyle(.secondary)
                    } else {
                        Grid(alignment: .leadingFirstTextBaseline, horizontalSpacing: 16, verticalSpacing: 8) {
                            GridRow {
                                Color.clear.frame(width: 1, height: 1)
                                header("Runner")
                                header("State")
                                header("Last heartbeat")
                                header("Hoardable").gridColumnAlignment(.trailing)
                                header("Active runs")
                                header("Host certificate")
                            }
                            Divider().gridCellUnsizedAxes(.horizontal)
                            ForEach(overview.runners) { r in
                                GridRow {
                                    MarkImage(r.mark)
                                    Text(r.name).fontWeight(.medium)
                                    Text(r.state)
                                    Text(r.lastHeartbeat).monospacedDigit()
                                    Text(r.hoardable).monospacedDigit()
                                    Text(r.activeRuns)
                                    cert(r.cert)
                                }
                                .accessibilityElement(children: .combine)
                            }
                        }
                    }
                }

                if let s = overview.sink {
                    box("Sink") {
                        Grid(alignment: .leadingFirstTextBaseline, horizontalSpacing: 16, verticalSpacing: 8) {
                            GridRow {
                                MarkImage(s.mark)
                                Text(s.name).fontWeight(.medium)
                                Text(s.words)
                                    .textSelection(.enabled)
                                    .fixedSize(horizontal: false, vertical: true)
                            }
                            GridRow {
                                Color.clear.frame(width: 1, height: 1)
                                Text("Host certificate").foregroundStyle(.secondary)
                                cert(s.cert)
                            }
                        }
                    }
                }

                if let day = overview.dayKey, let client = overview.clientCert {
                    box("This laptop") {
                        VStack(alignment: .leading, spacing: 10) {
                            Grid(alignment: .leadingFirstTextBaseline, horizontalSpacing: 16, verticalSpacing: 8) {
                                GridRow {
                                    Text("Day key").foregroundStyle(.secondary)
                                    HStack(alignment: .firstTextBaseline) {
                                        cert(day)
                                        Spacer(minLength: 16)
                                        if overview.renewal.available {
                                            Button("Renew Day Key", action: renewDayKey)
                                                .controlSize(.small)
                                                .disabled(!overview.renewal.canRenew)
                                                .accessibilityIdentifier("renewDayKey")
                                                .accessibilityValue(overview.renewal.renewed ? "renewed" : "")
                                        }
                                    }
                                }
                                GridRow {
                                    Text("Client certificate").foregroundStyle(.secondary)
                                    cert(client)
                                }
                            }
                            ForEach(overview.renewal.lines) { NoticeRow($0) }
                        }
                    }
                }

                Text(overview.versions)
                    .font(.footnote)
                    .foregroundStyle(.secondary)
                    .textSelection(.enabled)
            }
            .padding(20)
            .frame(maxWidth: .infinity, alignment: .leading)
        }
    }

    private func header(_ s: String) -> some View {
        Text(s).font(.subheadline.weight(.semibold)).foregroundStyle(.secondary)
    }

    private func cert(_ c: CertLine) -> some View {
        HStack(spacing: 5) {
            MarkImage(c.mark)
            Text(c.words).monospacedDigit()
        }
    }

    private func box<C: View>(_ title: String, trailing: String? = nil, @ViewBuilder _ content: () -> C) -> some View {
        GroupBox {
            content()
                .padding(8)
                .frame(maxWidth: .infinity, alignment: .leading)
        } label: {
            HStack {
                Text(title).font(.headline)
                Spacer()
                if let trailing {
                    Text(trailing).font(.callout).foregroundStyle(.secondary)
                }
            }
        }
    }
}

/// The window: Runs and Hoard, as tabs; or the setup screen in their place
/// while the laptop is not set up.
public struct HoardWindow: View {
    @Bindable var model: AppModel
    let fixedClock: ViewClock?

    /// `clock` nil draws for the moment, again as `ClockTicks` says;
    /// previews give a fixed one.
    public init(model: AppModel, clock: ViewClock? = nil) {
        self.model = model
        self.fixedClock = clock
    }

    public var body: some View {
        Group {
            if model.ownerKey.showsSetupScreen {
                SetupView(model: model.ownerKey)
                    .toolbar(removing: .title)
                    .frame(minWidth: 760, maxWidth: .infinity, minHeight: 540, maxHeight: .infinity)
            } else {
                tabs
            }
        }
        // Read again each time the window opens, and each time Hoard comes
        // back to the front while the setup screen shows: the laptop may
        // have been set up from a terminal since.
        .task { await model.ownerKey.refresh() }
        .onReceive(NotificationCenter.default.publisher(for: NSApplication.didBecomeActiveNotification)) { _ in
            guard model.ownerKey.showsSetupScreen else { return }
            Task { await model.ownerKey.refresh() }
        }
    }

    private var tabs: some View {
        Group {
            switch model.tab {
            case .runs:
                RunsView(runs: model.runs, warnings: model.runsWarnings, notice: model.runsNotice(fixedClock ?? ViewClock()),
                         dayKeyLine: model.runsDayKeyLine(fixedClock ?? ViewClock()),
                         renewal: model.runsRenewal, renewDayKey: { model.dayKeyRenewal.start() },
                         live: model.runsLive, clock: fixedClock, inspectorShown: $model.inspectorShown)
            case .hoard:
                Ticking(fixedClock, every: model.runs.tickInterval(live: model.runsLive)) { clock in
                    HoardView(model.overview(clock), renewDayKey: { model.dayKeyRenewal.start() })
                }
            }
        }
        .toolbar(removing: .title)
        .toolbar {
            ToolbarItem(placement: .navigation) {
                Picker("Show", selection: $model.tab) {
                    ForEach(AppModel.WindowTab.allCases, id: \.self) { Text($0.rawValue).tag($0) }
                }
                .pickerStyle(.segmented)
                .labelsHidden()
                .fixedSize()
            }
            if model.tab == .runs {
                ToolbarItem(placement: .primaryAction) {
                    Button {
                        model.inspectorShown.toggle()
                    } label: {
                        Label(model.inspectorShown ? "Hide Inspector" : "Show Inspector",
                              systemImage: Symbols.inspector)
                    }
                    .help(model.inspectorShown ? "Hide Run Details" : "Show Run Details")
                }
            }
        }
        .frame(minWidth: 760, maxWidth: .infinity, minHeight: 540, maxHeight: .infinity)
    }
}
