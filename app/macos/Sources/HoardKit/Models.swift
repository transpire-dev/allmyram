// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// The JSON of docs/reference/hoard-json.md (RunList, Health) and the small
// shapes of the serve contract (docs/reference/serve-api.md).
// Read with HoardJSON.decoder: snake_case keys, unknown keys ignored. A
// field the JSON leaves out when empty is optional here, or, for a flag
// left out when false, `@DefaultFalse`.

import Foundation

// MARK: flags left out when false

/// A Bool the JSON leaves out when it is false.
@propertyWrapper
public struct DefaultFalse: Codable, Hashable, Sendable {
    public var wrappedValue: Bool
    public init(wrappedValue: Bool = false) { self.wrappedValue = wrappedValue }
    public init(from decoder: Decoder) throws {
        wrappedValue = try decoder.singleValueContainer().decode(Bool.self)
    }
    public func encode(to encoder: Encoder) throws {
        var c = encoder.singleValueContainer()
        try c.encode(wrappedValue)
    }
}

extension KeyedDecodingContainer {
    // Synthesized Decodable calls this overload for a @DefaultFalse
    // property, so a missing key reads as false instead of failing.
    public func decode(_ type: DefaultFalse.Type, forKey key: Key) throws -> DefaultFalse {
        try decodeIfPresent(type, forKey: key) ?? DefaultFalse()
    }
}

// MARK: lists sent as null when empty

/// An array Go sends as `null` when it is empty, as `Health.runners` of a
/// laptop with no runner. The key must be there.
@propertyWrapper
public struct NullAsEmpty<Element: Codable & Hashable & Sendable>: Codable, Hashable, Sendable {
    public var wrappedValue: [Element]
    public init(wrappedValue: [Element] = []) { self.wrappedValue = wrappedValue }
    public init(from decoder: Decoder) throws {
        let c = try decoder.singleValueContainer()
        wrappedValue = c.decodeNil() ? [] : try c.decode([Element].self)
    }
    public func encode(to encoder: Encoder) throws {
        var c = encoder.singleValueContainer()
        try c.encode(wrappedValue)
    }
}

// MARK: states

/// A run's state. One of five today; a state added later is kept as its
/// raw value.
public struct RunState: RawRepresentable, Codable, Hashable, Sendable, CustomStringConvertible {
    public let rawValue: String
    public init(rawValue: String) { self.rawValue = rawValue }
    public init(from decoder: Decoder) throws {
        rawValue = try decoder.singleValueContainer().decode(String.self)
    }
    public func encode(to encoder: Encoder) throws {
        var c = encoder.singleValueContainer()
        try c.encode(rawValue)
    }
    public var description: String { rawValue }

    public static let noReply = RunState(rawValue: "no_reply")
    public static let started = RunState(rawValue: "started")
    public static let running = RunState(rawValue: "running")
    public static let unknown = RunState(rawValue: "unknown")
    public static let ended = RunState(rawValue: "ended")
}

/// What stopped a command at the laptop's day key, `day_key_problem`: only
/// a new day key mends it. One of three today; one added later is kept as
/// its raw value.
public struct DayKeyProblem: RawRepresentable, Codable, Hashable, Sendable {
    public let rawValue: String
    public init(rawValue: String) { self.rawValue = rawValue }
    public init(from decoder: Decoder) throws {
        rawValue = try decoder.singleValueContainer().decode(String.self)
    }
    public func encode(to encoder: Encoder) throws {
        var c = encoder.singleValueContainer()
        try c.encode(rawValue)
    }

    /// The day key, or the client certificate it signed, has ended.
    public static let ended = DayKeyProblem(rawValue: "ended")
    /// The laptop has no day key yet.
    public static let missing = DayKeyProblem(rawValue: "missing")
    /// The day key's files can't be used as they are.
    public static let broken = DayKeyProblem(rawValue: "broken")

    /// The problem in Hoard's words, as a clause that starts a sentence,
    /// lower case: serve's words for it send the owner to a terminal.
    public var words: String {
        switch self {
        case .ended: "the day key has ended"
        case .missing: "this laptop has no day key yet"
        default: "the day key can't be used"
        }
    }
}

/// A runner's state: `up`, `quiet` or `lost`; a state added later is kept
/// as its raw value.
public struct RunnerState: RawRepresentable, Codable, Hashable, Sendable, CustomStringConvertible {
    public let rawValue: String
    public init(rawValue: String) { self.rawValue = rawValue }
    public init(from decoder: Decoder) throws {
        rawValue = try decoder.singleValueContainer().decode(String.self)
    }
    public func encode(to encoder: Encoder) throws {
        var c = encoder.singleValueContainer()
        try c.encode(rawValue)
    }
    public var description: String { rawValue }

    public static let up = RunnerState(rawValue: "up")
    public static let quiet = RunnerState(rawValue: "quiet")
    public static let lost = RunnerState(rawValue: "lost")
}

/// `serve`'s judgement of the whole hoard. The app computes none of its own.
public struct Verdict: RawRepresentable, Codable, Hashable, Sendable, CustomStringConvertible {
    public let rawValue: String
    public init(rawValue: String) { self.rawValue = rawValue }
    public init(from decoder: Decoder) throws {
        rawValue = try decoder.singleValueContainer().decode(String.self)
    }
    public func encode(to encoder: Encoder) throws {
        var c = encoder.singleValueContainer()
        try c.encode(rawValue)
    }
    public var description: String { rawValue }

    public static let ok = Verdict(rawValue: "ok")
    public static let attention = Verdict(rawValue: "attention")
    public static let wrong = Verdict(rawValue: "wrong")
}

/// One thing `serve` found wrong with the hoard, in a sentence.
public struct Problem: Codable, Hashable, Sendable {
    public var level: ProblemLevel
    public var text: String

    public init(level: ProblemLevel, text: String) {
        self.level = level
        self.text = text
    }
}

/// How bad a problem is: `wrong` or `attention`; a level added later is
/// kept as its raw value.
public struct ProblemLevel: RawRepresentable, Codable, Hashable, Sendable, CustomStringConvertible {
    public let rawValue: String
    public init(rawValue: String) { self.rawValue = rawValue }
    public init(from decoder: Decoder) throws {
        rawValue = try decoder.singleValueContainer().decode(String.self)
    }
    public func encode(to encoder: Encoder) throws {
        var c = encoder.singleValueContainer()
        try c.encode(rawValue)
    }
    public var description: String { rawValue }

    public static let wrong = ProblemLevel(rawValue: "wrong")
    public static let attention = ProblemLevel(rawValue: "attention")
}

// MARK: RunList

public struct RunList: Codable, Hashable, Sendable {
    /// Newest first.
    public var runs: [Run]
    public var ledger: LedgerStatus
    public var sink: SinkStatus
}

public struct LedgerStatus: Codable, Hashable, Sendable {
    /// Why the ledger could not be read at all.
    public var error: String?
    public var skippedLines: Int
    public var unreadFiles: [String]
    /// Why an ending the sink gave could not be written to the ledger.
    public var cacheError: String?
}

public struct SinkStatus: Codable, Hashable, Sendable {
    public var name: String?
    public var asked: Bool
    public var answered: Bool
    public var dayKeyBusy: Bool
    /// Why the sink could not be asked, when it was the laptop's day key;
    /// a new day key mends it.
    public var dayKeyProblem: DayKeyProblem?
    @DefaultFalse public var tooOld: Bool
    /// Why the sink's part is missing, for a person to read.
    public var error: String?
    /// Why the sink was not asked.
    public var skipped: String?

    /// A reader warns only when the sink was asked and did not answer.
    public var shouldWarn: Bool { asked && !answered }

    /// `skipped`'s words when the laptop has no sink (hoard.ErrNoSink).
    public static let noSinkWords = "the laptop has no sink"

    /// The sink was not asked because the laptop has none.
    public var laptopHasNoSink: Bool { !asked && skipped == Self.noSinkWords }
}

public struct Run: Codable, Hashable, Sendable, Identifiable {
    public var key: String?
    public var runId: String?
    public var runner: String?
    public var state: RunState
    public var submitted: APITime?
    public var started: APITime?
    public var ended: APITime?
    public var submit: Submit?
    public var end: End?
    @DefaultFalse public var elsewhere: Bool
    public var live: Live?
    public var durationSeconds: Double?
    public var peakMemoryBytes: Int64?
    /// How long the same command usually takes on the same runner, in
    /// seconds: the median of its history (docs/reference/hoard-json.md,
    /// "Usual time"). nil when it has too little history.
    public var usualSeconds: Double?
    /// When the run, if still running, has run well past its usual time;
    /// nil with `usualSeconds`, and once the run has ended.
    public var overdueAt: APITime?

    /// Whether the run has run well past its usual time at `now`: the sink
    /// says it is running, and `now` is after `overdueAt`, to the
    /// nanosecond. Never for a `started` run, which may have ended without
    /// this laptop seeing it, nor an `unknown` one, nor a run from
    /// elsewhere. The one rule the Runs tab and the notices go by.
    public func isOverdue(at now: Date) -> Bool {
        guard let due = dueWhileRunning else { return false }
        return Notifier.isBefore(due, now)
    }

    /// Whether the run had run well past its usual time at `time`, as a
    /// reading's time, to the nanosecond: as `isOverdue(at:)`.
    public func isOverdue(at time: APITime) -> Bool {
        guard let due = dueWhileRunning else { return false }
        return due < time
    }

    /// `overdueAt`, for a run the sink says is running that is this
    /// laptop's own.
    private var dueWhileRunning: APITime? {
        state == .running && !elsewhere ? overdueAt : nil
    }

    /// The run's identity: its `key` when it has one (every run this laptop
    /// sent), else its `run_id` (a run from elsewhere). "" for neither,
    /// which the API never sends.
    public var id: String { key ?? runId ?? "" }

    /// The run's earliest time, as `runs` orders by: the earliest of submit,
    /// start and end, or when none is known, as for a run from elsewhere,
    /// when it was last seen.
    public var earliest: APITime? {
        [submitted, started, ended].compactMap { $0 }.min() ?? live?.seen
    }
}

public struct Submit: Codable, Hashable, Sendable {
    /// `macos` for a command in a macOS VM, which has no image and no
    /// container limits; nil for a Linux container, and for a run recorded
    /// before targets were.
    public var target: String?
    /// The target of a command in a macOS VM.
    public static let macOS = "macos"
    public var repoPath: String
    public var repoKey: String
    public var origin: String?
    public var branch: String?
    public var snapshot: String
    public var service: String?
    public var composeFiles: [String]?
    public var image: String
    /// `[]` when the job cleared its entrypoint; nil when it kept the image's.
    public var entrypoint: [String]?
    public var command: [String]
    @DefaultFalse public var commandTruncated: Bool
    public var services: [ServiceImage]?
    public var limits: Limits
    public var timeLimitSeconds: Int64?
    @DefaultFalse public var gpu: Bool
    public var clientVersion: String
}

public struct ServiceImage: Codable, Hashable, Sendable {
    public var name: String
    public var image: String
}

public struct Limits: Codable, Hashable, Sendable {
    public var memoryBytes: Int64
    public var cpuMillis: Int64
    public var pids: Int64
}

public struct End: Codable, Hashable, Sendable {
    /// The runner's final state as a watching client saw it; nil for a
    /// refused submit and for an ending only the sink gave.
    public var state: String?
    public var reason: String
    public var exitCode: Int
    public var detail: String?
    @DefaultFalse public var detailTruncated: Bool
    public var usage: Usage?
    /// `client`, or `sink` for an ending the sink gave.
    public var from: String
    public var sink: SinkEnd?
    /// What the run left in `$ALLMYRAM_ARTIFACTS`; nil for a run that
    /// predates artifacts.
    public var artifacts: EndArtifacts?
}

public struct EndArtifacts: Codable, Hashable, Sendable {
    public var files: Int
    public var bytes: Int64
    /// Files the runner could not read and left out.
    public var skipped: Int?
    /// When the runner deletes the archive.
    public var expires: APITime?
    /// Why nothing was kept.
    public var notKept: String?
}

public struct Usage: Codable, Hashable, Sendable {
    public var memoryPeakBytes: Int64
    public var cpuSeconds: Double
    public var discarded: Discarded?
}

public struct Discarded: Codable, Hashable, Sendable {
    public var tmpPeakBytes: Int64
    public var overlayPeakBytes: Int64
    public var largest: [DirUsage]?
    @DefaultFalse public var largestTruncated: Bool
}

public struct DirUsage: Codable, Hashable, Sendable {
    public var path: String
    public var bytes: Int64
    @DefaultFalse public var memory: Bool
}

public struct SinkEnd: Codable, Hashable, Sendable {
    public var created: APITime?
    public var finished: APITime?
    public var memoryLimitBytes: Int64
    public var usedGibMinutes: Double?
    public var reservedGibMinutes: Double
    public var coreMinutes: Double
}

public struct Live: Codable, Hashable, Sendable {
    public var seen: APITime
    public var ageSeconds: Double
    public var memoryBytes: Int64
    public var cpuSeconds: Double
}

// MARK: Health

public struct Health: Codable, Hashable, Sendable {
    public var time: APITime
    @NullAsEmpty public var runners: [RunnerHealth]
    public var sink: SinkHealth
    public var laptop: LaptopHealth
    /// nil from a `serve` older than the verdict.
    public var verdict: Verdict?
    /// What is wrong, worst first; nil as `verdict`.
    public var problems: [Problem]?
}

public struct RunnerHealth: Codable, Hashable, Sendable, Identifiable {
    public var name: String
    /// nil when the sink did not answer.
    public var state: RunnerState?
    public var lastHeartbeat: APITime?
    public var ageSeconds: Double?
    /// All the runner lends to jobs, counting what its jobs hold.
    public var hoardableBytes: Int64?
    /// What is left of it for new jobs; nil also from a runner or `serve`
    /// older than it.
    public var availableForJobsBytes: Int64?
    public var activeRuns: [ActiveRun]
    public var hostCert: Cert

    public var id: String { name }
}

public struct ActiveRun: Codable, Hashable, Sendable {
    public var runId: String
    public var memoryBytes: Int64
    public var cpuSeconds: Double
}

public struct Cert: Codable, Hashable, Sendable {
    public var expires: APITime?
    public var daysLeft: Int?
}

/// The sink in `Health`: `RunList`'s sink status and the sink's host
/// certificate, side by side in one JSON object.
public struct SinkHealth: Codable, Hashable, Sendable {
    public var status: SinkStatus
    public var hostCert: Cert

    private enum CodingKeys: String, CodingKey { case hostCert }

    public init(status: SinkStatus, hostCert: Cert) {
        self.status = status
        self.hostCert = hostCert
    }

    public init(from decoder: Decoder) throws {
        status = try SinkStatus(from: decoder)
        hostCert = try decoder.container(keyedBy: CodingKeys.self).decode(Cert.self, forKey: .hostCert)
    }

    public func encode(to encoder: Encoder) throws {
        try status.encode(to: encoder)
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(hostCert, forKey: .hostCert)
    }
}

public struct LaptopHealth: Codable, Hashable, Sendable {
    public var dayKey: Cert
    public var clientCert: Cert
}

// MARK: the serve contract's own shapes

/// The one line `allmyram serve` prints on stdout once it listens.
public struct Ready: Codable, Hashable, Sendable {
    /// `127.0.0.1:PORT`.
    public var listen: String
    public var token: String
    public var version: String
}

/// `GET /v1/runs/ID`.
public struct RunAnswer: Codable, Hashable, Sendable {
    public var run: Run
    public var sink: SinkStatus
}

/// `GET /v1/runs/ID/output`.
public struct OutputAnswer: Codable, Hashable, Sendable {
    public var frames: [OutputFrame]
    /// Frames remain past this answer.
    public var more: Bool

    /// Where the next page starts: past the last frame of each stream here,
    /// or where this page started for a stream with no frame in it.
    public func next(after cursor: OutputCursor) -> OutputCursor {
        var c = cursor
        for f in frames {
            switch f.stream {
            case .stdout: c.stdout = max(c.stdout, f.nextOffset)
            case .stderr: c.stderr = max(c.stderr, f.nextOffset)
            default: break
            }
        }
        return c
    }
}

/// Offsets into a run's two output streams.
public struct OutputCursor: Hashable, Sendable {
    public var stdout: Int64
    public var stderr: Int64
    public init(stdout: Int64 = 0, stderr: Int64 = 0) {
        self.stdout = stdout
        self.stderr = stderr
    }
}

/// One frame of a run's output, as the sink's `output` query gives it
/// (docs/reference/sink-queries.md), without `more`.
public struct OutputFrame: Codable, Hashable, Sendable {
    public struct Stream: RawRepresentable, Codable, Hashable, Sendable {
        public let rawValue: String
        public init(rawValue: String) { self.rawValue = rawValue }
        public init(from decoder: Decoder) throws {
            rawValue = try decoder.singleValueContainer().decode(String.self)
        }
        public func encode(to encoder: Encoder) throws {
            var c = encoder.singleValueContainer()
            try c.encode(rawValue)
        }
        public static let stdout = Stream(rawValue: "stdout")
        public static let stderr = Stream(rawValue: "stderr")
    }

    public var stream: Stream
    /// Bytes of this stream before the frame.
    public var offset: Int64
    /// The frame's length as the job wrote it.
    public var bytes: Int64
    /// When the runner read the frame. The sink gives whole nanoseconds;
    /// APITime reads that or RFC 3339.
    public var time: APITime
    public var text: String
    /// The frame was not UTF-8 and `text` is an escaped rendering.
    @DefaultFalse public var binary: Bool

    public var nextOffset: Int64 { offset + bytes }
}

/// `POST /v1/runs/ID/cancel`.
public struct CancelAnswer: Codable, Hashable, Sendable {
    public var cancelled: Bool
}

/// Every error answer.
public struct ErrorBody: Codable, Hashable, Sendable {
    public var error: String
    /// What stopped the request at the laptop's day key; a new one mends it.
    public var dayKeyProblem: DayKeyProblem?
}
