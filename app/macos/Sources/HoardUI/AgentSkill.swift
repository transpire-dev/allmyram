// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import HoardKit
import Observation

/// The agent skill section of Settings: whether the using-allmyram skill
/// inside Hoard's `allmyram` is installed for coding agents, and a button to
/// install it. It shows what `allmyram link-skill` reports.
@MainActor
@Observable
public final class AgentSkillModel {
    /// Whether there is an `allmyram` inside Hoard to install from.
    @ObservationIgnored private let available: Bool
    @ObservationIgnored private let home: String
    @ObservationIgnored private let run: @Sendable (_ check: Bool) async throws -> SkillLinkState

    /// The last answer: a state, or why there is none.
    private var result: Result<SkillLinkState, CLILinkError>?
    /// Whether `link-skill` is running.
    public private(set) var isWorking = false

    /// `run` runs `allmyram link-skill`, with `--check` as asked. `home` is
    /// shown as `~` in paths.
    public init(available: Bool, home: String, run: @escaping @Sendable (_ check: Bool) async throws -> SkillLinkState) {
        self.available = available
        self.home = home
        self.run = run
    }

    /// The section is shown only when Hoard has an `allmyram` inside it.
    public var isShown: Bool { available }

    public var buttonTitle: String { "Install Agent Skill" }

    public var lines: [NoticeLine] {
        switch result {
        case nil:
            return isWorking ? [NoticeLine(Mark(Symbols.waiting, .neutral), "Checking the agent skill…")] : []
        case .failure(let e):
            return [NoticeLine(Mark(Symbols.wrong, .wrong), "Could not run allmyram link-skill", detail: e.description)]
        case .success(let s):
            return s.targets.flatMap { lines($0, version: s.version) }
        }
    }

    /// Install is offered when a target has nothing or an outdated copy,
    /// when one holds something the owner can move aside (so Install works
    /// once they have, without reopening Settings), and after link-skill
    /// could not be run: it never replaces what it did not write, so trying
    /// blind is safe.
    public var canInstall: Bool {
        guard available, !isWorking else { return false }
        switch result {
        case nil: return false
        case .failure: return true
        case .success(let s):
            return s.targets.contains { $0.kind == "none" || $0.kind == "outdated" || ($0.kind == "other" && $0.moveTo != nil) }
        }
    }

    /// Asks `link-skill` what is there, changing nothing.
    public func refresh() async {
        await perform(check: true)
    }

    /// Installs the skill.
    public func install() async {
        await perform(check: false)
    }

    private func perform(check: Bool) async {
        guard available, !isWorking else { return }
        isWorking = true
        defer { isWorking = false }
        do {
            result = .success(try await run(check))
        } catch let e as CLILinkError {
            result = .failure(e)
        } catch {
            result = .failure(CLILinkError(error.localizedDescription))
        }
    }

    private func lines(_ t: SkillLinkState.Target, version: String) -> [NoticeLine] {
        let at = CommandLineToolModel.tilde(t.path, home: home)
        switch t.kind {
        case "installed":
            // An error here is an old copy left behind after the new one
            // went in.
            let installed = NoticeLine(Mark(Symbols.allWell, .ok), "The skill is installed at \(at)", detail: "from allmyram \(version)")
            return t.error.isEmpty ? [installed] : [NoticeLine(Mark(Symbols.wrong, .wrong), t.error), installed]
        case "link":
            // A link has an error only when an install around it failed,
            // and the error says where the old copy was left.
            let link = NoticeLine(Mark(Symbols.allWell, .ok), "\(at) is a link, which Hoard leaves alone",
                                  detail: t.pointsTo.map { "It links to \(CommandLineToolModel.tilde($0, home: home))" })
            return t.error.isEmpty ? [link] : [NoticeLine(Mark(Symbols.wrong, .wrong), t.error), link]
        case "other" where t.moveTo != nil:
            // link-skill's error names full paths; this one is shorter.
            let to = CommandLineToolModel.tilde(t.moveTo ?? "", home: home)
            let move = "mv " + Self.shellWord(at) + " " + Self.shellWord(to)
            return [NoticeLine(Mark(Symbols.wrong, .wrong), "\(at) holds something Hoard will not replace",
                               detail: "It is not a copy Hoard installed, or it was changed since. To install, move it aside: \(move)")]
        case "other":
            return [NoticeLine(Mark(Symbols.wrong, .wrong), t.error.isEmpty ? "Hoard cannot use \(at)" : t.error)]
        default:
            var out: [NoticeLine] = []
            if !t.error.isEmpty { out.append(NoticeLine(Mark(Symbols.wrong, .wrong), t.error)) }
            if t.kind == "outdated" {
                out.append(NoticeLine(Mark(Symbols.attention, .attention), "\(at) has the skill from another allmyram",
                                      detail: "Install replaces it with \(version)."))
            } else {
                out.append(NoticeLine(Mark(Symbols.notFound, .neutral), "The skill is not installed at \(at)"))
            }
            return out
        }
    }

    /// `path` as a shell word, a leading `~/` left unquoted so the shell
    /// still expands it.
    static func shellWord(_ path: String) -> String {
        if path.hasPrefix("~/") { return "~/" + CommandLineToolModel.shellQuoted(String(path.dropFirst(2))) }
        return CommandLineToolModel.shellQuoted(path)
    }
}
