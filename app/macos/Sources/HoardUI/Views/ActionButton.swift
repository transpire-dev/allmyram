// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import AppKit
import SwiftUI

/// A button for one of a run's actions, as its model describes it; its
/// title is the tooltip's first words and what VoiceOver reads when only
/// the symbol shows.
struct ActionButton: View {
    let controls: ActionControls
    let iconOnly: Bool
    let action: @MainActor () async -> Void

    init(_ controls: ActionControls, iconOnly: Bool, action: @escaping @MainActor () async -> Void) {
        self.controls = controls
        self.iconOnly = iconOnly
        self.action = action
    }

    var body: some View {
        let button = Button { Task { await action() } } label: {
            Label(controls.title, systemImage: controls.symbol)
        }
        .disabled(!controls.enabled)
        .help(controls.help)
        if iconOnly {
            button.labelStyle(.iconOnly)
        } else {
            button.labelStyle(.titleAndIcon)
        }
    }
}

/// The general pasteboard, as plain text.
enum Clipboard {
    /// Changes whenever anything is put on the pasteboard, by any app.
    @MainActor
    static var changeCount: Int { NSPasteboard.general.changeCount }

    @MainActor
    static func put(_ text: String) {
        NSPasteboard.general.clearContents()
        NSPasteboard.general.setString(text, forType: .string)
    }
}
