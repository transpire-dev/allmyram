// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import SwiftUI

/// The Hoard tab: what is wrong, each runner, the sink, the laptop's keys.
public struct HoardView: View {
    let overview: HoardOverview

    public init(_ overview: HoardOverview) { self.overview = overview }

    public var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 18) {
                VStack(alignment: .leading, spacing: 8) {
                    if overview.problems.isEmpty {
                        NoticeRow(NoticeLine(Mark(Symbols.allWell, .ok), "All well"))
                    }
                    ForEach(overview.problems) { NoticeRow($0) }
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
                        Grid(alignment: .leadingFirstTextBaseline, horizontalSpacing: 16, verticalSpacing: 8) {
                            GridRow {
                                Text("Day key").foregroundStyle(.secondary)
                                cert(day)
                            }
                            GridRow {
                                Text("Client certificate").foregroundStyle(.secondary)
                                cert(client)
                            }
                        }
                    }
                }

                Text(overview.serve)
                    .font(.footnote)
                    .foregroundStyle(.secondary)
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

/// The window: Runs and Hoard, as tabs.
public struct HoardWindow: View {
    @Bindable var model: AppModel
    let fixedClock: ViewClock?

    /// `clock` nil draws for the moment each change of the model redraws
    /// the window; previews give a fixed one.
    public init(model: AppModel, clock: ViewClock? = nil) {
        self.model = model
        self.fixedClock = clock
    }

    public var body: some View {
        let clock = fixedClock ?? ViewClock()
        return VStack(spacing: 0) {
            Picker("Show", selection: $model.tab) {
                ForEach(AppModel.WindowTab.allCases, id: \.self) { Text($0.rawValue).tag($0) }
            }
            .pickerStyle(.segmented)
            .labelsHidden()
            .fixedSize()
            .padding(.vertical, 8)
            Divider()
            switch model.tab {
            case .runs: RunsView(runs: model.runs, warnings: model.runsWarnings, clock: fixedClock)
            case .hoard: HoardView(model.overview(clock))
            }
        }
        .frame(minWidth: 1120, minHeight: 600)
    }
}
