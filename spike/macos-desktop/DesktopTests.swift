// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import XCTest

@MainActor
final class DesktopTests: XCTestCase {
    func testGuestMenuBar() throws {
        guard ProcessInfo.processInfo.environment["DESKTOP_PROBE_GUEST"] == "1" else {
            return XCTFail("Run through ./probe test inside the guest")
        }
        let app = XCUIApplication()
        app.launch()
        defer { app.terminate() }

        let status = app.statusItems.firstMatch
        guard status.waitForExistence(timeout: 10) else {
            return XCTFail("Guest menu bar item did not appear")
        }
        status.click()
        let button = app.buttons["Confirm click"]
        guard button.waitForExistence(timeout: 5) else {
            return XCTFail("Guest popover did not open")
        }
        button.click()
        XCTAssertTrue(app.staticTexts["Click received"].waitForExistence(timeout: 5))
    }
}
