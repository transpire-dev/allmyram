// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// A made-up hoard, written by hand in the shapes of
// docs/reference/hoard-json.md, for the view models' tests and the
// previews. Runners are alpha, bravo and charlie; the sink is collector;
// repositories live under /src. The clock stands at 14:07:00 UTC on
// 2026-12-15.

import Foundation
import HoardKit
import HoardUI

public enum Fixtures {
    /// The fixtures' "now".
    public static let now = APITime(nanosecondsSinceEpoch: 1_797_343_620_000_000_000)

    /// The clock the fixtures are drawn with: their now, in UTC.
    public static let clock = ViewClock(now: now.date, timeZone: TimeZone(identifier: "UTC")!)

    /// A time on the fixtures' day, as the API writes it: `t("13:55")`.
    public static func t(_ hhmm: String, day: Int = 15, month: Int = 12, year: Int = 2026) -> String {
        let parts = hhmm.split(separator: ":")
        let s = parts.count > 2 ? String(parts[2]) : "00"
        return String(format: "%04d-%02d-%02dT%@:%@:%@.000000000Z", year, month, day, String(parts[0]), String(parts[1]), s)
    }

    public static let gib: Int64 = 1 << 30
    public static let mib: Int64 = 1 << 20

    // MARK: runners

    public static func cert(_ expires: String?, daysLeft: Int?) -> String {
        guard let expires, let daysLeft else { return #"{"expires":null,"days_left":null}"# }
        return #"{"expires":"\#(expires)","days_left":\#(daysLeft)}"#
    }

    public static let longCert = cert(t("00:00", day: 14, month: 1, year: 2027), daysLeft: 29)

    public static func runner(_ name: String, state: String?, lastHeartbeat: String? = t("14:06:59"), age: Double? = 1,
                              hoardable: Int64? = 41 << 30, available: Int64?? = nil, active: [(String, Int64, Double)] = [],
                              hostCert: String = longCert) -> String {
        // `available` left out is the same as `hoardable`; .some(nil) is a
        // runner too old to say.
        let left = available ?? hoardable
        func q(_ s: String?) -> String { s.map { "\"\($0)\"" } ?? "null" }
        let runs = active.map { #"{"run_id":"\#($0.0)","memory_bytes":\#($0.1),"cpu_seconds":\#($0.2)}"# }
            .joined(separator: ",")
        return #"""
        {"name":"\#(name)","state":\#(q(state)),"last_heartbeat":\#(q(lastHeartbeat)),"age_seconds":\#(age.map { String($0) } ?? "null"),
         "hoardable_bytes":\#(hoardable.map { String($0) } ?? "null"),"available_for_jobs_bytes":\#(left.map { String($0) } ?? "null"),
         "active_runs":[\#(runs)],"host_cert":\#(hostCert)}
        """#
    }

    /// The laptop's day key and client certificate end at `dayKeyEnds`.
    public static func health(verdict: String, problems: [(String, String)], runners: [String],
                              sinkAnswered: Bool = true, sinkError: String? = nil, sinkCert: String = longCert,
                              sinkDayKeyEnded: Bool = false, dayKeyEnds: (String, Int) = (t("09:00", day: 16), 0)) -> String {
        let ps = problems.map { #"{"level":"\#($0.0)","text":"\#($0.1)"}"# }.joined(separator: ",")
        let err = sinkError.map { #","error":"\#($0)""# } ?? ""
        let ended = sinkDayKeyEnded ? #","day_key_problem":"ended""# : ""
        let day = cert(dayKeyEnds.0, daysLeft: dayKeyEnds.1)
        return #"""
        {"time":"\#(t("14:07"))","verdict":"\#(verdict)","problems":[\#(ps)],"runners":[\#(runners.joined(separator: ","))],
         "sink":{"name":"collector","asked":true,"answered":\#(sinkAnswered),"day_key_busy":false\#(ended)\#(err),"host_cert":\#(sinkCert)},
         "laptop":{"day_key":\#(day),"client_cert":\#(day)}}
        """#
    }

    /// The words serve gives when the day key has ended: the CLI's, for a
    /// terminal.
    public static let dayKeyEndedError = "the day key has expired; run an allmyram command at a terminal to renew it (or run `allmyram renew-day-key`)"

    /// As all well, but the day key ends at 18:00, within the 8 hours in
    /// which the menu offers to renew it.
    public static let healthDayKeyEndsSoon = health(verdict: "ok", problems: [], runners: [
        runner("alpha", state: "up", active: alphaActive),
        runner("bravo", state: "quiet", lastHeartbeat: t("14:02"), age: 300, hoardable: nil),
        runner("charlie", state: "up", hoardable: 12 << 30, active: charlieActive),
    ], dayKeyEnds: (t("18:00"), 0))

    /// The day key ended at 09:00, so serve could not ask the sink: what
    /// `GET /v1/hoard` gives then.
    public static let healthDayKeyEnded = health(verdict: "attention", problems: [
        ("attention", "the sink did not answer: " + dayKeyEndedError),
    ], runners: [
        runner("alpha", state: nil, lastHeartbeat: nil, age: nil, hoardable: nil),
        runner("bravo", state: nil, lastHeartbeat: nil, age: nil, hoardable: nil),
        runner("charlie", state: nil, lastHeartbeat: nil, age: nil, hoardable: nil),
    ], sinkAnswered: false, sinkError: dayKeyEndedError, sinkDayKeyEnded: true, dayKeyEnds: (t("09:00"), -1))

    // The runs alpha's heartbeat lists in every state but wrong.
    static let alphaActive: [(String, Int64, Double)] = [("r-00000000000000a1", 3_435_973_837, 1520), ("r-00000000000000a2", 512 << 20, 95)]
    static let charlieActive: [(String, Int64, Double)] = [("r-00000000000000e1", 2 << 30, 610)]

    /// alpha up running two, bravo asleep, charlie up running one from
    /// elsewhere; nothing wrong.
    public static let healthAllWell = health(verdict: "ok", problems: [], runners: [
        runner("alpha", state: "up", active: alphaActive),
        runner("bravo", state: "quiet", lastHeartbeat: t("14:02"), age: 300, hoardable: nil),
        runner("charlie", state: "up", hoardable: 12 << 30, active: charlieActive),
    ])

    /// As all well, but alpha's certificate ends in 3 days.
    public static let healthAttention = health(verdict: "attention", problems: [
        ("attention", "alpha's certificate expires in 3 days"),
    ], runners: [
        runner("alpha", state: "up", active: alphaActive, hostCert: cert(t("20:00", day: 18), daysLeft: 3)),
        runner("bravo", state: "quiet", lastHeartbeat: t("14:02"), age: 300, hoardable: nil),
        runner("charlie", state: "up", hoardable: 12 << 30, active: charlieActive),
    ])

    /// charlie lost with a run in flight, bravo's certificate ended, and the
    /// sink's ends in 5 days.
    public static let healthWrong = health(verdict: "wrong", problems: [
        ("wrong", "charlie is lost, with 1 run in flight when last seen 13:58 UTC"),
        ("wrong", "bravo's certificate expired 2026-12-12 09:00 UTC"),
        ("attention", "the sink collector's certificate expires in 5 days"),
    ], runners: [
        runner("alpha", state: "up", active: alphaActive),
        runner("bravo", state: "quiet", lastHeartbeat: t("14:02"), age: 300, hoardable: nil,
               hostCert: cert(t("09:00", day: 12), daysLeft: -4)),
        runner("charlie", state: "lost", lastHeartbeat: t("13:58"), age: 540, hoardable: 12 << 30,
               active: [("r-00000000000000c9", 7 << 30, 2210)]),
    ], sinkCert: cert(t("12:00", day: 20), daysLeft: 5))

    // MARK: runs

    public static func submit(repo: String, command: [String], image: String = "golang:1.27",
                              memory: Int64 = 8 << 30, cpuMillis: Int64 = 4000) -> String {
        let cmd = command.map { "\"\($0)\"" }.joined(separator: ",")
        return #"""
        {"repo_path":"/src/\#(repo)","repo_key":"3b18e512dba79e4c8300dd08aeb37f8e728b8dad",
         "origin":"git@example.org:team/\#(repo).git","branch":"main","snapshot":"9fceb02d0ae598e95dc970b74767f19372d61af8",
         "image":"\#(image)","command":[\#(cmd)],"limits":{"memory_bytes":\#(memory),"cpu_millis":\#(cpuMillis),"pids":1024},
         "time_limit_seconds":3600,"client_version":"v0.9.0"}
        """#
    }

    public static func end(reason: String, exitCode: Int, detail: String? = nil, peak: Int64, cpu: Double,
                           from: String = "client", created: String? = nil, finished: String? = nil) -> String {
        let d = detail.map { #","detail":"\#($0)""# } ?? ""
        var sink = ""
        if from == "sink", let created, let finished {
            sink = #","sink":{"created":"\#(created)","finished":"\#(finished)","memory_limit_bytes":8589934592,"used_gib_minutes":41.5,"reserved_gib_minutes":88,"core_minutes":36.2}"#
        }
        let state = from == "client" ? #""state":"Exited","# : ""
        return #"""
        {\#(state)"reason":"\#(reason)","exit_code":\#(exitCode)\#(d),"from":"\#(from)",
         "usage":{"memory_peak_bytes":\#(peak),"cpu_seconds":\#(cpu),
                  "discarded":{"tmp_peak_bytes":\#(120 << 20),"overlay_peak_bytes":\#(1 << 30)}}\#(sink)}
        """#
    }

    public static let runRunningCheck = #"""
    {"key":"k-check","run_id":"r-00000000000000a1","runner":"alpha","state":"running",
     "submitted":"\#(t("13:54:58"))","started":"\#(t("13:55"))","submit":\#(submit(repo: "example", command: ["just", "check"])),
     "live":{"seen":"\#(t("14:06:59"))","age_seconds":1,"memory_bytes":3435973837,"cpu_seconds":1520},"duration_seconds":720}
    """#

    public static let runRunningTest = #"""
    {"key":"k-test","run_id":"r-00000000000000a2","runner":"alpha","state":"running",
     "submitted":"\#(t("14:04:58"))","started":"\#(t("14:05"))","submit":\#(submit(repo: "toolkit", command: ["just", "test-linux"])),
     "live":{"seen":"\#(t("14:06:59"))","age_seconds":1,"memory_bytes":536870912,"cpu_seconds":95},"duration_seconds":120}
    """#

    /// Running for 36m, on a command that usually takes 2m on bravo: past
    /// its usual time since 13:38, its start plus the 5-minute floor.
    public static let runRunningLong = #"""
    {"key":"k-e2e","run_id":"r-00000000000000a3","runner":"bravo","state":"running",
     "submitted":"\#(t("13:30:58"))","started":"\#(t("13:31"))","submit":\#(submit(repo: "example", command: ["just", "app-e2e"])),
     "live":{"seen":"\#(t("14:06:59"))","age_seconds":1,"memory_bytes":1073741824,"cpu_seconds":410},"duration_seconds":2160,
     "usual_seconds":124.5,"overdue_at":"\#(t("13:38:04"))"}
    """#

    public static let runElsewhere = #"""
    {"run_id":"r-00000000000000e1","runner":"charlie","state":"running","elsewhere":true,
     "live":{"seen":"\#(t("14:06:59"))","age_seconds":1,"memory_bytes":2147483648,"cpu_seconds":610}}
    """#

    public static let runFailed = #"""
    {"key":"k-fail","run_id":"r-00000000000000f1","runner":"charlie","state":"ended",
     "submitted":"\#(t("13:19:58"))","started":"\#(t("13:20"))","ended":"\#(t("13:31:12"))",
     "submit":\#(submit(repo: "example", command: ["go", "test", "./..."])),
     "end":\#(end(reason: "Error", exitCode: 1, peak: 6_871_947_674, cpu: 2412.5, from: "sink", created: t("13:20"), finished: t("13:31:12"))),
     "duration_seconds":672,"peak_memory_bytes":6871947674}
    """#

    public static let runPassed = #"""
    {"key":"k-pass","run_id":"r-00000000000000b2","runner":"alpha","state":"ended",
     "submitted":"\#(t("12:39:58"))","started":"\#(t("12:40"))","ended":"\#(t("12:48:30"))",
     "submit":\#(submit(repo: "webshop", command: ["npm", "test"], image: "node:24")),
     "end":\#(end(reason: "Completed", exitCode: 0, peak: 2_254_857_830, cpu: 801)),
     "duration_seconds":510,"peak_memory_bytes":2254857830}
    """#

    public static let runCancelled = #"""
    {"key":"k-bench","run_id":"r-00000000000000b3","runner":"bravo","state":"ended",
     "submitted":"\#(t("10:59:58"))","started":"\#(t("11:00"))","ended":"\#(t("11:25:04"))",
     "submit":\#(submit(repo: "example", command: ["just", "bench", "--count", "10"])),
     "end":\#(end(reason: "Cancelled", exitCode: -1, peak: 9_663_676_416, cpu: 5822)),
     "duration_seconds":1504,"peak_memory_bytes":9663676416}
    """#

    public static let runOutOfMemory = #"""
    {"key":"k-oom","run_id":"r-00000000000000b4","runner":"charlie","state":"ended",
     "submitted":"\#(t("10:01:58"))","started":"\#(t("10:02"))","ended":"\#(t("10:10:41"))",
     "submit":\#(submit(repo: "toolkit", command: ["make", "all"], memory: 16 << 30)),
     "end":\#(end(reason: "OOMKilled", exitCode: 137, detail: "the job used all 16 GiB it was given", peak: 17_179_869_184, cpu: 1904)),
     "duration_seconds":521,"peak_memory_bytes":17179869184}
    """#

    public static let runNoReply = #"""
    {"key":"k-lint","state":"no_reply","submitted":"\#(t("09:30"))",
     "submit":\#(submit(repo: "example", command: ["just", "lint"]))}
    """#

    /// In the wrong state: charlie's run, unknown since 13:58.
    public static let runUnknown = #"""
    {"key":"k-build","run_id":"r-00000000000000c9","runner":"charlie","state":"unknown",
     "submitted":"\#(t("13:40"))","started":"\#(t("13:40:02"))","submit":\#(submit(repo: "webshop", command: ["npm", "run", "build"], image: "node:24")),
     "live":{"seen":"\#(t("13:58"))","age_seconds":540,"memory_bytes":7516192768,"cpu_seconds":2210}}
    """#

    public static func runList(_ runs: [String], sinkAnswered: Bool = true) -> String {
        #"""
        {"runs":[\#(runs.joined(separator: ","))],"ledger":{"skipped_lines":0,"unread_files":[]},
         "sink":{"name":"collector","asked":true,"answered":\#(sinkAnswered),"day_key_busy":false}}
        """#
    }

    /// The ledger's runs alone, as asked with sink=0: the sink not asked,
    /// or, with `noSink`, a laptop that has none.
    public static func ledgerRunList(_ runs: [String], noSink: Bool = false) -> String {
        let sink = noSink
            ? #"{"asked":false,"answered":false,"day_key_busy":false,"skipped":"the laptop has no sink"}"#
            : #"{"name":"collector","asked":false,"answered":false,"day_key_busy":false,"skipped":"not asked (--no-sink)"}"#
        return #"{"runs":[\#(runs.joined(separator: ","))],"ledger":{"skipped_lines":0,"unread_files":[]},"sink":\#(sink)}"#
    }

    /// The ledger's runs, without the sink's figures: the day key ended.
    public static func runListDayKeyEnded(_ runs: [String]) -> String {
        #"""
        {"runs":[\#(runs.joined(separator: ","))],"ledger":{"skipped_lines":0,"unread_files":[]},
         "sink":{"name":"collector","asked":true,"answered":false,"day_key_busy":false,"day_key_problem":"ended",
                 "error":"\#(dayKeyEndedError)"}}
        """#
    }

    /// The runs of every state but wrong.
    public static let runsAllWell = [runRunningCheck, runRunningTest, runElsewhere, runFailed, runPassed,
                                     runCancelled, runOutOfMemory, runNoReply]
    /// Those runs and one past its usual time.
    public static let runsWithOneLong = [runRunningLong] + runsAllWell
    /// The runs of the wrong state: charlie's are unknown, not running.
    public static let runsWrong = [runRunningCheck, runRunningTest, runUnknown, runFailed, runPassed,
                                   runCancelled, runOutOfMemory, runNoReply]

    // MARK: output

    /// The failed run's output, in two pages: the first says there is more.
    public static let outputFirstPage = #"""
    {"frames":[
    {"stream":"stdout","offset":0,"bytes":91,"time":1797340800100000000,"text":"go: downloading github.com/example/assert v1.4.0\ngo: downloading golang.org/x/sync v0.12.0\n"},
    {"stream":"stdout","offset":91,"bytes":105,"time":1797340860100000000,"text":"ok  \texample.org/team/example/internal/config\t0.412s\nok  \texample.org/team/example/internal/store\t3.207s\n"},
    {"stream":"stderr","offset":0,"bytes":141,"time":1797341400100000000,"text":"--- FAIL: TestReplayAfterRestart (12.04s)\n    replay_test.go:88: got 41 entries, want 42\n    replay_test.go:91: last entry: key k-17 missing\n"},
    {"stream":"stdout","offset":196,"bytes":54,"time":1797341400200000000,"text":"FAIL\texample.org/team/example/internal/replay\t14.551s\n"}
    ],"more":true}
    """#

    public static let outputSecondPage = #"""
    {"frames":[
    {"stream":"stdout","offset":250,"bytes":54,"time":1797341460100000000,"text":"ok  \texample.org/team/example/cmd/example\t0.988s\nFAIL\n"}
    ],"more":false}
    """#

    /// The first page of a running run's output: all there is so far.
    public static let outputRunningPage = #"""
    {"frames":[
    {"stream":"stdout","offset":0,"bytes":28,"time":1797342900100000000,"text":"just check\n==> go vet ./...\n"},
    {"stream":"stdout","offset":28,"bytes":71,"time":1797343000100000000,"text":"==> go test ./...\nok  \texample.org/team/example/internal/config\t0.398s\n"},
    {"stream":"stderr","offset":0,"bytes":71,"time":1797343100100000000,"text":"warning: example.org/team/example/internal/replay: test cache disabled\n"},
    {"stream":"stdout","offset":99,"bytes":52,"time":1797343500100000000,"text":"ok  \texample.org/team/example/internal/store\t3.114s\n"}
    ],"more":false}
    """#

    /// A page of output made of `frames`, each stderr or not, whose
    /// offsets follow on from `cursor`.
    public static func outputPage(_ frames: [(stderr: Bool, text: String)], from cursor: OutputCursor = OutputCursor(),
                                  more: Bool = false) -> OutputAnswer {
        var next = cursor
        var made: [[String: Any]] = []
        for (i, f) in frames.enumerated() {
            let bytes = Int64(f.text.utf8.count)
            let offset = f.stderr ? next.stderr : next.stdout
            if f.stderr { next.stderr += bytes } else { next.stdout += bytes }
            made.append(["stream": f.stderr ? "stderr" : "stdout", "offset": offset, "bytes": bytes,
                         "time": 1_797_340_800_100_000_000 + Int64(i) * 1_000_000, "text": f.text])
        }
        do {
            let json = try JSONSerialization.data(withJSONObject: ["frames": made, "more": more])
            return try HoardJSON.decode(OutputAnswer.self, from: json)
        } catch {
            fatalError("output page does not encode: \(error)")
        }
    }

    /// A long build's output, about `bytes` long: lines of stdout in
    /// frames of a hundred, with a stderr warning after every tenth frame.
    public static func longOutput(bytes: Int) -> OutputAnswer {
        var frames: [(stderr: Bool, text: String)] = []
        var size = 0
        var line = 0
        while size < bytes {
            var text = ""
            for _ in 0..<100 {
                line += 1
                text += "alpha: [\(line)] compiled example.org/team/example/internal/package\(line % 97)\t0.\(line % 1000)s\n"
            }
            frames.append((false, text))
            size += text.utf8.count
            if frames.count % 11 == 10 {
                let warning = "warning: example.org/team/example/internal/package\(line % 97): test cache disabled\n"
                frames.append((true, warning))
                size += warning.utf8.count
            }
        }
        return outputPage(frames)
    }

    // MARK: fakeserve

    /// The hoard when all is well, as a fakeserve scenario: what the real
    /// app shows in the docs' screenshots. fakeserve moves its times to the
    /// moment it starts.
    public static func scenario() throws -> Data {
        func object(_ json: String) throws -> [String: Any] {
            try JSONSerialization.jsonObject(with: Data(json.utf8)) as? [String: Any] ?? [:]
        }
        func ok(_ body: [String: Any]) -> [String: Any] { ["status": 200, "body": body] }
        let health = try object(healthAllWell)
        let snapshot: [String: Any] = ["type": "snapshot", "time": t("14:07"), "health": health]
        let event = String(decoding: try JSONSerialization.data(withJSONObject: snapshot), as: UTF8.self)
        // One answer per route, so the failed run's two pages are one here.
        let frames = try [outputFirstPage, outputSecondPage].flatMap { try object($0)["frames"] as? [Any] ?? [] }
        return try JSONSerialization.data(withJSONObject: [
            "now": t("14:07"),
            "version": "v0.9.0",
            "routes": [
                "GET /v1/hoard": ok(health),
                "GET /v1/runs": ok(try object(runList(runsAllWell))),
                "GET /v1/runs/k-fail/output": ok(["frames": frames, "more": false]),
                "GET /v1/runs/k-check/output": ok(try object(outputRunningPage)),
            ],
            "events": [event],
        ] as [String: Any], options: [.prettyPrinted, .sortedKeys, .withoutEscapingSlashes])
    }

    // MARK: stores

    public static func decode<T: Decodable>(_ type: T.Type, _ json: String) -> T {
        do {
            return try HoardJSON.decode(type, from: Data(json.utf8))
        } catch {
            fatalError("fixture does not decode as \(type): \(error)\n\(json)")
        }
    }

    public static func event(_ type: String, _ body: String) -> Event {
        decode(Event.self, #"{"type":"\#(type)","time":"\#(t("14:07"))",\#(body)}"#)
    }

    // MARK: the owner key

    /// Hoard's agent socket on the fixtures' laptop.
    public static let agentSocket = "/Users/someone/Library/Application Support/Hoard/agent.sock"

    /// What `allmyram setup-state` says of the fixtures' laptop: set up from
    /// `owner` in the agent at `socket`, with its runners and sink joined.
    public static func setupState(setUp: Bool = true, owner: String = "SHA256:k2Jd6XqfVv0m3tqG1n2b8YbW7sCq5c1o9GJ9m0eTZ4E",
                                  socket: String = agentSocket) -> SetupState {
        setUp ? SetupState(setUp: true, ownerFingerprint: owner, ownerAgentSocket: socket,
                           runners: ["alpha", "bravo", "charlie"], sinks: ["collector"])
              : SetupState(setUp: false, ownerFingerprint: "", ownerAgentSocket: "", runners: [], sinks: [])
    }

    /// The handles of two fixed software keys, so the previews' fingerprints
    /// are the same each time: the owner key's, then a candidate's.
    static let ownerHandle = Data(repeating: 0x11, count: 32)
    static let candidateHandle = Data(repeating: 0x22, count: 32)

    public static var ownerKeyFingerprint: String { fingerprint(ownerHandle) }
    public static var candidateKeyFingerprint: String { fingerprint(candidateHandle) }

    private static func fingerprint(_ handle: Data) -> String {
        do {
            return SSHWire.fingerprint(try SoftwareKeyMaker().load(handle: handle, prompts: false).publicKeyX963)
        } catch {
            fatalError("fixture key does not load: \(error)")
        }
    }

    /// A store of software keys in a new directory inside `parent`, holding
    /// the fixed owner key when `owner` is given and the fixed candidate
    /// when `candidate` is, each with that prompt policy. The caller removes
    /// `parent` when done with it.
    public static func ownerKeyStore(in parent: URL, owner: Bool? = nil, candidate: Bool? = nil) -> OwnerKeyStore {
        let dir = parent.appendingPathComponent(UUID().uuidString)
        do {
            try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true,
                                                    attributes: [.posixPermissions: 0o700])
            // The store's own file format: {"prompts": Bool, "handle": base64}.
            for (name, prompts, handle) in [("owner-key", owner, ownerHandle), ("owner-key.new", candidate, candidateHandle)] {
                guard let prompts else { continue }
                let json = #"{"prompts":\#(prompts),"handle":"\#(handle.base64EncodedString())"}"#
                try Data(json.utf8).write(to: dir.appendingPathComponent(name))
            }
        } catch {
            fatalError("cannot write the fixture key store: \(error)")
        }
        return OwnerKeyStore(directory: dir, maker: SoftwareKeyMaker())
    }

    /// An owner key model over `store`, whose agent answered `agent` at
    /// launch, whose `setup-state` answers `state`
    /// and whose `init` answers `initAnswer`, or fails as when Hoard has no
    /// `allmyram` inside it.
    @MainActor
    public static func ownerKey(store: OwnerKeyStore?, agent: OwnerKeyHost.Started? = nil, state: SetupState,
                                initAnswer: Result<InitOutcome, CLILinkError> = .failure(CLILinkError("no allmyram inside Hoard")),
                                buildPrompts: Bool = OwnerKeyBuild.prompts) -> OwnerKeyModel {
        OwnerKeyModel(store: store, agent: agent, agentSocket: agentSocket, buildPrompts: buildPrompts,
                      state: { state }, initLaptop: { _, _ in try initAnswer.get() })
    }

    /// The store while the day key has ended, as serve tells it: its
    /// Health, the stream lost to the same cause, and the ledger's runs.
    @MainActor
    public static func storeDayKeyEnded(runs: [String] = [runFailed, runPassed]) -> HoardStore {
        let s = HoardStore()
        s.applyHealth(decode(Health.self, healthDayKeyEnded), asked: s.beginHealth())
        s.apply(event("disconnected", #""error":"\#(dayKeyEndedError)","sink":{"name":"collector","asked":true,"answered":false,"day_key_busy":false,"day_key_problem":"ended","error":"\#(dayKeyEndedError)"}"#))
        s.beginRunList()
        s.applyRunList(decode(RunList.self, runListDayKeyEnded(runs)))
        return s
    }

    /// A store that has had a snapshot of `health` and the run list `runs`,
    /// as the session gives them.
    @MainActor
    public static func store(health: String, runs: [String]) -> HoardStore {
        let s = HoardStore()
        s.apply(event("snapshot", #""health":\#(health)"#))
        s.beginRunList()
        s.applyRunList(decode(RunList.self, runList(runs)))
        return s
    }
}
