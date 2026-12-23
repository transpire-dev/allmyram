// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
@testable import HoardKit

/// JSON written by hand in the shapes of docs/reference/hoard-json.md and
/// the serve contract. Hosts are alpha, bravo and charlie; the sink is
/// collector. Some carry fields no reader knows, which must be ignored.
enum Fixture {
    static let endedRun = #"""
    {"key":"k-ended","run_id":"r-00000000000000e1","runner":"alpha","state":"ended",
     "submitted":"2026-12-15T13:00:00.000000001Z","started":"2026-12-15T13:00:01.5Z","ended":"2026-12-15T13:10:01.000000000Z",
     "submit":{"repo_path":"/src/example","repo_key":"0123abcd","origin":"git@example.org:team/example.git","branch":"main",
               "snapshot":"s-1","service":"app","compose_files":["compose.yaml"],"image":"golang:1.27",
               "entrypoint":[],"command":["just","check"],"services":[{"name":"db","image":"postgres:17"}],
               "limits":{"memory_bytes":4294967296,"cpu_millis":4000,"pids":1024},"time_limit_seconds":3600,"gpu":true,
               "client_version":"v0.9.0","a_field_from_later":1},
     "end":{"state":"exited","reason":"Error","exit_code":3,"detail":"tests failed","from":"sink",
            "usage":{"memory_peak_bytes":104857600,"cpu_seconds":42.5,
                     "discarded":{"tmp_peak_bytes":1024,"overlay_peak_bytes":2048,"largest":[{"path":"/tmp/x","bytes":1024,"memory":true}],"largest_truncated":true}},
            "sink":{"created":"2026-12-15T13:00:01.000000000Z","finished":"2026-12-15T13:10:01.000000000Z","memory_limit_bytes":4294967296,
                    "reserved_gib_minutes":40,"core_minutes":0.7}},
     "duration_seconds":600,"peak_memory_bytes":104857600,"another_new_field":{"x":[1,2]}}
    """#

    static let runningElsewhere = #"""
    {"run_id":"r-0000000000000001","runner":"alpha","state":"running","elsewhere":true,
     "live":{"seen":"2026-12-15T14:06:59.850000000Z","age_seconds":0.4,"memory_bytes":1048576,"cpu_seconds":12.5}}
    """#

    static let noReply = #"""
    {"key":"k-noreply","state":"no_reply","submitted":"2026-12-15T12:00:00.000000000Z",
     "submit":{"repo_path":"/src/example","repo_key":"0123abcd","snapshot":"s-2","image":"golang:1.27",
               "command":["go","test"],"limits":{"memory_bytes":1,"cpu_millis":1,"pids":1},"client_version":"v0.9.0"}}
    """#

    static let runList = """
    {"runs":[\(runningElsewhere),\(endedRun),\(noReply)],
     "ledger":{"skipped_lines":2,"unread_files":["2026-W50.jsonl.zst"],"cache_error":"disk full"},
     "sink":{"name":"collector","asked":true,"answered":false,"day_key_busy":true,
             "error":"the day key is in use by another allmyram process, which may be waiting for you to approve a signature"}}
    """

    static func runner(_ name: String, state: String?, activeRunIds: [String] = [], age: Double = 0.4,
                       heartbeat: String = "2026-12-15T14:06:59.850000000Z") -> String {
        let st = state.map { "\"\($0)\"" } ?? "null"
        let active = activeRunIds.map { #"{"run_id":"\#($0)","memory_bytes":1048576,"cpu_seconds":12.5}"# }
            .joined(separator: ",")
        return #"""
        {"name":"\#(name)","state":\#(st),"last_heartbeat":"\#(heartbeat)","age_seconds":\#(age),
         "hoardable_bytes":8589934592,"active_runs":[\#(active)],
         "host_cert":{"expires":"2027-01-14T00:00:00.000000000Z","days_left":29}}
        """#
    }

    static func health(verdict: String? = "attention", problems: [String] = ["bravo's certificate expires in 3 days"],
                       runners: [String]? = nil) -> String {
        let rs = runners ?? [runner("alpha", state: "up", activeRunIds: ["r-0000000000000001"]),
                             runner("bravo", state: "quiet")]
        let level = verdict == "wrong" ? "wrong" : "attention"
        let v = verdict.map { #","verdict":"\#($0)","problems":["# + problems.map { #"{"level":"\#(level)","text":"\#($0)"}"# }.joined(separator: ",") + "]" } ?? ""
        return #"""
        {"time":"2026-12-15T14:07:00.250000000Z","runners":[\#(rs.joined(separator: ","))],
         "sink":{"name":"collector","asked":true,"answered":true,"day_key_busy":false,
                 "host_cert":{"expires":"2027-01-14T00:00:00.000000000Z","days_left":29}},
         "laptop":{"day_key":{"expires":"2026-12-16T09:00:00.000000000Z","days_left":0},
                   "client_cert":{"expires":null,"days_left":null}}\#(v)}
        """#
    }

    static func event(_ type: String, _ body: String = "") -> String {
        let rest = body.isEmpty ? "" : "," + body
        return #"{"type":"\#(type)","time":"2026-12-15T14:07:00.250000000Z"\#(rest)}"#
    }

    static func snapshot(_ health: String = health()) -> String { event("snapshot", #""health":\#(health)"#) }
    static func runnerEvent(_ runner: String) -> String { event("runner", #""runner":\#(runner)"#) }
    static func runEvent(_ run: String) -> String { event("run", #""run":\#(run)"#) }
    static let disconnected = event("disconnected", #""error":"the laptop has no sink","sink":{"asked":false,"answered":false,"day_key_busy":false,"skipped":"the laptop has no sink"}"#)
    static let connected = event("connected")

    /// A run of this laptop's, in the given state, with an ending when
    /// `reason` is given.
    /// `usual` and `overdueAt` give its usual time, with a start at
    /// 13:00:10.
    static func ownRun(key: String, runId: String? = nil, state: String, reason: String? = nil, exitCode: Int = 0,
                       duration: Double? = nil, live: Bool = false, usual: Double? = nil, overdueAt: String? = nil) -> String {
        var fields = [#""key":"\#(key)""#, #""runner":"alpha""#, #""state":"\#(state)""#,
                      #""submitted":"2026-12-15T13:00:00.000000000Z""#]
        if let runId { fields.append(#""run_id":"\#(runId)""#) }
        if usual != nil || overdueAt != nil { fields.append(#""started":"2026-12-15T13:00:10.000000000Z""#) }
        if let usual { fields.append(#""usual_seconds":\#(usual)"#) }
        if let overdueAt { fields.append(#""overdue_at":"\#(overdueAt)""#) }
        if let reason {
            fields.append(#""end":{"state":"exited","reason":"\#(reason)","exit_code":\#(exitCode),"from":"client"}"#)
            fields.append(#""ended":"2026-12-15T13:10:00.000000000Z""#)
        }
        if let duration { fields.append(#""duration_seconds":\#(duration)"#) }
        if live {
            fields.append(#""live":{"seen":"2026-12-15T14:06:59.850000000Z","age_seconds":0.4,"memory_bytes":1,"cpu_seconds":1}"#)
        }
        return "{" + fields.joined(separator: ",") + "}"
    }

    /// A run list of these rows, whose sink answered.
    static func list(_ rows: String...) -> String {
        #"{"runs":[\#(rows.joined(separator: ","))],"ledger":{"skipped_lines":0,"unread_files":[]},"sink":{"name":"collector","asked":true,"answered":true,"day_key_busy":false}}"#
    }

    /// A run list of these rows from the ledger alone, as `sink=0` gives.
    static func ledgerList(_ rows: String...) -> String {
        #"{"runs":[\#(rows.joined(separator: ","))],"ledger":{"skipped_lines":0,"unread_files":[]},"sink":{"name":"collector","asked":false,"answered":false,"day_key_busy":false,"skipped":"not asked (--no-sink)"}}"#
    }

    static func decode<T: Decodable>(_ type: T.Type, _ json: String) throws -> T {
        try HoardJSON.decode(type, from: Data(json.utf8))
    }
}

func wrongs(_ texts: String...) -> [Problem] { texts.map { Problem(level: .wrong, text: $0) } }
func attentions(_ texts: String...) -> [Problem] { texts.map { Problem(level: .attention, text: $0) } }
