// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import SwiftUI

/// The window's setup screen, in place of the runs, while the laptop is not
/// set up and after Set Up until the owner presses Done.
public struct SetupView: View {
    let model: OwnerKeyModel

    public init(model: OwnerKeyModel) {
        self.model = model
    }

    private var isDone: Bool {
        if case .done? = model.outcome { return true }
        return false
    }

    public var body: some View {
        VStack(spacing: 20) {
            Text(model.setupTitle)
                .font(.title)
            if isDone {
                lines(model.outcomeLines)
                Button("Done", action: model.finishSetup)
                    .keyboardShortcut(.defaultAction)
                    .controlSize(.large)
            } else {
                Text(model.setupParagraph)
                    .multilineTextAlignment(.center)
                    .fixedSize(horizontal: false, vertical: true)
                lines(model.outcomeLines)
                Button(model.setupButtonTitle) {
                    Task { await model.setUp() }
                }
                .keyboardShortcut(.defaultAction)
                .controlSize(.large)
                .disabled(!model.canSetUp)
                if let working = model.workingText {
                    HStack(spacing: 8) {
                        ProgressView().controlSize(.small)
                        Text(working).foregroundStyle(.secondary)
                    }
                }
                lines(model.setupLines)
                Text(model.setupAlternative.attributed)
                    .font(.callout)
                    .foregroundStyle(.secondary)
                    .multilineTextAlignment(.center)
                    .fixedSize(horizontal: false, vertical: true)
                    .padding(.top, 12)
            }
        }
        .frame(maxWidth: 460)
        .padding(40)
        .frame(maxWidth: .infinity, maxHeight: .infinity)
    }

    @ViewBuilder
    private func lines(_ lines: [NoticeLine]) -> some View {
        if !lines.isEmpty {
            VStack(alignment: .leading, spacing: 10) {
                ForEach(lines) { NoticeRow($0) }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .textSelection(.enabled)
        }
    }
}
