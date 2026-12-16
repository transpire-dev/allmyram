// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation

/// SIGTERM routed to a handler, so the app quits as it does from its menu
/// and stops `serve` the same way.
public enum TerminationSignal {
    /// Calls `handler` on `queue` for each SIGTERM; the process no longer
    /// ends on it. Keep the source: it stops when released.
    public static func route(on queue: DispatchQueue, _ handler: @escaping @Sendable () -> Void) -> DispatchSourceSignal {
        // A dispatch source only watches a signal; its default action, to
        // end the process, must be taken away first.
        signal(SIGTERM, SIG_IGN)
        let source = DispatchSource.makeSignalSource(signal: SIGTERM, queue: queue)
        source.setEventHandler(handler: handler)
        source.resume()
        return source
    }
}
