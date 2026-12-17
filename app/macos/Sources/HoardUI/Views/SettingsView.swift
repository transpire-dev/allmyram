// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import AppKit
import SwiftUI

/// Settings: the path to `allmyram`, and the command-line tool.
public struct SettingsView: View {
    @Bindable var settings: SettingsModel
    @Bindable var commandLineTool: CommandLineToolModel

    public init(settings: SettingsModel, commandLineTool: CommandLineToolModel) {
        self.settings = settings
        self.commandLineTool = commandLineTool
    }

    public var body: some View {
        Form {
            Section {
                VStack(alignment: .leading, spacing: 6) {
                    Text("Path to allmyram")
                    TextField("Path to allmyram", text: $settings.path, prompt: Text(settings.placeholder))
                        .labelsHidden()
                        .textFieldStyle(.roundedBorder)
                        .font(.system(.body, design: .monospaced))
                        .multilineTextAlignment(.leading)
                }
                NoticeRow(settings.status)
                    .font(.callout)
                HStack {
                    Button("Choose…", action: choose)
                    Button(settings.defaultButtonTitle, action: settings.useSearch)
                        .disabled(!settings.canUseSearch)
                    Spacer()
                    Button("Apply", action: settings.apply)
                        .keyboardShortcut(.defaultAction)
                        .disabled(!settings.canApply)
                }
            } footer: {
                Text(settings.footer)
                    .font(.callout)
                    .foregroundStyle(.secondary)
                    .multilineTextAlignment(.leading)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .fixedSize(horizontal: false, vertical: true)
            }
            if commandLineTool.isShown {
                Section("Command-Line Tool") {
                    ForEach(commandLineTool.lines) { line in
                        NoticeRow(line)
                            .font(.callout)
                    }
                    HStack {
                        Spacer()
                        Button(commandLineTool.buttonTitle) {
                            Task { await commandLineTool.installPressed() }
                        }
                        .disabled(!commandLineTool.canInstall)
                    }
                }
                .confirmationDialog(commandLineTool.replaceQuestion ?? "", isPresented: $commandLineTool.isAskingToReplace,
                                    titleVisibility: .visible) {
                    Button(commandLineTool.replaceButtonTitle, role: .destructive) {
                        Task { await commandLineTool.install(replace: true) }
                    }
                }
            }
        }
        .formStyle(.grouped)
        .task { await commandLineTool.refresh() }
        .frame(width: 540)
        .fixedSize(horizontal: false, vertical: true)
    }

    private func choose() {
        let panel = NSOpenPanel()
        panel.canChooseFiles = true
        panel.canChooseDirectories = false
        panel.allowsMultipleSelection = false
        panel.message = "Choose the allmyram program"
        if panel.runModal() == .OK, let url = panel.url {
            settings.path = url.path
        }
    }
}
