// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import AppKit

/// How the output shown differs from the output now loaded, so the text
/// view edits only what changed.
public enum OutputChange: Equatable, Sendable {
    case unchanged
    /// Blocks before the first one shown, as an older page gives.
    case prepend([OutputBlock])
    /// Text at the end of the last block shown, then blocks after it, as
    /// a newer page gives; either may be empty, not both.
    case append(growingLast: String, blocks: [OutputBlock])
    /// Anything else: the text is built again.
    case replace

    /// The change from `old` to `new`. Blocks are compared by what they
    /// show, stream and text, not by ID: an older page renumbers them.
    public static func between(_ old: [OutputBlock], _ new: [OutputBlock]) -> OutputChange {
        if old.count == new.count, zip(old, new).allSatisfy(sameShown) { return .unchanged }
        if old.isEmpty { return .replace }
        // Newer output is tried first: output that ends as it began fits
        // both, and only newer pages are read today.
        let last = old.count - 1
        if new.count >= old.count,
           zip(old[..<last], new[..<last]).allSatisfy(sameShown),
           old[last].stderr == new[last].stderr,
           starts(new[last].shown, with: old[last].shown) {
            // old's text ends on a scalar boundary, so the rest is whole UTF-8.
            let grown = String(decoding: new[last].shown.utf8.dropFirst(old[last].shown.utf8.count), as: UTF8.self)
            return .append(growingLast: grown, blocks: Array(new[old.count...]))
        }
        if new.count > old.count, zip(old, new.suffix(old.count)).allSatisfy(sameShown) {
            return .prepend(Array(new.prefix(new.count - old.count)))
        }
        return .replace
    }

    /// Whether two blocks show the same text, unit for unit: Swift's own
    /// string equality takes "é" and "e" with an accent to be equal.
    private static func sameShown(_ a: OutputBlock, _ b: OutputBlock) -> Bool {
        a.stderr == b.stderr && a.shown.utf8.count == b.shown.utf8.count && starts(a.shown, with: b.shown)
    }

    /// Whether `s` starts with `prefix`'s UTF-8, compared as memory: each
    /// page compares all the output shown, megabytes of it, and text not
    /// changed is the same storage.
    static func starts(_ s: String, with prefix: String) -> Bool {
        let n = prefix.utf8.count
        guard n > 0 else { return true }
        guard s.utf8.count >= n else { return false }
        let fast = s.utf8.withContiguousStorageIfAvailable { whole in
            prefix.utf8.withContiguousStorageIfAvailable { start in
                whole.baseAddress == start.baseAddress || memcmp(whole.baseAddress!, start.baseAddress!, n) == 0
            }
        }
        if let same = fast ?? nil { return same }
        return s.utf8.starts(with: prefix.utf8)
    }
}

/// The output as attributed text for the text view: each block's text in
/// a fixed-width face, one line between blocks, and each stderr block
/// headed by a "stderr" label line and indented beside a bar, so the two
/// streams differ by more than colour.
@MainActor
public enum OutputText {
    /// Marks the characters of a stderr block, label included; the text
    /// view draws the bar beside their lines.
    public nonisolated static let stderrKey = NSAttributedString.Key("HoardOutputStderr")
    /// Marks a label line: shown, but left out of a copy.
    public nonisolated static let labelKey = NSAttributedString.Key("HoardOutputLabel")

    /// The label heading each stderr block.
    public nonisolated static let stderrLabel = "stderr"
    /// How far stderr's text and label sit in from stdout's.
    public nonisolated static let stderrIndent: CGFloat = 12
    /// The bar beside stderr's lines.
    public nonisolated static let barWidth: CGFloat = 3

    private static let font = NSFont.monospacedSystemFont(ofSize: 11, weight: .regular)

    private static let stderrParagraph: NSParagraphStyle = {
        let p = NSMutableParagraphStyle()
        p.firstLineHeadIndent = stderrIndent
        p.headIndent = stderrIndent
        return p
    }()

    private static let stdoutAttributes: [NSAttributedString.Key: Any] = [
        .font: font,
        .foregroundColor: NSColor.textColor,
    ]

    private static let stderrAttributes: [NSAttributedString.Key: Any] = [
        .font: font,
        .foregroundColor: NSColor.textColor,
        .paragraphStyle: stderrParagraph,
        stderrKey: true,
    ]

    private static let labelAttributes: [NSAttributedString.Key: Any] = [
        .font: NSFont.systemFont(ofSize: 10, weight: .semibold),
        .foregroundColor: NSColor.systemOrange,
        .paragraphStyle: stderrParagraph,
        stderrKey: true,
        labelKey: true,
    ]

    static func attributes(_ block: OutputBlock) -> [NSAttributedString.Key: Any] {
        block.stderr ? stderrAttributes : stdoutAttributes
    }

    /// `blocks` as text; `previous`, the block shown before them, if any,
    /// whose line the first of them starts after.
    public static func attributed<C: Collection<OutputBlock>>(_ blocks: C, after previous: OutputBlock? = nil) -> NSAttributedString {
        let out = NSMutableAttributedString()
        var before = previous
        for b in blocks {
            if let before {
                // The line break between blocks ends the one before's last
                // line, so it takes that block's look.
                out.append(NSAttributedString(string: "\n", attributes: attributes(before)))
            }
            if b.stderr {
                out.append(NSAttributedString(string: stderrLabel + "\n", attributes: labelAttributes))
            }
            out.append(NSAttributedString(string: b.shown, attributes: attributes(b)))
            before = b
        }
        return out
    }

    /// Makes `text`, which shows `old`, show `new` by `change`, which is
    /// the change between them. Returns how many UTF-16 units went in
    /// before what was there, for the reader's place and selection.
    @discardableResult
    public static func apply(_ change: OutputChange, from old: [OutputBlock], to new: [OutputBlock],
                             in text: NSMutableAttributedString) -> Int {
        switch change {
        case .unchanged:
            return 0
        case .replace:
            text.setAttributedString(attributed(new))
            return 0
        case .prepend(let blocks):
            let head = NSMutableAttributedString(attributedString: attributed(blocks))
            if let last = blocks.last, !old.isEmpty {
                head.append(NSAttributedString(string: "\n", attributes: attributes(last)))
            }
            text.insert(head, at: 0)
            return head.length
        case .append(let grown, let blocks):
            if let last = old.last, !grown.isEmpty {
                text.append(NSAttributedString(string: grown, attributes: attributes(last)))
            }
            text.append(attributed(blocks, after: old.last))
            return 0
        }
    }

    /// `text` without its label lines: what a copy from the text view
    /// gives.
    public static func plain(_ text: NSAttributedString) -> String {
        var out = ""
        let whole = text.string as NSString
        text.enumerateAttribute(labelKey, in: NSRange(location: 0, length: text.length)) { label, range, _ in
            if label == nil { out += whole.substring(with: range) }
        }
        return out
    }
}
