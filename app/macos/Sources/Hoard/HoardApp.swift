// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// The Hoard app: a menu bar item and a window over `allmyram serve`. It
// starts serve as a child, follows its events, and shows what HoardUI's
// view models say.

import AppKit
import HoardKit
import HoardUI
import os
import SwiftUI

@main
struct HoardApp: App {
    @NSApplicationDelegateAdaptor(AppDelegate.self) private var delegate

    var body: some Scene {
        MenuBarExtra {
            MenuContentView(model: delegate.model)
        } label: {
            BadgeLabel(model: delegate.model)
        }
        .menuBarExtraStyle(.window)

        Window("Hoard", id: HoardApp.windowID) {
            HoardWindow(model: delegate.model)
        }
        .defaultSize(width: 1280, height: 760)
        .windowToolbarStyle(.unified)
        // Edit › Find, for the output here and in a run's window.
        .commands { OutputFindCommands() }

        // A run's output in a window of its own; one per run, as opening
        // a value already shown brings its window forward.
        WindowGroup(id: RunWindowModel.sceneID, for: String.self) { $id in
            if let id {
                RunWindowView(model: delegate.model.runWindow(id))
                    .onDisappear { delegate.model.closeRunWindow(id) }
            }
        }
        .defaultSize(width: 900, height: 640)
        .windowToolbarStyle(.unified)
        // No File › New Window: a run's window opens from its run.
        .commandsRemoved()

        Settings {
            SettingsView(settings: delegate.model.settings, commandLineTool: delegate.model.commandLineTool,
                         agentSkill: delegate.model.agentSkill, ownerKey: delegate.model.ownerKey)
        }
    }

    static let windowID = "hoard"
}

/// The menu bar item. The badge is read in a view's body, which SwiftUI
/// tracks for the model's changes; read in the App's body it was not
/// redrawn as the state changed.
struct BadgeLabel: View {
    let model: AppModel
    #if DEBUG
    @Environment(\.openWindow) private var openWindow
    @State private var openedForE2E = false
    #endif

    var body: some View {
        #if DEBUG
        StatusLabel(model.badge)
            .task {
                // Debug-only hook so UI tests that do not exercise the menu
                // bar can open the Hoard window directly without waiting on
                // status-item layout. Guarded by #if DEBUG and the HOARD_E2E_
                // prefix checked by bundle.sh in release builds.
                guard !openedForE2E,
                      ProcessInfo.processInfo.environment["HOARD_E2E_OPEN_WINDOW"] == "1" else {
                    return
                }
                openedForE2E = true
                openWindow(id: HoardApp.windowID)
                NSApplication.shared.activate()
            }
        #else
        StatusLabel(model.badge)
        #endif
    }
}

/// The menu, with the app's actions.
struct MenuContentView: View {
    let model: AppModel
    @Environment(\.openWindow) private var openWindow
    @Environment(\.openSettings) private var openSettings
    @Environment(\.dismiss) private var dismiss

    var body: some View {
        Ticking(nil, every: model.runs.tickInterval(live: model.runsLive)) { clock in menu(clock) }
    }

    private func menu(_ clock: ViewClock) -> some View {
        MenuView(model.menu(clock), actions: MenuActions(
            openHoard: {
                dismiss()
                openWindow(id: HoardApp.windowID)
                NSApplication.shared.activate()
            },
            openSettings: {
                dismiss()
                openSettings()
                NSApplication.shared.activate()
            },
            showRun: { id in
                model.show(run: id)
                dismiss()
                openWindow(id: HoardApp.windowID)
                NSApplication.shared.activate()
            },
            renewDayKey: { model.dayKeyRenewal.start() },
            quit: { NSApplication.shared.terminate(nil) }
        ))
    }
}

@MainActor
final class AppDelegate: NSObject, NSApplicationDelegate {
    let model: AppModel
    private var session: HoardSession?
    /// The restart under way: each waits for the one before, so only the
    /// last setting's serve is left running, and a quit waits for them.
    private var restarting: Task<Void, Never>?
    private let notifications = Notifications()
    private var sigterm: DispatchSourceSignal?
    /// Set when the quit comes from SIGTERM: no question is asked then.
    private var quittingForSignal = false
    /// The owner key's store and agent; nil when Hoard can't keep the key,
    /// as with no allmyram inside it or when run from a translocated copy.
    private let ownerKeyHost: OwnerKeyHost?
    /// Where the key lives, and how setup-state, init and serve are run.
    private let ownerKeyPlace: OwnerKeyPlace

    private static let log = Logger(subsystem: "org.allmyram.hoard", category: "owner-key")

    static let pathKey = "allmyramPath"

    override init() {
        let env = ProcessInfo.processInfo.environment
        let bundled = AllmyramLocator.bundledCLI(in: .main)
        let settings = SettingsModel(path: UserDefaults.standard.string(forKey: Self.pathKey) ?? "",
                                     bundled: bundled,
                                     environmentPATH: env["PATH"], home: NSHomeDirectory())
        // The command installed is always the one inside Hoard, whatever
        // path serve runs from.
        let commandLineTool = CommandLineToolModel(available: bundled != nil, home: NSHomeDirectory()) { check, replace in
            guard let bundled else { throw CLILinkError("Hoard has no allmyram inside it") }
            return try await CLILink.run(bundled, check: check, replace: replace)
        }
        let agentSkill = AgentSkillModel(available: bundled != nil, home: NSHomeDirectory()) { check in
            guard let bundled else { throw CLILinkError("Hoard has no allmyram inside it") }
            return try await SkillLink.run(bundled, check: check)
        }
        // Where the owner key lives and which allmyram sets the laptop up:
        // Hoard's directory in the home, whose socket is the one the CLI
        // computes, and the default config, as serve uses.
        let place = OwnerKeyPlace.forApp(environment: env, home: NSHomeDirectory(), bundledCLI: bundled)
        ownerKeyPlace = place
        let host = place.setupCLI.map { _ in OwnerKeyHost(directory: place.directory, maker: place.maker) }
        ownerKeyHost = host
        let state: @Sendable () async throws -> SetupState = {
            guard let cli = place.setupCLI else { throw CLILinkError("Hoard has no allmyram inside it") }
            return try await SetupCommand.state(cli, config: place.config, environment: place.environment)
        }
        // The agent runs for the app's whole life. Only the Hoard serving
        // it gets the store and settles a leftover candidate; any other
        // shows where the key is and why it can't change it.
        let launched = host?.launch(state: state)
        switch launched?.started {
        case .anotherHoard?:
            Self.log.notice("Another Hoard serves the owner key; this one leaves the key alone")
        case .failed(let why)?:
            Self.log.error("The owner key agent did not start: \(why, privacy: .public)")
        case .serving?, nil:
            break
        }
        let socket = place.socket.path
        let ownerKey = OwnerKeyModel(store: launched?.store, agent: launched?.started, agentSocket: socket, state: {
            await launched?.settled.value
            return try await state()
        }, initLaptop: { fingerprint, newOwner in
            guard let cli = place.setupCLI else { throw CLILinkError("Hoard has no allmyram inside it") }
            return try await SetupCommand.initLaptop(cli, config: place.config, ownerFingerprint: fingerprint,
                                                     agentSocket: socket, newOwner: newOwner, environment: place.environment)
        })
        // The same allmyram, config and environment as init. A setup that
        // names the owner key's agent is reached wherever it is. One that
        // names none leaves the CLI to $SSH_AUTH_SOCK in Hoard's own
        // environment, which for a Hoard opened from the Finder is the agent
        // macOS gives every app, not a shell's; DayKeyRenewal says so when
        // that renewal fails.
        let dayKeyRenewal = DayKeyRenewal(renew: place.setupCLI.map { cli in
            { @Sendable in
                // A candidate key left over is settled first, as for setup-state.
                await launched?.settled.value
                try await SetupCommand.renewDayKey(cli, config: place.config, environment: place.environment)
            }
        })
        model = AppModel(store: HoardStore(), settings: settings, commandLineTool: commandLineTool, agentSkill: agentSkill,
                         ownerKey: ownerKey, dayKeyRenewal: dayKeyRenewal, runsDefaults: UserDefaults.standard)
        super.init()
        // init has rewritten client.json: serve starts again on it.
        ownerKey.onChanged = { [weak self] in self?.restart() }
        // serve's picture holds the old day key's end until it reads the
        // laptop's files again, which a live stream does only on a runner's
        // heartbeat; started again, it reads them at once.
        dayKeyRenewal.onRenewed = { [weak self] in self?.restart() }
        settings.onApply = { [weak self] path in
            UserDefaults.standard.set(path, forKey: Self.pathKey)
            self?.restart()
        }
    }

    func applicationDidFinishLaunching(_ notification: Notification) {
        // SIGTERM would end the process without the delegate's quit; route
        // it through a normal quit so serve is stopped the same way.
        // serve and what it starts still get SIGTERM's default action:
        // Process sets it back in the child (TerminationSignalTests).
        sigterm = TerminationSignal.route(on: .main) { [weak self] in
            MainActor.assumeIsolated {
                self?.quittingForSignal = true
                // Not from inside this main-queue block: terminate waits in
                // a nested run loop for the stop task, which runs on the
                // main queue and could not start until this block returned.
                RunLoop.main.perform { MainActor.assumeIsolated { NSApplication.shared.terminate(nil) } }
            }
        }

        notifications.setUp()
        restart()
        // Read once at launch even with the window closed, so a window
        // opened later shows the setup screen at once, not the runs until
        // its own read answers.
        Task { await model.ownerKey.refresh() }
    }

    /// Starts serve, or starts it again with the settings as they are now.
    private func restart() {
        let previous = restarting
        restarting = Task {
            await previous?.value
            let old = session
            session = nil
            model.link = nil
            await old?.stop()
            start()
        }
    }

    private func start() {
        var config = model.settings.configuration
        config.configPath = ownerKeyPlace.config
        // A scratch root's HOME and TMPDIR for serve too, so a real serve
        // keeps its state there; the rest of Hoard's environment, PATH
        // included, as usual.
        if let scratch = ownerKeyPlace.environment {
            config.environment = ProcessInfo.processInfo.environment
                .merging(scratch.filter { $0.key != "PATH" }) { $1 }
        }
        model.notFound = nil
        model.translocated = false
        switch ServeProcess.find(config) {
        case .failure(.notFound(let searched)):
            model.notFound = searched
            return
        case .failure(.translocated):
            model.translocated = true
            return
        default:
            break
        }
        let s = HoardSession(configuration: config, store: model.store)
        s.onNotice = { [notifications] notice in notifications.post(notice) }
        session = s
        model.link = s
        s.start()
    }

    func applicationShouldTerminate(_ sender: NSApplication) -> NSApplication.TerminateReply {
        if notifications.asking && !quittingForSignal && !confirmQuitWhileAsking() {
            return .terminateCancel
        }
        // A signature waiting on the owner fails now rather than hang, and
        // the socket and lock are released for the next Hoard.
        ownerKeyHost?.stop()
        let pending = restarting
        Task {
            await pending?.value
            await session?.stop()
            sender.reply(toApplicationShouldTerminate: true)
        }
        return .terminateLater
    }

    /// Quitting while macOS asks whether Hoard may notify leaves it unable
    /// to, with no second question; the owner is told and decides.
    private func confirmQuitWhileAsking() -> Bool {
        let alert = NSAlert()
        alert.messageText = "Hoard is waiting for your answer about notifications"
        alert.informativeText = "If you quit now, macOS turns Hoard's notifications off and does not ask again. You can turn them on later in System Settings › Notifications."
        alert.addButton(withTitle: "Keep Running")
        alert.addButton(withTitle: "Quit Anyway")
        NSApplication.shared.activate()
        return alert.runModal() == .alertSecondButtonReturn
    }
}
