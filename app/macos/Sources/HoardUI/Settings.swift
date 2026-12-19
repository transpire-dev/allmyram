// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import HoardKit
import Observation

/// Where the app looks for `allmyram`.
public enum AllmyramLocator {
    /// Looked in after the PATH. An app started from the Finder gets a
    /// short PATH, without the places `allmyram` is usually installed.
    public static let extraDirectories = ["~/.local/bin", "/usr/local/bin", "/opt/homebrew/bin"]

    /// The PATH, then the extra directories it lacks, `~` expanded.
    public static func searchPath(environmentPATH: String?, home: String,
                                  extra: [String] = extraDirectories) -> String {
        var dirs = (environmentPATH ?? "").split(separator: ":").map(String.init).filter { !$0.isEmpty }
        for d in extra {
            let full = expand(d, home: home)
            if !dirs.contains(full) { dirs.append(full) }
        }
        return dirs.joined(separator: ":")
    }

    /// The `allmyram` inside the app bundle, when it is there and can be run.
    public static func bundledCLI(in bundle: Bundle) -> URL? {
        let url = bundle.bundleURL.appendingPathComponent("Contents/Helpers/allmyram")
        return FileManager.default.isExecutableFile(atPath: url.path) ? url : nil
    }

    /// How to start `serve`: from `setting` when the owner set a path, else
    /// the `bundled` one, else by searching.
    public static func configuration(setting: String, bundled: URL?, environmentPATH: String?, home: String,
                                     extra: [String] = extraDirectories) -> ServeConfiguration {
        let path = setting.trimmingCharacters(in: .whitespaces)
        if !path.isEmpty {
            return ServeConfiguration(executable: URL(fileURLWithPath: expand(path, home: home)))
        }
        if let bundled {
            return ServeConfiguration(executable: bundled)
        }
        return ServeConfiguration(searchPath: searchPath(environmentPATH: environmentPATH, home: home, extra: extra))
    }

    static func expand(_ path: String, home: String) -> String {
        if path == "~" { return home }
        if path.hasPrefix("~/") { return home + path.dropFirst(1) }
        return path
    }
}

/// The Settings pane: one setting, the path to `allmyram`.
@MainActor
@Observable
public final class SettingsModel {
    /// What the field holds.
    public var path: String
    /// The setting in use.
    public private(set) var applied: String

    @ObservationIgnored private let bundled: URL?
    @ObservationIgnored private let environmentPATH: String?
    @ObservationIgnored private let home: String
    @ObservationIgnored private let extra: [String]
    @ObservationIgnored public var onApply: (@MainActor (String) -> Void)?

    /// `extraDirectories` are looked in after the PATH; tests and
    /// previews give their own, so what this Mac has installed does not
    /// matter.
    public init(path: String, bundled: URL? = nil, environmentPATH: String?, home: String,
                extraDirectories: [String] = AllmyramLocator.extraDirectories) {
        self.path = path
        self.applied = path
        self.bundled = bundled
        self.environmentPATH = environmentPATH
        self.home = home
        self.extra = extraDirectories
    }

    public var configuration: ServeConfiguration {
        AllmyramLocator.configuration(setting: applied, bundled: bundled, environmentPATH: environmentPATH, home: home, extra: extra)
    }

    /// What the field's path would find, in words, with a mark.
    public var status: NoticeLine {
        let c = AllmyramLocator.configuration(setting: path, bundled: bundled, environmentPATH: environmentPATH, home: home, extra: extra)
        let searched = path.trimmingCharacters(in: .whitespaces).isEmpty
        switch ServeProcess.find(c) {
        case .success(let url):
            let text = !searched ? "This file can be run"
                : bundled != nil ? "Using the allmyram inside Hoard" : "Found allmyram"
            return NoticeLine(Mark(Symbols.allWell, .ok), text, detail: url.path)
        case .failure(.notFound(let searched)):
            return NoticeLine(Mark(Symbols.notFound, .attention), "allmyram was not found",
                              detail: Verdicts.lookedIn(searched))
        case .failure(.notExecutable(let path)):
            return NoticeLine(Mark(Symbols.wrong, .wrong), "Not an executable file", detail: path)
        case .failure(.translocated):
            return NoticeLine(Mark(Symbols.attention, .attention), "Hoard must be moved to Applications",
                              detail: Verdicts.moveHoard)
        }
    }

    /// Shown in the empty field.
    public let placeholder = "/usr/local/bin/allmyram"

    /// Under the field: what Hoard runs with no path set, and why to set
    /// one.
    public var footer: String {
        if bundled != nil {
            return "With no path set, Hoard uses the allmyram inside it.\nSet a path here to use another one."
        }
        return "With no path set, Hoard looks on \(Verdicts.searchedPlaces)\n"
            + "An app started from the Finder has a short PATH, so set the path here if allmyram is somewhere else."
    }

    /// The button that drops the set path: back to the bundled allmyram, or
    /// to searching when there is none.
    public var defaultButtonTitle: String { bundled != nil ? "Use Default" : "Search Instead" }

    /// Apply is offered once the field differs from the setting in use.
    public var canApply: Bool { normalized(path) != normalized(applied) }

    public func apply() {
        path = normalized(path)
        applied = path
        onApply?(applied)
    }

    /// The default button is offered while a path is set or typed.
    public var canUseSearch: Bool { !normalized(path).isEmpty || !normalized(applied).isEmpty }

    /// Back to the default: the bundled allmyram, else searching the PATH
    /// and the usual places.
    public func useSearch() {
        path = ""
        if canApply { apply() }
    }

    private func normalized(_ s: String) -> String { s.trimmingCharacters(in: .whitespaces) }
}
