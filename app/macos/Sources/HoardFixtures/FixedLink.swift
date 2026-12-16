// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import HoardKit
import HoardUI
import Observation

/// A link to a `serve` that is not there: its state is set by hand.
@MainActor
@Observable
public final class FixedLink: ServeLink {
    public var serve: ServeUpdate?
    public var client: APIClient? { nil }
    public var runsError: String?
    public var warnings: [String]

    public init(serve: ServeUpdate?, runsError: String? = nil, warnings: [String] = []) {
        self.serve = serve
        self.runsError = runsError
        self.warnings = warnings
    }

    /// serve as it is once ready.
    public static var ready: FixedLink {
        FixedLink(serve: .ready(Fixtures.decode(Ready.self,
            #"{"listen":"127.0.0.1:49152","token":"q3Jx8m0Zr5tY1uVwB2cD4eF6gH8iJ0kL2mN4oP6qR8s","version":"v0.9.0"}"#)))
    }
}

/// Answers for the detail pane, from pages given in advance.
public final class FixedActions: RunActions, @unchecked Sendable {
    // Read and written on the main actor only, by tests and previews.
    public var pages: [OutputAnswer]
    public var cancelError: APIError?
    public private(set) var asked: [OutputCursor] = []
    public private(set) var cancelled: [String] = []

    public init(pages: [OutputAnswer] = [], cancelError: APIError? = nil) {
        self.pages = pages
        self.cancelError = cancelError
    }

    public func output(_ id: String, from cursor: OutputCursor) async throws(APIError) -> OutputAnswer {
        asked.append(cursor)
        guard !pages.isEmpty else { throw .status(404, "run \"\(id)\": no output") }
        return pages.removeFirst()
    }

    public func cancel(_ id: String) async throws(APIError) -> CancelAnswer {
        cancelled.append(id)
        if let e = cancelError { throw e }
        return Fixtures.decode(CancelAnswer.self, #"{"cancelled":true}"#)
    }
}
