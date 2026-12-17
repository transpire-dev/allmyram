// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import AppKit
import SwiftUI

/// A run's output in an AppKit text view: read-only, selectable, wrapped
/// to the width, with AppKit's find bar. SwiftUI's Text cannot find, and
/// one block of a thousand lines is slow as a Text.
struct OutputTextView: NSViewRepresentable {
    let blocks: [OutputBlock]
    /// Whose output it is: output of another run is shown afresh, from
    /// its top.
    let source: String

    func makeCoordinator() -> OutputTextController { OutputTextController() }

    func makeNSView(context: Context) -> NSView {
        // Wrap the scroll view in a plain NSView so SwiftUI's .inspector
        // does not pick up NSScrollView/NSTextView document height via
        // AppKit layout or scroll-edge tracking.
        let container = NSView()
        let scroll = context.coordinator.scrollView
        scroll.frame = container.bounds
        scroll.autoresizingMask = [.width, .height]
        container.addSubview(scroll)
        return container
    }

    func updateNSView(_ view: NSView, context: Context) {
        context.coordinator.show(blocks, from: source)
    }

    func sizeThatFits(_ proposal: ProposedViewSize, nsView: NSView, context: Context) -> CGSize? {
        let w = proposal.width.flatMap { $0.isFinite ? $0 : nil } ?? 200
        let h = proposal.height.flatMap { $0.isFinite ? $0 : nil } ?? 120
        return CGSize(width: w, height: h)
    }
}

/// The text view, its scroll view, and the output they show; edits the
/// text with each change rather than setting it again, keeping the
/// reader's place and selection, and follows the end only for a reader
/// already there.
@MainActor
final class OutputTextController {
    let scrollView: NSScrollView
    let textView: OutputDocumentView
    private(set) var blocks: [OutputBlock] = []
    private var source: String?

    init() {
        let storage = NSTextStorage()
        let layout = OutputLayoutManager()
        // Lays out only what is drawn, or scrolled or searched to, so a
        // long output opens at once. TextKit 1 for this and the bar.
        layout.allowsNonContiguousLayout = true
        storage.addLayoutManager(layout)
        let container = NSTextContainer(size: NSSize(width: 0, height: CGFloat.greatestFiniteMagnitude))
        container.widthTracksTextView = true
        layout.addTextContainer(container)

        let text = OutputDocumentView(frame: .zero, textContainer: container)
        text.isEditable = false
        text.isSelectable = true
        text.allowsUndo = false
        text.drawsBackground = false
        text.textContainerInset = NSSize(width: 4, height: 8)
        text.isVerticallyResizable = true
        text.isHorizontallyResizable = false
        text.autoresizingMask = [.width]
        text.minSize = .zero
        text.maxSize = NSSize(width: CGFloat.greatestFiniteMagnitude, height: CGFloat.greatestFiniteMagnitude)
        text.usesFindBar = true
        text.isIncrementalSearchingEnabled = true
        text.setAccessibilityLabel("Output")

        let scroll = NSScrollView()
        scroll.hasVerticalScroller = true
        scroll.autohidesScrollers = true
        scroll.drawsBackground = false
        scroll.documentView = text
        scrollView = scroll
        textView = text
    }

    /// Whether the reader is at the end of the output: its last line in
    /// view, or no output. Asked of the layout, not the view's height:
    /// a long output is laid out a part at a time, and the view is only
    /// as tall as the part laid out so far.
    var isAtEnd: Bool {
        guard let layout = textView.layoutManager, let container = textView.textContainer,
              let length = textView.textStorage?.length, length > 0 else { return true }
        let origin = textView.textContainerOrigin
        let inView = scrollView.documentVisibleRect.offsetBy(dx: -origin.x, dy: -origin.y)
        let glyphs = layout.glyphRange(forBoundingRectWithoutAdditionalLayout: inView, in: container)
        return NSMaxRange(layout.characterRange(forGlyphRange: glyphs, actualGlyphRange: nil)) >= length
    }

    /// Shows `new`, from `source`, editing the text by what changed.
    func show(_ new: [OutputBlock], from source: String) {
        let change = source == self.source ? OutputChange.between(blocks, new) : .replace
        self.source = source
        defer { blocks = new }
        guard let storage = textView.textStorage, change != .unchanged else { return }

        let followEnd = isAtEnd
        var place: (character: Int, offset: CGFloat)?
        if case .prepend = change { place = topOfView() }
        let selection = textView.selectedRanges.map(\.rangeValue)

        storage.beginEditing()
        let inserted = OutputText.apply(change, from: blocks, to: new, in: storage)
        storage.endEditing()

        switch change {
        case .unchanged:
            break
        case .replace:
            textView.setSelectedRange(NSRange(location: 0, length: 0))
            textView.scroll(.zero)
        case .prepend:
            textView.selectedRanges = selection.map { NSValue(range: NSRange(location: $0.location + inserted, length: $0.length)) }
            if let place { scrollTo(character: place.character + inserted, offset: place.offset) }
        case .append:
            textView.selectedRanges = selection.map { NSValue(range: $0) }
            if followEnd { scrollToEnd() }
        }
    }

    func scrollToEnd() {
        textView.scrollRangeToVisible(NSRange(location: textView.textStorage?.length ?? 0, length: 0))
    }

    /// The character at the top of the view, and how far the view's top
    /// is below its line's top.
    func topOfView() -> (character: Int, offset: CGFloat)? {
        guard let layout = textView.layoutManager, let container = textView.textContainer,
              let storage = textView.textStorage, storage.length > 0 else { return nil }
        let top = scrollView.documentVisibleRect.minY
        let origin = textView.textContainerOrigin
        let glyph = layout.glyphIndex(for: NSPoint(x: 0, y: top - origin.y), in: container)
        let line = layout.lineFragmentRect(forGlyphAt: glyph, effectiveRange: nil)
        return (layout.characterIndexForGlyph(at: glyph), top - (line.minY + origin.y))
    }

    /// Scrolls so the line of `character` is `offset` above the view's top.
    func scrollTo(character: Int, offset: CGFloat) {
        guard let layout = textView.layoutManager else { return }
        let glyph = layout.glyphIndexForCharacter(at: character)
        let line = layout.lineFragmentRect(forGlyphAt: glyph, effectiveRange: nil)
        textView.scroll(NSPoint(x: 0, y: line.minY + textView.textContainerOrigin.y + offset))
    }
}

/// The output's text view: copies leave out the stderr labels, and
/// Escape closes the find bar.
final class OutputDocumentView: NSTextView {
    override var writablePasteboardTypes: [NSPasteboard.PasteboardType] { [.string] }

    override func writeSelection(to pboard: NSPasteboard, type: NSPasteboard.PasteboardType) -> Bool {
        guard type == .string, let storage = textStorage else { return false }
        let text = selectedRanges.map { OutputText.plain(storage.attributedSubstring(from: $0.rangeValue)) }
        return pboard.setString(text.joined(separator: "\n"), forType: .string)
    }

    override func cancelOperation(_ sender: Any?) {
        if enclosingScrollView?.isFindBarVisible == true {
            OutputFinder.perform(.hideFindInterface, on: self)
        } else {
            super.cancelOperation(sender)
        }
    }
}

/// Draws the bar beside each line of a stderr block.
final class OutputLayoutManager: NSLayoutManager {
    override func drawBackground(forGlyphRange glyphsToShow: NSRange, at origin: NSPoint) {
        super.drawBackground(forGlyphRange: glyphsToShow, at: origin)
        guard let storage = textStorage else { return }
        let characters = characterRange(forGlyphRange: glyphsToShow, actualGlyphRange: nil)
        NSColor.systemOrange.setFill()
        storage.enumerateAttribute(OutputText.stderrKey, in: characters) { value, range, _ in
            guard value != nil else { return }
            let glyphs = glyphRange(forCharacterRange: range, actualCharacterRange: nil)
            enumerateLineFragments(forGlyphRange: glyphs) { rect, _, container, _, _ in
                NSRect(x: origin.x + rect.minX + container.lineFragmentPadding, y: origin.y + rect.minY,
                       width: OutputText.barWidth, height: rect.height).fill()
            }
        }
    }
}

/// Find in the output: the Find menu's commands and the Find button act
/// on the output's text view in the key window, whether or not it has
/// the keyboard focus.
@MainActor
public enum OutputFinder {
    /// Performs `action` on the output in `window`; does nothing when the
    /// window shows no output.
    public static func perform(_ action: NSTextFinder.Action, in window: NSWindow?) {
        guard let window, let view = outputView(in: window) else { return }
        // Leave the focus in the find bar, which is inside the scroll view.
        let focus = window.firstResponder as? NSView
        if let scroll = view.enclosingScrollView, focus?.isDescendant(of: scroll) != true {
            window.makeFirstResponder(view)
        }
        perform(action, on: view)
    }

    static func perform(_ action: NSTextFinder.Action, on view: NSTextView) {
        // performTextFinderAction reads the action from its sender's tag.
        let sender = NSMenuItem()
        sender.tag = action.rawValue
        view.performTextFinderAction(sender)
    }

    /// The output's text view in `window`: the one with the focus, or
    /// else the first found.
    static func outputView(in window: NSWindow) -> OutputDocumentView? {
        if let focused = window.firstResponder as? OutputDocumentView { return focused }
        guard let content = window.contentView else { return nil }
        var views: [NSView] = [content]
        while !views.isEmpty {
            let v = views.removeFirst()
            if let found = v as? OutputDocumentView { return found }
            views += v.subviews
        }
        return nil
    }
}

/// Edit › Find, which a SwiftUI app's menu lacks: Find…, Find Next and
/// Find Previous, for the output in the key window.
public struct OutputFindCommands: Commands {
    public init() {}

    public var body: some Commands {
        CommandGroup(after: .textEditing) {
            Menu("Find") {
                Button("Find…") { OutputFinder.perform(.showFindInterface, in: NSApp.keyWindow) }
                    .keyboardShortcut("f")
                Button("Find Next") { OutputFinder.perform(.nextMatch, in: NSApp.keyWindow) }
                    .keyboardShortcut("g")
                Button("Find Previous") { OutputFinder.perform(.previousMatch, in: NSApp.keyWindow) }
                    .keyboardShortcut("g", modifiers: [.command, .shift])
            }
        }
    }
}
