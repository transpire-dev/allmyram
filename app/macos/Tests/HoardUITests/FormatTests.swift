// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import HoardFixtures
import HoardKit
import Testing
@testable import HoardUI

@Suite struct FormatTests {
    let clock = Fixtures.clock

    func at(_ s: String) -> Date { try! APITime(parsing: s).date }

    @Test func durationsAreCutDownAsTheCommandLineCutsThem() {
        #expect(Format.duration(0) == "0s")
        #expect(Format.duration(45.9) == "45s")
        #expect(Format.duration(60) == "1m")
        #expect(Format.duration(720) == "12m")
        #expect(Format.duration(3599) == "59m")
        #expect(Format.duration(3840) == "1h04m")
        #expect(Format.duration(26 * 3600 + 60) == "26h01m")
        #expect(Format.duration(-3) == "0s")
    }

    @Test func bytesArePowersOf1024WithADecimalOnlyBelowTen() {
        #expect(Format.bytes(0) == "0 B")
        #expect(Format.bytes(1023) == "1023 B")
        #expect(Format.bytes(1024) == "1 KiB")
        #expect(Format.bytes(1536) == "1.5 KiB")
        #expect(Format.bytes(512 << 20) == "512 MiB")
        #expect(Format.bytes(41 << 30) == "41 GiB")
        #expect(Format.bytes(3_435_973_837) == "3.2 GiB")
        #expect(Format.bytes(Int64(9.97 * Double(1 << 30))) == "10 GiB")
        #expect(Format.bytes(3 << 40) == "3 TiB")
    }

    @Test func relativeTimesSayHowLongAgoOrUntil() {
        #expect(Format.relative(at("2026-12-15T14:06:55Z"), clock) == "just now")
        #expect(Format.relative(at("2026-12-15T14:06:20Z"), clock) == "40s ago")
        #expect(Format.relative(at("2026-12-15T14:02:00Z"), clock) == "5m ago")
        #expect(Format.relative(at("2026-12-15T11:00:00Z"), clock) == "3h ago")
        #expect(Format.relative(at("2026-12-12T09:00:00Z"), clock) == "3d ago")
        #expect(Format.relative(at("2026-12-15T14:10:00Z"), clock) == "in 3m")
        #expect(Format.relative(at("2026-12-16T09:00:00Z"), clock) == "in 18h")
    }

    @Test func clockTimesGiveTheDateOnlyWhenItIsNotToday() {
        #expect(Format.clock(at("2026-12-15T14:02:00Z"), clock) == "14:02 UTC")
        #expect(Format.clock(at("2026-12-12T09:00:00Z"), clock) == "Dec 12 09:00 UTC")
        #expect(Format.clock(at("2025-11-03T09:00:00Z"), clock) == "2025-11-03 09:00 UTC")
    }

    @Test func clockTimesAreInTheOwnersZoneAndSayWhichItIs() {
        let la = ViewClock(now: clock.now, timeZone: TimeZone(identifier: "America/Los_Angeles")!)
        #expect(Format.clock(at("2026-12-15T13:58:00Z"), la) == "05:58 PST")
        // Today is the owner's day: 03:00 here is yesterday evening there.
        #expect(Format.clock(at("2026-12-15T03:00:00Z"), la) == "Dec 14 19:00 PST")
        // Summer time where the time falls, not where now falls.
        #expect(Format.clock(at("2026-07-01T12:00:00Z"), la) == "Jul 1 05:00 PDT")
        let tokyo = ViewClock(now: clock.now, timeZone: TimeZone(identifier: "Asia/Tokyo")!)
        #expect(Format.clock(at("2026-12-15T14:02:00Z"), tokyo) == "23:02 UTC+9")
        let delhi = ViewClock(now: clock.now, timeZone: TimeZone(identifier: "Asia/Kolkata")!)
        #expect(Format.clock(at("2026-12-15T14:02:00Z"), delhi) == "19:32 UTC+5:30")
        // macOS abbreviates these GMT, or London GMT+0 on some versions.
        for name in ["UTC", "Etc/UTC", "Europe/London", "Atlantic/Reykjavik"] {
            let there = ViewClock(now: clock.now, timeZone: TimeZone(identifier: name)!)
            #expect(Format.clock(at("2026-12-15T14:02:00Z"), there) == "14:02 UTC")
        }
    }

    @Test func fullTimesKeepEveryNanosecond() throws {
        let t = try APITime(parsing: "2026-12-15T13:55:00.000000001Z")
        #expect(Format.full(t, clock) == "2026-12-15 13:55:00.000000001 UTC")
        let la = ViewClock(now: clock.now, timeZone: TimeZone(identifier: "America/Los_Angeles")!)
        #expect(Format.full(t, la) == "2026-12-15 05:55:00.000000001 PST")
    }

    @Test func certificatesSayWhenTheyEnd() throws {
        func cert(_ json: String) -> Cert { Fixtures.decode(Cert.self, json) }
        #expect(Format.cert(cert(Fixtures.longCert), clock) == "29 days left, ends 2027-01-14 00:00 UTC")
        #expect(Format.cert(cert(Fixtures.cert(Fixtures.t("20:00", day: 16), daysLeft: 1)), clock) == "1 day left, ends Dec 16 20:00 UTC")
        #expect(Format.cert(cert(Fixtures.cert(Fixtures.t("09:00", day: 16), daysLeft: 0)), clock) == "ends in 18h, Dec 16 09:00 UTC")
        #expect(Format.cert(cert(Fixtures.cert(Fixtures.t("09:00", day: 12), daysLeft: -4)), clock) == "ended Dec 12 09:00 UTC")
        #expect(Format.cert(cert(Fixtures.cert(nil, daysLeft: nil)), clock) == "not seen yet")
    }

    @Test func commandsAreQuotedOnlyWhereTheyMustBe() {
        #expect(Format.command(["just", "check"]) == "just check")
        #expect(Format.command(["sh", "-c", "echo hi; exit 3"]) == "sh -c 'echo hi; exit 3'")
        #expect(Format.command(["echo", "it's"]) == #"echo 'it'\''s'"#)
        #expect(Format.command(["printf", "a\nb"]) == "printf 'a b'")
        #expect(Format.command([]) == "")
    }
}

@Suite struct ClockTicksTests {
    func runs(_ json: [String]) -> [Run] { json.map { Fixtures.decode(Run.self, $0) } }

    /// A running run's duration counts seconds, so the clock ticks each
    /// second; with none running, the relative times move slower and a
    /// tick each 15 seconds keeps them close.
    @Test func ticksEachSecondWhileARunIsRunning() {
        #expect(ClockTicks.interval(runs(Fixtures.runsAllWell)) == 1)
        #expect(ClockTicks.interval(runs([Fixtures.runPassed, Fixtures.runFailed])) == 15)
        #expect(ClockTicks.interval([]) == 15)
        // With the feed lost, a running run's duration stops at when it was
        // last heard from, so only the relative times move.
        #expect(ClockTicks.interval(runs(Fixtures.runsAllWell), live: false) == 15)
    }
}
