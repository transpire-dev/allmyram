// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import Testing

/// app/macos/bundle.sh, which writes Hoard.app and replaces an existing one.
@Suite struct BundleScriptTests {
    /// Runs bundle.sh with `/usr/bin/true` as the binary and `out` as --out;
    /// gives the exit status and stderr.
    static func bundle(out: String) throws -> (status: Int32, stderr: String) {
        let p = Process()
        p.executableURL = GoBuild.packageDir.appendingPathComponent("bundle.sh")
        p.arguments = ["--binary", "/usr/bin/true", "--id", "org.allmyram.hoard.test", "--version", "0.0.0", "--out", out]
        let errors = Pipe()
        p.standardOutput = FileHandle.nullDevice
        p.standardError = errors
        try p.run()
        let said = errors.fileHandleForReading.readDataToEndOfFile()
        p.waitUntilExit()
        return (p.terminationStatus, String(decoding: said, as: UTF8.self))
    }

    static func tempDir() throws -> URL {
        let d = FileManager.default.temporaryDirectory.appendingPathComponent("hoard-bundle-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: d, withIntermediateDirectories: true)
        return d
    }

    /// --out is removed before it is written, so one not ending in .app is
    /// refused, untouched.
    @Test func refusesAnOutThatIsNotAnApp() throws {
        let dir = try Self.tempDir()
        defer { try? FileManager.default.removeItem(at: dir) }
        let kept = dir.appendingPathComponent("keep.txt")
        try Data("mine".utf8).write(to: kept)
        let (status, stderr) = try Self.bundle(out: dir.path)
        #expect(status == 2)
        #expect(stderr.contains("must end in .app"))
        #expect(stderr.contains("usage: app/macos/bundle.sh"))
        #expect(FileManager.default.fileExists(atPath: kept.path))
    }

    /// The check is on --out as given: `Hoard.app/` is refused, though it
    /// names a directory ending in .app.
    @Test func refusesAnOutWithATrailingSlash() throws {
        let dir = try Self.tempDir()
        defer { try? FileManager.default.removeItem(at: dir) }
        let app = dir.appendingPathComponent("Hoard.app")
        try FileManager.default.createDirectory(at: app, withIntermediateDirectories: true)
        let kept = app.appendingPathComponent("keep.txt")
        try Data("mine".utf8).write(to: kept)
        let (status, stderr) = try Self.bundle(out: app.path + "/")
        #expect(status == 2)
        #expect(stderr.contains("must end in .app"))
        #expect(FileManager.default.fileExists(atPath: kept.path))
    }

    @Test func writesAnApp() throws {
        let dir = try Self.tempDir()
        defer { try? FileManager.default.removeItem(at: dir) }
        let app = dir.appendingPathComponent("Hoard.app")
        let (status, stderr) = try Self.bundle(out: app.path)
        #expect(status == 0, "\(stderr)")
        #expect(stderr.isEmpty)
        #expect(FileManager.default.isExecutableFile(atPath: app.appendingPathComponent("Contents/MacOS/Hoard").path))
        #expect(FileManager.default.fileExists(atPath: app.appendingPathComponent("Contents/Info.plist").path))
    }

    /// Finder and notifications show the icon the Info.plist names, and the
    /// drawing's licence travels with it.
    @Test func carriesItsIcon() throws {
        let dir = try Self.tempDir()
        defer { try? FileManager.default.removeItem(at: dir) }
        let app = dir.appendingPathComponent("Hoard.app")
        let (status, stderr) = try Self.bundle(out: app.path)
        #expect(status == 0, "\(stderr)")
        let plist = try PropertyListSerialization.propertyList(
            from: Data(contentsOf: app.appendingPathComponent("Contents/Info.plist")), format: nil) as? [String: Any]
        let name = try #require(plist?["CFBundleIconFile"] as? String)
        let resources = app.appendingPathComponent("Contents/Resources")
        let icon = try Data(contentsOf: resources.appendingPathComponent("\(name).icns"))
        #expect(icon.prefix(4) == Data("icns".utf8))
        let notice = try String(contentsOf: resources.appendingPathComponent("ram-LICENSE.txt"), encoding: .utf8)
        #expect(notice.contains("Google"))
        let licence = try String(contentsOf: resources.appendingPathComponent("LICENSE.txt"), encoding: .utf8)
        #expect(licence.contains("TERMS AND CONDITIONS FOR USE, REPRODUCTION, AND DISTRIBUTION"))
    }
}
