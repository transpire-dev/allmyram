// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// End-to-end UI tests for Hoard.app, running the real macOS app bundle
// against fakeserve (the Go stand-in for `allmyram serve`).

import Darwin
import XCTest

/// Shared base class for Hoard XCUITest suites. Contains helpers only (no
/// test methods) so XCTest runs only its subclasses: `HoardE2ETests` (fast
/// fakeserve UI/layout tests) and `HoardSetupE2ETests` (owner-key/setup CLI
/// flows).
@MainActor
class HoardUITestCase: XCTestCase {
    let allmyramPath = ProcessInfo.processInfo.environment["HOARD_E2E_ALLMYRAM"] ?? ""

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

    /// `environment` is given to Hoard; without a scratch root it uses the
    /// guest's real home, as the tests before the owner key did.
    ///
    /// Pass `viaMenuBar: true` to exercise opening the window through the real
    /// menu bar status item; otherwise a Debug-only `HOARD_E2E_OPEN_WINDOW=1`
    /// hook opens the Hoard window directly on launch.
    func launchAndOpenWindow(environment: [String: String] = [:], viaMenuBar: Bool = false) -> (XCUIApplication, XCUIElement) {
        let app = XCUIApplication()
        // The Runs tab's range as at first launch, whatever an earlier
        // test chose.
        app.launchArguments = ["-allmyramPath", allmyramPath, "-runsSince", "24h"]
        var launchEnv = environment
        if !viaMenuBar {
            launchEnv["HOARD_E2E_OPEN_WINDOW"] = "1"
        }
        app.launchEnvironment = launchEnv
        app.launch()

        if viaMenuBar {
            let statusItem = app.statusItems.firstMatch
            XCTAssertTrue(statusItem.waitForExistence(timeout: 10), "Menu bar item did not appear")
            // The item moves while the menu bar is laid out after a cold launch,
            // and a click where it was opens no menu. Wait for it to stay put.
            var frame = statusItem.frame
            for _ in 0..<50 {
                Thread.sleep(forTimeInterval: 0.1)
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
        }

        let window = app.windows["Hoard"]
        XCTAssertTrue(window.waitForExistence(timeout: 10), "Hoard window did not open")
        return (app, window)
    }

    /// Hoard's environment for a scratch laptop setup: the owner key's
    /// directory, the client config, and the setup CLI's and serve's HOME
    /// and TMPDIR are redirected into the root; the command line tool,
    /// agent skill and path settings still use the real home. run-ui makes
    /// the root with a directory for each test that sets one up (this runner is sandboxed and can't), and
    /// builds the real allmyram that runs setup-state and init. Hoard
    /// honours these only in a Debug build.
    func scratch(_ name: String) throws -> [String: String] {
        let env = ProcessInfo.processInfo.environment
        guard let root = env["HOARD_E2E_ROOT"], let cli = env["HOARD_E2E_SETUP_CLI"] else {
            throw XCTSkip("HOARD_E2E_ROOT and HOARD_E2E_SETUP_CLI must be set (run via `just app-e2e`)")
        }
        return ["HOARD_E2E_ROOT": root + "/" + name, "HOARD_E2E_SETUP_CLI": cli]
    }

    /// Quits Hoard and opens it again on the same scratch laptop. The new
    /// process has read nothing, so what it shows of the laptop comes from
    /// a setup-state run after the relaunch: this runner is sandboxed and
    /// can't run one itself.
    func relaunch(_ app: XCUIApplication, environment: [String: String]) -> XCUIApplication {
        app.terminate()
        return launchAndOpenWindow(environment: environment).0
    }

    /// Opens Settings afresh, so it reads the laptop's setup-state again,
    /// and gives its replace button.
    func openSettings(_ app: XCUIApplication) -> XCUIElement {
        app.typeKey(",", modifierFlags: .command)
        let replace = app.buttons["Make a New Owner Key…"]
        XCTAssertTrue(replace.waitForExistence(timeout: 15), "Settings has no replace button: \(app.debugDescription)")
        return replace
    }

    /// Matches an element whose label or value has `text` in it. The value
    /// is cast because it isn't always a string: it can be a number, or
    /// another element. CONTAINS raises on those inside Hoard, where the
    /// exception is swallowed, and the query then waits out XCUITest's 30
    /// seconds, three times over.
    func shows(_ text: String) -> NSPredicate {
        NSPredicate(format: "label CONTAINS %@ OR CAST(value, 'NSString') CONTAINS %@", text, text)
    }

    /// The key fingerprints `element` shows, in the order shown.
    func fingerprints(in element: XCUIElement) -> [String] {
        var found: [String] = []
        for e in element.descendants(matching: .any).matching(shows("SHA256:")).allElementsBoundByIndex {
            for text in [e.label, e.value as? String ?? ""] {
                for match in text.matches(of: /SHA256:[A-Za-z0-9+\/]+/) where !found.contains(String(match.0)) {
                    found.append(String(match.0))
                }
            }
        }
        return found
    }

    /// Sets the scratch laptop up from the setup screen, checks what it
    /// shows on the way, and gives the owner key's fingerprint.
    func setUp(_ app: XCUIApplication, _ window: XCUIElement) -> String {
        XCTAssertTrue(window.staticTexts["Set up this laptop"].waitForExistence(timeout: 15),
                      "The setup screen did not appear: \(window.debugDescription)")
        XCTAssertTrue(window.staticTexts.matching(shows("Hoard keeps allmyram's owner key")).firstMatch.exists,
                      "The setup screen has no paragraph")
        // Commands are shown as code, not between Markdown's backticks.
        XCTAssertTrue(window.descendants(matching: .any).matching(shows("Run allmyram init --owner-key")).firstMatch.exists,
                      "The setup screen does not show its command as code: \(said(window))")
        let setUp = window.buttons["Set Up"]
        XCTAssertTrue(setUp.waitForExistence(timeout: 5), "The setup screen has no Set Up button: \(said(window))")
        wait(for: [expectation(for: NSPredicate(format: "isEnabled == true"), evaluatedWith: setUp)], timeout: 15)
        setUp.click()
        let done = window.buttons["Done"]
        XCTAssertTrue(done.waitForExistence(timeout: 120), "Set Up did not finish: \(said(window))")
        XCTAssertTrue(window.descendants(matching: .any).matching(shows("This laptop is set up")).firstMatch.exists,
                      "Set Up ended without saying the laptop is set up: \(said(window))")
        XCTAssertTrue(window.descendants(matching: .any).matching(shows("Next, add a runner")).firstMatch.exists,
                      "The setup result has no next step: \(said(window))")
        XCTAssertTrue(window.descendants(matching: .any).matching(shows("Run allmyram invite in a terminal")).firstMatch.exists,
                      "The next step does not show its commands as code: \(said(window))")
        XCTAssertFalse(window.descendants(matching: .any).matching(shows("`")).firstMatch.exists,
                       "The setup screen shows a backtick: \(said(window))")
        let keys = fingerprints(in: window)
        XCTAssertEqual(keys.count, 2, "Expected the owner and client keys' fingerprints: \(window.debugDescription)")
        done.click()
        return keys.first ?? ""
    }

    /// Every text `element` shows, whole: debugDescription cuts values short,
    /// and a failure's reason is in them.
    func said(_ element: XCUIElement) -> String {
        element.descendants(matching: .any).allElementsBoundByIndex
            .map { [$0.label, $0.value as? String ?? ""].filter { !$0.isEmpty }.joined(separator: " = ") }
            .filter { !$0.isEmpty }
            .joined(separator: "\n")
    }

    func runsTable(_ window: XCUIElement) -> XCUIElement {
        window.outlines.firstMatch.waitForExistence(timeout: 10) ? window.outlines.firstMatch : window.tables.firstMatch
    }
}

/// Fast UI and layout E2E tests against `fakeserve` (`just app-e2e-fast`).
@MainActor
final class HoardE2ETests: HoardUITestCase {
    func testTabSwitcherStaysPutAcrossTabs() {
        // Exercise the real menu bar status item -> "Open hoard..." flow here
        // so menu-bar launching stays covered on every fast and full run.
        let (app, window) = launchAndOpenWindow(viaMenuBar: true)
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

        // Filter Repo to "example" so only 2 rows show (a non-full table).
        let repoPicker = window.popUpButtons["runsRepo"]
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

    func testALongerRangeListsTheOlderRun() {
        let (app, window) = launchAndOpenWindow()
        defer { app.terminate() }
        XCTAssertTrue(window.staticTexts["82 runs"].waitForExistence(timeout: 10), "The day's runs did not load: \(said(window))")

        // fakeserve answers since=7d with one run more, from days before.
        let since = window.popUpButtons["runsSince"]
        XCTAssertTrue(since.waitForExistence(timeout: 5), "The Since filter is missing")
        since.click()
        since.menuItems["Last 7 days"].click()
        XCTAssertTrue(window.staticTexts["83 runs"].waitForExistence(timeout: 10),
                      "The week's list did not come: \(said(window))")

        since.click()
        since.menuItems["Last 24 hours"].click()
        XCTAssertTrue(window.staticTexts["82 runs"].waitForExistence(timeout: 10),
                      "The older run stayed in the day's list: \(said(window))")
    }

    func testASlowSinksAnswerJoinsTheList() {
        let (app, window) = launchAndOpenWindow()
        defer { app.terminate() }
        // The count's own words, cheap to read where the whole window's
        // texts, with 82 rows, take minutes.
        let shownCount = window.staticTexts["runsCount"].firstMatch
        XCTAssertTrue(window.staticTexts["82 runs"].waitForExistence(timeout: 10),
                      "The day's runs did not load; the count says \(shownCount.exists ? shownCount.label : "nothing")")

        // The month's list with the sink comes two seconds late, adding a
        // run sent from elsewhere (84 runs, where the ledger has 83); this
        // checks that the late answer joins the list in the window and
        // leaves no wait on show. XCUITest waits for the app to be idle
        // before it looks, so it cannot see the list during the wait: that
        // the ledger's rows show at once, and the words for the wait, are
        // HoardSessionTests.showsTheLedgersListThenWaitsForTheSinks and
        // RunsTests. The count is matched by its start: where the bar has
        // room it also says how long the sink took. No failure here lists
        // the window's texts: with 84 rows that takes minutes.
        let since = window.popUpButtons["runsSince"]
        XCTAssertTrue(since.waitForExistence(timeout: 5), "The Since filter is missing")
        since.click()
        since.menuItems["Last 30 days"].click()
        let count = window.staticTexts.matching(NSPredicate(format: "value BEGINSWITH %@ OR label BEGINSWITH %@", "84 runs", "84 runs"))
        XCTAssertTrue(count.firstMatch.waitForExistence(timeout: 20), "The sink's list did not come")
        XCTAssertTrue(runsTable(window).staticTexts["just release"].exists, "The ledger's older run is missing")
        XCTAssertFalse(window.staticTexts.matching(shows("Waiting for the sink")).firstMatch.exists,
                       "The bar still says the sink is awaited")
    }
}

/// Owner-key setup, day-key renewal, and key-replacement E2E tests running
/// the real `allmyram` CLI against a scratch laptop (`just app-e2e`).
@MainActor
final class HoardSetupE2ETests: HoardUITestCase {
    func testSetUpShowsTheKeysThenTheRuns() throws {
        let (app, window) = launchAndOpenWindow(environment: try scratch("setup"))
        defer { app.terminate() }
        _ = setUp(app, window)
        XCTAssertTrue(runsTable(window).waitForExistence(timeout: 10), "The runs did not appear after Done")
        XCTAssertFalse(window.staticTexts["Set up this laptop"].exists, "The setup screen stayed after Done: \(said(window))")

        // Renew Day Key runs the real renew-day-key on the scratch laptop.
        // The row's expiry is fakeserve's, so what is checked here is that
        // the renewal finished without a failure and serve came back.
        window.toolbars.radioButtons["Hoard"].click()
        let renew = window.buttons["renewDayKey"]
        XCTAssertTrue(renew.waitForExistence(timeout: 10), "The Hoard tab has no Renew Day Key: \(said(window))")
        wait(for: [expectation(for: NSPredicate(format: "isEnabled == true"), evaluatedWith: renew)], timeout: 15)
        XCTAssertNotEqual(renew.value as? String, "renewed", "Renewed before the click: \(said(window))")
        renew.click()
        // The button's value is "renewed" only after a renewal that worked,
        // until the next starts, so it can't be met before this one ends,
        // and a renewal too quick to see start still meets it. The failure
        // line ends the wait early. serve starts again after it, and the
        // row can be gone a moment.
        let failed = window.descendants(matching: .any).matching(shows("The day key was not renewed")).firstMatch
        let ended = NSPredicate { _, _ in failed.exists || (renew.exists && renew.value as? String == "renewed") }
        wait(for: [expectation(for: ended, evaluatedWith: renew)], timeout: 120)
        XCTAssertFalse(failed.exists, "The renewal failed: \(said(window))")
        XCTAssertTrue(window.staticTexts["All well"].waitForExistence(timeout: 30),
                      "serve did not come back after the renewal: \(said(window))")
        XCTAssertTrue(window.staticTexts["Day key"].waitForExistence(timeout: 10), "The day key's row is gone: \(said(window))")
    }

    /// The question's two answers through the real dialog: Cancel changes
    /// nothing; the destructive button replaces the key.
    func testReplacingTheOwnerKeyAsksFirst() throws {
        let laptop = try scratch("replace")
        let launched = launchAndOpenWindow(environment: laptop)
        var app = launched.0
        defer { app.terminate() }
        let first = setUp(app, launched.1)

        var replace = openSettings(app)
        XCTAssertTrue(app.descendants(matching: .any).matching(shows(first)).firstMatch.waitForExistence(timeout: 10),
                      "Settings does not name the owner key \(first)")

        replace.click()
        let question = app.descendants(matching: .any).matching(shows("Hoard will make a new owner key")).firstMatch
        XCTAssertTrue(question.waitForExistence(timeout: 15), "The question did not appear: \(app.debugDescription)")
        // In a window: macOS 26 lists the question's buttons in the Touch Bar too.
        let cancel = app.windows.buttons["Cancel"]
        XCTAssertTrue(cancel.exists, "The question has no Cancel: \(app.debugDescription)")
        cancel.click()
        XCTAssertFalse(app.windows.buttons["Make New Key"].waitForExistence(timeout: 3), "The question stayed up after Cancel")
        XCTAssertFalse(app.descendants(matching: .any).matching(shows("Hoard holds the new owner key")).firstMatch.exists,
                       "Cancel replaced the key")
        // A Hoard opened afresh has read nothing yet, so the key it names
        // comes from a new setup-state: the laptop still trusts the first.
        app = relaunch(app, environment: laptop)
        replace = openSettings(app)
        XCTAssertTrue(app.descendants(matching: .any).matching(shows("The owner key is in Hoard")).firstMatch
                          .waitForExistence(timeout: 10) && app.descendants(matching: .any).matching(shows(first)).firstMatch.exists,
                      "The laptop no longer trusts the owner key after Cancel: \(said(app))")

        replace.click()
        let confirm = app.windows.buttons["Make New Key"]
        XCTAssertTrue(confirm.waitForExistence(timeout: 15), "The question did not appear again: \(app.debugDescription)")
        confirm.click()
        let replaced = app.descendants(matching: .any).matching(shows("Hoard holds the new owner key")).firstMatch
        XCTAssertTrue(replaced.waitForExistence(timeout: 120),
                      "Confirming did not replace the key: \(said(app))")
        // The sheet shows the owner key, then the client key.
        let sheet = app.sheets.firstMatch
        let second = try XCTUnwrap(fingerprints(in: sheet).first, "The sheet shows no fingerprint: \(said(sheet))")
        XCTAssertNotEqual(second, first, "The owner key did not change")
        sheet.buttons["Done"].click()
        XCTAssertTrue(app.descendants(matching: .any).matching(shows(second)).firstMatch.waitForExistence(timeout: 10),
                      "Settings does not name the new owner key \(second): \(said(app))")
        XCTAssertFalse(app.descendants(matching: .any).matching(shows(first)).firstMatch.exists,
                       "Settings still names the old owner key \(first)")
        // And in a Hoard opened afresh, from a new setup-state.
        app = relaunch(app, environment: laptop)
        _ = openSettings(app)
        XCTAssertTrue(app.descendants(matching: .any).matching(shows("The owner key is in Hoard")).firstMatch
                          .waitForExistence(timeout: 10) && app.descendants(matching: .any).matching(shows(second)).firstMatch.exists,
                      "The laptop does not trust the new owner key \(second): \(said(app))")
        XCTAssertFalse(app.descendants(matching: .any).matching(shows(first)).firstMatch.exists,
                       "Hoard opened afresh still names the old owner key \(first)")
    }
}
