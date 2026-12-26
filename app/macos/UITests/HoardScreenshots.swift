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

    /// Default set matches the 6 views shown in `docs/images/hoard/`.
    /// `run-window` remains available when requested explicitly via
    /// `HOARD_SCREENSHOT_SHOTS`.
    private static let defaultShots: Set<String> = [
        "menu", "setup", "setup-done", "runs", "hoard", "settings",
    ]

    private var requestedShots: Set<String> {
        let raw = environment["HOARD_SCREENSHOT_SHOTS"] ?? ""
        let parsed = Set(raw.split(separator: ",").map { $0.trimmingCharacters(in: .whitespaces) }.filter { !$0.isEmpty })
        return parsed.isEmpty ? Self.defaultShots : parsed
    }

    func testLight() throws { try takeAll(dark: false) }
    func testDark() throws { try takeAll(dark: true) }

    private func takeAll(dark: Bool) throws {
        try useRetina()
        XCUIDevice.shared.appearance = dark ? .dark : .light
        let shots = requestedShots
        let allmyram = try XCTUnwrap(environment["HOARD_E2E_ALLMYRAM"])
        let root = try XCTUnwrap(environment["HOARD_E2E_ROOT"], "run-ui gives the scratch root")

        // When setup or setup-done is requested, use a fresh uninitialized
        // scratch dir per appearance so the setup flow runs from scratch.
        // Otherwise reuse the shared shots-seeded dir across shots and
        // appearances so Set Up runs at most once per invocation.
        let needsFreshSetup = shots.contains("setup") || shots.contains("setup-done")
        let laptopDir = root + "/" + (needsFreshSetup ? "shots-\(dark ? "dark" : "light")" : "shots-seeded")
        let laptop = ["HOARD_E2E_ROOT": laptopDir]
        let alreadySeeded = !needsFreshSetup && FileManager.default.fileExists(atPath: laptopDir + "/client.json")

        let wantsWindow = !shots.isDisjoint(with: ["setup", "setup-done", "runs", "run-window", "hoard"])
        let needsSeedRun = !needsFreshSetup && !alreadySeeded && !shots.isDisjoint(with: ["runs", "run-window", "hoard", "settings"])
        let wantsMenu = shots.contains("menu")

        if wantsMenu || wantsWindow || needsSeedRun {
            var launchEnv = laptop
            // Only direct-open the window when we don't need to capture the
            // menu bar popover first.
            let directOpen = !wantsMenu && (wantsWindow || needsSeedRun)
            if directOpen {
                launchEnv["HOARD_E2E_OPEN_WINDOW"] = "1"
            }
            let app = launch(["-allmyramPath", allmyram], launchEnv)
            defer { app.terminate() }

            var openHoardButton: XCUIElement?
            if wantsMenu {
                let openHoard = openMenu(app)
                XCTAssertTrue(app.descendants(matching: .any).matching(shows("just check")).firstMatch.waitForExistence(timeout: 10),
                              "The menu shows no runs: \(app.debugDescription)")
                let menu = try container(of: openHoard, in: app)
                keep(try screen(menu.frame.union(app.statusItems.firstMatch.frame)), "menu", dark)
                openHoardButton = openHoard
            }

            if wantsWindow || needsSeedRun {
                if let openHoard = openHoardButton {
                    openHoard.click()
                }
                let window = app.windows["Hoard"]
                XCTAssertTrue(window.waitForExistence(timeout: 10), "Hoard window did not open")

                if needsFreshSetup || needsSeedRun {
                    let setUp = window.buttons["Set Up"]
                    XCTAssertTrue(setUp.waitForExistence(timeout: 15), "No setup screen: \(window.debugDescription)")
                    wait(for: [expectation(for: NSPredicate(format: "isEnabled == true"), evaluatedWith: setUp)], timeout: 15)
                    if shots.contains("setup") {
                        keep(try screen(window.frame), "setup", dark)
                    }
                    setUp.click()
                    let done = window.buttons["Done"]
                    XCTAssertTrue(done.waitForExistence(timeout: 120), "Set Up did not finish: \(window.debugDescription)")
                    if shots.contains("setup-done") {
                        keep(try screen(window.frame), "setup-done", dark)
                    }
                    done.click()
                }

                if shots.contains("runs") || shots.contains("run-window") {
                    let failed = window.staticTexts.matching(shows("go test ./...")).firstMatch
                    XCTAssertTrue(failed.waitForExistence(timeout: 10), "No failed run in the table: \(window.debugDescription)")
                    failed.click()
                    let openRun = window.buttons["Open in Window"].firstMatch
                    XCTAssertTrue(openRun.waitForExistence(timeout: 5), "No run detail: \(window.debugDescription)")
                    if shots.contains("runs") {
                        keep(try screen(window.frame), "runs", dark)
                    }
                    if shots.contains("run-window") {
                        openRun.click()
                        let run = app.windows.matching(NSPredicate(format: "title != %@ AND title != ''", "Hoard")).firstMatch
                        XCTAssertTrue(run.waitForExistence(timeout: 5), "The run's window did not open: \(app.debugDescription)")
                        keep(try screen(run.frame), "run-window", dark)
                        app.typeKey("w", modifierFlags: .command)
                    }
                }

                if shots.contains("hoard") {
                    window.toolbars.radioButtons["Hoard"].click()
                    XCTAssertTrue(window.staticTexts["All well"].waitForExistence(timeout: 5), "Hoard tab did not appear")
                    keep(try screen(window.frame), "hoard", dark)
                }
            }
        }

        if shots.contains("settings") {
            // With no path set, Settings is as after an install: Hoard runs the
            // allmyram inside it, and offers to put it on the PATH.
            var settingsEnv = laptop
            settingsEnv["HOARD_E2E_OPEN_WINDOW"] = "1"
            let fresh = launch([], settingsEnv)
            defer { fresh.terminate() }
            XCTAssertTrue(fresh.windows["Hoard"].waitForExistence(timeout: 10), "Hoard window did not open")
            fresh.typeKey("w", modifierFlags: .command)
            fresh.typeKey(",", modifierFlags: .command)
            let install = fresh.buttons["Install Command-Line Tool"]
            XCTAssertTrue(install.waitForExistence(timeout: 10), "Settings did not open: \(fresh.debugDescription)")
            // Wait for both link-cli (up to 5s) and ownerKey.refresh() so
            // Settings never captures an unsettled owner-key section.
            let ready = expectation(for: NSPredicate(format: "isEnabled == true"), evaluatedWith: install)
            wait(for: [ready], timeout: 15)
            XCTAssertTrue(fresh.descendants(matching: .any).matching(shows("The owner key is in Hoard")).firstMatch.waitForExistence(timeout: 15),
                          "Owner key section did not settle as in-Hoard: \(fresh.debugDescription)")
            keep(try screen(try container(of: install, in: fresh).frame), "settings", dark)
        }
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
        for _ in 0..<40 {
            let cropped = try crop(XCUIScreen.main.screenshot().pngRepresentation, to: frame)
            let pixels = try rgbaBytes(cropped)
            if pixels == last {
                return NSImage(cgImage: cropped, size: frame.size)
            }
            last = pixels
            Thread.sleep(forTimeInterval: 0.15)
        }
        throw NotStill()
    }

    private func crop(_ png: Data, to frame: CGRect) throws -> CGImage {
        let pixels = try XCTUnwrap(NSBitmapImageRep(data: png)?.cgImage)
        let points = try XCTUnwrap(NSScreen.screens.first).frame
        XCTAssertTrue(points.contains(CGRect(x: frame.minX, y: points.height - frame.maxY, width: frame.width, height: frame.height)),
                      "\(frame) does not fit on the \(points.size) screen")
        let scale = CGFloat(pixels.width) / points.width
        let area = CGRect(x: frame.minX * scale, y: frame.minY * scale, width: frame.width * scale, height: frame.height * scale)
        return try XCTUnwrap(pixels.cropping(to: area.integral))
    }

    /// Draws `image` into a tightly sized RGBA buffer so settle comparison
    /// checks only the cropped window pixels (CGImage.cropping shares the
    /// parent full-screen dataProvider, which includes unrelated screen areas
    /// such as the menu bar clock).
    private func rgbaBytes(_ image: CGImage) throws -> Data {
        let width = image.width
        let height = image.height
        let bytesPerRow = width * 4
        var data = Data(count: height * bytesPerRow)
        let ok = data.withUnsafeMutableBytes { buf -> Bool in
            guard let base = buf.baseAddress,
                  let ctx = CGContext(data: base, width: width, height: height,
                                      bitsPerComponent: 8, bytesPerRow: bytesPerRow,
                                      space: CGColorSpaceCreateDeviceRGB(),
                                      bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue) else {
                return false
            }
            ctx.draw(image, in: CGRect(x: 0, y: 0, width: width, height: height))
            return true
        }
        guard ok else { throw NotStill() }
        return data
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
