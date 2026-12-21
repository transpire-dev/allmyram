// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import SwiftUI

/// Settings' Owner Key section: where the key is, whether it prompts, and
/// the button that replaces it. Replacing asks first, then shows its
/// progress and outcome in a sheet.
public struct OwnerKeySection: View {
    @Bindable var model: OwnerKeyModel
    @State private var sheetShown = false

    public init(model: OwnerKeyModel) {
        self.model = model
    }

    public var body: some View {
        Section("Owner Key") {
            ForEach(model.lines) { line in
                NoticeRow(line)
                    .font(.callout)
            }
            if let title = model.replaceButtonTitle {
                HStack {
                    if !sheetShown, let working = model.workingText {
                        ProgressView().controlSize(.small)
                        Text(working).font(.callout).foregroundStyle(.secondary)
                    }
                    Spacer()
                    Button(title) {
                        Task { await model.askToReplace() }
                    }
                    .disabled(model.isWorking)
                }
            }
        }
        // A dialog can't be put up from under a sheet: while the sheet is up,
        // Try Again's question is asked from the sheet. The sheet opens only
        // for a replacement that started.
        .replaceQuestion(model, isPresented: questionShown(inSheet: false), onConfirm: { sheetShown = true })
        .sheet(isPresented: $sheetShown) {
            ReplaceOwnerKeySheet(model: model) { sheetShown = false }
                .replaceQuestion(model, isPresented: questionShown(inSheet: true), onConfirm: {})
        }
    }

    /// The model's question, shown where it can be: the sheet's while it is up.
    private func questionShown(inSheet: Bool) -> Binding<Bool> {
        Binding(get: { model.isAskingToReplace && sheetShown == inSheet },
                set: { if !$0 { model.isAskingToReplace = false } })
    }
}

extension View {
    /// The question before a replacement. Its confirming button calls
    /// `confirmReplace()` in the button's own action, never from a Task:
    /// SwiftUI may put the binding down first, and the model keeps the
    /// question only until the end of that turn. `onConfirm` runs only
    /// when a replacement started.
    func replaceQuestion(_ model: OwnerKeyModel, isPresented: Binding<Bool>,
                         onConfirm: @escaping () -> Void) -> some View {
        confirmationDialog(model.replaceQuestion, isPresented: isPresented, titleVisibility: .visible) {
            Button(model.replaceConfirmTitle, role: .destructive) {
                if model.confirmReplace() != nil { onConfirm() }
            }
        }
    }
}

/// A replacement under way, and how it ended: until it is done, Try Again
/// and, while the laptop surely doesn't trust the new key, Cancel; after
/// success, how to rejoin each runner and sink. Try Again may ask the
/// question again, which clears the last failure; if the owner dismisses
/// it, Try Again and Cancel stay, so the new key can still be finished or
/// removed.
public struct ReplaceOwnerKeySheet: View {
    let model: OwnerKeyModel
    let close: () -> Void

    public init(model: OwnerKeyModel, close: @escaping () -> Void) {
        self.model = model
        self.close = close
    }

    private var isDone: Bool {
        if case .done? = model.outcome { return true }
        return false
    }

    public var body: some View {
        VStack(alignment: .leading, spacing: 16) {
            if let working = model.workingText {
                HStack(spacing: 8) {
                    ProgressView().controlSize(.small)
                    Text(working)
                }
            }
            // Many dropped runners make many steps: they scroll, and the
            // buttons stay below them.
            ScrollView {
                VStack(alignment: .leading, spacing: 16) {
                    if !model.outcomeLines.isEmpty {
                        VStack(alignment: .leading, spacing: 10) {
                            ForEach(model.outcomeLines) { NoticeRow($0) }
                        }
                    }
                    if !model.rejoinSteps.isEmpty {
                        VStack(alignment: .leading, spacing: 8) {
                            ForEach(model.rejoinSteps, id: \.self) { step in
                                Text(step.attributed)
                                    .font(.callout)
                                    .fixedSize(horizontal: false, vertical: true)
                            }
                        }
                    }
                }
                .frame(maxWidth: .infinity, alignment: .leading)
                .textSelection(.enabled)
            }
            .scrollBounceBehavior(.basedOnSize)
            .frame(maxHeight: 420)
            .fixedSize(horizontal: false, vertical: true)
            HStack {
                if model.canCancelReplace {
                    Button("Cancel") {
                        Task {
                            await model.cancelReplace()
                            if model.outcome == nil { close() }
                        }
                    }
                }
                Spacer()
                if isDone {
                    Button("Done", action: close)
                        .keyboardShortcut(.defaultAction)
                } else {
                    if !model.canCancelReplace {
                        Button("Close", action: close)
                            .disabled(model.isWorking)
                    }
                    if !model.isWorking {
                        Button("Try Again") {
                            Task { await model.replace() }
                        }
                        .keyboardShortcut(.defaultAction)
                    }
                }
            }
        }
        .padding(20)
        .frame(width: 480, alignment: .leading)
        .fixedSize(horizontal: false, vertical: true)
    }
}
