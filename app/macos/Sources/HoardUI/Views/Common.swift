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
                if let c = line.detailCommands {
                    // Commands the owner may copy into a terminal.
                    Text(c.attributed)
                        .font(.callout)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                        .textSelection(.enabled)
                } else if let d = line.detail {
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

    public var body: some View {
        HStack(spacing: 3) {
            Image(nsImage: RamMark.menuBar(symbol: badge.state == .allWell ? nil : badge.mark.symbol))
            if let n = badge.count {
                Text("\(n)").monospacedDigit()
            }
        }
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(badge.words)
        .help(badge.words)
    }
}

/// Draws `content` for the timeline's moment, again every `interval`, so
/// relative times and running durations move on by themselves. A fixed
/// clock, as previews and tests give, draws once.
public struct Ticking<Content: View>: View {
    let fixed: ViewClock?
    let interval: TimeInterval
    @ViewBuilder let content: (ViewClock) -> Content

    public init(_ fixed: ViewClock?, every interval: TimeInterval, @ViewBuilder content: @escaping (ViewClock) -> Content) {
        self.fixed = fixed
        self.interval = interval
        self.content = content
    }

    public var body: some View {
        if let fixed {
            content(fixed)
        } else {
            TimelineView(.periodic(from: .now, by: interval)) { context in
                content(ViewClock(now: context.date))
            }
        }
    }
}
