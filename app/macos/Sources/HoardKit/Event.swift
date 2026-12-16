// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation

/// One event of `allmyram watch`, as `serve` sends it on `/v1/events`: one
/// whole object, to replace what a viewer holds by key. See "Events" in
/// docs/reference/hoard-json.md.
public enum Event: Hashable, Sendable, Decodable {
    /// Replaces the runners, the sink and the certificates.
    case snapshot(time: APITime, health: Health)
    /// Replaces the runner of that name.
    case runner(time: APITime, runner: RunnerHealth)
    /// Replaces the run of the same identity, or adds it.
    case run(time: APITime, run: Run)
    /// The stream to the sink is lost: the picture is stale.
    case disconnected(time: APITime, error: String, sink: SinkStatus?)
    /// The stream is back; a snapshot follows at once.
    case connected(time: APITime)
    /// A type this reader does not know, to be skipped.
    case unknown(type: String)

    private enum CodingKeys: String, CodingKey {
        case type, time, health, runner, run, error, sink
    }

    /// Reads one event. An unknown `type` gives `.unknown`; a known type
    /// whose body does not fit its shape throws.
    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        let type = try c.decode(String.self, forKey: .type)
        switch type {
        case "snapshot":
            self = .snapshot(time: try c.decode(APITime.self, forKey: .time),
                             health: try c.decode(Health.self, forKey: .health))
        case "runner":
            self = .runner(time: try c.decode(APITime.self, forKey: .time),
                           runner: try c.decode(RunnerHealth.self, forKey: .runner))
        case "run":
            self = .run(time: try c.decode(APITime.self, forKey: .time),
                        run: try c.decode(Run.self, forKey: .run))
        case "disconnected":
            self = .disconnected(time: try c.decode(APITime.self, forKey: .time),
                                 error: try c.decode(String.self, forKey: .error),
                                 sink: try c.decodeIfPresent(SinkStatus.self, forKey: .sink))
        case "connected":
            self = .connected(time: try c.decode(APITime.self, forKey: .time))
        default:
            self = .unknown(type: type)
        }
    }

    /// Reads one event line, as a WebSocket message carries it.
    public init(json data: Data) throws {
        self = try HoardJSON.decode(Event.self, from: data)
    }
}
