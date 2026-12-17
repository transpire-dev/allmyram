// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import HoardKit
import Observation

/// The command-line tool section of Settings: whether `allmyram` in
/// `~/.local/bin` is the one inside Hoard, and a button to make it so. It
/// shows what `allmyram link-cli` reports.
@MainActor
@Observable
public final class CommandLineToolModel {
    /// Whether there is an `allmyram` inside Hoard to install.
    @ObservationIgnored private let available: Bool
    @ObservationIgnored private let home: String
    @ObservationIgnored private let run: @Sendable (_ check: Bool, _ replace: Bool) async throws -> CLILinkState

    /// The last answer: a state, or why there is none.
    private var result: Result<CLILinkState, CLILinkError>?
    /// Whether `link-cli` is running.
    public private(set) var isWorking = false

    /// `run` runs `allmyram link-cli` with `--check` or `--replace` as
    /// asked. `home` is shown as `~` in paths.
    public init(available: Bool, home: String,
                run: @escaping @Sendable (_ check: Bool, _ replace: Bool) async throws -> CLILinkState) {
        self.available = available
        self.home = home
        self.run = run
    }

    /// The section is shown only when Hoard has an `allmyram` inside it.
    public var isShown: Bool { available }

    public var buttonTitle: String { "Install Command-Line Tool" }

    public var lines: [NoticeLine] {
        switch result {
        case nil:
            return isWorking ? [NoticeLine(Mark(Symbols.waiting, .neutral), "Checking the allmyram command…")] : []
        case .failure(let e):
            return [NoticeLine(Mark(Symbols.wrong, .wrong), "Could not run allmyram link-cli", detail: e.description)]
        case .success(let s):
            var lines: [NoticeLine] = []
            if !s.error.isEmpty { lines.append(NoticeLine(Mark(Symbols.wrong, .wrong), s.error)) }
            lines.append(installedLine(s))
            for sh in s.shadowedBy {
                let shown = tilde(sh.path)
                let version = sh.version == Self.unknownVersion ? "version unknown" : sh.version
                // One in the owner's home is the owner's to remove.
                let remove = shown.hasPrefix("~/")
                    ? "rm ~/" + Self.shellQuoted(String(shown.dropFirst(2)))
                    : "sudo rm " + Self.shellQuoted(sh.path)
                lines.append(NoticeLine(Mark(Symbols.attention, .attention), "\(shown) (\(version)) comes first on your PATH",
                                        detail: "Remove it with: \(remove)"))
            }
            switch s.onPath {
            case true?: break
            case false?:
                let dir = tilde((s.path as NSString).deletingLastPathComponent)
                lines.append(NoticeLine(Mark(Symbols.attention, .attention), "\(dir) is not on your PATH",
                                        detail: "Add it to your PATH in ~/.zprofile (zsh) or with fish_add_path (fish), then reopen Settings."))
            case nil:
                lines.append(NoticeLine(Mark(Symbols.unknown, .neutral), "Hoard could not read your shell's PATH",
                                        detail: s.pathUnknownReason.isEmpty ? nil : s.pathUnknownReason))
            }
            return lines
        }
    }

    /// Install is offered once the state is known and the link is not
    /// already to Hoard's `allmyram`, and again after link-cli could not be
    /// run: it refuses to replace a regular file without `--replace`, so
    /// trying blind is safe.
    public var canInstall: Bool {
        guard available, !isWorking else { return false }
        switch result {
        case nil: return false
        case .failure: return true
        case .success(let s): return !s.linksHere
        }
    }

    /// Asked before installing over a regular file, which a link would
    /// replace.
    public var replaceQuestion: String? {
        guard case .success(let s)? = result, s.installed.kind == "file" else { return nil }
        return "Replace the \(Self.named(s.installed.version)) at \(tilde(s.path)) with a link to the one inside Hoard?"
    }

    /// Whether the question before replacing a regular file is up.
    public var isAskingToReplace = false

    /// The answer to `replaceQuestion` that replaces the file.
    public var replaceButtonTitle: String { "Replace" }

    /// The install button: installs, or first asks `replaceQuestion` when
    /// a regular file would be replaced.
    public func installPressed() async {
        if replaceQuestion != nil {
            isAskingToReplace = true
        } else {
            await install(replace: false)
        }
    }

    /// Asks `link-cli` what is there, changing nothing.
    public func refresh() async {
        await perform(check: true, replace: false)
    }

    /// Makes the link; `replace` to replace a regular file.
    public func install(replace: Bool) async {
        await perform(check: false, replace: replace)
    }

    private func perform(check: Bool, replace: Bool) async {
        guard available, !isWorking else { return }
        isWorking = true
        defer { isWorking = false }
        do {
            result = .success(try await run(check, replace))
        } catch let e as CLILinkError {
            result = .failure(e)
        } catch {
            result = .failure(CLILinkError(error.localizedDescription))
        }
    }

    private func installedLine(_ s: CLILinkState) -> NoticeLine {
        let at = tilde(s.path)
        switch s.installed.kind {
        case "none":
            return NoticeLine(Mark(Symbols.notFound, .neutral), "The allmyram command is not installed")
        case "broken":
            return NoticeLine(Mark(Symbols.attention, .attention), "\(at) points to an app that has moved",
                              detail: s.installed.pointsTo.map { "It points to \(tilde($0))" })
        case "link" where s.linksHere:
            let version = s.installed.version.flatMap { $0 == Self.unknownVersion ? nil : $0 } ?? s.selfVersion
            return NoticeLine(Mark(Symbols.allWell, .ok), "allmyram \(version) is installed at \(at)", detail: "from this app")
        case "link":
            return NoticeLine(Mark(Symbols.attention, .attention), "\(at) is \(Self.named(s.installed.version)) from elsewhere",
                              detail: s.installed.pointsTo.map { "It links to \(tilde($0))" })
        default:
            // "file", and any kind added later: something Hoard did not put there.
            return NoticeLine(Mark(Symbols.attention, .attention),
                              "\(at) is \(Self.named(s.installed.version)), a file rather than a link to Hoard")
        }
    }

    /// What link-cli says of a command that does not answer `version`.
    static let unknownVersion = "unknown"

    /// "allmyram v0.1.2", or "allmyram of unknown version".
    static func named(_ version: String?) -> String {
        guard let version, version != unknownVersion else { return "allmyram of unknown version" }
        return "allmyram \(version)"
    }

    private func tilde(_ path: String) -> String { Self.tilde(path, home: home) }

    /// `word` as a shell word: as it is when it is only letters, digits and
    /// `/._-`, otherwise in single quotes, each `'` in it written `'\''`.
    static func shellQuoted(_ word: String) -> String {
        let plain = Set("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789/._-")
        if !word.isEmpty && word.allSatisfy(plain.contains) { return word }
        return "'" + word.replacingOccurrences(of: "'", with: #"'\''"#) + "'"
    }

    /// `path` with the home directory shown as `~`.
    static func tilde(_ path: String, home: String) -> String {
        var home = home
        while home.count > 1 && home.hasSuffix("/") { home.removeLast() }
        if path == home { return "~" }
        if path.hasPrefix(home + "/") { return "~" + path.dropFirst(home.count) }
        return path
    }
}
