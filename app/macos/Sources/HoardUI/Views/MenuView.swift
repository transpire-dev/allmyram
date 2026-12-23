// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import SwiftUI

/// What the menu's items do; the app gives these.
public struct MenuActions {
    public var openHoard: () -> Void
    public var openSettings: () -> Void
    public var showRun: (String) -> Void
    public var renewDayKey: () -> Void
    public var quit: () -> Void

    public init(openHoard: @escaping () -> Void, openSettings: @escaping () -> Void,
                showRun: @escaping (String) -> Void, renewDayKey: @escaping () -> Void = {},
                quit: @escaping () -> Void) {
        self.openHoard = openHoard
        self.openSettings = openSettings
        self.showRun = showRun
        self.renewDayKey = renewDayKey
        self.quit = quit
    }

    /// Items that do nothing, for previews.
    public static var none: MenuActions { MenuActions(openHoard: {}, openSettings: {}, showRun: { _ in }, quit: {}) }
}

/// The menu bar item's menu, as section 5 of the design draws it. It is a
/// window-style menu, so the previews render this same view.
public struct MenuView: View {
    let content: MenuContent
    let actions: MenuActions

    public static let width: CGFloat = 440

    public init(_ content: MenuContent, actions: MenuActions) {
        self.content = content
        self.actions = actions
    }

    public var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            VStack(alignment: .leading, spacing: 8) {
                ForEach(content.headline) { NoticeRow($0) }
                if content.offersSettings {
                    Button("Open Settings…", action: actions.openSettings)
                        .padding(.leading, 26)
                }
                if content.offersDayKeyRenewal {
                    Button("Renew Day Key", action: actions.renewDayKey)
                        .disabled(!content.canRenewDayKey)
                        .padding(.leading, 26)
                        .accessibilityIdentifier("renewDayKeyMenu")
                }
                ForEach(content.renewalLines) { NoticeRow($0) }
            }
            .padding(.horizontal, 14)
            .padding(.vertical, 10)

            Divider().padding(.horizontal, 8)
            section(content.runnersHeading) {
                if let empty = content.runnersEmpty {
                    placeholder(empty)
                } else {
                    // Mark and name are columns; the rest of each row is its
                    // own, so a long sentence on one row widens no column.
                    Grid(alignment: .leadingFirstTextBaseline, horizontalSpacing: 10, verticalSpacing: 5) {
                        ForEach(content.runners) { r in
                            GridRow {
                                MarkImage(r.mark).frame(width: 18)
                                Text(r.name).fontWeight(.medium)
                                    .foregroundStyle(r.dimmed ? .secondary : .primary)
                                HStack(alignment: .firstTextBaseline, spacing: 10) {
                                    Text(r.activity)
                                        .foregroundStyle(r.dimmed ? .secondary : .primary)
                                        .fixedSize(horizontal: false, vertical: true)
                                    Spacer(minLength: 0)
                                    if let m = r.memory {
                                        Text(m)
                                            .foregroundStyle(.secondary)
                                            .monospacedDigit()
                                            .fixedSize()
                                    }
                                }
                            }
                            .accessibilityElement(children: .combine)
                        }
                    }
                    .padding(.horizontal, 14)
                }
            }

            Divider().padding(.horizontal, 8)
            section(content.runningHeading) {
                if let empty = content.runningEmpty {
                    placeholder(empty)
                } else {
                    VStack(spacing: 0) {
                        ForEach(content.running) { r in
                            MenuItem(action: { actions.showRun(r.id) }) {
                                HStack(spacing: 8) {
                                    MarkImage(r.mark).frame(width: 18)
                                    Text(r.repo)
                                        .italic(r.elsewhere)
                                        .lineLimit(1)
                                        .frame(width: 84, alignment: .leading)
                                    Text(r.command)
                                        .italic(r.elsewhere)
                                        .lineLimit(1)
                                        .truncationMode(.middle)
                                        .frame(maxWidth: .infinity, alignment: .leading)
                                    Text(r.duration)
                                        .monospacedDigit()
                                        .lineLimit(1)
                                        .fixedSize()
                                    if let usual = r.usual {
                                        Text(usual)
                                            .monospacedDigit()
                                            .foregroundStyle(.secondary)
                                            .lineLimit(1)
                                            .fixedSize()
                                    }
                                    Text(r.runner)
                                        .lineLimit(1)
                                        .frame(width: 58, alignment: .leading)
                                }
                            }
                            .help(r.words)
                            .accessibilityLabel(r.words)
                        }
                    }
                    .padding(.horizontal, 6)
                }
            }

            Divider().padding(.horizontal, 8)
            VStack(spacing: 0) {
                MenuItem(action: actions.openHoard) {
                    HStack {
                        Text("Open hoard…")
                        Spacer()
                        Text("⌘O").foregroundStyle(.secondary)
                    }
                }
                .keyboardShortcut("o")
                MenuItem(action: actions.openSettings) {
                    HStack {
                        Text("Settings…")
                        Spacer()
                        Text("⌘,").foregroundStyle(.secondary)
                    }
                }
                .keyboardShortcut(",")
                MenuItem(action: actions.quit) {
                    HStack {
                        Text("Quit Hoard")
                        Spacer()
                        Text("⌘Q").foregroundStyle(.secondary)
                    }
                }
                .keyboardShortcut("q")
            }
            .padding(.horizontal, 6)
            .padding(.vertical, 5)
        }
        .frame(width: Self.width, alignment: .leading)
    }

    private func section<C: View>(_ title: String, @ViewBuilder _ body: () -> C) -> some View {
        VStack(alignment: .leading, spacing: 5) {
            Text(title)
                .font(.subheadline.weight(.semibold))
                .foregroundStyle(.secondary)
                .padding(.horizontal, 14)
            body()
        }
        .padding(.vertical, 8)
    }

    private func placeholder(_ text: String) -> some View {
        Text(text)
            .foregroundStyle(.secondary)
            .padding(.horizontal, 14)
    }
}

/// A row that highlights under the pointer, as a menu item does.
struct MenuItem<Label: View>: View {
    let action: () -> Void
    @ViewBuilder let label: () -> Label
    @State private var hovering = false

    var body: some View {
        Button(action: action) {
            label()
                .padding(.horizontal, 8)
                .padding(.vertical, 4)
                .frame(maxWidth: .infinity, alignment: .leading)
                .contentShape(Rectangle())
                .foregroundStyle(hovering ? Color.white : Color.primary)
                .background(RoundedRectangle(cornerRadius: 5).fill(hovering ? Color.accentColor : .clear))
        }
        .buttonStyle(.plain)
        .onHover { hovering = $0 }
    }
}
