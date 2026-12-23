// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Renders the app's views with HoardFixtures' made-up hoard to PNG files,
// light and dark, for the owner to judge the look. No network, no serve:
// the view models are fed fixture events and pages directly.
//
// Usage: HoardPreviews OUTPUT-DIRECTORY [--only SUBSTR ...] [--light | --dark]
//        HoardPreviews --list
//        HoardPreviews --scenario FILE
//        HoardPreviews --help
//
// --scenario writes the same made-up hoard as a fakeserve scenario, for the
// real app to show when its screenshots are taken (just app-screenshots).
//
// Each view is drawn by an NSHostingView in an off-screen window and
// captured with cacheDisplay. ImageRenderer is not used: it cannot draw
// controls backed by AppKit, such as Table, Picker, TextField and the tab
// view, which it replaces with a placeholder.

import AppKit
import HoardFixtures
import HoardKit
import HoardUI
import SwiftUI
import Synchronization

@main
@MainActor
struct Previews {
    static let usageText = """
        usage: HoardPreviews OUTPUT-DIRECTORY [--only SUBSTR ...] [--light | --dark]
               HoardPreviews --list
               HoardPreviews --scenario FILE
               HoardPreviews --help
        """

    enum Command {
        case help
        case list
        case scenario(String)
        case render(outDir: String, filters: [String], looks: [Bool])
    }

    static func parseArgs(_ args: [String]) -> Command {
        if args.isEmpty {
            failUsage()
        }
        if args.count == 1, args[0] == "--help" || args[0] == "-h" {
            return .help
        }
        if args.count == 1, args[0] == "--list" {
            return .list
        }
        if args.count == 2, args[0] == "--scenario" {
            return .scenario(args[1])
        }
        if args[0].hasPrefix("-") {
            failUsage("unknown option \(args[0])")
        }
        let outDir = args[0]
        var filters: [String] = []
        var onlyLight = false
        var onlyDark = false
        var i = 1
        while i < args.count {
            switch args[i] {
            case "--only":
                i += 1
                guard i < args.count, !args[i].isEmpty else {
                    failUsage("--only requires a scene name or substring")
                }
                filters.append(args[i].lowercased())
            case "--light":
                onlyLight = true
            case "--dark":
                onlyDark = true
            case "--help", "-h":
                return .help
            default:
                failUsage("unknown argument \(args[i])")
            }
            i += 1
        }
        if onlyLight && onlyDark {
            failUsage("cannot pass both --light and --dark")
        }
        let looks: [Bool] = onlyLight ? [false] : (onlyDark ? [true] : [false, true])
        return .render(outDir: outDir, filters: filters, looks: looks)
    }

    static func failUsage(_ reason: String? = nil) -> Never {
        if let reason {
            FileHandle.standardError.write(Data("HoardPreviews: \(reason)\n".utf8))
        }
        FileHandle.standardError.write(Data("\(usageText)\n".utf8))
        exit(2)
    }

    static func main() {
        let cmd = parseArgs(Array(CommandLine.arguments.dropFirst()))
        switch cmd {
        case .help:
            print(usageText)
            return
        case .scenario(let path):
            do {
                try Fixtures.scenario().write(to: URL(fileURLWithPath: path))
            } catch {
                FileHandle.standardError.write(Data("HoardPreviews: \(error.localizedDescription)\n".utf8))
                exit(1)
            }
            return
        case .list:
            for scene in scenes() {
                print(scene.name)
            }
            try? FileManager.default.removeItem(at: ownerKeyStores)
            return
        case .render(let outDir, let filters, let looks):
            let out = URL(fileURLWithPath: outDir, isDirectory: true)
            do {
                try FileManager.default.createDirectory(at: out, withIntermediateDirectories: true)
            } catch {
                FileHandle.standardError.write(Data("HoardPreviews: \(error.localizedDescription)\n".utf8))
                exit(1)
            }
            NSApplication.shared.setActivationPolicy(.prohibited)

            let allScenes = scenes()
            let selected = filters.isEmpty
                ? allScenes
                : allScenes.filter { scene in
                    let lower = scene.name.lowercased()
                    return filters.contains { lower.contains($0) }
                }
            if selected.isEmpty {
                try? FileManager.default.removeItem(at: ownerKeyStores)
                FileHandle.standardError.write(Data("HoardPreviews: no scenes matched \(filters.joined(separator: ", ")) (run with --list to see names)\n".utf8))
                exit(2)
            }

            var written: [String] = []
            for scene in selected {
                for dark in looks {
                    let name = "\(scene.name)-\(dark ? "dark" : "light").png"
                    do {
                        try render(scene, dark: dark, to: out.appendingPathComponent(name))
                        written.append(name)
                    } catch {
                        try? FileManager.default.removeItem(at: ownerKeyStores)
                        FileHandle.standardError.write(Data("HoardPreviews: \(name): \(error)\n".utf8))
                        exit(1)
                    }
                }
            }
            try? FileManager.default.removeItem(at: ownerKeyStores)
            print("HoardPreviews: wrote \(written.count) files to \(out.path)")
        }
    }

    struct Scene {
        let name: String
        /// nil to fit the view.
        let size: CGSize?
        let view: AnyView
    }

    static let windowSize = CGSize(width: 1280, height: 760)

    static func scenes() -> [Scene] {
        let clock = Fixtures.clock
        func picture(_ store: HoardStore, _ serve: ServeCondition = .ready(version: "v0.9.0")) -> HoardPicture {
            HoardPicture(health: store.health, runs: store.runs, freshness: store.freshness, serve: serve)
        }
        func menu(_ name: String, _ p: HoardPicture, at c: ViewClock = clock,
                  renewal: DayKeyRenewal.Status = .unavailable) -> Scene {
            Scene(name: "menu-\(name)", size: nil, view: AnyView(MenuPreview(content: MenuContent(p, c, renewal: renewal))))
        }
        // Twelve minutes after the stale picture was last live.
        let later = ViewClock(now: clock.now.addingTimeInterval(720), timeZone: clock.timeZone)
        let losAngeles = ViewClock(now: clock.now, timeZone: TimeZone(identifier: "America/Los_Angeles")!)
        let allWell = Fixtures.store(health: Fixtures.healthAllWell, runs: Fixtures.runsAllWell)
        let attention = Fixtures.store(health: Fixtures.healthAttention, runs: Fixtures.runsAllWell)
        let wrong = Fixtures.store(health: Fixtures.healthWrong, runs: Fixtures.runsWrong)
        let stale = Fixtures.store(health: Fixtures.healthAllWell, runs: Fixtures.runsAllWell)
        stale.apply(Fixtures.event("disconnected", #""error":"sink \"collector\": the sink did not answer within 10s""#))

        var scenes = [
            menu("all-well", picture(allWell)),
            menu("needs-attention", picture(attention)),
            menu("wrong", picture(wrong)),
            menu("wrong-los-angeles", picture(wrong), at: losAngeles),
            menu("stale", picture(stale), at: later),
            // A run past its usual time: its line says both, the usual
            // time in secondary text.
            menu("past-usual-time", picture(Fixtures.store(health: Fixtures.healthAllWell, runs: Fixtures.runsWithOneLong))),
            menu("not-found", HoardPicture(health: nil, runs: [], freshness: .waiting,
                                           serve: .notFound(searched: "/usr/bin:/bin:/usr/sbin:/sbin"))),
            menu("translocated", HoardPicture(health: nil, runs: [], freshness: .waiting, serve: .translocated)),
            menu("no-serve-yet", HoardPicture(health: nil, runs: [], freshness: .serveLost("x"), serve: ServeCondition(
                .exited(status: 2, reason: "it exited before it was ready",
                        said: #"allmyram: unknown command "serve""#, restartIn: .seconds(8))))),
        ]

        // A laptop with no sink: its own runs only, nothing wrong.
        let noSink = Fixtures.store(health: Fixtures.health(verdict: "ok", problems: [], runners: []),
                                    runs: [Fixtures.runPassed, Fixtures.runFailed])
        noSink.apply(Fixtures.event("disconnected", #""error":"the laptop has no sink","sink":{"asked":false,"answered":false,"day_key_busy":false,"skipped":"the laptop has no sink"}"#))
        scenes.append(menu("no-sink", picture(noSink)))

        // A runner up, the sink lost from the start: one line, not two.
        let lostAtStart = HoardStore()
        _ = lostAtStart.applyHealth(Fixtures.decode(Health.self, Fixtures.health(
            verdict: "attention", problems: [("attention", "the sink did not answer: no route to host")],
            runners: [Fixtures.runner("alpha", state: nil, lastHeartbeat: nil, age: nil, hoardable: nil)],
            sinkAnswered: false, sinkError: "no route to host")), asked: lostAtStart.beginHealth())
        lostAtStart.apply(Fixtures.event("disconnected", #""error":"sink \"collector\": no route to host","sink":{"name":"collector","asked":true,"answered":false,"day_key_busy":false,"error":"no route to host"}"#))
        scenes.append(menu("sink-lost-at-start", picture(lostAtStart)))

        // An allmyram that cannot be launched: tried again.
        scenes.append(menu("cannot-launch", HoardPicture(health: nil, runs: [], freshness: .waiting, serve: ServeCondition(
            .exited(status: -1, reason: "/opt/tools/allmyram could not be started: bad CPU type in executable",
                    said: nil, restartIn: .seconds(4))))))

        // A run sent from elsewhere, selected: no output or cancel here.
        let elsewhere = appModel(Fixtures.store(health: Fixtures.healthAllWell, runs: Fixtures.runsAllWell))
        elsewhere.runs.select("r-00000000000000e1")
        scenes.append(Scene(name: "runs-elsewhere-run", size: windowSize,
                            view: AnyView(HoardWindow(model: elsewhere, clock: clock))))

        // Runs, with a failed run selected and two pages of its output read.
        let failed = appModel(Fixtures.store(health: Fixtures.healthAllWell, runs: Fixtures.runsAllWell))
        failed.runs.select("k-fail")
        failed.runs.detail?.take(Fixtures.decode(OutputAnswer.self, Fixtures.outputFirstPage))
        scenes.append(Scene(name: "runs-failed-run", size: windowSize,
                            view: AnyView(HoardWindow(model: failed, clock: clock))))
        // The same on a small screen, where the list's pane is narrow.
        scenes.append(Scene(name: "runs-narrow", size: CGSize(width: 1024, height: 680),
                            view: AnyView(HoardWindow(model: failed, clock: clock))))

        // The detail pane's buttons, a key too long for one line, and a
        // Copy as JSON that serve refused.
        let longKey = Fixtures.runFailed.replacingOccurrences(
            of: #""key":"k-fail""#, with: #""key":"3b18e512dba79e4c8300dd08aeb37f8e728b8dad-k-fail""#)
        let refusing = FixedActions(pages: [Fixtures.decode(OutputAnswer.self, Fixtures.outputFirstPage)])
        let actionsModel = appModel(Fixtures.store(health: Fixtures.healthAllWell,
                                                   runs: Fixtures.runsAllWell.filter { $0 != Fixtures.runFailed } + [longKey]),
                                    actions: refusing)
        let longKeyID = "3b18e512dba79e4c8300dd08aeb37f8e728b8dad-k-fail"
        actionsModel.runs.select(longKeyID)
        if let d = actionsModel.runs.detail, let r = actionsModel.runs.selectedRun {
            Task { _ = await d.runJSON(for: r) }
            settleUntil("runs-detail-actions did not settle") { d.jsonNotice != nil }
        }
        scenes.append(Scene(name: "runs-detail-actions", size: windowSize,
                            view: AnyView(HoardWindow(model: actionsModel, clock: clock))))

        // Save Output part-way: one page read, the next one asked for.
        let saving = FixedActions(pages: [Fixtures.decode(OutputAnswer.self, Fixtures.outputFirstPage),
                                          Fixtures.decode(OutputAnswer.self, Fixtures.outputSecondPage)])
        let saveGate = Gate()
        saving.gate = saveGate
        saving.gateFrom = 1
        let savingModel = appModel(Fixtures.store(health: Fixtures.healthAllWell, runs: Fixtures.runsAllWell), actions: saving)
        savingModel.runs.select("k-fail")
        if let d = savingModel.runs.detail, let r = savingModel.runs.selectedRun {
            d.take(Fixtures.decode(OutputAnswer.self, Fixtures.outputFirstPage))
            Task { await d.save.save(to: URL(fileURLWithPath: "/nonexistent/example.log"), for: r) }
            settleUntil("runs-save-in-progress did not reach gate") { saveGate.waiting == 1 }
        }
        scenes.append(Scene(name: "runs-save-in-progress", size: windowSize,
                            view: AnyView(HoardWindow(model: savingModel, clock: clock))))

        // A run's own window, with two pages of its output read.
        let windowModel = appModel(Fixtures.store(health: Fixtures.healthAllWell, runs: Fixtures.runsAllWell))
        let runWindow = windowModel.runWindow("k-fail")
        runWindow.detail.take(Fixtures.decode(OutputAnswer.self, Fixtures.outputFirstPage))
        runWindow.detail.take(Fixtures.decode(OutputAnswer.self, Fixtures.outputSecondPage))
        scenes.append(Scene(name: "run-window", size: CGSize(width: 900, height: 640),
                            view: AnyView(RunWindowView(model: runWindow, clock: clock))))

        // A run's own window on output longer than it, with stderr
        // warnings among the stdout.
        let longModel = appModel(Fixtures.store(health: Fixtures.healthAllWell, runs: Fixtures.runsAllWell))
        let longWindow = longModel.runWindow("k-fail")
        longWindow.detail.take(Fixtures.longOutput(bytes: 120_000))
        scenes.append(Scene(name: "run-window-long-output", size: CGSize(width: 900, height: 640),
                            view: AnyView(RunWindowView(model: longWindow, clock: clock))))

        // Runs, with a running run selected: Cancel shows.
        let running = appModel(Fixtures.store(health: Fixtures.healthAllWell, runs: Fixtures.runsAllWell))
        running.runs.select("k-check")
        running.runs.detail?.take(Fixtures.decode(OutputAnswer.self, Fixtures.outputRunningPage))
        scenes.append(Scene(name: "runs-running-run", size: windowSize,
                            view: AnyView(HoardWindow(model: running, clock: clock))))

        // Runs, with a run past its usual time selected: its row and its
        // details say both times, as plain secondary text. Also on a small
        // screen, where the list's pane is narrow.
        let long = appModel(Fixtures.store(health: Fixtures.healthAllWell, runs: Fixtures.runsWithOneLong))
        long.runs.select("k-e2e")
        long.runs.detail?.take(Fixtures.decode(OutputAnswer.self, Fixtures.outputRunningPage))
        scenes.append(Scene(name: "runs-past-usual-time", size: windowSize,
                            view: AnyView(HoardWindow(model: long, clock: clock))))
        scenes.append(Scene(name: "runs-past-usual-time-narrow", size: CGSize(width: 1024, height: 680),
                            view: AnyView(HoardWindow(model: long, clock: clock))))

        // Runs, filtered to failures, nothing selected.
        let filtered = appModel(Fixtures.store(health: Fixtures.healthAllWell, runs: Fixtures.runsAllWell))
        filtered.runs.outcome = .failed
        scenes.append(Scene(name: "runs-filtered", size: windowSize,
                            view: AnyView(HoardWindow(model: filtered, clock: clock))))

        // Runs over the last 7 days, as chosen in the Since filter.
        let week = appModel(Fixtures.store(health: Fixtures.healthAllWell, runs: Fixtures.runsAllWell))
        week.runs.since = .week
        scenes.append(Scene(name: "runs-since-week", size: windowSize,
                            view: AnyView(HoardWindow(model: week, clock: clock))))
        // No run in the range chosen: the empty list names it.
        let noneInRange = appModel(Fixtures.store(health: Fixtures.healthAllWell, runs: []))
        noneInRange.runs.since = .month
        noneInRange.store.applyRunList(Fixtures.decode(RunList.self, Fixtures.runList([])))
        scenes.append(Scene(name: "runs-none-in-range", size: windowSize,
                            view: AnyView(HoardWindow(model: noneInRange, clock: clock))))

        // No run in the ledger, the sink's list still awaited: the empty
        // list speaks of the ledger alone.
        let ledgerEmpty = appModel(Fixtures.store(health: Fixtures.healthAllWell, runs: []))
        ledgerEmpty.store.applyRunList(Fixtures.decode(RunList.self, Fixtures.ledgerRunList([])),
                                       asked: ledgerEmpty.store.beginRunList(sink: false))
        let awaitingLink = FixedLink.ready
        awaitingLink.runsSinkAwaitedSince = clock.now.addingTimeInterval(-3.2)
        ledgerEmpty.link = awaitingLink
        scenes.append(Scene(name: "runs-none-in-ledger-sink-awaited", size: windowSize,
                            view: AnyView(HoardWindow(model: ledgerEmpty, clock: clock))))

        // The week's runs on show after the day's list failed to come.
        let failedRange = Fixtures.store(health: Fixtures.healthAllWell, runs: [])
        let failedModel = appModel(failedRange)
        failedModel.runs.since = .week
        failedRange.applyRunList(Fixtures.decode(RunList.self, Fixtures.runList(Fixtures.runsAllWell)))
        failedModel.runs.since = .day
        failedModel.link = FixedLink(serve: FixedLink.ready.serve, runsError: "serve did not answer within 10s")
        scenes.append(Scene(name: "runs-other-range-shown", size: windowSize,
                            view: AnyView(HoardWindow(model: failedModel, clock: clock))))

        // The ledger's list shown while the sink has been awaited for 9
        // seconds, and after a sink that took 9.8: at the window's size,
        // and in the narrowest pane with the count at its longest.
        for (name, since, took) in [("runs-sink-awaited", clock.now.addingTimeInterval(-9.8), nil as TimeInterval?),
                                    ("runs-sink-slow", nil, 9.8)] {
            for narrow in [false, true] {
                let m = appModel(Fixtures.store(health: Fixtures.healthAllWell, runs: Fixtures.runsAllWell))
                let link = FixedLink.ready
                link.runsSinkAwaitedSince = since
                link.runsSinkTook = took
                m.link = link
                if narrow { m.runs.repo = "example" }
                scenes.append(Scene(name: narrow ? "\(name)-narrow" : name,
                                    size: narrow ? CGSize(width: 1024, height: 680) : windowSize,
                                    view: AnyView(HoardWindow(model: m, clock: clock))))
            }
        }

        // The ledger's list shown after serve could not give the sink's.
        let sinkFailed = appModel(Fixtures.store(health: Fixtures.healthAllWell, runs: Fixtures.runsAllWell))
        let failedSinkLink = FixedLink.ready
        failedSinkLink.runsSinkError = "serve answered 502: the sink's list could not be made"
        sinkFailed.link = failedSinkLink
        scenes.append(Scene(name: "runs-sink-list-failed", size: windowSize,
                            view: AnyView(HoardWindow(model: sinkFailed, clock: clock))))

        // Runs, before the first list was read.
        let unread = HoardStore()
        unread.apply(Fixtures.event("snapshot", #""health":\#(Fixtures.healthAllWell)"#))
        scenes.append(Scene(name: "runs-not-read-yet", size: windowSize,
                            view: AnyView(HoardWindow(model: appModel(unread), clock: clock))))

        // Runs, twelve minutes after the sink was lost: running runs say
        // since when.
        let staleRuns = Fixtures.store(health: Fixtures.healthAllWell, runs: Fixtures.runsAllWell)
        staleRuns.apply(Fixtures.event("disconnected", #""error":"sink \"collector\": the sink did not answer within 10s""#))
        scenes.append(Scene(name: "runs-not-live", size: windowSize,
                            view: AnyView(HoardWindow(model: appModel(staleRuns), clock: later))))

        for (name, store) in [("hoard-wrong", wrong), ("hoard-all-well", allWell)] {
            let m = appModel(store)
            m.tab = .hoard
            scenes.append(Scene(name: name, size: windowSize, view: AnyView(HoardWindow(model: m, clock: clock))))
        }

        // Renew Day Key on the Hoard tab: idle, waiting for the owner key,
        // and failed; and with the day key ended.
        for (name, state) in [("idle", RenewalPreview.idle), ("waiting", .waiting), ("failed", .failed),
                              ("failed-no-agent-named", .failedNoAgentNamed)] {
            let m = appModel(Fixtures.store(health: Fixtures.healthAllWell, runs: Fixtures.runsAllWell),
                             renewal: dayKeyRenewal(state))
            m.tab = .hoard
            scenes.append(Scene(name: "hoard-renew-\(name)", size: windowSize, view: AnyView(HoardWindow(model: m, clock: clock))))
        }
        let endedHoard = appModel(Fixtures.storeDayKeyEnded(), renewal: dayKeyRenewal(.idle))
        endedHoard.tab = .hoard
        scenes.append(Scene(name: "hoard-day-key-ended", size: windowSize, view: AnyView(HoardWindow(model: endedHoard, clock: clock))))

        // The Runs tab with the day key ended: one notice, with Renew Day Key.
        scenes.append(Scene(name: "runs-day-key-ended", size: windowSize, view: AnyView(HoardWindow(
            model: appModel(Fixtures.storeDayKeyEnded(), renewal: dayKeyRenewal(.idle)), clock: clock))))
        scenes.append(Scene(name: "runs-day-key-ended-renew-failed", size: windowSize, view: AnyView(HoardWindow(
            model: appModel(Fixtures.storeDayKeyEnded(), renewal: dayKeyRenewal(.failed)), clock: clock))))
        // serve lost, and the run list read before lacks the sink's figures
        // for the ended day key: that line carries Renew Day Key.
        let serveLostEnded = Fixtures.storeDayKeyEnded()
        serveLostEnded.serveLost("the event stream closed")
        scenes.append(Scene(name: "runs-day-key-ended-serve-lost", size: windowSize, view: AnyView(HoardWindow(
            model: appModel(serveLostEnded, renewal: dayKeyRenewal(.idle)), clock: clock))))
        // No allmyram inside Hoard: nothing offers the renewal, so the
        // command is named.
        scenes.append(Scene(name: "runs-day-key-ended-no-allmyram", size: windowSize, view: AnyView(HoardWindow(
            model: appModel(Fixtures.storeDayKeyEnded(), renewal: DayKeyRenewal(renew: nil)), clock: clock))))

        // The menu offers Renew Day Key within 8 hours of the day key's end.
        let endsSoon = Fixtures.store(health: Fixtures.healthDayKeyEndsSoon, runs: Fixtures.runsAllWell)
        scenes.append(menu("day-key-ends-soon", picture(endsSoon), renewal: dayKeyRenewal(.idle).status))
        scenes.append(menu("day-key-renewing", picture(endsSoon), renewal: dayKeyRenewal(.waiting).status))
        scenes.append(menu("day-key-renew-failed", picture(endsSoon), renewal: dayKeyRenewal(.failed).status))
        scenes.append(menu("day-key-ended", picture(Fixtures.storeDayKeyEnded()), renewal: dayKeyRenewal(.idle).status))
        scenes.append(menu("day-key-ended-no-allmyram", picture(Fixtures.storeDayKeyEnded()), renewal: .unavailable))

        let none = commandLineTool(nil)
        let noSkill = agentSkill(nil)
        let notFound = SettingsModel(path: "", environmentPATH: "/nonexistent", home: "/nonexistent",
                                     extraDirectories: ["/nonexistent"])
        scenes.append(Scene(name: "settings-not-found", size: nil,
                            view: AnyView(SettingsView(settings: notFound, commandLineTool: none, agentSkill: noSkill))))
        let badPath = SettingsModel(path: "/opt/tools/allmyram", environmentPATH: "/nonexistent", home: "/nonexistent")
        scenes.append(Scene(name: "settings-bad-path", size: nil,
                            view: AnyView(SettingsView(settings: badPath, commandLineTool: none, agentSkill: noSkill))))

        // An executable that is on every Mac stands in for the allmyram
        // inside Hoard, so the path line says it is found.
        func bundled() -> SettingsModel {
            SettingsModel(path: "", bundled: URL(fileURLWithPath: "/bin/sh"), environmentPATH: "/nonexistent", home: "/nonexistent")
        }
        let link = previewHome + "/.local/bin/allmyram"
        let inHoard = "/Applications/Hoard.app/Contents/Helpers/allmyram"
        func state(_ installed: CLILinkState.Installed = .init(kind: "link", pointsTo: inHoard, version: "v0.1.3"),
                   linksHere: Bool = true, onPath: Bool? = true, reason: String = "",
                   shadows: [CLILinkState.Shadow] = [], error: String = "") -> Result<CLILinkState, CLILinkError> {
            .success(CLILinkState(path: link, selfPath: inHoard, selfVersion: "v0.1.3", installed: installed, linksHere: linksHere,
                                  onPath: onPath, pathUnknownReason: reason, shadowedBy: shadows, changed: false, error: error))
        }
        let cliStates: [(String, Result<CLILinkState, CLILinkError>)] = [
            ("bundled", state()),
            ("cli-none", state(.init(kind: "none"), linksHere: false)),
            ("cli-broken", state(.init(kind: "broken", pointsTo: previewHome + "/Downloads/Hoard.app/Contents/Helpers/allmyram"),
                                 linksHere: false)),
            ("cli-other-link", state(.init(kind: "link", pointsTo: previewHome + "/src/allmyram/allmyram", version: "v0.1.2"),
                                     linksHere: false)),
            ("cli-file", state(.init(kind: "file", version: "v0.1.2"), linksHere: false)),
            ("cli-shadowed", state(shadows: [.init(path: "/usr/local/bin/allmyram", version: "v0.1.2")])),
            ("cli-not-on-path", state(onPath: false)),
            ("cli-path-unknown", state(onPath: nil, reason: "the login shell /bin/zsh did not answer within 5s")),
            ("cli-refused", state(.init(kind: "none"), linksHere: false,
                                  error: "Hoard is running from a temporary location macOS made because it was opened from Downloads or a disk image; move Hoard to Applications first, then open it from there")),
            ("cli-failed", .failure(CLILinkError("allmyram link-cli exited with status 3"))),
        ]
        let skillInstalled = skillState(.init(path: previewHome + "/.claude/skills/using-allmyram", kind: "installed"))
        for (name, answer) in cliStates {
            scenes.append(Scene(name: "settings-\(name)", size: nil,
                                view: AnyView(SettingsView(settings: bundled(), commandLineTool: commandLineTool(answer),
                                                           agentSkill: agentSkill(skillInstalled)))))
        }
        let claudeSkill = previewHome + "/.claude/skills/using-allmyram"
        let agentsSkill = previewHome + "/.agents/skills/using-allmyram"
        let skillStates: [(String, Result<SkillLinkState, CLILinkError>)] = [
            ("skill-none", skillState(.init(path: claudeSkill, kind: "none"), .init(path: agentsSkill, kind: "none"))),
            ("skill-outdated", skillState(.init(path: claudeSkill, kind: "outdated"))),
            ("skill-link", skillState(.init(path: claudeSkill, kind: "link", pointsTo: previewHome + "/src/allmyram/skills/using-allmyram"),
                                      .init(path: agentsSkill, kind: "installed"))),
            ("skill-other", skillState(.init(path: claudeSkill, kind: "other", moveTo: claudeSkill + ".old", error: "refused"))),
            ("skill-failed", .failure(CLILinkError("allmyram link-skill exited with status 3"))),
        ]
        for (name, answer) in skillStates {
            scenes.append(Scene(name: "settings-\(name)", size: nil,
                                view: AnyView(SettingsView(settings: bundled(), commandLineTool: commandLineTool(state()),
                                                           agentSkill: agentSkill(answer)))))
        }
        scenes += ownerKeyScenes(settings: bundled(), commandLineTool: commandLineTool(state()),
                                 agentSkill: agentSkill(skillInstalled))
        return scenes
    }

    // MARK: the owner key

    /// The setup screen, Settings' Owner Key section in each place the key
    /// can be, and the replacement sheet. Software keys in a temporary
    /// directory stand in for the Secure Enclave.
    static func ownerKeyScenes(settings: SettingsModel, commandLineTool: CommandLineToolModel,
                               agentSkill: AgentSkillModel) -> [Scene] {
        let keys = ownerKeyStores
        let owner = Fixtures.ownerKeyFingerprint
        let inHoard = Fixtures.setupState(owner: owner)
        var scenes: [Scene] = []

        // The setup screen, in the window.
        func window(_ name: String, _ ownerKey: OwnerKeyModel) {
            let m = AppModel(store: Fixtures.store(health: Fixtures.healthAllWell, runs: Fixtures.runsAllWell),
                             settings: SettingsModel(path: "", environmentPATH: nil, home: "/nonexistent"),
                             ownerKey: ownerKey)
            m.link = FixedLink.ready
            scenes.append(Scene(name: name, size: windowSize, view: AnyView(HoardWindow(model: m, clock: Fixtures.clock))))
        }
        let notSetUp = Fixtures.setupState(setUp: false)
        let idle = Fixtures.ownerKey(store: Fixtures.ownerKeyStore(in: keys), state: notSetUp)
        settle(idle) { await idle.refresh() }
        window("setup", idle)

        let working = OwnerKeyModel(store: Fixtures.ownerKeyStore(in: keys), agentSocket: Fixtures.agentSocket,
                                    state: { notSetUp }, initLaptop: { _, _ in try await never() })
        settle(working) { await working.refresh() }
        Task { await working.setUp() }
        settle(working, until: { working.workingText != nil })
        window("setup-working", working)

        let failed = Fixtures.ownerKey(store: Fixtures.ownerKeyStore(in: keys), state: notSetUp, initAnswer: .failure(CLILinkError(
            "allmyram init: the owner key did not sign: the agent refused (was the macOS prompt cancelled?)")))
        settle(failed) { await failed.refresh() }
        settle(failed) { await failed.setUp() }
        window("setup-failed", failed)

        let laptop = Laptop(notSetUp)
        let done = OwnerKeyModel(store: Fixtures.ownerKeyStore(in: keys), agentSocket: Fixtures.agentSocket, state: { laptop.state },
                                 initLaptop: { fp, _ in
            laptop.state = Fixtures.setupState(owner: fp)
            return InitOutcome(ownerFingerprint: fp, clientKeyFingerprint: "SHA256:Q0mV7c2s1Rk0p3Xr9wqgG4aZ8m1eVtYb6nHdLjUo2fA",
                               droppedRunners: [], droppedSinks: [])
        })
        settle(done) { await done.refresh() }
        settle(done) { await done.setUp() }
        window("setup-done", done)

        let second = Fixtures.ownerKey(store: nil, agent: .anotherHoard, state: notSetUp)
        settle(second) { await second.refresh() }
        window("setup-another-hoard", second)

        // Settings' section, in each place.
        func section(_ name: String, _ m: OwnerKeyModel) {
            settle(m) { await m.refresh() }
            scenes.append(Scene(name: "settings-owner-key-\(name)", size: nil, view: AnyView(
                Form { OwnerKeySection(model: m) }
                    .formStyle(.grouped)
                    .frame(width: 540)
                    .fixedSize(horizontal: false, vertical: true))))
        }
        section("unknown", OwnerKeyModel(store: Fixtures.ownerKeyStore(in: keys), agentSocket: Fixtures.agentSocket, state: {
            throw CLILinkError("allmyram setup-state: open /Users/someone/.config/allmyram/client.json: permission denied")
        }, initLaptop: { _, _ in throw CLILinkError("unused") }))
        section("not-set-up", Fixtures.ownerKey(store: Fixtures.ownerKeyStore(in: keys), state: notSetUp))
        section("in-hoard", Fixtures.ownerKey(store: Fixtures.ownerKeyStore(in: keys, owner: true), state: inHoard))
        section("in-hoard-silent", Fixtures.ownerKey(store: Fixtures.ownerKeyStore(in: keys, owner: false), state: inHoard))
        section("lost", Fixtures.ownerKey(store: Fixtures.ownerKeyStore(in: keys), state: inHoard))
        section("other-agent", Fixtures.ownerKey(store: Fixtures.ownerKeyStore(in: keys), state: Fixtures.setupState(
            socket: "/Users/someone/Library/Containers/com.maxgoedjen.Secretive.SecretAgent/Data/socket.ssh")))
        section("ssh-auth-sock", Fixtures.ownerKey(store: Fixtures.ownerKeyStore(in: keys), state: Fixtures.setupState(socket: "")))
        section("no-store", Fixtures.ownerKey(store: nil, state: inHoard))
        section("another-hoard", Fixtures.ownerKey(store: nil, agent: .anotherHoard, state: inHoard))
        section("agent-failed", Fixtures.ownerKey(store: nil, agent: .failed(
            "the agent socket's path is 110 bytes, over macOS's limit of 103: /Users/someone/Library/Application Support/Hoard/agent.sock"),
            state: inHoard))

        // The whole of Settings, with the section after the path.
        let full = Fixtures.ownerKey(store: Fixtures.ownerKeyStore(in: keys, owner: true), state: inHoard)
        settle(full) { await full.refresh() }
        scenes.append(Scene(name: "settings-with-owner-key", size: nil, view: AnyView(
            SettingsView(settings: settings, commandLineTool: commandLineTool, agentSkill: agentSkill, ownerKey: full))))

        // The replacement sheet.
        func sheet(_ name: String, _ m: OwnerKeyModel) {
            scenes.append(Scene(name: "owner-key-sheet-\(name)", size: nil,
                                view: AnyView(ReplaceOwnerKeySheet(model: m, close: {}))))
        }
        func confirmed(_ m: OwnerKeyModel) {
            settle(m) { await m.askToReplace() }
            settle(m) { await m.confirmReplace()?.value }
        }
        let refused = CLILinkError("allmyram init: the new owner key did not sign: the agent refused (was the macOS prompt cancelled?)")
        let replaceFailed = Fixtures.ownerKey(store: Fixtures.ownerKeyStore(in: keys, owner: true), state: inHoard,
                                              initAnswer: .failure(refused))
        confirmed(replaceFailed)
        sheet("failed", replaceFailed)

        // init recorded the new key, then failed: Try Again is the way out.
        let trusting = Laptop(inHoard)
        let trusted = OwnerKeyModel(store: Fixtures.ownerKeyStore(in: keys, owner: true), agentSocket: Fixtures.agentSocket,
                                    state: { trusting.state }, initLaptop: { fp, _ in
            trusting.state = Fixtures.setupState(owner: fp)
            throw CLILinkError("allmyram init: the day key did not sign: the agent refused (was the macOS prompt cancelled?)")
        })
        confirmed(trusted)
        sheet("failed-trusted", trusted)

        let replaced = Laptop(inHoard)
        let replacedModel = OwnerKeyModel(store: Fixtures.ownerKeyStore(in: keys, owner: true), agentSocket: Fixtures.agentSocket,
                                          state: { replaced.state }, initLaptop: { fp, _ in
            let old = replaced.state
            replaced.state = SetupState(setUp: true, ownerFingerprint: fp, ownerAgentSocket: Fixtures.agentSocket,
                                        runners: [], sinks: [])
            return InitOutcome(ownerFingerprint: fp, clientKeyFingerprint: "SHA256:Q0mV7c2s1Rk0p3Xr9wqgG4aZ8m1eVtYb6nHdLjUo2fA",
                               droppedRunners: old.runners, droppedSinks: old.sinks)
        })
        confirmed(replacedModel)
        sheet("done", replacedModel)

        let replacing = OwnerKeyModel(store: Fixtures.ownerKeyStore(in: keys, owner: true), agentSocket: Fixtures.agentSocket,
                                      state: { inHoard }, initLaptop: { _, _ in try await never() })
        settle(replacing) { await replacing.askToReplace() }
        replacing.confirmReplace()
        settle(replacing, until: { replacing.workingText != nil })
        sheet("working", replacing)
        return scenes
    }

    /// Where the previews' key stores are; removed once the files are written.
    static let ownerKeyStores = FileManager.default.temporaryDirectory
        .appendingPathComponent("hoard-previews-\(UUID().uuidString)")

    /// The laptop's setup as a preview's `init` leaves it.
    final class Laptop: Sendable {
        private let box: Mutex<SetupState>
        init(_ state: SetupState) { box = Mutex(state) }
        var state: SetupState {
            get { box.withLock { $0 } }
            set { box.withLock { $0 = newValue } }
        }
    }

    /// An `init` that is still waiting on the owner.
    static func never() async throws -> InitOutcome {
        try await Task.sleep(for: .seconds(86_400))
        throw CLILinkError("unused")
    }

    /// Runs `action` and the run loop until it has finished, so the scene
    /// is drawn as the model stands after it.
    static func settle(_ m: OwnerKeyModel, _ action: @escaping @MainActor () async -> Void) {
        var finished = false
        Task {
            await action()
            finished = true
        }
        settle(m, until: { finished })
    }

    static func settle(_ m: OwnerKeyModel, until: () -> Bool) {
        settleUntil("the owner key preview did not settle", until: until)
    }

    static func settleUntil(_ message: String, until: () -> Bool) {
        let deadline = Date().addingTimeInterval(5)
        while !until() {
            guard Date() < deadline else { fatalError(message) }
            RunLoop.main.run(mode: .default, before: Date().addingTimeInterval(0.005))
        }
    }

    /// The home of the made-up owner, shown as `~`.
    static let previewHome = "/Users/someone"

    /// The command-line tool section answering `answer`, or not shown for
    /// nil. It is answered before the scene is measured, so the scene is
    /// drawn at its full height.
    static func commandLineTool(_ answer: Result<CLILinkState, CLILinkError>?) -> CommandLineToolModel {
        let m = CommandLineToolModel(available: answer != nil, home: previewHome) { _, _ in
            guard let answer else { throw CLILinkError("no allmyram inside Hoard") }
            return try answer.get()
        }
        guard answer != nil else { return m }
        Task { await m.refresh() }
        let deadline = Date().addingTimeInterval(5)
        while m.lines.isEmpty || m.isWorking {
            guard Date() < deadline else { fatalError("the command-line tool preview did not answer") }
            RunLoop.main.run(until: Date().addingTimeInterval(0.01))
        }
        return m
    }

    static func skillState(_ targets: SkillLinkState.Target...) -> Result<SkillLinkState, CLILinkError> {
        .success(SkillLinkState(skill: "using-allmyram", version: "v0.1.3", targets: targets))
    }

    /// The agent skill section answering `answer`, or not shown for nil,
    /// answered before the scene is measured as `commandLineTool` is.
    static func agentSkill(_ answer: Result<SkillLinkState, CLILinkError>?) -> AgentSkillModel {
        let m = AgentSkillModel(available: answer != nil, home: previewHome) { _ in
            guard let answer else { throw CLILinkError("no allmyram inside Hoard") }
            return try answer.get()
        }
        guard answer != nil else { return m }
        Task { await m.refresh() }
        let deadline = Date().addingTimeInterval(5)
        while m.lines.isEmpty || m.isWorking {
            guard Date() < deadline else { fatalError("the agent skill preview did not answer") }
            RunLoop.main.run(until: Date().addingTimeInterval(0.01))
        }
        return m
    }

    enum RenewalPreview { case idle, waiting, failed, failedNoAgentNamed }

    /// Renew Day Key with nothing pressed, waiting for an owner key that
    /// never answers, after a renewal that failed, or after one that failed
    /// on a laptop whose setup names no agent for the owner key.
    static func dayKeyRenewal(_ state: RenewalPreview) -> DayKeyRenewal {
        switch state {
        case .idle:
            return DayKeyRenewal(renew: {})
        case .waiting:
            let gate = Gate()
            let r = DayKeyRenewal(renew: { await gate.wait() })
            r.start()
            return r
        case .failed, .failedNoAgentNamed:
            let named = state == .failed
            let r = DayKeyRenewal(renew: {
                throw DayKeyRenewalFailure(reason: "allmyram renew-day-key: the owner key's agent did not sign: the owner cancelled",
                                           setupNamesAgent: named)
            })
            r.start()
            let deadline = Date().addingTimeInterval(5)
            while r.isRenewing {
                guard Date() < deadline else { fatalError("the failed renewal preview did not finish") }
                RunLoop.main.run(until: Date().addingTimeInterval(0.01))
            }
            return r
        }
    }

    static func appModel(_ store: HoardStore, actions: FixedActions? = nil,
                         renewal: DayKeyRenewal? = nil) -> AppModel {
        let m = AppModel(store: store, settings: SettingsModel(path: "", environmentPATH: nil, home: "/nonexistent"),
                         dayKeyRenewal: renewal, actions: { actions })
        m.link = FixedLink.ready
        return m
    }

    static func render(_ scene: Scene, dark: Bool, to url: URL) throws {
        let appearance = NSAppearance(named: dark ? .darkAqua : .aqua)!
        // AppKit controls inside SwiftUI, such as the tab view's segments,
        // follow the application's appearance, not only the window's.
        NSApplication.shared.appearance = appearance
        let isWindow = scene.size != nil
        let root: AnyView
        if isWindow {
            root = AnyView(scene.view.environment(\.colorScheme, dark ? .dark : .light))
        } else {
            root = AnyView(scene.view
                .environment(\.colorScheme, dark ? .dark : .light)
                .background(Color(nsColor: .windowBackgroundColor)))
        }
        let controller = NSHostingController(rootView: root)
        let hosting = controller.view
        hosting.appearance = appearance
        let size = scene.size ?? hosting.fittingSize
        let styleMask: NSWindow.StyleMask = isWindow
            ? [.titled, .closable, .miniaturizable, .resizable, .fullSizeContentView]
            : [.borderless]
        let window = NSWindow(contentRect: CGRect(origin: .zero, size: size), styleMask: styleMask,
                              backing: .buffered, defer: false)
        window.appearance = appearance
        if isWindow {
            window.title = "Hoard"
            window.toolbarStyle = .unified
        }
        window.contentViewController = controller
        window.setContentSize(size)
        // Let SwiftUI, the toolbar and the table lay out and settle any
        // immediate .task refreshes without sleeping for a fixed wall delay.
        for _ in 0..<3 {
            window.contentView?.superview?.layoutSubtreeIfNeeded()
            hosting.layoutSubtreeIfNeeded()
            RunLoop.current.run(mode: .default, before: Date().addingTimeInterval(0.01))
        }
        window.contentView?.superview?.layoutSubtreeIfNeeded()
        hosting.layoutSubtreeIfNeeded()
        let capture = (isWindow ? window.contentView?.superview : nil) ?? hosting
        let captureSize = capture.bounds.size
        // Twice the points, as on a Retina screen.
        guard let rep = NSBitmapImageRep(bitmapDataPlanes: nil, pixelsWide: Int(captureSize.width * 2),
                                         pixelsHigh: Int(captureSize.height * 2),
                                         bitsPerSample: 8, samplesPerPixel: 4, hasAlpha: true, isPlanar: false,
                                         colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0) else {
            throw RenderError("no bitmap for \(captureSize)")
        }
        rep.size = captureSize
        appearance.performAsCurrentDrawingAppearance {
            capture.cacheDisplay(in: capture.bounds, to: rep)
        }
        // The window server paints a window's background, so cacheDisplay leaves
        // it transparent. Put the window background colour behind the capture,
        // as on screen.
        guard let flat = NSBitmapImageRep(bitmapDataPlanes: nil, pixelsWide: rep.pixelsWide,
                                          pixelsHigh: rep.pixelsHigh, bitsPerSample: 8, samplesPerPixel: 4,
                                          hasAlpha: true, isPlanar: false, colorSpaceName: .deviceRGB,
                                          bytesPerRow: 0, bitsPerPixel: 0),
              let context = NSGraphicsContext(bitmapImageRep: flat) else {
            throw RenderError("no bitmap for \(captureSize)")
        }
        // The context works in pixels until flat.size is set, so draw at full size first.
        let pixels = CGRect(x: 0, y: 0, width: rep.pixelsWide, height: rep.pixelsHigh)
        NSGraphicsContext.saveGraphicsState()
        NSGraphicsContext.current = context
        appearance.performAsCurrentDrawingAppearance {
            NSColor.windowBackgroundColor.setFill()
            pixels.fill()
        }
        rep.draw(in: pixels, from: .zero, operation: .sourceOver,
                 fraction: 1, respectFlipped: false, hints: nil)
        NSGraphicsContext.restoreGraphicsState()
        flat.size = captureSize
        guard let png = flat.representation(using: .png, properties: [:]) else { throw RenderError("no PNG") }
        try png.write(to: url)
        window.close()
    }

    struct RenderError: Error, CustomStringConvertible {
        let description: String
        init(_ d: String) { description = d }
    }
}

/// The menu as the window-style menu bar extra shows it: on a menu's
/// rounded background.
struct MenuPreview: View {
    let content: MenuContent

    var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            HStack(spacing: 6) {
                Text("Menu bar item:").foregroundStyle(.secondary)
                StatusLabel(content.badge)
                    .padding(.horizontal, 6)
                    .padding(.vertical, 2)
                    .background(RoundedRectangle(cornerRadius: 4).fill(Color.primary.opacity(0.08)))
            }
            .font(.callout)
            MenuView(content, actions: .none)
                .background(RoundedRectangle(cornerRadius: 10).fill(Color(nsColor: .controlBackgroundColor)))
                .overlay(RoundedRectangle(cornerRadius: 10).stroke(Color(nsColor: .separatorColor)))
        }
        .padding(16)
    }
}
