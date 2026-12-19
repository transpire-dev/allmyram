// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// End-to-end UI tests for Hoard.app, running the real macOS app bundle
// against fakeserve (the Go stand-in for `allmyram serve`).

import Darwin
import XCTest

@MainActor
final class HoardE2ETests: XCTestCase {
    private let allmyramPath = ProcessInfo.processInfo.environment["HOARD_E2E_ALLMYRAM"] ?? ""

    override func setUpWithError() throws {
        continueAfterFailure = false
        var model = [UInt8](repeating: 0, count: 256)
        var size = model.count
        guard sysctlbyname("hw.model", &model, &size, nil, 0) == 0,
              model.starts(with: "VirtualMac".utf8) else {
            throw XCTSkip("Hoard UI tests require a macOS VM. Run just app-e2e.")
        }
        guard !allmyramPath.isEmpty else {
            throw XCTSkip("HOARD_E2E_ALLMYRAM must be set (run via `just app-e2e`)")
        }
    }

    private func launchAndOpenWindow() -> (XCUIApplication, XCUIElement) {
        let app = XCUIApplication()
        app.launchArguments = ["-allmyramPath", allmyramPath]
        app.launch()

        let statusItem = app.statusItems.firstMatch
        XCTAssertTrue(statusItem.waitForExistence(timeout: 10), "Menu bar item did not appear")
        // The item moves while the menu bar is laid out after a cold launch,
        // and a click where it was opens no menu. Wait for it to stay put.
        var frame = statusItem.frame
        for _ in 0..<20 {
            Thread.sleep(forTimeInterval: 0.25)
            if statusItem.frame == frame { break }
            frame = statusItem.frame
        }
        statusItem.click()

        let openButton = app.buttons.matching(NSPredicate(format: "label BEGINSWITH %@", "Open hoard")).firstMatch
        if !openButton.waitForExistence(timeout: 5) {
            // Say where the click went, then try once more: a second click
            // tells a missed click from a menu that never comes.
            XCTContext.runActivity(named: "menu did not open; item was at \(frame), is at \(statusItem.frame), hittable \(statusItem.isHittable)") { _ in }
            print("HoardE2E: menu did not open; item was at \(frame), is at \(statusItem.frame), hittable \(statusItem.isHittable)")
            statusItem.click()
        }
        XCTAssertTrue(openButton.waitForExistence(timeout: 5),
                      "Open hoard… menu item did not appear; buttons=\(app.buttons.allElementsBoundByIndex.map { $0.label })")
        openButton.click()

        let window = app.windows["Hoard"]
        XCTAssertTrue(window.waitForExistence(timeout: 5), "Hoard window did not open")
        return (app, window)
    }

    func testTabSwitcherStaysPutAcrossTabs() {
        let (app, window) = launchAndOpenWindow()
        defer { app.terminate() }

        let runsTab = window.toolbars.radioButtons["Runs"]
        let hoardTab = window.toolbars.radioButtons["Hoard"]
        XCTAssertTrue(runsTab.waitForExistence(timeout: 5), "Runs tab not found in toolbar")
        XCTAssertTrue(hoardTab.exists, "Hoard tab not found in toolbar")

        let runsFrameBefore = runsTab.frame
        let hoardFrameBefore = hoardTab.frame

        hoardTab.click()
        XCTAssertTrue(window.staticTexts["All well"].waitForExistence(timeout: 5),
                      "Hoard tab did not appear; texts=\(window.staticTexts.allElementsBoundByIndex.map { $0.value as? String ?? $0.label })")

        XCTAssertEqual(runsTab.frame.minX, runsFrameBefore.minX, accuracy: 1.0,
                       "Runs tab moved horizontally when switching to Hoard")
        XCTAssertEqual(hoardTab.frame.minX, hoardFrameBefore.minX, accuracy: 1.0,
                       "Hoard tab moved horizontally when switching to Hoard")

        runsTab.click()
        let table = window.outlines.firstMatch.waitForExistence(timeout: 5)
            ? window.outlines.firstMatch
            : window.tables.firstMatch
        XCTAssertTrue(table.exists, "Runs table did not reappear")
        XCTAssertEqual(runsTab.frame.minX, runsFrameBefore.minX, accuracy: 1.0,
                       "Runs tab moved horizontally when switching back to Runs")
    }

    func testSelectingRunKeepsSplitViewAndTableInsideWindow() {
        let (app, window) = launchAndOpenWindow()
        defer { app.terminate() }

        let table = window.outlines.firstMatch.waitForExistence(timeout: 5)
            ? window.outlines.firstMatch
            : window.tables.firstMatch
        XCTAssertTrue(table.waitForExistence(timeout: 10),
                      "Runs table did not appear; tables=\(window.tables.count) outlines=\(window.outlines.count)")

        let firstRow = table.outlineRows.firstMatch.exists ? table.outlineRows.firstMatch : table.tableRows.firstMatch
        XCTAssertTrue(firstRow.waitForExistence(timeout: 10), "No run rows loaded from fakeserve")

        let winFrame = window.frame
        let splitterBefore = window.splitGroups.firstMatch.frame
        XCTAssertLessThanOrEqual(splitterBefore.height, winFrame.height + 2,
                                 "Splitter exceeded window height before selection: \(splitterBefore) vs \(winFrame)")

        // Select the first run (one with long output).
        firstRow.cells.firstMatch.click()
        XCTAssertTrue(window.staticTexts["Output"].waitForExistence(timeout: 5),
                      "Output section did not appear in inspector")

        let splitterAfter = window.splitGroups.firstMatch.frame
        let scrollFrames = window.scrollViews.allElementsBoundByIndex.map { "\($0.frame)" }.joined(separator: ", ")
        XCTAssertLessThanOrEqual(splitterAfter.height, winFrame.height + 2,
                                 "Splitter blew up after selecting run: \(splitterAfter) vs window \(winFrame); scrolls=[\(scrollFrames)]")
        XCTAssertGreaterThanOrEqual(splitterAfter.minY, winFrame.minY - 2,
                                    "Splitter shifted above window top: \(splitterAfter) vs window \(winFrame)")

        let tableFrameAfter = table.frame
        XCTAssertLessThanOrEqual(tableFrameAfter.height, winFrame.height + 2,
                                 "Table exceeded window height after selecting run: \(tableFrameAfter) vs \(winFrame)")

        // Select a second run (one with no output: no_reply).
        let secondRow = table.outlineRows.count > 1 ? table.outlineRows.element(boundBy: 1) : table.tableRows.element(boundBy: 1)
        secondRow.cells.firstMatch.click()
        let noOutputText = "No output: the runner's answer never arrived, so this laptop does not know the run's ID."
        XCTAssertTrue(window.staticTexts[noOutputText].waitForExistence(timeout: 5),
                      "No-output detail did not appear")

        let splitterAfterNoOutput = window.splitGroups.firstMatch.frame
        XCTAssertLessThanOrEqual(splitterAfterNoOutput.height, winFrame.height + 2,
                                 "Splitter blew up after selecting no-output run: \(splitterAfterNoOutput) vs \(winFrame)")
    }

    func testNotFullTableAndInspectorToggleStayInsideWindow() {
        let (app, window) = launchAndOpenWindow()
        defer { app.terminate() }

        let table = window.outlines.firstMatch.waitForExistence(timeout: 5)
            ? window.outlines.firstMatch
            : window.tables.firstMatch
        XCTAssertTrue(table.waitForExistence(timeout: 10), "Runs table did not appear")

        // Filter Repository to "example" so only 2 rows show (a non-full table).
        let repoPicker = window.popUpButtons.firstMatch
        XCTAssertTrue(repoPicker.waitForExistence(timeout: 5), "Repository filter not found")
        repoPicker.click()
        let exampleItem = repoPicker.menuItems["example"]
        XCTAssertTrue(exampleItem.waitForExistence(timeout: 5), "example menu item not found")
        exampleItem.click()

        XCTAssertTrue(window.staticTexts["2 of 82 runs"].waitForExistence(timeout: 5),
                      "Filtered count did not update to 2 of 82 runs")

        let firstRow = table.outlineRows.firstMatch.exists ? table.outlineRows.firstMatch : table.tableRows.firstMatch
        firstRow.cells.firstMatch.click()
        XCTAssertTrue(window.staticTexts["Output"].waitForExistence(timeout: 5),
                      "Output section did not appear for filtered run")

        let winFrame = window.frame
        let splitterAfter = window.splitGroups.firstMatch.frame
        XCTAssertLessThanOrEqual(splitterAfter.height, winFrame.height + 2,
                                 "Splitter exceeded window height on non-full table: \(splitterAfter) vs \(winFrame)")
        XCTAssertGreaterThanOrEqual(splitterAfter.minY, winFrame.minY - 2,
                                    "Splitter shifted above window top on non-full table: \(splitterAfter) vs \(winFrame)")

        // Toggle inspector closed and back open.
        let toggle = window.toolbars.buttons.matching(NSPredicate(format: "label CONTAINS %@", "Inspector")).firstMatch
        XCTAssertTrue(toggle.waitForExistence(timeout: 5), "Inspector toggle button not found in toolbar")
        toggle.click()
        XCTAssertFalse(window.staticTexts["Output"].waitForExistence(timeout: 2),
                       "Inspector did not hide when toggled")
        toggle.click()
        XCTAssertTrue(window.staticTexts["Output"].waitForExistence(timeout: 5),
                      "Inspector did not reappear when toggled")

        let splitterAfterToggle = window.splitGroups.firstMatch.frame
        XCTAssertLessThanOrEqual(splitterAfterToggle.height, winFrame.height + 2,
                                 "Splitter exceeded window height after toggling inspector: \(splitterAfterToggle) vs \(winFrame)")
    }
}
