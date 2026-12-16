// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import SwiftUI

extension Tone {
    /// Colour is extra: the symbol's shape and the words carry the state.
    public var color: Color {
        switch self {
        case .ok: .green
        case .attention: .orange
        case .wrong: .red
        case .neutral: .secondary
        case .active: .blue
        }
    }
}

/// A mark's symbol, in its tone's colour.
public struct MarkImage: View {
    let mark: Mark
    var size: CGFloat?

    public init(_ mark: Mark, size: CGFloat? = nil) {
        self.mark = mark
        self.size = size
    }

    public var body: some View {
        Image(systemName: mark.symbol)
            .font(size.map { .system(size: $0, weight: .medium) } ?? .body)
            .foregroundStyle(mark.tone.color)
            .accessibilityHidden(true)
    }
}

/// A notice: its mark, its words, and a smaller second line.
public struct NoticeRow: View {
    let line: NoticeLine

    public init(_ line: NoticeLine) { self.line = line }

    public var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: 8) {
            MarkImage(line.mark)
                .frame(width: 18)
            VStack(alignment: .leading, spacing: 2) {
                Text(line.text)
                    .fixedSize(horizontal: false, vertical: true)
                if let d = line.detail {
                    Text(d)
                        .font(.callout)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
        }
        .accessibilityElement(children: .combine)
    }
}

/// The menu bar item: a ram, alone when all is well; otherwise the state's
/// symbol follows it, and the count when there is one.
public struct StatusLabel: View {
    let badge: StatusBadge

    public init(_ badge: StatusBadge) { self.badge = badge }

    /// The app's mark: all my RAM.
    static let ram = "\u{1F40F}"

    public var body: some View {
        HStack(spacing: 3) {
            Text(StatusLabel.ram)
            if badge.state != .allWell {
                Image(systemName: badge.mark.symbol)
            }
            if let n = badge.count {
                Text("\(n)").monospacedDigit()
            }
        }
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(badge.words)
        .help(badge.words)
    }
}
