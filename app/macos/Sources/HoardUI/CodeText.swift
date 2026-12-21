// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation

/// A sentence with commands in it, as the models write one: shown with each
/// command in a monospaced font, and never read as Markdown, so a name or
/// message spliced into it stays exactly as it is.
public struct CodeText: Sendable, Hashable {
    public enum Part: Sendable, Hashable {
        case words(String)
        case command(String)
    }

    public var parts: [Part]

    public init(_ parts: [Part]) {
        self.parts = parts
    }

    /// One of the model's own fixed sentences, its commands between
    /// backticks. Only for literals: text from elsewhere could hold a
    /// backtick, so build those sentences from parts.
    public init(fixed sentence: String) {
        parts = sentence.split(separator: "`", omittingEmptySubsequences: false).enumerated().compactMap { i, piece in
            if piece.isEmpty { return nil }
            return i.isMultiple(of: 2) ? .words(String(piece)) : .command(String(piece))
        }
    }

    /// Whether a part is a command.
    public var hasCommands: Bool {
        parts.contains { if case .command = $0 { true } else { false } }
    }

    /// As typed in a terminal or Markdown: each command between backticks.
    public var plain: String {
        parts.map {
            switch $0 {
            case .words(let w): w
            case .command(let c): "`" + c + "`"
            }
        }.joined()
    }

    /// For SwiftUI's Text: each command marked as code, which Text shows
    /// monospaced at the surrounding size, with no backticks.
    public var attributed: AttributedString {
        var out = AttributedString()
        for part in parts {
            switch part {
            case .words(let w):
                out += AttributedString(w)
            case .command(let c):
                var run = AttributedString(c)
                run.inlinePresentationIntent = .code
                out += run
            }
        }
        return out
    }
}

/// A literal is words alone, with no command in it: its backticks, if any,
/// are kept as they are.
extension CodeText: ExpressibleByStringLiteral {
    public init(stringLiteral words: String) {
        self.init([.words(words)])
    }
}
