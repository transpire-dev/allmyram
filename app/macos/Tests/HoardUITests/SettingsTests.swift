// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import HoardFixtures
import HoardKit
import Testing
@testable import HoardUI

@MainActor
@Suite struct SettingsTests {
    /// A temp home with an executable `allmyram` in `.local/bin`.
    final class Home {
        let url: URL
        var path: String { url.path }
        var binary: String { url.appendingPathComponent(".local/bin/allmyram").path }

        init() throws {
            url = FileManager.default.temporaryDirectory.appendingPathComponent("hoard-settings-\(UUID().uuidString)")
            let bin = url.appendingPathComponent(".local/bin")
            try FileManager.default.createDirectory(at: bin, withIntermediateDirectories: true)
            FileManager.default.createFile(atPath: bin.appendingPathComponent("allmyram").path, contents: Data("#!/bin/sh\n".utf8),
                                           attributes: [.posixPermissions: 0o755])
        }

        deinit { try? FileManager.default.removeItem(at: url) }
    }

    @Test func theSearchAddsTheUsualPlacesAfterThePATH() {
        #expect(AllmyramLocator.searchPath(environmentPATH: "/usr/bin:/bin", home: "/home/x")
            == "/usr/bin:/bin:/home/x/.local/bin:/usr/local/bin:/opt/homebrew/bin")
        #expect(AllmyramLocator.searchPath(environmentPATH: "/opt/homebrew/bin:/usr/bin", home: "/home/x")
            == "/opt/homebrew/bin:/usr/bin:/home/x/.local/bin:/usr/local/bin")
        #expect(AllmyramLocator.searchPath(environmentPATH: nil, home: "/home/x")
            == "/home/x/.local/bin:/usr/local/bin:/opt/homebrew/bin")
    }

    @Test func aFinderPATHStillFindsAllmyramInLocalBin() throws {
        let home = try Home()
        let c = AllmyramLocator.configuration(setting: "", bundled: nil, environmentPATH: "/usr/bin:/bin:/usr/sbin:/sbin", home: home.path)
        #expect(c.executable == nil)
        #expect(try ServeProcess.find(c).get().path == home.binary)
    }

    @Test func aSetPathIsUsedAsItIsWithTildeExpanded() throws {
        let home = try Home()
        let c = AllmyramLocator.configuration(setting: " ~/.local/bin/allmyram ", bundled: nil, environmentPATH: nil, home: home.path)
        #expect(c.executable?.path == home.binary)
    }

    @Test func statusSaysWhatTheFieldWouldFind() throws {
        let home = try Home()
        let m = SettingsModel(path: "", environmentPATH: "/usr/bin", home: home.path)
        // Each path on a line of its own, so none is broken.
        #expect(m.status == NoticeLine(Mark(Symbols.allWell, .ok), "Found allmyram", detail: home.binary))
        m.path = home.binary
        #expect(m.status == NoticeLine(Mark(Symbols.allWell, .ok), "This file can be run", detail: home.binary))
        m.path = home.path + "/nothing"
        #expect(m.status == NoticeLine(Mark(Symbols.wrong, .wrong), "Not an executable file", detail: home.path + "/nothing"))

        // Its own fallback directories, so an allmyram installed on this
        // Mac is not found.
        let empty = SettingsModel(path: "", environmentPATH: "/nonexistent", home: "/nonexistent-home",
                                  extraDirectories: ["/nonexistent-fallback"])
        #expect(empty.status.text == "allmyram was not found")
        // Each place it looked, in order, a line each.
        #expect(empty.status.detail == "Looked in\n/nonexistent\n/nonexistent-fallback")
    }

    @Test func theFieldAndFooterWords() {
        let m = SettingsModel(path: "", environmentPATH: "/nonexistent", home: "/nonexistent-home")
        #expect(m.placeholder == "/usr/local/bin/allmyram")
        #expect(m.footer == "With no path set, Hoard looks on the PATH, then in\n~/.local/bin\n/usr/local/bin\n/opt/homebrew/bin\n"
            + "An app started from the Finder has a short PATH, so set the path here if allmyram is somewhere else.")
    }

    @Test func settingWinsOverBundled() {
        let c = AllmyramLocator.configuration(setting: "/opt/x/allmyram", bundled: URL(fileURLWithPath: "/B/allmyram"),
                                              environmentPATH: nil, home: "/nonexistent")
        #expect(c.executable?.path == "/opt/x/allmyram")
    }

    @Test func bundledWinsOverSearch() {
        let c = AllmyramLocator.configuration(setting: "", bundled: URL(fileURLWithPath: "/B/allmyram"),
                                              environmentPATH: "/usr/bin", home: "/nonexistent")
        #expect(c.executable?.path == "/B/allmyram")
        #expect(c.searchPath == nil)
    }

    @Test func searchWhenNoBundled() {
        let c = AllmyramLocator.configuration(setting: "", bundled: nil, environmentPATH: "/usr/bin", home: "/home/x")
        #expect(c.executable == nil)
        #expect(c.searchPath == "/usr/bin:/home/x/.local/bin:/usr/local/bin:/opt/homebrew/bin")
    }

    @Test func statusSaysBundled() throws {
        let home = try Home()
        let m = SettingsModel(path: "", bundled: URL(fileURLWithPath: home.binary), environmentPATH: "/nonexistent",
                              home: "/nonexistent")
        #expect(m.status.text == "Using the allmyram inside Hoard")
        #expect(m.status.detail == home.binary)
    }

    @Test func anAppRunFromATemporaryLocationRunsNoAllmyramOfItsOwn() throws {
        let home = try Home()
        let dir = home.url.appendingPathComponent("AppTranslocation/3F87/d/Hoard.app/Contents/Helpers")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        let inside = dir.appendingPathComponent("allmyram")
        try FileManager.default.copyItem(atPath: home.binary, toPath: inside.path)

        let m = SettingsModel(path: "", bundled: inside, environmentPATH: "/nonexistent", home: "/nonexistent")
        #expect(ServeProcess.find(m.configuration) == .failure(.translocated))
        #expect(m.status.text == "Hoard must be moved to Applications")

        // One set in Settings stays where it is, so it can run.
        let elsewhere = SettingsModel(path: home.binary, bundled: inside, environmentPATH: "/nonexistent", home: "/nonexistent")
        #expect(try ServeProcess.find(elsewhere.configuration).get().path == home.binary)
    }

    @Test func footerWithBundled() {
        let m = SettingsModel(path: "", bundled: URL(fileURLWithPath: "/B/allmyram"), environmentPATH: nil, home: "/nonexistent")
        #expect(m.footer == "With no path set, Hoard uses the allmyram inside it.\nSet a path here to use another one.")
    }

    @Test func theDefaultButtonSaysWhatItDoes() {
        let withBundled = SettingsModel(path: "", bundled: URL(fileURLWithPath: "/B/allmyram"), environmentPATH: nil,
                                        home: "/nonexistent")
        #expect(withBundled.defaultButtonTitle == "Use Default")
        let without = SettingsModel(path: "", environmentPATH: nil, home: "/nonexistent")
        #expect(without.defaultButtonTitle == "Search Instead")
    }

    @Test func applyIsOfferedOnlyForAChangeAndTellsTheApp() throws {
        let home = try Home()
        let m = SettingsModel(path: "", environmentPATH: "/usr/bin", home: home.path)
        var told: [String] = []
        m.onApply = { told.append($0) }
        #expect(!m.canApply)
        m.path = "  "
        #expect(!m.canApply)
        m.path = home.binary + " "
        #expect(m.canApply)
        m.apply()
        #expect(told == [home.binary])
        #expect(m.applied == home.binary)
        #expect(m.configuration.executable?.path == home.binary)
        #expect(!m.canApply)
        m.useSearch()
        #expect(told == [home.binary, ""])
        #expect(m.configuration.executable == nil)
    }
}

@MainActor
@Suite struct AppModelTests {
    func model(link: FixedLink?, notFound: String? = nil) -> AppModel {
        let m = AppModel(store: Fixtures.store(health: Fixtures.healthAllWell, runs: Fixtures.runsAllWell),
                         settings: SettingsModel(path: "", environmentPATH: nil, home: "/nonexistent"))
        m.link = link
        m.notFound = notFound
        return m
    }

    @Test func theServeConditionComesFromTheLink() {
        #expect(model(link: nil).serve == .notStarted)
        #expect(model(link: nil, notFound: "/bin").serve == .notFound(searched: "/bin"))
        let moved = model(link: nil)
        moved.translocated = true
        #expect(moved.serve == .translocated)
        #expect(model(link: FixedLink.ready).serve == .ready(version: "v0.9.0"))
        #expect(model(link: FixedLink.ready).badge.state == .allWell)
        #expect(model(link: nil).badge.state == .needsAttention)
    }

    @Test func showingARunFromTheMenuOpensItInRuns() {
        let m = model(link: FixedLink.ready)
        m.tab = .hoard
        m.inspectorShown = false
        m.runs.outcome = .failed
        m.show(run: "k-check")
        #expect(m.tab == .runs)
        #expect(m.inspectorShown)
        #expect(m.runs.outcome == nil)
        #expect(m.runs.selectedRun?.key == "k-check")
    }

    @Test func runsWarningsIncludeWhyTheListCouldNotBeRead() {
        let m = model(link: FixedLink(serve: nil, runsError: "serve could not be reached: refused"))
        #expect(m.runsWarnings == ["The run list could not be read: serve could not be reached: refused"])
    }
}
