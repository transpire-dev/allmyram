// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import AppKit
import HoardFixtures
import HoardKit
import Testing
@testable import HoardUI

/// The output's text view, in a window that is never shown.
@MainActor
@Suite struct OutputTextViewTests {
    let controller = OutputTextController()
    let window: NSWindow

    init() {
        _ = NSApplication.shared
        window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 600, height: 300), styleMask: [.titled],
                          backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        // Nested, as SwiftUI nests it.
        let content = NSView(frame: NSRect(x: 0, y: 0, width: 600, height: 300))
        let holder = NSView(frame: content.bounds)
        holder.autoresizingMask = [.width, .height]
        controller.scrollView.frame = holder.bounds
        controller.scrollView.autoresizingMask = [.width, .height]
        holder.addSubview(controller.scrollView)
        content.addSubview(holder)
        window.contentView = content
    }

    var text: String { controller.textView.string }
    var visible: NSRect { controller.scrollView.documentVisibleRect }

    func lines(_ range: ClosedRange<Int>, _ word: String = "line") -> String {
        range.map { "\(word) \($0)\n" }.joined()
    }

    /// Draws the view, as the window would: the text is laid out as far
    /// as it is drawn.
    func draw() {
        let view = controller.scrollView
        view.layoutSubtreeIfNeeded()
        guard let rep = view.bitmapImageRepForCachingDisplay(in: view.bounds) else { return }
        view.cacheDisplay(in: view.bounds, to: rep)
    }

    func show(_ blocks: [OutputBlock], from source: String) {
        controller.show(blocks, from: source)
        draw()
    }

    /// The line at the top of the view.
    func topLine() -> String {
        guard let top = controller.topOfView() else { return "" }
        let s = text as NSString
        return s.substring(with: s.lineRange(for: NSRange(location: top.character, length: 0)))
    }

    @Test func theTextViewIsReadOnlySelectableAndFinds() {
        let t = controller.textView
        #expect(!t.isEditable)
        #expect(t.isSelectable)
        #expect(t.usesFindBar)
        #expect(t.isIncrementalSearchingEnabled)
        #expect(controller.scrollView.documentView === t)
        #expect(t.textContainer?.widthTracksTextView == true)
        #expect(!t.isHorizontallyResizable)
    }

    @Test func theFirstOutputShowsFromTheTop() {
        show([block(0, lines(1...200))], from: "k-fail")
        #expect(text == OutputText.attributed([block(0, lines(1...200))]).string)
        #expect(visible.minY == 0)
        #expect(!controller.isAtEnd)
    }

    @Test func outputAddedBelowKeepsThePlaceAndSelection() {
        var b = block(0, lines(1...200))
        show([b], from: "k-fail")
        controller.textView.scroll(NSPoint(x: 0, y: 400))
        let top = topLine()
        let selected = NSRange(location: 30, length: 12)
        controller.textView.setSelectedRange(selected)

        b.append(lines(201...400))
        let added = [b, block(1, "warning\n", stderr: true)]
        show(added, from: "k-fail")
        #expect(text == OutputText.attributed(added).string)
        #expect(visible.minY == 400, "\(visible) \(controller.textView.frame)")
        #expect(topLine() == top, "\(topLine()) vs \(top)")
        #expect(controller.textView.selectedRange() == selected)
    }

    @Test func outputAddedBelowIsFollowedFromTheEnd() {
        var b = block(0, lines(1...200))
        show([b], from: "k-fail")
        controller.scrollToEnd()
        #expect(controller.isAtEnd)
        b.append(lines(201...400))
        show([b], from: "k-fail")
        #expect(controller.isAtEnd)
        #expect(topLine() != "line 1\n")
    }

    @Test func shortOutputIsFollowedAsItGrows() {
        var b = block(0, "one\n")
        show([b], from: "k-fail")
        #expect(controller.isAtEnd)
        b.append(lines(1...200))
        show([b], from: "k-fail")
        #expect(controller.isAtEnd)
    }

    @Test func olderOutputAddedAboveKeepsThePlaceAndSelection() {
        let shown = [block(0, lines(1...200)), block(1, "warning\n", stderr: true)]
        show(shown, from: "k-fail")
        controller.textView.scroll(NSPoint(x: 0, y: 400))
        let top = topLine()
        let offset = controller.topOfView()?.offset
        let selected = NSRange(location: 30, length: 12)
        let selectedText = (text as NSString).substring(with: selected)
        controller.textView.setSelectedRange(selected)

        let older = [block(0, lines(1...100, "older"), stderr: true)] + shown
        show(older, from: "k-fail")
        #expect(text == OutputText.attributed(older).string)
        #expect(topLine() == top, "\(topLine()) vs \(top)")
        #expect(controller.topOfView()?.offset == offset)
        #expect((text as NSString).substring(with: controller.textView.selectedRange()) == selectedText)
    }

    @Test func anotherRunsOutputIsShownFromTheTop() {
        show([block(0, lines(1...200))], from: "k-fail")
        controller.textView.scroll(NSPoint(x: 0, y: 400))
        controller.textView.setSelectedRange(NSRange(location: 30, length: 12))
        // The same text at its start: still another run's.
        show([block(0, lines(1...300))], from: "k-pass")
        #expect(visible.minY == 0)
        #expect(controller.textView.selectedRange() == NSRange(location: 0, length: 0))
    }

    @Test func theFindBarOpensAndStaysOpenAsOutputArrives() {
        var b = block(0, lines(1...200))
        show([b], from: "k-fail")
        OutputFinder.perform(.showFindInterface, in: window)
        #expect(controller.scrollView.isFindBarVisible)
        b.append(lines(201...210))
        show([b, block(1, "warning\n", stderr: true)], from: "k-fail")
        #expect(controller.scrollView.isFindBarVisible)
        // Escape in the text closes it.
        window.makeFirstResponder(controller.textView)
        controller.textView.cancelOperation(nil)
        #expect(!controller.scrollView.isFindBarVisible)
    }

    @Test func findReachesTheOutputWithoutTheFocus() {
        show([block(0, lines(1...20))], from: "k-fail")
        window.makeFirstResponder(nil)
        #expect(OutputFinder.outputView(in: window) === controller.textView)
        OutputFinder.perform(.showFindInterface, in: window)
        #expect(window.firstResponder !== window)
        #expect(controller.scrollView.isFindBarVisible)
    }

    @Test func findDoesNothingWithoutOutput() {
        let empty = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 100, height: 100), styleMask: [.titled],
                             backing: .buffered, defer: false)
        empty.isReleasedWhenClosed = false
        #expect(OutputFinder.outputView(in: empty) == nil)
        OutputFinder.perform(.showFindInterface, in: empty)
        OutputFinder.perform(.showFindInterface, in: nil)
    }

    @Test func aCopyByHandLeavesOutTheLabels() {
        show([block(0, "a1\n"), block(1, "e1\n\te2\n", stderr: true), block(2, "b1\n")], from: "k-fail")
        controller.textView.selectAll(nil)
        let board = NSPasteboard(name: NSPasteboard.Name("hoard-test-\(UUID().uuidString)"))
        defer { board.releaseGlobally() }
        #expect(controller.textView.writeSelection(to: board, types: [.string]))
        #expect(board.string(forType: .string) == "a1\ne1\n        e2\nb1")
    }

    /// About 2 MB in one page, about 25,000 lines: shown, drawn, scrolled
    /// to the end and drawn, then a newer page while at the end.
    @Test func twoMegabytesOfOutputOpenWithoutAHang() {
        let page = Fixtures.longOutput(bytes: 2_000_000)
        let m = RunDetailModel(runID: "k-fail", actions: { nil })
        let clock = ContinuousClock()
        let take = clock.measure { m.take(page) }
        let open = clock.measure {
            controller.show(m.blocks, from: "k-fail")
            draw()
        }
        let end = clock.measure {
            controller.scrollToEnd()
            draw()
        }
        let more = Fixtures.outputPage([(false, lines(1...100, "newer"))], from: m.cursor)
        let newer = clock.measure {
            m.take(more)
            controller.show(m.blocks, from: "k-fail")
            draw()
        }
        #expect(text.utf8.count > 2_000_000)
        #expect(controller.isAtEnd)
        let times = "take \(take), open \(open), end \(end), newer page \(newer)"
        #expect(take + open + end + newer < .seconds(3), "\(times)")
    }
}
