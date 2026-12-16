// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation

/// A time as the API gives it: UTC, RFC 3339, nine fractional digits, such as
/// `2026-12-15T14:07:00.250000000Z`.
///
/// `Date` is a `Double` of seconds and cannot hold nanoseconds this far from
/// its epoch, so the time keeps the text it came as and the exact seconds
/// and nanoseconds beside the `Date`. Ordering and equality go by the exact
/// instant.
///
/// `ISO8601DateFormatter` reads at most three fractional digits, so the text
/// is parsed here by hand. An RFC 3339 time is read with 0 to 9 fractional
/// digits and `Z` or an offset, except a leap second (`:60`), which Unix
/// time cannot order and the API, written in Go, never gives. A JSON integer is read as whole
/// nanoseconds since the Unix epoch, as the sink's rows (an output frame's
/// `time`) give it; its `text` is then the API's shape.
public struct APITime: Sendable, Hashable, Comparable, Codable, CustomStringConvertible {
    /// The time as it was received.
    public let text: String
    /// Whole seconds since the Unix epoch.
    public let seconds: Int64
    /// Nanoseconds past `seconds`, 0 to 999 999 999.
    public let nanoseconds: Int32

    public var date: Date {
        Date(timeIntervalSince1970: Double(seconds) + Double(nanoseconds) / 1e9)
    }

    public var description: String { text }

    public struct ParseError: Error, CustomStringConvertible {
        public let text: String
        public var description: String { "not an RFC 3339 time: \(text)" }
    }

    public init(parsing text: String) throws {
        guard let (s, n) = Self.parse(Array(text.utf8)) else { throw ParseError(text: text) }
        self.text = text
        self.seconds = s
        self.nanoseconds = n
    }

    /// The time `nanosecondsSinceEpoch` after the Unix epoch, as text in the
    /// API's shape.
    public init(nanosecondsSinceEpoch ns: Int64) {
        var s = ns / 1_000_000_000
        var n = ns % 1_000_000_000
        if n < 0 { n += 1_000_000_000; s -= 1 }
        self.seconds = s
        self.nanoseconds = Int32(n)
        self.text = Self.format(seconds: s, nanoseconds: Int32(n))
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.singleValueContainer()
        if let ns = try? c.decode(Int64.self) {
            self.init(nanosecondsSinceEpoch: ns)
            return
        }
        let text = try c.decode(String.self)
        do {
            try self.init(parsing: text)
        } catch {
            throw DecodingError.dataCorruptedError(in: c, debugDescription: "not an RFC 3339 time: \(text)")
        }
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.singleValueContainer()
        try c.encode(text)
    }

    public static func == (a: APITime, b: APITime) -> Bool {
        a.seconds == b.seconds && a.nanoseconds == b.nanoseconds
    }

    public func hash(into h: inout Hasher) {
        h.combine(seconds)
        h.combine(nanoseconds)
    }

    public static func < (a: APITime, b: APITime) -> Bool {
        (a.seconds, a.nanoseconds) < (b.seconds, b.nanoseconds)
    }

    // MARK: parsing and formatting

    /// YYYY-MM-DDTHH:MM:SS[.F{1,9}](Z|±HH:MM)
    private static func parse(_ b: [UInt8]) -> (Int64, Int32)? {
        func digits(_ at: Int, _ count: Int) -> Int64? {
            guard at + count <= b.count else { return nil }
            var v: Int64 = 0
            for i in at..<(at + count) {
                let d = b[i]
                guard d >= 0x30, d <= 0x39 else { return nil }
                v = v * 10 + Int64(d - 0x30)
            }
            return v
        }
        func byte(_ at: Int, _ c: Character) -> Bool {
            at < b.count && b[at] == c.asciiValue!
        }
        guard let year = digits(0, 4), byte(4, "-"), let month = digits(5, 2), byte(7, "-"),
              let day = digits(8, 2), byte(10, "T"), let hour = digits(11, 2), byte(13, ":"),
              let minute = digits(14, 2), byte(16, ":"), let second = digits(17, 2)
        else { return nil }
        // No leap second: Unix time cannot order one, and Go, which writes
        // these times, never gives one.
        guard (1...12).contains(month), day >= 1, day <= daysIn(month: month, year: year),
              hour < 24, minute < 60, second < 60
        else { return nil }

        var i = 19
        var nanos: Int64 = 0
        if byte(i, ".") {
            i += 1
            let start = i
            while i < b.count, b[i] >= 0x30, b[i] <= 0x39 { i += 1 }
            let count = i - start
            guard (1...9).contains(count), let f = digits(start, count) else { return nil }
            nanos = f
            for _ in count..<9 { nanos *= 10 }
        }

        var offset: Int64 = 0
        if byte(i, "Z") {
            i += 1
        } else if byte(i, "+") || byte(i, "-") {
            let sign: Int64 = b[i] == Character("-").asciiValue! ? -1 : 1
            guard let oh = digits(i + 1, 2), byte(i + 3, ":"), let om = digits(i + 4, 2),
                  oh < 24, om < 60 else { return nil }
            offset = sign * (oh * 3600 + om * 60)
            i += 6
        } else {
            return nil
        }
        guard i == b.count else { return nil }

        let days = daysFromCivil(year: year, month: month, day: day)
        let s = days * 86400 + hour * 3600 + minute * 60 + second - offset
        return (s, Int32(nanos))
    }

    private static func format(seconds s: Int64, nanoseconds n: Int32) -> String {
        var days = s / 86400
        var rest = s % 86400
        if rest < 0 { rest += 86400; days -= 1 }
        let (y, m, d) = civilFromDays(days)
        func pad(_ v: Int64, _ w: Int) -> String {
            let t = String(v)
            return String(repeating: "0", count: max(0, w - t.count)) + t
        }
        return "\(pad(y, 4))-\(pad(m, 2))-\(pad(d, 2))T\(pad(rest / 3600, 2)):\(pad(rest / 60 % 60, 2)):\(pad(rest % 60, 2)).\(pad(Int64(n), 9))Z"
    }

    private static func daysIn(month: Int64, year: Int64) -> Int64 {
        switch month {
        case 2:
            let leap = year % 4 == 0 && (year % 100 != 0 || year % 400 == 0)
            return leap ? 29 : 28
        case 4, 6, 9, 11: return 30
        default: return 31
        }
    }

    // Howard Hinnant's days_from_civil and civil_from_days: the proleptic
    // Gregorian calendar in whole integers, so no formatter or time zone is
    // involved.
    private static func daysFromCivil(year: Int64, month: Int64, day: Int64) -> Int64 {
        let y = month <= 2 ? year - 1 : year
        let era = (y >= 0 ? y : y - 399) / 400
        let yoe = y - era * 400
        let doy = (153 * (month + (month > 2 ? -3 : 9)) + 2) / 5 + day - 1
        let doe = yoe * 365 + yoe / 4 - yoe / 100 + doy
        return era * 146097 + doe - 719468
    }

    private static func civilFromDays(_ z0: Int64) -> (Int64, Int64, Int64) {
        let z = z0 + 719468
        let era = (z >= 0 ? z : z - 146096) / 146097
        let doe = z - era * 146097
        let yoe = (doe - doe / 1460 + doe / 36524 - doe / 146096) / 365
        let doy = doe - (365 * yoe + yoe / 4 - yoe / 100)
        let mp = (5 * doy + 2) / 153
        let d = doy - (153 * mp + 2) / 5 + 1
        let m = mp < 10 ? mp + 3 : mp - 9
        return (yoe + era * 400 + (m <= 2 ? 1 : 0), m, d)
    }
}
