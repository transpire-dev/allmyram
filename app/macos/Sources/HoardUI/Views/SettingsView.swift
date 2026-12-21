// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import AppKit
import SwiftUI

/// Settings: the path to `allmyram`, the owner key, the command-line tool
/// and the agent skill.
public struct SettingsView: View {
    @Bindable var settings: SettingsModel
    @Bindable var commandLineTool: CommandLineToolModel
    var agentSkill: AgentSkillModel
    var ownerKey: OwnerKeyModel?

    /// With no `ownerKey` the Owner Key section is not shown.
    public init(settings: SettingsModel, commandLineTool: CommandLineToolModel, agentSkill: AgentSkillModel,
                ownerKey: OwnerKeyModel? = nil) {
        self.settings = settings
        self.commandLineTool = commandLineTool
        self.agentSkill = agentSkill
        self.ownerKey = ownerKey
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
            if let ownerKey {
                OwnerKeySection(model: ownerKey)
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
            if agentSkill.isShown {
                Section("Agent Skill") {
                    ForEach(agentSkill.lines) { line in
                        NoticeRow(line)
                            .font(.callout)
                    }
                    HStack {
                        Spacer()
                        Button(agentSkill.buttonTitle) {
                            Task { await agentSkill.install() }
                        }
                        .disabled(!agentSkill.canInstall)
                    }
                }
            }
        }
        .formStyle(.grouped)
        .task {
            async let tool: Void = commandLineTool.refresh()
            async let skill: Void = agentSkill.refresh()
            async let owner: Void? = ownerKey?.refresh()
            _ = await (tool, skill, owner)
        }
        .frame(width: 540)
        // As tall as its sections, but no taller than the screen: past that
        // the form scrolls. Clamped before fixedSize, which asks for the
        // ideal height.
        .frame(maxHeight: Self.tallest)
        .fixedSize(horizontal: false, vertical: true)
    }

    /// The screen's height, less room for the title bar.
    private static var tallest: CGFloat {
        (NSScreen.main?.visibleFrame.height ?? 800) - 40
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
