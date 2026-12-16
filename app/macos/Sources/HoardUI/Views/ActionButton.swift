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

/// The general pasteboard, as plain text. A copy that must wait for
/// serve takes a ticket when clicked and is put only if it is still the
/// latest: no copy was clicked here since, and no app put anything there.
@MainActor
enum Clipboard {
    struct Ticket {
        fileprivate let turn: Int
        fileprivate let changeCount: Int
    }

    private static var turn = 0

    static func ticket() -> Ticket {
        turn += 1
        return Ticket(turn: turn, changeCount: NSPasteboard.general.changeCount)
    }

    /// Puts `text` at once.
    static func put(_ text: String) {
        put(text, ticket())
    }

    /// Puts `text` if `ticket` is still the latest.
    static func put(_ text: String, _ ticket: Ticket) {
        guard ticket.turn == turn, ticket.changeCount == NSPasteboard.general.changeCount else { return }
        NSPasteboard.general.clearContents()
        NSPasteboard.general.setString(text, forType: .string)
    }
}
