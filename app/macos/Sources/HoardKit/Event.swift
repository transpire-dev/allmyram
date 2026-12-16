// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation

/// One event of `allmyram watch`, as `serve` sends it on `/v1/events`: one
/// whole object, to replace what a viewer holds by key. See "Events" in
/// docs/reference/hoard-json.md.
public enum Event: Hashable, Sendable {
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

    private struct Header: Decodable { let type: String }
    private struct Snapshot: Decodable { let time: APITime; let health: Health }
    private struct RunnerBody: Decodable { let time: APITime; let runner: RunnerHealth }
    private struct RunBody: Decodable { let time: APITime; let run: Run }
    private struct Disconnected: Decodable { let time: APITime; let error: String; let sink: SinkStatus? }
    private struct Connected: Decodable { let time: APITime }

    /// Reads one event line. An unknown `type` gives `.unknown`; a known
    /// type with a body that does not fit its shape throws.
    public init(json data: Data) throws {
        let d = HoardJSON.decoder
        let type = try d.decode(Header.self, from: data).type
        switch type {
        case "snapshot":
            let b = try d.decode(Snapshot.self, from: data)
            self = .snapshot(time: b.time, health: b.health)
        case "runner":
            let b = try d.decode(RunnerBody.self, from: data)
            self = .runner(time: b.time, runner: b.runner)
        case "run":
            let b = try d.decode(RunBody.self, from: data)
            self = .run(time: b.time, run: b.run)
        case "disconnected":
            let b = try d.decode(Disconnected.self, from: data)
            self = .disconnected(time: b.time, error: b.error, sink: b.sink)
        case "connected":
            self = .connected(time: try d.decode(Connected.self, from: data).time)
        default:
            self = .unknown(type: type)
        }
    }
}
