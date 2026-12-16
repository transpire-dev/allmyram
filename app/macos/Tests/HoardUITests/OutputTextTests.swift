// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import AppKit
import HoardFixtures
import HoardKit
import Testing
@testable import HoardUI

func block(_ id: Int, _ text: String, stderr: Bool = false) -> OutputBlock {
    OutputBlock(id: id, stderr: stderr, text: text)
}

/// What changed between the output shown and the output loaded.
@Suite struct OutputChangeTests {
    @Test func theSameBlocksAreUnchanged() {
        let blocks = [block(0, "a\n"), block(1, "e\n", stderr: true)]
        #expect(OutputChange.between(blocks, blocks) == .unchanged)
        #expect(OutputChange.between([], []) == .unchanged)
    }

    @Test func aNewlineHeldBackIsUnchanged() {
        var grown = block(0, "a")
        grown.append("\n")
        // "a\n" shows as "a": the newline waits for more text.
        #expect(OutputChange.between([block(0, "a")], [grown]) == .unchanged)
    }

    @Test func theFirstBlocksReplaceNothing() {
        #expect(OutputChange.between([], [block(0, "a\n")]) == .replace)
    }

    @Test func textAtTheEndOfTheLastBlockIsAppended() {
        var grown = block(1, "e1\n", stderr: true)
        grown.append("e2\n")
        let change = OutputChange.between([block(0, "a\n"), block(1, "e1\n", stderr: true)], [block(0, "a\n"), grown])
        // The newline held back from "e1\n" comes out with the new line.
        #expect(change == .append(growingLast: "\ne2", blocks: []))
    }

    @Test func newBlocksAreAppended() {
        let old = [block(0, "a\n")]
        let new = old + [block(1, "e\n", stderr: true), block(2, "b\n")]
        #expect(OutputChange.between(old, new) == .append(growingLast: "", blocks: Array(new[1...])))
    }

    @Test func aGrownLastBlockAndNewBlocksAreOneAppend() {
        var grown = block(0, "a")
        grown.append("b\n")
        let added = block(1, "e\n", stderr: true)
        #expect(OutputChange.between([block(0, "a")], [grown, added]) == .append(growingLast: "b", blocks: [added]))
    }

    @Test func textGrownAcrossAScalarIsWhole() {
        var grown = block(0, "caf")
        grown.append("é ☕︎\n")
        #expect(OutputChange.between([block(0, "caf")], [grown]) == .append(growingLast: "é ☕︎", blocks: []))
    }

    @Test func olderBlocksArePrependedWhateverTheirIDs() {
        let old = [block(0, "c\n"), block(1, "e\n", stderr: true)]
        let new = [block(0, "a\n"), block(1, "b\n", stderr: true), block(2, "c\n"), block(3, "e\n", stderr: true)]
        #expect(OutputChange.between(old, new) == .prepend(Array(new[..<2])))
    }

    @Test func newerOutputThatRepeatsTheOldIsAnAppend() {
        // The new text ends as the old one does, but it is newer output:
        // what is shown stays where it is.
        let old = [block(0, "step\n")]
        let new = [block(0, "step\n"), block(1, "warn\n", stderr: true), block(2, "step\n")]
        #expect(OutputChange.between(old, new) == .append(growingLast: "", blocks: Array(new[1...])))
    }

    @Test func textTheSameOnlyWhenNormalisedIsAReplace() {
        // "é" as one scalar, and as "e" with a combining accent: equal as
        // Swift strings, but not the same text to show or copy.
        #expect(OutputChange.between([block(0, "caf\u{E9}\n")], [block(0, "cafe\u{301}\n")]) == .replace)
        #expect(OutputChange.between([block(0, "a\n"), block(1, "caf\u{E9}\n", stderr: true)],
                                     [block(0, "a\n"), block(1, "cafe\u{301}\n", stderr: true)]) == .replace)
    }

    @Test func textStartsWithItsUnitsWhereverItIsKept() {
        let long = String(repeating: "line of output\n", count: 1000)
        #expect(OutputChange.starts(long, with: long))
        #expect(OutputChange.starts(long + "more", with: long))
        #expect(!OutputChange.starts(long, with: long + "more"))
        #expect(!OutputChange.starts("x" + long, with: long))
        #expect(OutputChange.starts("abc", with: ""))
        #expect(OutputChange.starts("abc", with: "ab"))
        #expect(!OutputChange.starts("cafe\u{301}", with: "caf\u{E9}"))
        // Text bridged from Foundation, which may not be kept as UTF-8.
        let bridged = NSString(string: "caf\u{E9} " + long) as String
        #expect(OutputChange.starts(bridged, with: "caf\u{E9} "))
        #expect(!OutputChange.starts(bridged, with: "cafe\u{301} "))
    }

    @Test func anOlderPageThatJoinsTheFirstBlockIsAReplace() {
        // Older stdout runs into the first block shown: the block changed
        // at its start, which is not an insertion of blocks.
        #expect(OutputChange.between([block(0, "c\n")], [block(0, "b\nc\n")]) == .replace)
    }

    @Test func aChangeInsideIsAReplace() {
        let old = [block(0, "a\n"), block(1, "e\n", stderr: true), block(2, "b\n")]
        let new = [block(0, "a\n"), block(1, "E\n", stderr: true), block(2, "b\nc\n")]
        #expect(OutputChange.between(old, new) == .replace)
    }

    @Test func aLastBlockThatIsNotAGrowthIsAReplace() {
        #expect(OutputChange.between([block(0, "abc\n")], [block(0, "abd\n")]) == .replace)
        #expect(OutputChange.between([block(0, "abc\n")], [block(0, "ab")]) == .replace)
        #expect(OutputChange.between([block(0, "a\n")], [block(0, "a\nb\n", stderr: true)]) == .replace)
    }

    @Test func fewerBlocksAreAReplace() {
        #expect(OutputChange.between([block(0, "a\n"), block(1, "e\n", stderr: true)], [block(0, "a\n")]) == .replace)
        #expect(OutputChange.between([block(0, "a\n")], []) == .replace)
    }
}

/// The output as the text view shows it.
@MainActor
@Suite struct OutputTextTests {
    let mixed = [block(0, "a1\na2\n"), block(1, "e1\n\te2\n", stderr: true), block(2, "b1\n")]

    @Test func blocksAreLinesWithALabelBeforeEachStderrBlock() {
        let text = OutputText.attributed(mixed)
        #expect(text.string == "a1\na2\nstderr\ne1\n        e2\nb1")
    }

    @Test func stderrIsMarkedIndentedAndLabelled() {
        let text = OutputText.attributed(mixed)
        let s = text.string as NSString
        func attrs(at needle: String) -> [NSAttributedString.Key: Any] {
            text.attributes(at: s.range(of: needle).location, effectiveRange: nil)
        }
        let label = attrs(at: "stderr")
        #expect(label[OutputText.labelKey] as? Bool == true)
        #expect(label[OutputText.stderrKey] as? Bool == true)
        #expect((label[.paragraphStyle] as? NSParagraphStyle)?.headIndent == OutputText.stderrIndent)

        let err = attrs(at: "e1")
        #expect(err[OutputText.labelKey] == nil)
        #expect(err[OutputText.stderrKey] as? Bool == true)
        #expect((err[.paragraphStyle] as? NSParagraphStyle)?.firstLineHeadIndent == OutputText.stderrIndent)
        #expect((err[.font] as? NSFont)?.isFixedPitch == true)
        #expect((err[.font] as? NSFont)?.pointSize == 11)

        let out = attrs(at: "b1")
        #expect(out[OutputText.stderrKey] == nil)
        #expect(out[OutputText.labelKey] == nil)
        #expect(out[.paragraphStyle] == nil)
        #expect((out[.font] as? NSFont)?.isFixedPitch == true)
    }

    @Test func theLineBreakBetweenBlocksTakesTheLookOfTheBlockItEnds() {
        let text = OutputText.attributed(mixed)
        let s = text.string as NSString
        let afterErr = s.range(of: "e2").location + 2
        #expect(text.attributes(at: afterErr, effectiveRange: nil)[OutputText.stderrKey] as? Bool == true)
        let afterOut = s.range(of: "a2").location + 2
        #expect(text.attributes(at: afterOut, effectiveRange: nil)[OutputText.stderrKey] == nil)
    }

    @Test func aCopyLeavesOutTheLabels() {
        #expect(OutputText.plain(OutputText.attributed(mixed)) == "a1\na2\ne1\n        e2\nb1")
        let text = OutputText.attributed(mixed)
        let s = text.string as NSString
        // A selection from inside the label to inside stderr's text.
        let from = s.range(of: "derr").location
        let part = text.attributedSubstring(from: NSRange(location: from, length: s.range(of: "e1").location + 1 - from))
        #expect(OutputText.plain(part) == "e")
    }

    /// Applies each page in turn, as the text view does, and checks the
    /// text against one built afresh.
    func expectIncrementalMatchesFresh(_ pages: [OutputAnswer], sourceLocation: SourceLocation = #_sourceLocation) {
        let m = RunDetailModel(runID: "k-fail", actions: { nil })
        let text = NSMutableAttributedString()
        var shown: [OutputBlock] = []
        for p in pages {
            m.take(p)
            let change = OutputChange.between(shown, m.blocks)
            OutputText.apply(change, from: shown, to: m.blocks, in: text)
            shown = m.blocks
            #expect(text.isEqual(to: OutputText.attributed(m.blocks)), "after \(change)", sourceLocation: sourceLocation)
        }
    }

    @Test func pagesAppliedInTurnGiveTheTextBuiltAfresh() {
        expectIncrementalMatchesFresh([Fixtures.decode(OutputAnswer.self, Fixtures.outputFirstPage),
                                       Fixtures.decode(OutputAnswer.self, Fixtures.outputSecondPage)])
    }

    @Test func linesSplitAcrossPagesAndStreamsGiveTheTextBuiltAfresh() {
        var cursor = OutputCursor()
        var pages: [OutputAnswer] = []
        for frames in [[(false, "one"), (false, " line\ntwo\n")],
                       [(true, "warn\n")],
                       [(true, "more warn\n"), (false, "three\n")],
                       [(false, "\n\n")],
                       [(false, "\tfour\n"), (true, "x")],
                       [(true, "y\n"), (false, "five")]] as [[(Bool, String)]] {
            let p = Fixtures.outputPage(frames.map { (stderr: $0.0, text: $0.1) }, from: cursor)
            cursor = p.next(after: cursor)
            pages.append(p)
        }
        expectIncrementalMatchesFresh(pages)
    }

    @Test func anOlderPagePrependedGivesTheTextBuiltAfresh() {
        let old = [block(0, "c\n"), block(1, "e\n", stderr: true)]
        let new = [block(0, "a\n"), block(1, "b\n", stderr: true), block(2, "c\n"), block(3, "e\n", stderr: true)]
        let text = NSMutableAttributedString(attributedString: OutputText.attributed(old))
        let before = text.length
        let inserted = OutputText.apply(OutputChange.between(old, new), from: old, to: new, in: text)
        #expect(text.isEqual(to: OutputText.attributed(new)))
        #expect(inserted == text.length - before)
    }

    @Test func aReplaceGivesTheTextBuiltAfresh() {
        let old = [block(0, "c\n")]
        let new = [block(0, "x\n", stderr: true)]
        let text = NSMutableAttributedString(attributedString: OutputText.attributed(old))
        #expect(OutputText.apply(.replace, from: old, to: new, in: text) == 0)
        #expect(text.isEqual(to: OutputText.attributed(new)))
    }
}
