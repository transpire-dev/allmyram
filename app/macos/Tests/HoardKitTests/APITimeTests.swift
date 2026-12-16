// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import Testing
@testable import HoardKit

@Suite struct APITimeTests {
    // 2026-12-15T14:07:00Z
    let base: Int64 = 1_797_343_620

    @Test(arguments: [
        ("2026-12-15T14:07:00Z", Int32(0)),
        ("2026-12-15T14:07:00.250Z", Int32(250_000_000)),
        ("2026-12-15T14:07:00.123456Z", Int32(123_456_000)),
        ("2026-12-15T14:07:00.123456789Z", Int32(123_456_789)),
    ])
    func parsesZeroThreeSixAndNineDigits(text: String, nanos: Int32) throws {
        let t = try APITime(parsing: text)
        #expect(t.text == text)
        #expect(t.seconds == base)
        #expect(t.nanoseconds == nanos)
        #expect(abs(t.date.timeIntervalSince1970 - (Double(base) + Double(nanos) / 1e9)) < 1e-6)
    }

    @Test func keepsAllNineDigitsThroughJSON() throws {
        let json = #"["2026-12-15T14:07:00.000000001Z"]"#
        let times = try HoardJSON.decoder.decode([APITime].self, from: Data(json.utf8))
        #expect(times[0].nanoseconds == 1)
        #expect(times[0].text == "2026-12-15T14:07:00.000000001Z")
        let back = try JSONEncoder().encode(times)
        #expect(String(decoding: back, as: UTF8.self) == json)
    }

    @Test func ordersByNanoseconds() throws {
        let a = try APITime(parsing: "2026-12-15T14:07:00.000000001Z")
        let b = try APITime(parsing: "2026-12-15T14:07:00.000000002Z")
        #expect(a < b)
        #expect(a.date == b.date || a.date < b.date)
    }

    @Test func readsAnOffsetAsTheSameInstant() throws {
        let t = try APITime(parsing: "2026-12-15T15:07:00.5+01:00")
        #expect(t.seconds == base)
        #expect(t.nanoseconds == 500_000_000)
    }

    @Test(arguments: ["", "yesterday", "2026-12-15T14:07:00", "2026-12-15T14:07:00.Z",
                      "2026-12-15T14:07:00.1234567890Z", "2026-12-15T14:07:00.12a4Z",
                      // No such day, and a leap second, which Unix time
                      // cannot order and the API never sends.
                      "2026-02-29T00:00:00Z", "2026-04-31T00:00:00Z", "2100-02-29T00:00:00Z",
                      "2016-12-31T23:59:60Z"])
    func refusesWhatIsNotRFC3339(text: String) {
        #expect(throws: APITime.ParseError.self) { try APITime(parsing: text) }
    }

    @Test(arguments: ["2028-02-29T00:00:00Z", "2000-02-29T00:00:00Z"])
    func readsALeapDay(text: String) throws {
        let t = try APITime(parsing: text)
        #expect(APITime(nanosecondsSinceEpoch: t.seconds * 1_000_000_000).text == text.dropLast() + ".000000000Z")
    }

    @Test func readsWholeNanosecondsSinceTheEpoch() throws {
        // The sink's rows, such as an output frame's time, are integers.
        let json = "[1797343620123456789]"
        let times = try HoardJSON.decoder.decode([APITime].self, from: Data(json.utf8))
        #expect(times[0].seconds == base)
        #expect(times[0].nanoseconds == 123_456_789)
        #expect(times[0].text == "2026-12-15T14:07:00.123456789Z")
    }
}
