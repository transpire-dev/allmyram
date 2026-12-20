// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation

/// What `allmyram link-skill --json` reports: docs/reference/link-skill.md.
public struct SkillLinkState: Decodable, Sendable, Equatable {
    /// One place the skill goes.
    public struct Target: Decodable, Sendable, Equatable {
        public var path: String
        /// `none`, `installed`, `outdated`, `link` or `other`.
        public var kind: String
        /// Where a `link` points.
        public var pointsTo: String?
        /// A free path to move an `other` target to, so the skill can be
        /// installed.
        public var moveTo: String?
        /// Whether this run wrote the skill there.
        public var changed: Bool
        /// Why it refused or failed there; empty when it did not.
        public var error: String

        public init(path: String, kind: String, pointsTo: String? = nil, moveTo: String? = nil,
                    changed: Bool = false, error: String = "") {
            self.path = path
            self.kind = kind
            self.pointsTo = pointsTo
            self.moveTo = moveTo
            self.changed = changed
            self.error = error
        }
    }

    /// The skill's name.
    public var skill: String
    /// The version of the allmyram that carries it.
    public var version: String
    public var targets: [Target]

    public init(skill: String, version: String, targets: [Target]) {
        self.skill = skill
        self.version = version
        self.targets = targets
    }

    /// Whether any target was refused or failed.
    public var failed: Bool { targets.contains { !$0.error.isEmpty } }
}

/// Runs `allmyram link-skill`.
public enum SkillLink {
    /// Runs `<cli> link-skill --json`, with --check when asked. An exit of 1
    /// with a state whose targets record the failure gives that state;
    /// anything else but a state with exit 0 throws, with the last line the
    /// command wrote on stderr.
    public static func run(_ cli: URL, check: Bool) async throws -> SkillLinkState {
        try await run(cli, check: check, environment: nil)
    }

    /// `run`, with the child's environment (nil for this process's) and how
    /// long it may take.
    static func run(_ cli: URL, check: Bool, environment: [String: String]?,
                    timeout: Duration = .seconds(30)) async throws -> SkillLinkState {
        try await LinkCommand.run(cli, command: "link-skill", arguments: check ? ["--json", "--check"] : ["--json"],
                                  environment: environment, timeout: timeout) { (s: SkillLinkState) in s.failed }
    }
}
