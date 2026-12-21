// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Takes the docs' pictures of Hoard.app on a real screen, light and dark,
// while it shows HoardFixtures' made-up hoard. Run by
// `just app-screenshots`, which exports the attachments as NAME-light.png
// and NAME-dark.png; the UI tests leave this class out.

import AppKit
import XCTest

@MainActor
final class HoardScreenshots: XCTestCase {
    private let environment = ProcessInfo.processInfo.environment

    override func setUpWithError() throws {
        continueAfterFailure = false
        guard environment["HOARD_SCREENSHOTS"] == "1" else {
            throw XCTSkip("Run just app-screenshots.")
        }
    }

    /// Where run-ui puts the app, as the docs have the reader do: Settings
    /// shows the path.
    private let installed = URL(fileURLWithPath: "/Applications/Hoard.app")

    /// Puts the guest's screen in its largest mode of two pixels to a point,
    /// if it has one with room for Hoard's window.
    private func useRetina() throws {
        let display = CGMainDisplayID()
        let options = [kCGDisplayShowDuplicateLowResolutionModes: true] as CFDictionary
        let modes = CGDisplayCopyAllDisplayModes(display, options) as? [CGDisplayMode] ?? []
        let retina = modes.filter { $0.isUsableForDesktopGUI() && $0.pixelWidth == 2 * $0.width && $0.width >= 1280 }
        guard let best = retina.max(by: { $0.width < $1.width }) else {
            print("no Retina mode; modes: \(modes.map { "\($0.width)x\($0.height) in \($0.pixelWidth)x\($0.pixelHeight)" })")
            return
        }
        XCTAssertEqual(CGDisplaySetDisplayMode(display, best, nil), .success)
    }

    func testLight() throws { try takeAll(dark: false) }
    func testDark() throws { try takeAll(dark: true) }

    private func takeAll(dark: Bool) throws {
        try useRetina()
        XCUIDevice.shared.appearance = dark ? .dark : .light
        let allmyram = try XCTUnwrap(environment["HOARD_E2E_ALLMYRAM"])
        // A laptop of its own for each look, not yet set up: the window
        // opens on the setup screen, as after an install.
        let root = try XCTUnwrap(environment["HOARD_E2E_ROOT"], "run-ui gives the scratch root")
        let dir = root + "/shots-" + (dark ? "dark" : "light") + "-" + UUID().uuidString.prefix(8)
        // The config's directory holds the laptop's keys: allmyram wants it 0700.
        try FileManager.default.createDirectory(atPath: dir, withIntermediateDirectories: false,
                                                attributes: [.posixPermissions: 0o700])
        let laptop = ["HOARD_E2E_ROOT": dir]
        let app = launch(["-allmyramPath", allmyram], laptop)
        let openHoard = openMenu(app)
        XCTAssertTrue(app.descendants(matching: .any).matching(shows("just check")).firstMatch.waitForExistence(timeout: 10),
                      "The menu shows no runs: \(app.debugDescription)")
        let menu = try container(of: openHoard, in: app)
        keep(try screen(menu.frame.union(app.statusItems.firstMatch.frame)), "menu", dark)

        openHoard.click()
        let window = app.windows["Hoard"]
        XCTAssertTrue(window.waitForExistence(timeout: 5), "Hoard window did not open")
        let setUp = window.buttons["Set Up"]
        XCTAssertTrue(setUp.waitForExistence(timeout: 15), "No setup screen: \(window.debugDescription)")
        wait(for: [expectation(for: NSPredicate(format: "isEnabled == true"), evaluatedWith: setUp)], timeout: 15)
        keep(try screen(window.frame), "setup", dark)
        setUp.click()
        let done = window.buttons["Done"]
        XCTAssertTrue(done.waitForExistence(timeout: 120), "Set Up did not finish: \(window.debugDescription)")
        keep(try screen(window.frame), "setup-done", dark)
        done.click()
        let failed = window.staticTexts.matching(shows("go test ./...")).firstMatch
        XCTAssertTrue(failed.waitForExistence(timeout: 10), "No failed run in the table: \(window.debugDescription)")
        failed.click()
        let openRun = window.buttons["Open in Window"].firstMatch
        XCTAssertTrue(openRun.waitForExistence(timeout: 5), "No run detail: \(window.debugDescription)")
        keep(try screen(window.frame), "runs", dark)

        openRun.click()
        let run = app.windows.matching(NSPredicate(format: "title != %@ AND title != ''", "Hoard")).firstMatch
        XCTAssertTrue(run.waitForExistence(timeout: 5), "The run's window did not open: \(app.debugDescription)")
        keep(try screen(run.frame), "run-window", dark)
        app.typeKey("w", modifierFlags: .command)

        window.toolbars.radioButtons["Hoard"].click()
        XCTAssertTrue(window.staticTexts["All well"].waitForExistence(timeout: 5), "Hoard tab did not appear")
        keep(try screen(window.frame), "hoard", dark)
        app.terminate()

        // With no path set, Settings is as after an install: Hoard runs the
        // allmyram inside it, and offers to put it on the PATH.
        let fresh = launch([], laptop)
        let button = openMenu(fresh)
        button.click()
        XCTAssertTrue(fresh.windows["Hoard"].waitForExistence(timeout: 5), "Hoard window did not open")
        fresh.typeKey("w", modifierFlags: .command)
        fresh.typeKey(",", modifierFlags: .command)
        let install = fresh.buttons["Install Command-Line Tool"]
        XCTAssertTrue(install.waitForExistence(timeout: 10), "Settings did not open: \(fresh.debugDescription)")
        // link-cli asks the login shell for its PATH, for up to 5 seconds.
        let ready = expectation(for: NSPredicate(format: "isEnabled == true"), evaluatedWith: install)
        wait(for: [ready], timeout: 15)
        keep(try screen(try container(of: install, in: fresh).frame), "settings", dark)
        fresh.terminate()
    }

    private func launch(_ arguments: [String], _ environment: [String: String]) -> XCUIApplication {
        let app = XCUIApplication(url: installed)
        app.launchArguments = arguments
        app.launchEnvironment = environment
        app.launch()
        return app
    }

    /// Opens the menu bar item's menu and returns its Open hoard button.
    private func openMenu(_ app: XCUIApplication) -> XCUIElement {
        let item = app.statusItems.firstMatch
        XCTAssertTrue(item.waitForExistence(timeout: 10), "Menu bar item did not appear")
        item.click()
        let open = app.buttons.matching(NSPredicate(format: "label BEGINSWITH %@", "Open hoard")).firstMatch
        XCTAssertTrue(open.waitForExistence(timeout: 5), "The menu did not open: \(app.debugDescription)")
        return open
    }

    private func shows(_ text: String) -> NSPredicate {
        NSPredicate(format: "value CONTAINS %@ OR label CONTAINS %@", text, text)
    }

    /// The window, or the menu's panel, that `element` is in.
    private func container(of element: XCUIElement, in app: XCUIApplication) throws -> XCUIElement {
        let frame = element.frame
        let all = app.windows.allElementsBoundByIndex + app.dialogs.allElementsBoundByIndex
        return try XCTUnwrap(all.first { $0.frame.contains(frame) }, "No window around \(element): \(app.debugDescription)")
    }

    /// The part of the screen in `frame`, once it has stopped changing: a
    /// window fades in and its controls settle after it exists.
    private func screen(_ frame: CGRect) throws -> NSImage {
        var last: Data?
        for _ in 0..<20 {
            let shot = try crop(XCUIScreen.main.screenshot().pngRepresentation, to: frame)
            let data = shot.tiffRepresentation
            if data == last { return shot }
            last = data
            Thread.sleep(forTimeInterval: 0.3)
        }
        throw NotStill()
    }

    private func crop(_ png: Data, to frame: CGRect) throws -> NSImage {
        let pixels = try XCTUnwrap(NSBitmapImageRep(data: png)?.cgImage)
        let points = try XCTUnwrap(NSScreen.screens.first).frame
        XCTAssertTrue(points.contains(CGRect(x: frame.minX, y: points.height - frame.maxY, width: frame.width, height: frame.height)),
                      "\(frame) does not fit on the \(points.size) screen")
        let scale = CGFloat(pixels.width) / points.width
        let area = CGRect(x: frame.minX * scale, y: frame.minY * scale, width: frame.width * scale, height: frame.height * scale)
        return NSImage(cgImage: try XCTUnwrap(pixels.cropping(to: area.integral)), size: frame.size)
    }

    private func keep(_ image: NSImage, _ name: String, _ dark: Bool) {
        let attachment = XCTAttachment(image: image, quality: .original)
        attachment.name = "\(name)-\(dark ? "dark" : "light")"
        attachment.lifetime = .keepAlways
        add(attachment)
    }
}

/// A picture that never settled.
private struct NotStill: Error, CustomStringConvertible {
    let description = "the screen was still changing after 6 seconds"
}
