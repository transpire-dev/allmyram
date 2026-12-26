// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import HoardKit
import Observation

/// What the detail pane asks of `serve` for a run.
public protocol RunActions: Sendable {
    func output(_ id: String, from cursor: OutputCursor) async throws(APIError) -> OutputAnswer
    func cancel(_ id: String) async throws(APIError) -> CancelAnswer
    /// The run as `GET /v1/runs/ID` gives it, its bytes as serve wrote them.
    func runJSON(_ id: String) async throws(APIError) -> Data
}

/// A button that acts on the run: its words, symbol and tooltip.
public struct ActionControls: Sendable, Hashable {
    public var title: String
    public var symbol: String
    public var enabled: Bool
    public var help: String

    public init(title: String, symbol: String, enabled: Bool, help: String) {
        self.title = title
        self.symbol = symbol
        self.enabled = enabled
        self.help = help
    }
}

extension APIClient: RunActions {}

/// A stretch of output from one stream: frames in a row from the same
/// stream, joined.
public struct OutputBlock: Sendable, Hashable, Identifiable {
    public var id: Int
    public var stderr: Bool
    /// The text as the job wrote it, without terminal escapes.
    public private(set) var text = ""
    /// The text as the pane shows it: tabs set to stops every eight
    /// columns, since a text view draws a tab as nothing, and without the
    /// last newline, which the next block's own line stands for.
    public private(set) var shown = ""
    /// The column the next character falls in, for the tab stops.
    private var column = 0
    /// The last newline, held back from `shown` until more text comes.
    private var newlineHeld = false

    init(id: Int, stderr: Bool, text: String) {
        self.id = id
        self.stderr = stderr
        append(text)
    }

    /// Adds text, formatting only what is added, so a long block is not
    /// walked again for each frame.
    mutating func append(_ more: String) {
        text += more
        var out = ""
        out.reserveCapacity(more.utf8.count)
        if newlineHeld, !more.isEmpty {
            out.append("\n")
            newlineHeld = false
        }
        for c in more {
            switch c {
            case "\t":
                let n = 8 - column % 8
                out += String(repeating: " ", count: n)
                column += n
            case "\n":
                out.append(c)
                column = 0
            default:
                out.append(c)
                column += 1
            }
        }
        if out.hasSuffix("\n") {
            out.removeLast()
            newlineHeld = true
        }
        shown += out
    }
}

/// The "load more" button under the output.
public struct OutputControls: Sendable, Hashable {
    /// Whether to show the button.
    public var shows: Bool
    public var title: String
    public var enabled: Bool
    /// Said in place of output when there is none to show, or why it could
    /// not be read.
    public var note: CodeText?
}

/// The Cancel button.
public struct CancelControls: Sendable, Hashable {
    /// Shown only while the run may run: running, started or unknown.
    public var shows: Bool
    public var title: String
    public var enabled: Bool
    /// serve's words when the cancel failed, or that it was sent; only
    /// while the run may run.
    public var notice: NoticeLine?
}

/// The selected run's output, read in pages, and its Cancel button.
@MainActor
@Observable
public final class RunDetailModel {
    public let runID: String
    public private(set) var blocks: [OutputBlock] = []
    public private(set) var cursor = OutputCursor()
    /// Pages remain, as the last answer said.
    public private(set) var more = false
    public private(set) var pagesRead = 0
    public private(set) var loading = false
    public private(set) var outputError: CodeText?
    public private(set) var cancelState: CancelState = .idle
    /// Save Output, for the pane and the run's window alike.
    public let save: OutputSave
    /// For each stream, stderr or not, the end of its last frame that the
    /// next frame may finish: an escape sequence cut short, or a carriage
    /// return whose newline may come next; and the offset that next frame
    /// starts at. It goes before that frame only if the frame follows on
    /// and is text; otherwise it is dropped.
    @ObservationIgnored private var unfinished: [Bool: (text: String, next: Int64)] = [:]

    public enum CancelState: Sendable, Hashable {
        case idle, cancelling, sent
        case failed(CodeText)
    }

    @ObservationIgnored private let actions: @MainActor () -> (any RunActions)?
    /// Whether Hoard has an `allmyram` of its own to renew the day key.
    @ObservationIgnored private let hoardRenewsDayKey: Bool

    /// `actions` gives the client of the `serve` running now, nil while
    /// there is none. `hoardRenewsDayKey` false: Hoard has no `allmyram` of
    /// its own, so a day key problem is said with the command that mends it.
    public init(runID: String, hoardRenewsDayKey: Bool = true, actions: @escaping @MainActor () -> (any RunActions)?) {
        self.runID = runID
        self.hoardRenewsDayKey = hoardRenewsDayKey
        self.actions = actions
        save = OutputSave(runID: runID, hoardRenewsDayKey: hoardRenewsDayKey, actions: actions)
    }

    /// Reads the next page of output: the first, or the one after the last
    /// read. Does nothing while a read is under way.
    public func loadOutput(for run: Run) async {
        guard !loading, !run.elsewhere else { return }
        guard let api = actions() else {
            outputError = "allmyram serve is not running, so the output cannot be read."
            return
        }
        loading = true
        defer {
            loading = false
            let waiting = readEnded
            readEnded = []
            waiting.forEach { $0.resume() }
        }
        do {
            take(try await api.output(runID, from: cursor))
        } catch {
            outputError = Self.words(error, hoardRenews: hoardRenewsDayKey)
        }
    }

    /// Reads the first page when the run has output to ask for and none
    /// has been read; for when the pane first shows the run.
    public func loadFirstPage(for run: Run) async {
        // Not cancelled with the view that asked: the pane and the run's
        // window share this model, and one may go while the other stays.
        // Checked inside the task, so a page that arrived meanwhile is not
        // followed by a second, unasked for.
        await Task {
            guard run.runId != nil, !run.elsewhere, pagesRead == 0, outputError == nil else { return }
            await loadOutput(for: run)
        }.value
    }

    /// How often a run that may still run has its newer output read.
    public static let followInterval: Duration = .seconds(2)
    /// How long after a followed run ends its output is read once more:
    /// the runner's last frames can reach the sink after its ending.
    public static let trailingWait: Duration = .seconds(2)

    /// Whether `follow` has read a run that may still run, and owes it a
    /// trailing read after it ends.
    @ObservationIgnored private var followed = false
    /// The one of the follows under way that reads, when the pane and the
    /// run's window both follow this model; the others only wait.
    @ObservationIgnored private var reader: Int?
    @ObservationIgnored private var followsBegun = 0
    /// Waiting for the read under way to end.
    @ObservationIgnored private var readEnded: [CheckedContinuation<Void, Never>] = []

    /// Keeps the output up to date for a view of `run`, a snapshot the view
    /// starts again each time the run's state changes. While the run may
    /// still run, reads the next page from the cursor every
    /// `followInterval`, until the task is cancelled. Once a run read here
    /// has ended, waits `trailingWait` and reads every page left. A run
    /// that had ended before it was followed is not read here. After a
    /// failed read nothing is read until one succeeds, as Try again's: a
    /// laptop with no sink, or with serve gone, is not asked each interval.
    /// `pause` waits, and throws once the view has gone.
    public func follow(_ run: Run, pause: (Duration) async throws -> Void = { try await Task.sleep(for: $0) }) async {
        guard Self.asksForOutput(run) else { return }
        guard Self.mayRun(run) else {
            guard followed else { return }
            do { try await pause(Self.trailingWait) } catch { return }
            // Another view's follow may have read it meanwhile.
            guard followed, !Task.isCancelled else { return }
            followed = false
            await readRest(run)
            return
        }
        followed = true
        let me = followsBegun
        followsBegun += 1
        defer { if reader == me { reader = nil } }
        while true {
            do { try await pause(Self.followInterval) } catch { return }
            // Gone as the pause ended, before this resumed.
            if Task.isCancelled { return }
            if reader == nil { reader = me }
            guard reader == me, outputError == nil else { continue }
            await readWhole(run)
        }
    }

    /// Reads page after page until the sink says there is no more, a read
    /// fails, or a page moves the cursor nowhere.
    private func readRest(_ run: Run) async {
        while !Task.isCancelled {
            // A read under way, as Load newer output's or Try again's, may
            // have begun before the last frames came; read on from where
            // it ends.
            while loading { await withCheckedContinuation { readEnded.append($0) } }
            if outputError != nil || Task.isCancelled { return }
            let before = (cursor, pagesRead)
            await readWhole(run)
            // Another read took the turn first: wait for it, and go on.
            if pagesRead == before.1, outputError == nil, loading { continue }
            if !more || pagesRead == before.1 || cursor == before.0 { return }
        }
    }

    /// Reads the next page, not cancelled with the view that asked: a
    /// request cut short would show as a failed read.
    private func readWhole(_ run: Run) async {
        await Task { await loadOutput(for: run) }.value
    }

    /// Adds a page of output, joining frames of one stream that come in a
    /// row, and moves the cursor past it.
    public func take(_ page: OutputAnswer) {
        outputError = nil
        pagesRead += 1
        cursor = page.next(after: cursor)
        more = page.more
        for f in page.frames {
            let err = f.stream == .stderr
            var whole = f.text
            if let held = unfinished.removeValue(forKey: err), held.next == f.offset, !f.binary {
                whole = held.text + whole
            }
            // A binary frame's text is an escaped rendering, not the bytes.
            if !f.binary, let i = Self.unfinishedStart(whole) {
                let scalars = whole.unicodeScalars
                unfinished[err] = (String(String.UnicodeScalarView(scalars[i...])), f.nextOffset)
                whole = String(String.UnicodeScalarView(scalars[..<i]))
            }
            let text = Self.plain(whole)
            if text.isEmpty { continue }
            if let last = blocks.indices.last, blocks[last].stderr == err {
                blocks[last].append(text)
            } else {
                blocks.append(OutputBlock(id: blocks.count, stderr: err, text: text))
            }
        }
    }

    public func outputControls(for run: Run) -> OutputControls {
        if run.elsewhere {
            // serve gives output and cancels only for runs this laptop sent.
            return OutputControls(shows: false, title: "", enabled: false,
                                  note: "Output and cancel are only available on the machine that sent this run.")
        }
        if run.runId == nil {
            let why: CodeText = run.state == .noReply
                ? "No output: the runner's answer never arrived, so this laptop does not know the run's ID."
                : "No output: the run never started."
            return OutputControls(shows: false, title: "", enabled: false, note: why)
        }
        let note: CodeText?
        if let e = outputError {
            note = e
        } else if pagesRead > 0 && blocks.isEmpty && !more {
            note = "The run printed nothing."
        } else {
            note = nil
        }
        let title: String
        if outputError != nil {
            // A failed read is tried again from the same cursor.
            title = "Try again"
        } else if more {
            title = "Load more"
        } else if pagesRead > 0 {
            // `more: false` covers only what had reached the sink: a run
            // going on prints more, and an ended run's last frames may
            // arrive after its ending.
            title = "Load newer output"
        } else {
            return OutputControls(shows: false, title: "", enabled: false, note: note)
        }
        return OutputControls(shows: true, title: loading ? "Loading…" : title, enabled: !loading, note: note)
    }

    // MARK: copying

    /// The output loaded here, as the job wrote it but without terminal
    /// escapes: stdout and stderr in the order shown, with no labels.
    public var loadedOutput: String { blocks.map(\.text).joined() }

    /// Whether serve can be asked for the run's output: it has a run ID,
    /// and was sent from this laptop.
    public static func asksForOutput(_ run: Run) -> Bool {
        run.runId != nil && !run.elsewhere
    }

    public var openWindowControls: ActionControls {
        ActionControls(title: "Open in Window", symbol: Symbols.openWindow, enabled: true,
                       help: "Open this run's output in a window of its own.")
    }

    public var findControls: ActionControls {
        ActionControls(title: "Find", symbol: Symbols.find, enabled: !blocks.isEmpty, help: "Find in the output (⌘F)")
    }

    public var copyOutputControls: ActionControls {
        ActionControls(title: "Copy Output", symbol: Symbols.copy, enabled: !blocks.isEmpty,
                       help: "Copy the output loaded here, as plain text. Save Output reads all of it.")
    }

    public enum JSONState: Sendable, Hashable {
        case idle, reading
        case failed(CodeText)
    }

    public private(set) var jsonState: JSONState = .idle

    /// The run's JSON to copy: the run as serve gives it, laid out for
    /// reading with its keys and numbers as served. serve cannot give a
    /// run sent from elsewhere, so that is the run Hoard holds, encoded
    /// with sorted keys. Nil when it could not be read, as `jsonNotice`
    /// then says, or while a read is under way.
    public func runJSON(for run: Run) async -> String? {
        guard jsonState != .reading else { return nil }
        if run.elsewhere {
            do {
                let e = JSONEncoder()
                e.keyEncodingStrategy = .convertToSnakeCase
                e.outputFormatting = [.sortedKeys, .withoutEscapingSlashes]
                jsonState = .idle
                return JSONText.indented(try e.encode(run))
            } catch {
                jsonState = .failed(CodeText([.words(String(describing: error))]))
                return nil
            }
        }
        guard let api = actions() else {
            jsonState = .failed("allmyram serve is not running, so it cannot be asked for the run.")
            return nil
        }
        jsonState = .reading
        do {
            let bytes = try await api.runJSON(runID)
            jsonState = .idle
            return JSONText.indented(bytes)
        } catch {
            jsonState = .failed(Self.words(error, hoardRenews: hoardRenewsDayKey))
            return nil
        }
    }

    public func copyJSONControls(for run: Run) -> ActionControls {
        let help = run.elsewhere
            ? "Copy this run's details as JSON. It was sent from another machine, so allmyram serve cannot give it: this is what Hoard holds, with its keys sorted."
            : "Copy this run's details as JSON, as allmyram serve gives them."
        return ActionControls(title: "Copy as JSON", symbol: Symbols.json, enabled: jsonState != .reading, help: help)
    }

    /// Why the last Copy as JSON failed, in serve's words.
    public var jsonNotice: NoticeLine? {
        guard case .failed(let words) = jsonState else { return nil }
        return Self.failure("Could not copy the JSON", words)
    }

    // MARK: cancel

    /// Whether a run may be cancelled from here: sent from this laptop, as
    /// its key shows (serve finds the run in this laptop's ledger), and in
    /// a state `allmyram cancel` acts on, one that may still run.
    static func cancellable(_ run: Run) -> Bool {
        run.key != nil && !run.elsewhere && mayRun(run)
    }

    /// Whether the run may still run, and print: running, started, or
    /// unknown.
    static func mayRun(_ run: Run) -> Bool {
        run.state == .running || run.state == .started || run.state == .unknown
    }

    /// Asks serve to cancel the run, while it may run and was sent from
    /// here.
    public func cancel(_ run: Run) async {
        guard cancelState != .cancelling, Self.cancellable(run) else { return }
        guard let api = actions() else {
            cancelState = .failed("allmyram serve is not running, so the run cannot be cancelled.")
            return
        }
        cancelState = .cancelling
        do {
            _ = try await api.cancel(runID)
            cancelState = .sent
            cancelledAs = run
        } catch {
            cancelState = .failed(Self.words(error, hoardRenews: hoardRenewsDayKey))
        }
    }

    /// The run as it was when the last cancel was sent.
    private var cancelledAs: Run?

    /// Whether `now` says more of the run than `then`: another state, or a
    /// newer reading. An age or duration worked out afresh for the same
    /// reading, as a list read again gives, is no news.
    static func newsSince(_ then: Run?, _ now: Run) -> Bool {
        guard let then else { return true }
        if now.state != then.state { return true }
        switch (then.live?.seen, now.live?.seen) {
        case (nil, _?): return true
        case let (a?, b?): return b > a
        default: return false
        }
    }

    public func cancelControls(for run: Run) -> CancelControls {
        let shows = Self.cancellable(run)
        switch cancelState {
        case .idle:
            return CancelControls(shows: shows, title: "Cancel Run…", enabled: shows, notice: nil)
        case .cancelling:
            return CancelControls(shows: shows, title: "Cancelling…", enabled: false, notice: nil)
        case .sent where shows && Self.newsSince(cancelledAs, run):
            // News of the run since the cancel, and it has not ended: the
            // cancel may not have reached it, so it is offered again.
            return CancelControls(shows: true, title: "Cancel Run…", enabled: true, notice:
                NoticeLine(Mark(Symbols.attention, .attention), "A cancel was sent, and the run has not ended yet."))
        case .sent:
            return CancelControls(shows: shows, title: "Cancel Run…", enabled: false, notice: shows
                ? NoticeLine(Mark(Symbols.waiting, .neutral), "Cancel sent; waiting for the runner to say how the run ended.")
                : nil)
        case .failed(let words):
            return CancelControls(shows: shows, title: "Cancel Run…", enabled: shows, notice: shows
                ? Self.failure("Could not cancel", words)
                : nil)
        }
    }

    /// The question the owner confirms before a cancel.
    public func cancelQuestion(for run: Run) -> String {
        "Cancel \(RunPresentation.commandTitle(run)) on \(run.runner ?? "its runner")?"
    }

    // MARK: words

    /// serve's own words for a refusal, but Hoard's for a day key problem,
    /// since serve's send the owner to a terminal; otherwise what went
    /// wrong. `hoardRenews` false: Hoard has no `allmyram` of its own, so
    /// nothing in it offers Renew Day Key, and the command is named.
    static func words(_ error: any Error, hoardRenews: Bool = true) -> CodeText {
        switch error as? APIError {
        case .status(_, let words)?:
            return CodeText([.words(words)])
        case .dayKey(let problem, _, _)?:
            let said = problem.words.prefix(1).uppercased() + problem.words.dropFirst()
                + ", so Hoard can't reach the sink or the runner."
            guard hoardRenews else { return Verdicts.renewAtATerminal(said) }
            return CodeText([.words(said + " Renew it with Renew Day Key, on the Hoard tab or in the menu.")])
        default:
            return CodeText([.words(String(describing: error))])
        }
    }

    /// "Could not cancel: why", or, when why names a command, the lead
    /// with why under it, its command shown as code.
    static func failure(_ lead: String, _ why: CodeText) -> NoticeLine {
        if why.hasCommands { return NoticeLine(Mark(Symbols.wrong, .wrong), lead, commands: why) }
        return NoticeLine(Mark(Symbols.wrong, .wrong), "\(lead): \(why.plain)")
    }

    /// Where, at the end of `s`, an escape sequence or a carriage return
    /// starts that the next frame may finish; nil when `s` ends whole.
    static func unfinishedStart(_ s: String) -> String.Index? {
        let u = s.unicodeScalars
        guard let last = u.last else { return nil }
        // An operating system command, as a title, runs from ESC ] to BEL
        // or ESC \; held whole until it ends, whatever it holds.
        var i = u.endIndex
        while let esc = u[..<i].lastIndex(of: "\u{1B}") {
            i = esc
            let after = u.index(after: esc)
            guard after < u.endIndex, u[after] == "]" else { continue }
            let rest = u[u.index(after: after)...]
            let ended = rest.contains("\u{07}") || zip(rest, rest.dropFirst()).contains { $0 == "\u{1B}" && $1 == "\\" }
            if !ended { return esc }
            break
        }
        if last == "\r" { return u.index(before: u.endIndex) }
        guard let esc = u.lastIndex(of: "\u{1B}") else { return nil }
        let rest = u[u.index(after: esc)...]
        switch rest.first {
        case nil:
            return esc
        case "["?:
            // A control sequence ends with its one byte in @ to ~.
            return rest.dropFirst().contains { (0x40...0x7E).contains($0.value) } ? nil : esc
        default:
            return nil
        }
    }

    /// Output text without terminal escape sequences, which would show as
    /// junk: colours, cursor moves, and carriage returns before a newline.
    static func plain(_ s: String) -> String {
        // By scalar: as a String, "\r\n" is one character, which holds no "\r".
        guard s.unicodeScalars.contains(where: { $0 == "\u{1B}" || $0 == "\r" }) else { return s }
        var t = s.replacingOccurrences(of: #"\x{1B}\[[0-9;?]*[ -/]*[@-~]"#, with: "", options: .regularExpression)
        t = t.replacingOccurrences(of: #"\x{1B}\][^\x{07}\x{1B}]*(\x{07}|\x{1B}\\)"#, with: "", options: .regularExpression)
        return t.replacingOccurrences(of: "\r\n", with: "\n")
    }
}
