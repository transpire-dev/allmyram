// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import AppKit
import Testing
@testable import HoardUI

/// The menu bar's ram: a silhouette macOS colours for the menu bar.
@MainActor @Suite struct RamMarkTests {
    /// How opaque the ram is at a point of its 128-unit drawing.
    func opacity(_ x: Double, _ y: Double) throws -> Double {
        let side = 512
        let rep = try #require(NSBitmapImageRep(
            bitmapDataPlanes: nil, pixelsWide: side, pixelsHigh: side, bitsPerSample: 8, samplesPerPixel: 4,
            hasAlpha: true, isPlanar: false, colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0))
        NSGraphicsContext.saveGraphicsState()
        defer { NSGraphicsContext.restoreGraphicsState() }
        NSGraphicsContext.current = NSGraphicsContext(bitmapImageRep: rep)
        RamMark.ram.draw(in: NSRect(x: 0, y: 0, width: side, height: side))
        let box = RamMark.viewBox
        let px = Int((x - box.minX) / box.width * Double(side))
        let py = Int((y - box.minY) / box.height * Double(side))
        return Double(try #require(rep.colorAt(x: px, y: py)).alphaComponent)
    }

    @Test func outlinesTheHornsAndEyes() throws {
        #expect(try opacity(37, 75) > 0.9, "the face is filled")
        #expect(try opacity(45, 15) > 0.9, "the fringe is filled")
        #expect(try opacity(85, 25) > 0.9, "the near horn is filled")
        #expect(try opacity(57.5, 35) < 0.1, "a gap parts the near horn from the fringe")
        #expect(try opacity(6, 35) > 0.9, "the far horn is filled")
        #expect(try opacity(18.5, 57) < 0.1, "a gap parts the far horn from the face")
        #expect(try opacity(47.4, 51.5) < 0.1, "the near eye is cut out")
        #expect(try opacity(28.3, 50) < 0.1, "the far eye is cut out")
        #expect(try opacity(90, 84) < 0.1, "nothing is drawn around the ram")
    }

    @Test func macOSColoursIt() {
        #expect(RamMark.menuBar(symbol: nil).isTemplate)
        #expect(RamMark.menuBar(symbol: Symbols.attention).isTemplate)
    }

    /// A menu bar item shows one image, so the state's symbol is in it.
    @Test func theSymbolFollowsTheRam() {
        let alone = RamMark.menuBar(symbol: nil).size
        let both = RamMark.menuBar(symbol: Symbols.attention).size
        #expect(both.width > alone.width + 8)
        #expect(both.height == alone.height)
        #expect(alone.height <= 18)
    }
}
