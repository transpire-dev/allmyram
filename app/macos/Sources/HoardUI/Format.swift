// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import HoardKit
import Synchronization

/// The moment and the time zone a view is drawn for. Views pass the time
/// their timeline gives (see `Ticking`); tests and previews pass a fixed one.
public struct ViewClock: Sendable, Hashable {
    public var now: Date
    public var timeZone: TimeZone

    public init(now: Date = Date(), timeZone: TimeZone = .current) {
        self.now = now
        self.timeZone = timeZone
    }
}

/// How often a view of runs is drawn again so its relative times and
/// running durations move on between changes from `serve`.
public enum ClockTicks {
    /// Each second while a run is running, as its duration counts seconds;
    /// otherwise every 15 seconds, which keeps "40s ago" and "5m ago" close
    /// without redrawing a long list each second. A picture that is not
    /// `live` shows a running run's duration as of when it was last heard
    /// from, which does not move.
    public static func interval(_ runs: [Run], live: Bool = true) -> TimeInterval {
        live && runs.contains { $0.state == .running } ? 1 : 15
    }
}

/// How figures and times are written, everywhere in the app.
public enum Format {
    /// 45s, 12m or 1h04m, cut down to the whole second or minute, as the
    /// command line's TIME column.
    public static func duration(_ seconds: Double) -> String {
        let s = max(0, Int(seconds.rounded(.down)))
        if s < 60 { return "\(s)s" }
        if s < 3600 { return "\(s / 60)m" }
        return "\(s / 3600)h" + String(format: "%02dm", s % 3600 / 60)
    }

    /// Powers of 1024: 512 MiB, 41 GiB, and one decimal below ten, 3.2 GiB,
    /// dropped when it is .0.
    public static func bytes(_ n: Int64) -> String {
        if n < 1024 { return "\(n) B" }
        var v = Double(n)
        var unit = ""
        for u in ["KiB", "MiB", "GiB", "TiB", "PiB"] {
            v /= 1024
            unit = u
            if v < 1024 { break }
        }
        let tenths = (v * 10).rounded()
        if tenths < 100, tenths.truncatingRemainder(dividingBy: 10) != 0 {
            return String(format: "%.1f %@", tenths / 10, unit)
        }
        return "\(Int(v.rounded())) \(unit)"
    }

    /// "just now", "40s ago", "5m ago", "3h ago", "3d ago"; "in 3m" for a
    /// time to come.
    public static func relative(_ date: Date, _ clock: ViewClock) -> String {
        let d = clock.now.timeIntervalSince(date)
        if abs(d) < 10 { return "just now" }
        let amount: String
        let a = Int(abs(d).rounded(.down))
        switch a {
        case ..<60: amount = "\(a)s"
        case ..<3600: amount = "\(a / 60)m"
        case ..<86400: amount = "\(a / 3600)h"
        default: amount = "\(a / 86400)d"
        }
        return d > 0 ? "\(amount) ago" : "in \(amount)"
    }

    /// 14:02 UTC today, Dec 12 14:02 UTC this year, 2025-11-03 09:00 UTC
    /// before, in the clock's time zone, named, on a 24-hour clock.
    public static func clock(_ date: Date, _ clock: ViewClock) -> String {
        var cal = Calendar(identifier: .gregorian)
        cal.timeZone = clock.timeZone
        let pattern: String
        if cal.isDate(date, inSameDayAs: clock.now) {
            pattern = "HH:mm"
        } else if cal.component(.year, from: date) == cal.component(.year, from: clock.now) {
            pattern = "MMM d HH:mm"
        } else {
            pattern = "yyyy-MM-dd HH:mm"
        }
        return formatter(pattern, clock.timeZone).string(from: date) + " " + zone(clock.timeZone, at: date)
    }

    /// The whole time, nanoseconds kept, in the clock's time zone, named:
    /// 2026-12-15 13:55:00.000000001 UTC.
    public static func full(_ t: APITime, _ clock: ViewClock) -> String {
        let whole = Date(timeIntervalSince1970: TimeInterval(t.seconds))
        let base = formatter("yyyy-MM-dd HH:mm:ss", clock.timeZone).string(from: whole)
        return base + "." + String(format: "%09d", t.nanoseconds) + " " + zone(clock.timeZone, at: whole)
    }

    /// The zone's short name at that time: PST or PDT, or where macOS has no
    /// name for it, its offset: UTC, UTC+9. macOS writes those as GMT, GMT+9,
    /// and, for some zones on some versions, GMT+0.
    static func zone(_ zone: TimeZone, at date: Date) -> String {
        let name = zone.abbreviation(for: date) ?? zone.identifier
        if name == "GMT+0" { return "UTC" }
        return name.hasPrefix("GMT") ? "UTC" + name.dropFirst(3) : name
    }

    /// A certificate's end: "29 days left, ends Jan 14 00:00", "ends in
    /// 18h, Dec 16 09:00" within a day, "ended Dec 12 09:00".
    public static func cert(_ c: Cert, _ clock: ViewClock) -> String {
        guard let expires = c.expires?.date, let days = c.daysLeft else { return "not seen yet" }
        let when = Self.clock(expires, clock)
        if expires <= clock.now { return "ended \(when)" }
        if days < 1 { return "ends \(relative(expires, clock)), \(when)" }
        return "\(days) day\(days == 1 ? "" : "s") left, ends \(when)"
    }

    /// A command as a shell would take it back: each argument as it is when
    /// it needs no quoting, else in single quotes. Control characters, such
    /// as a newline, show as spaces so no row breaks.
    public static func command(_ args: [String]) -> String {
        args.map { a in
            let shown = String(a.unicodeScalars.map { CharacterSet.controlCharacters.contains($0) ? " " : Character($0) })
            if !shown.isEmpty, shown.unicodeScalars.allSatisfy(plain.contains) { return shown }
            return "'" + shown.replacingOccurrences(of: "'", with: #"'\''"#) + "'"
        }.joined(separator: " ")
    }

    private static let plain = CharacterSet(charactersIn:
        "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_./=:,+@%")

    /// One formatter for each pattern and zone, kept: the views draw
    /// every row's times again each tick. A DateFormatter may format from
    /// several threads at once.
    private static func formatter(_ pattern: String, _ zone: TimeZone) -> DateFormatter {
        formatters.withLock { kept in
            let key = FormatterKey(pattern: pattern, zone: zone)
            if let f = kept[key] { return f.formatter }
            let f = DateFormatter()
            f.locale = Locale(identifier: "en_US_POSIX")
            f.timeZone = zone
            f.dateFormat = pattern
            kept[key] = SharedFormatter(formatter: f)
            return f
        }
    }

    private struct FormatterKey: Hashable {
        var pattern: String
        var zone: TimeZone
    }

    /// A formatter set up once and only read after.
    private struct SharedFormatter: @unchecked Sendable {
        let formatter: DateFormatter
    }

    private static let formatters = Mutex<[FormatterKey: SharedFormatter]>([:])
}
