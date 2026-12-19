// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import AppKit

/// The ram in the menu bar: the face of the one in the app's icon, in one
/// colour. Its shapes are Noto Emoji's (app/macos/Icon/ram.svg, Apache-2.0, Google).
@MainActor enum RamMark {
    /// The part of the 128-unit drawing that the face and horns fill.
    static let viewBox = NSRect(x: 0, y: 6, width: 98, height: 82)

    /// The ram alone. The masks cut out the eyes and leave a gap around
    /// each horn: without them it is one blob, and with more it is a
    /// muddle, at the menu bar's size. It is
    /// drawn large once and scaled down, as AppKit draws an SVG's masks too
    /// coarsely at the menu bar's size.
    static let ram: NSImage = {
        let size = NSSize(width: viewBox.width * 10, height: viewBox.height * 10)
        guard let drawing = NSImage(data: Data(svg.utf8)),
              let rep = NSBitmapImageRep(
                  bitmapDataPlanes: nil, pixelsWide: Int(size.width), pixelsHigh: Int(size.height),
                  bitsPerSample: 8, samplesPerPixel: 4, hasAlpha: true, isPlanar: false,
                  colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0)
        else { preconditionFailure("the ram cannot be drawn") }
        NSGraphicsContext.saveGraphicsState()
        defer { NSGraphicsContext.restoreGraphicsState() }
        NSGraphicsContext.current = NSGraphicsContext(bitmapImageRep: rep)
        drawing.draw(in: NSRect(origin: .zero, size: size))
        let image = NSImage(size: size)
        image.addRepresentation(rep)
        return image
    }()

    /// The menu bar item's image: the ram, then the state's symbol if there
    /// is one. One image, as a menu bar item shows only one. A template, so
    /// macOS colours it for a light, dark or selected menu bar.
    static func menuBar(symbol: String?) -> NSImage {
        let height = 18.0, gap = 3.0
        let width = (height * viewBox.width / viewBox.height).rounded(.up)
        let mark = symbol.flatMap {
            NSImage(systemSymbolName: $0, accessibilityDescription: nil)?
                .withSymbolConfiguration(.init(pointSize: 13, weight: .regular))
        }
        let size = NSSize(width: width + (mark.map { gap + $0.size.width.rounded(.up) } ?? 0), height: height)
        let image = NSImage(size: size, flipped: false) { _ in
            NSGraphicsContext.current?.imageInterpolation = .high
            ram.draw(in: NSRect(x: 0, y: 0, width: width, height: height))
            if let mark {
                mark.draw(in: NSRect(x: width + gap, y: (height - mark.size.height) / 2,
                                     width: mark.size.width, height: mark.size.height))
            }
            return true
        }
        image.isTemplate = true
        return image
    }

    private static let svg = """
        <svg xmlns="http://www.w3.org/2000/svg" viewBox="0 6 98 82">
        <defs>
        <clipPath id="cap">
        <path d="M14 8H66V50H22Z"/>
        </clipPath>
        <mask id="far" maskUnits="userSpaceOnUse" x="0" y="0" width="128" height="128">
        <rect width="128" height="128" fill="#fff"/>
        <g clip-path="url(#cap)">
        <path d="M59.49,20.21c0,0-2.4-7.11-12.25-7.46c-11.68-0.42-14.08,8.87-14.08,8.87s-5.77-3.1-11.12,2.53 s-1.13,11.68-1.13,11.68s-3.14,2.26-2.67,6.34c0.42,3.66,2.53,4.79,2.53,4.79s-7.85,4.12-8.87,13.51 c-1.13,10.42,3.52,14.08,3.52,14.08s-4.08,6.62,0.42,15.91c4.3,8.87,10.42,9.29,10.42,9.29s3.24,7.32,9.15,8.73 s10.84-0.28,10.84-0.28s5.35,4.79,11.12,4.08c5.77-0.7,7.6-3.52,7.6-3.52s3.52,3.38,10.56,1.83s8.31-5.49,8.31-5.49 s6.48,3.66,13.09,0.14c6.62-3.52,7.18-9.71,7.18-9.71s7.18-1.13,10.98-8.45c3.8-7.32,0.28-12.11,0.28-12.11s1.83-3.8-0.14-11.54 c-1.97-7.74-7.88-8.59-7.88-8.59s4.36-7.88-1.55-13.8c-5.91-5.91-14.64-4.79-14.64-4.79l-22.52-7.88c0,0,2.88-4.09-1.97-7.32 C62.87,18.52,59.49,20.21,59.49,20.21z" fill="#000" stroke="#000" stroke-width="11"/>
        </g>
        <path d="M21.71,47.33c0,0,2.35,0.28,4.97-1.78c2.63-2.06,4.04-4.79,4.04-4.79s2.4,5.03,7.88,6.01 c6.85,1.22,11.64-5.16,11.64-5.16s-0.75,3.66,3.1,6.66s8.45,1.78,8.45,1.78s-5.63,5.82-7.41,10.7s-2.72,13.14-7.32,17.18 c-6.5,5.7-26.09,4.88-27.5-8.63c-0.6-5.74,2.44-5.82,2.82-13.51C22.64,50.24,21.71,47.33,21.71,47.33z" fill="#000" stroke="#000" stroke-width="11"/>
        </mask>
        <mask id="head" maskUnits="userSpaceOnUse" x="0" y="0" width="128" height="128">
        <rect width="128" height="128" fill="#fff"/>
        <path d="M60.1,38.14c0,6.01,2.91,10.89,3.94,10.51c1.03-0.38,4.84-1.41,6.01-6.29 c0.56-2.32,3.42-4.69,6.56-5.05c3.2-0.37,6.7,1.34,8.36,7.31c1.5,5.4-0.18,10.52-3.1,12.67c-2.92,2.15-6.89,1.68-7.88-1.22 c-1.5-4.41,4.69-5.91,4.79-7.41s-7.6-4.79-12.86,0.38c-5.87,5.76-6.38,14.27-1.78,20.18s11.98,6.86,19.33,3 c7.51-3.94,13.81-11.93,13.33-27.31c-0.56-18.02-14.64-27.38-25.43-24.96c-3.99,0.89-6.69,2.84-8.39,5.71 C61.27,28.52,60.1,33.54,60.1,38.14z" fill="#000" stroke="#000" stroke-width="13"/>
        <path d="M64.04,48.65l-1.22-13.14l21.4-4.22l6.01,12.11L86.38,61.6l-1.22,5.44l-6.1,6.85 c0,0-4.33,2.51-10.04,0.84c-6.1-1.78-8.73-5.54-10.04-11.73C57,53.7,64.04,48.65,64.04,48.65z" fill="#000" stroke="#000" stroke-width="4"/>
        <ellipse fill="#000" cx="47" cy="52" rx="5" ry="5.75"/>
        <ellipse fill="#000" cx="28.5" cy="50" rx="5" ry="5.75"/>
        </mask>
        </defs>
        <g mask="url(#far)">
        <path d="M37.88,16.62c0,0-4.24-2.44-12.46-1.27c-6.29,0.9-13.37,4.36-17.67,12.6 c-4.93,9.43-4.6,18.61-1.06,25.06c4.19,7.63,11.76,12.18,11.76,12.18L37.88,16.62z"/>
        </g>
        <g mask="url(#head)">
        <g clip-path="url(#cap)">
        <path d="M59.49,20.21c0,0-2.4-7.11-12.25-7.46c-11.68-0.42-14.08,8.87-14.08,8.87s-5.77-3.1-11.12,2.53 s-1.13,11.68-1.13,11.68s-3.14,2.26-2.67,6.34c0.42,3.66,2.53,4.79,2.53,4.79s-7.85,4.12-8.87,13.51 c-1.13,10.42,3.52,14.08,3.52,14.08s-4.08,6.62,0.42,15.91c4.3,8.87,10.42,9.29,10.42,9.29s3.24,7.32,9.15,8.73 s10.84-0.28,10.84-0.28s5.35,4.79,11.12,4.08c5.77-0.7,7.6-3.52,7.6-3.52s3.52,3.38,10.56,1.83s8.31-5.49,8.31-5.49 s6.48,3.66,13.09,0.14c6.62-3.52,7.18-9.71,7.18-9.71s7.18-1.13,10.98-8.45c3.8-7.32,0.28-12.11,0.28-12.11s1.83-3.8-0.14-11.54 c-1.97-7.74-7.88-8.59-7.88-8.59s4.36-7.88-1.55-13.8c-5.91-5.91-14.64-4.79-14.64-4.79l-22.52-7.88c0,0,2.88-4.09-1.97-7.32 C62.87,18.52,59.49,20.21,59.49,20.21z"/>
        </g>
        <path d="M21.71,47.33c0,0,2.35,0.28,4.97-1.78c2.63-2.06,4.04-4.79,4.04-4.79s2.4,5.03,7.88,6.01 c6.85,1.22,11.64-5.16,11.64-5.16s-0.75,3.66,3.1,6.66s8.45,1.78,8.45,1.78s-5.63,5.82-7.41,10.7s-2.72,13.14-7.32,17.18 c-6.5,5.7-26.09,4.88-27.5-8.63c-0.6-5.74,2.44-5.82,2.82-13.51C22.64,50.24,21.71,47.33,21.71,47.33z"/>
        </g>
        <path d="M60.1,38.14c0,6.01,2.91,10.89,3.94,10.51c1.03-0.38,4.84-1.41,6.01-6.29 c0.56-2.32,3.42-4.69,6.56-5.05c3.2-0.37,6.7,1.34,8.36,7.31c1.5,5.4-0.18,10.52-3.1,12.67c-2.92,2.15-6.89,1.68-7.88-1.22 c-1.5-4.41,4.69-5.91,4.79-7.41s-7.6-4.79-12.86,0.38c-5.87,5.76-6.38,14.27-1.78,20.18s11.98,6.86,19.33,3 c7.51-3.94,13.81-11.93,13.33-27.31c-0.56-18.02-14.64-27.38-25.43-24.96c-3.99,0.89-6.69,2.84-8.39,5.71 C61.27,28.52,60.1,33.54,60.1,38.14z"/>
        </svg>
        """
}
