// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Draws Hoard's icon: a ram on circuit-board green. `just app-icon` runs it.
//
//   swift draw-icon.swift RAM.svg OUT.icns

import AppKit

struct Failure: Error, CustomStringConvertible {
    let description: String
}

func fail(_ message: String) -> Never {
    FileHandle.standardError.write(Data("draw-icon: \(message)\n".utf8))
    exit(1)
}

guard CommandLine.arguments.count == 3 else { fail("usage: swift draw-icon.swift RAM.svg OUT.icns") }
let out = CommandLine.arguments[2]
guard let ram = NSImage(contentsOfFile: CommandLine.arguments[1]) else { fail("cannot read \(CommandLine.arguments[1])") }

func png(_ pixels: Int) throws -> Data {
    guard let rep = NSBitmapImageRep(
        bitmapDataPlanes: nil, pixelsWide: pixels, pixelsHigh: pixels, bitsPerSample: 8, samplesPerPixel: 4,
        hasAlpha: true, isPlanar: false, colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0)
    else { throw Failure(description: "cannot make a \(pixels) pixel bitmap") }
    NSGraphicsContext.current = NSGraphicsContext(bitmapImageRep: rep)
    NSGraphicsContext.current?.imageInterpolation = .high
    // Apple's grid for Mac icons: an 824 square, its corners 185, in 1024.
    let unit = Double(pixels) / 1024
    let body = NSRect(x: 100 * unit, y: 100 * unit, width: 824 * unit, height: 824 * unit)
    let top = NSColor(srgbRed: 0x12 / 255, green: 0x70 / 255, blue: 0x3C / 255, alpha: 1)
    let bottom = NSColor(srgbRed: 0x06 / 255, green: 0x3A / 255, blue: 0x1F / 255, alpha: 1)
    NSGradient(starting: top, ending: bottom)?
        .draw(in: NSBezierPath(roundedRect: body, xRadius: 185 * unit, yRadius: 185 * unit), angle: -90)
    ram.draw(in: body.insetBy(dx: 90 * unit, dy: 90 * unit))
    guard let data = rep.representation(using: .png, properties: [:]) else { throw Failure(description: "cannot encode a PNG") }
    return data
}

let set = FileManager.default.temporaryDirectory.appendingPathComponent("hoard-\(UUID().uuidString).iconset")
do {
    try FileManager.default.createDirectory(at: set, withIntermediateDirectories: true)
    defer { try? FileManager.default.removeItem(at: set) }
    for points in [16, 32, 128, 256, 512] {
        try png(points).write(to: set.appendingPathComponent("icon_\(points)x\(points).png"))
        try png(points * 2).write(to: set.appendingPathComponent("icon_\(points)x\(points)@2x.png"))
    }
    let iconutil = Process()
    iconutil.executableURL = URL(fileURLWithPath: "/usr/bin/iconutil")
    iconutil.arguments = ["--convert", "icns", "--output", out, set.path]
    try iconutil.run()
    iconutil.waitUntilExit()
    if iconutil.terminationStatus != 0 { throw Failure(description: "iconutil exited \(iconutil.terminationStatus)") }
} catch {
    fail("\(error)")
}
