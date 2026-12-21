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

    var body: some View {
        StatusLabel(model.badge)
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
    private var ownerKeyStart: Task<Void, Never>?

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
        // The owner key lives in Hoard's directory; the agent's socket there
        // is the one the CLI computes. Serve runs with the default config,
        // so setup-state and init do too.
        let hoardDirectory = OwnerKeyHost.directory(home: NSHomeDirectory())
        let host: OwnerKeyHost? = switch bundled.map({ ServeProcess.find(ServeConfiguration(executable: $0)) }) {
        case .success?: OwnerKeyHost(directory: hoardDirectory, maker: EnclaveKeyMaker())
        default: nil
        }
        ownerKeyHost = host
        let socket = hoardDirectory.appendingPathComponent("agent.sock").path
        let ownerKey = OwnerKeyModel(store: host?.store, agentSocket: socket, state: {
            guard let bundled else { throw CLILinkError("Hoard has no allmyram inside it") }
            return try await SetupCommand.state(bundled, config: nil)
        }, initLaptop: { fingerprint, newOwner in
            guard let bundled else { throw CLILinkError("Hoard has no allmyram inside it") }
            return try await SetupCommand.initLaptop(bundled, config: nil, ownerFingerprint: fingerprint,
                                                     agentSocket: socket, newOwner: newOwner)
        })
        model = AppModel(store: HoardStore(), settings: settings, commandLineTool: commandLineTool, agentSkill: agentSkill,
                         ownerKey: ownerKey)
        super.init()
        // init has rewritten client.json: serve starts again on it.
        ownerKey.onChanged = { [weak self] in self?.restart() }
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
        startOwnerKey()
    }

    /// Starts the owner key's agent for the app's whole life, settling a
    /// replacement a quit interrupted, then reads where the key is. A Hoard
    /// that can't serve the key still shows where it is.
    private func startOwnerKey() {
        let host = ownerKeyHost
        let bundled = AllmyramLocator.bundledCLI(in: .main)
        ownerKeyStart = Task {
            if let host, let bundled {
                switch await host.start(state: { try await SetupCommand.state(bundled, config: nil) }) {
                case .serving:
                    break
                case .anotherHoard:
                    Self.log.notice("Another Hoard serves the owner key; this one does not start its agent")
                case .failed(let why):
                    Self.log.error("The owner key agent did not start: \(why, privacy: .public)")
                }
            }
            await model.ownerKey.refresh()
        }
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
        let config = model.settings.configuration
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
        ownerKeyStart?.cancel()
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
