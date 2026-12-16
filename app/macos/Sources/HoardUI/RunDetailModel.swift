// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import HoardKit
import Observation

/// What the detail pane asks of `serve` for a run.
public protocol RunActions: Sendable {
    func output(_ id: String, from cursor: OutputCursor) async throws(APIError) -> OutputAnswer
    func cancel(_ id: String) async throws(APIError) -> CancelAnswer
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
    public var note: String?
}

/// The Cancel button.
public struct CancelControls: Sendable, Hashable {
    /// Shown only while the run runs.
    public var shows: Bool
    public var title: String
    public var enabled: Bool
    /// serve's words when the cancel failed; or that it was sent.
    public var message: String?
    public var failed: Bool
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
    public private(set) var outputError: String?
    public private(set) var cancelState: CancelState = .idle
    /// Whether the run was still going on when the last page was asked for:
    /// that page's `more: false` said nothing of what it printed after.
    public private(set) var readWhileGoingOn = false

    public enum CancelState: Sendable, Hashable {
        case idle, cancelling, sent
        case failed(String)
    }

    @ObservationIgnored private let actions: @MainActor () -> (any RunActions)?

    /// `actions` gives the client of the `serve` running now, nil while
    /// there is none.
    public init(runID: String, actions: @escaping @MainActor () -> (any RunActions)?) {
        self.runID = runID
        self.actions = actions
    }

    /// Reads the next page of output: the first, or the one after the last
    /// read. Does nothing while a read is under way.
    public func loadOutput(for run: Run) async {
        guard !loading else { return }
        readWhileGoingOn = Self.goingOn(run)
        guard let api = actions() else {
            outputError = "allmyram serve is not running, so the output cannot be read."
            return
        }
        loading = true
        defer { loading = false }
        do {
            take(try await api.output(runID, from: cursor))
        } catch {
            outputError = Self.words(error)
        }
    }

    /// Reads the first page when the run has output to ask for and none
    /// has been read; for when the pane first shows the run.
    public func loadFirstPage(for run: Run) async {
        guard run.runId != nil, pagesRead == 0, outputError == nil else { return }
        await loadOutput(for: run)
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
            let text = Self.plain(f.text)
            if let last = blocks.indices.last, blocks[last].stderr == err {
                blocks[last].append(text)
            } else {
                blocks.append(OutputBlock(id: blocks.count, stderr: err, text: text))
            }
        }
    }

    public func outputControls(for run: Run) -> OutputControls {
        if run.runId == nil {
            let why = run.state == .noReply
                ? "No output: the runner's answer never arrived, so this laptop does not know the run's ID."
                : "No output: the run never started."
            return OutputControls(shows: false, title: "", enabled: false, note: why)
        }
        let note: String?
        if let e = outputError {
            note = e
        } else if pagesRead > 0 && blocks.isEmpty && !more {
            note = "The run printed nothing."
        } else {
            note = nil
        }
        // A run going on may have printed more since; so may one that has
        // ended since the last page was read.
        let goingOn = Self.goingOn(run) || readWhileGoingOn
        if more {
            return OutputControls(shows: true, title: loading ? "Loading…" : "Load more", enabled: !loading, note: note)
        }
        if pagesRead > 0 && goingOn {
            // The run may have printed more since.
            return OutputControls(shows: true, title: loading ? "Loading…" : "Load newer output", enabled: !loading, note: note)
        }
        if pagesRead == 0 && outputError != nil {
            return OutputControls(shows: true, title: loading ? "Loading…" : "Try again", enabled: !loading, note: note)
        }
        return OutputControls(shows: false, title: "", enabled: false, note: note)
    }

    static func goingOn(_ run: Run) -> Bool {
        run.state == .running || run.state == .unknown || run.state == .started
    }

    // MARK: cancel

    /// Asks serve to cancel the run.
    public func cancel() async {
        guard cancelState != .cancelling else { return }
        guard let api = actions() else {
            cancelState = .failed("allmyram serve is not running, so the run cannot be cancelled.")
            return
        }
        cancelState = .cancelling
        do {
            _ = try await api.cancel(runID)
            cancelState = .sent
        } catch {
            cancelState = .failed(Self.words(error))
        }
    }

    public func cancelControls(for run: Run) -> CancelControls {
        let shows = run.state == .running
        switch cancelState {
        case .idle:
            return CancelControls(shows: shows, title: "Cancel Run…", enabled: true, message: nil, failed: false)
        case .cancelling:
            return CancelControls(shows: shows, title: "Cancelling…", enabled: false, message: nil, failed: false)
        case .sent:
            return CancelControls(shows: shows, title: "Cancel Run…", enabled: false,
                                  message: "Cancelled; waiting for the runner to say it has ended.", failed: false)
        case .failed(let words):
            return CancelControls(shows: shows, title: "Cancel Run…", enabled: true,
                                  message: "Could not cancel: \(words)", failed: true)
        }
    }

    /// The question the owner confirms before a cancel.
    public func cancelQuestion(for run: Run) -> String {
        "Cancel \(RunPresentation.commandTitle(run)) on \(run.runner ?? "its runner")?"
    }

    // MARK: words

    /// serve's own words for a refusal; otherwise what went wrong.
    static func words(_ error: any Error) -> String {
        if let e = error as? APIError, case .status(_, let words) = e { return words }
        return String(describing: error)
    }

    /// Output text without terminal escape sequences, which would show as
    /// junk: colours, cursor moves, and carriage returns before a newline.
    static func plain(_ s: String) -> String {
        guard s.contains("\u{1B}") || s.contains("\r") else { return s }
        var t = s.replacingOccurrences(of: #"\x{1B}\[[0-9;?]*[ -/]*[@-~]"#, with: "", options: .regularExpression)
        t = t.replacingOccurrences(of: #"\x{1B}\][^\x{07}\x{1B}]*(\x{07}|\x{1B}\\)"#, with: "", options: .regularExpression)
        return t.replacingOccurrences(of: "\r\n", with: "\n")
    }
}
