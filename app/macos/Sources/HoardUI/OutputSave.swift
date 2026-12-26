// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import HoardKit
import Observation

/// Save Output: every page of a run's output the sink has, from the
/// start until serve says no more remain, written to one file. The file
/// holds the frames' text in the order served, as the job wrote it,
/// terminal escapes included; nothing is written unless every page was
/// read.
@MainActor
@Observable
public final class OutputSave {
    public let runID: String

    public enum State: Sendable, Hashable {
        case idle
        case reading(pages: Int, bytes: Int)
        /// All is read and the file is being written; past cancelling.
        case writing(name: String)
        case saved(name: String)
        case failed(CodeText)
    }

    public private(set) var state: State = .idle
    /// Counts saves begun and cancels; a read whose count is no longer the
    /// latest was cancelled, and stops at its next page without a word.
    @ObservationIgnored private var generation = 0
    @ObservationIgnored private let actions: @MainActor () -> (any RunActions)?
    /// Whether Hoard has an `allmyram` of its own to renew the day key.
    @ObservationIgnored private let hoardRenewsDayKey: Bool
    /// Writes the file; a test gives one it can hold.
    @ObservationIgnored var write: @Sendable (Data, URL) async throws -> Void = { data, url in
        // Off the main actor: a slow disk must not stop the app.
        try await Task.detached { try data.write(to: url, options: .atomic) }.value
    }

    public init(runID: String, hoardRenewsDayKey: Bool = true, actions: @escaping @MainActor () -> (any RunActions)?) {
        self.runID = runID
        self.hoardRenewsDayKey = hoardRenewsDayKey
        self.actions = actions
    }

    /// `REPO-RUNID.log`, with the repository's name as the list shows it,
    /// or `run-RUNID.log` for a run with none.
    public static func defaultName(for run: Run) -> String {
        "\(RunPresentation.repo(run) ?? "run")-\(run.runId ?? run.id).log"
    }

    /// Reads all the run's output and writes it to `url`, replacing what
    /// is there. Does nothing while a save is under way, or for a run
    /// with no output to ask for.
    public func save(to url: URL, for run: Run) async {
        if busy { return }
        guard RunDetailModel.asksForOutput(run) else { return }
        guard let api = actions() else {
            state = .failed("allmyram serve is not running, so the output cannot be read.")
            return
        }
        generation += 1
        let mine = generation
        state = .reading(pages: 0, bytes: 0)
        var text = Data()
        var cursor = OutputCursor()
        var pages = 0
        do {
            while true {
                let page = try await api.output(runID, from: cursor)
                if generation != mine { return }
                for f in page.frames { text.append(contentsOf: f.text.utf8) }
                pages += 1
                state = .reading(pages: pages, bytes: text.count)
                let next = page.next(after: cursor)
                if !page.more { break }
                // Asking again from the same place would loop forever.
                guard next != cursor else {
                    state = .failed("serve said more output remains but gave none past where the last page ended.")
                    return
                }
                cursor = next
            }
        } catch {
            if generation == mine { state = .failed(RunDetailModel.words(error, hoardRenews: hoardRenewsDayKey)) }
            return
        }
        do {
            state = .writing(name: url.lastPathComponent)
            try await write(text, url)
            state = .saved(name: url.lastPathComponent)
        } catch {
            state = .failed(CodeText([.words(error.localizedDescription)]))
        }
    }

    /// Stops the read under way; nothing is written.
    public func cancel() {
        guard case .reading = state else { return }
        generation += 1
        state = .idle
    }

    /// Reading or writing.
    private var busy: Bool {
        switch state {
        case .reading, .writing: true
        default: false
        }
    }

    /// Cancel shows while the pages are read; once writing, it is too late.
    public var canCancel: Bool {
        if case .reading = state { return true }
        return false
    }

    public func controls(for run: Run) -> ActionControls {
        let reading = busy
        return ActionControls(title: "Save Output…", symbol: Symbols.save,
                              enabled: RunDetailModel.asksForOutput(run) && !reading,
                              help: "Save all the output the sink has for this run as a text file, reading every page.")
    }

    /// How far the read has gone, while it goes; Cancel shows beside it.
    public var progress: String? {
        if case .writing(let name) = state { return "Writing \(name)…" }
        guard case .reading(let pages, let bytes) = state else { return nil }
        return "Reading the output: \(pages) page\(pages == 1 ? "" : "s"), \(Format.bytes(Int64(bytes)))"
    }

    /// How the last save went.
    public var notice: NoticeLine? {
        switch state {
        case .idle, .reading, .writing: nil
        case .saved(let name): NoticeLine(Mark(Symbols.passed, .ok), "Saved the output to \(name).")
        case .failed(let words): RunDetailModel.failure("Could not save the output", words)
        }
    }
}
