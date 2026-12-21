// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Gavin Carothers

import Foundation
import Testing
@testable import HoardKit

/// What the macOS prompt says for each thing the owner key is asked to sign.
/// The fixtures are the exact bytes Go hands the owner key
/// (internal/trust/hoardfixture_test.go writes them).
@Suite struct SigningRequestTests {
    static let utc = TimeZone(identifier: "UTC")!

    /// internal/trust/testdata/hoard-signing, found from this file's path.
    static let fixtureDir = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        .deletingLastPathComponent().deletingLastPathComponent()
        .appendingPathComponent("internal/trust/testdata/hoard-signing")

    static func fixture(_ name: String) throws -> Data {
        try Data(contentsOf: fixtureDir.appendingPathComponent(name))
    }

    static func fingerprint(_ name: String) throws -> String {
        try String(contentsOf: fixtureDir.appendingPathComponent(name), encoding: .utf8)
            .trimmingCharacters(in: .whitespacesAndNewlines)
    }

    static func reason(_ data: Data, in zone: TimeZone = utc) -> String {
        SigningRequest.reason(for: data, timeZone: zone)
    }

    static let unrecognized = "sign a request Hoard doesn't recognize"

    @Test func dayKeyCertificate() throws {
        #expect(Self.reason(try Self.fixture("daykey-cert.bin"))
            == "renew allmyram's day key, good from 2026-12-21 22:00 until 2026-12-22 22:05")
    }

    @Test func timesAreInTheGivenTimeZone() throws {
        let zone = TimeZone(identifier: "America/Los_Angeles")!
        #expect(Self.reason(try Self.fixture("daykey-cert.bin"), in: zone)
            == "renew allmyram's day key, good from 2026-12-21 14:00 until 2026-12-22 14:05")
    }

    @Test func approval() throws {
        let fp = try Self.fingerprint("approval.txt")
        #expect(Self.reason(try Self.fixture("approval.bin")) == "approve the client key \(fp)")
    }

    @Test func revocation() throws {
        let fp = try Self.fingerprint("revocation.txt")
        #expect(Self.reason(try Self.fixture("revocation.bin")) == "revoke the client key \(fp), for good")
    }

    @Test func sinkRecord() throws {
        #expect(Self.reason(try Self.fixture("sink-record.bin"))
            == "change which sink allmyram's runners report to")
    }

    @Test func sinkRecordThatClearsTheSink() throws {
        #expect(Self.reason(try Self.fixture("sink-record-clear.bin"))
            == "stop allmyram's runners reporting to a sink, deleting telemetry they hold")
    }

    @Test func sinkRecordWithAllZeroNodeKeyClearsTheSink() {
        let data = Data("allmyram-sink-record-v1\0".utf8) + SSHWire.string(Data([1, 2, 3]))
            + Data(repeating: 0, count: 7) + Data([5]) + SSHWire.string(Data(repeating: 0, count: 32))
        #expect(Self.reason(data)
            == "stop allmyram's runners reporting to a sink, deleting telemetry they hold")
    }

    @Test func emptyDataIsNotRecognized() {
        #expect(Self.reason(Data()) == Self.unrecognized)
    }

    @Test func unknownTagIsNotRecognized() {
        #expect(Self.reason(Data("allmyram-other-v1\0abc".utf8)) == Self.unrecognized)
    }

    @Test func truncatedBodiesAreNotRecognized() throws {
        for name in ["approval.bin", "revocation.bin", "sink-record.bin", "sink-record-clear.bin", "daykey-cert.bin",
                     "daykey-other-key-id.bin", "daykey-id-other-principals.bin", "host-cert-day-key-principal.bin",
                     "long-key-id.bin"] {
            let data = try Self.fixture(name)
            for cut in [1, 5, data.count / 2, data.count - 1] {
                #expect(Self.reason(data.prefix(data.count - cut)) == Self.unrecognized, "\(name) minus \(cut)")
            }
        }
    }

    @Test func tagWithNoBodyIsNotRecognized() {
        for tag in ["allmyram-client-key-v1\0", "allmyram-revoke-v1\0", "allmyram-sink-record-v1\0"] {
            #expect(Self.reason(Data(tag.utf8)) == Self.unrecognized, "\(tag)")
        }
    }

    @Test func trailingBytesAreNotRecognized() throws {
        #expect(Self.reason(try Self.fixture("approval.bin") + Data([0])) == Self.unrecognized)
    }

    @Test func certificateTypeFollowedByGarbageIsNotRecognized() {
        let data = SSHWire.string("ssh-ed25519-cert-v01@openssh.com") + Data([0xde, 0xad, 0xbe, 0xef])
        #expect(Self.reason(data) == Self.unrecognized)
    }

    @Test func plainKeyTypeIsNotRecognized() {
        #expect(Self.reason(SSHWire.string("ssh-ed25519") + SSHWire.string(Data(repeating: 1, count: 32)))
            == Self.unrecognized)
    }

    // MARK: what makes a day key

    /// A day key is what a runner takes for one (internal/trust/verify.go
    /// checkDayCert): a user certificate whose only principal is
    /// allmyram-day-key. Its key ID says nothing.
    @Test func aDayKeyCertificateWithAnyKeyIDIsARenewal() throws {
        #expect(Self.reason(try Self.fixture("daykey-other-key-id.bin"))
            == "renew allmyram's day key, good from 2026-12-21 22:00 until 2026-12-22 22:00")
    }

    @Test func theDayKeysIDWithOtherPrincipalsIsNotADayKey() throws {
        #expect(Self.reason(try Self.fixture("daykey-id-other-principals.bin"))
            == #"sign a user certificate that is not allmyram's day key, named "allmyram day key", for "allmyram-day-key", "root", good from 2026-12-21 22:00 until 2026-12-22 22:00"#)
    }

    @Test func aHostCertificateIsNotADayKey() throws {
        #expect(Self.reason(try Self.fixture("host-cert-day-key-principal.bin"))
            == #"sign a host certificate that is not allmyram's day key, named "allmyram day key", for "allmyram-day-key", good from 2026-12-21 22:00 until 2026-12-22 22:00"#)
    }

    /// A key ID is the requester's own words: its control characters and
    /// quotes go, and it is cut short, so it can't pass for the prompt's.
    @Test func aLongMultiLineKeyIDIsTamed() throws {
        let name = "deploy renew allmyram's day key " + String(repeating: "x", count: 28) + "…"
        #expect(Self.reason(try Self.fixture("long-key-id.bin"))
            == #"sign a user certificate that is not allmyram's day key, named "\#(name)", for "deploy", "root", good from 2026-12-21 22:00 until 2026-12-22 22:00"#)
    }

    @Test func quotesAndControlsInAKeyIDAndPrincipals() {
        let data = Self.certificate(keyID: "a\"b\tc\u{202E}d", principals: ["p\"1", "p\n2"], after: 0, before: 1)
        #expect(Self.reason(data)
            == #"sign a user certificate that is not allmyram's day key, named "a'b c d", for "p'1", "p 2", good from 1970-01-01 00:00 until 1970-01-01 00:00"#)
    }

    @Test func noPrincipalsIsAnyPrincipal() {
        let data = Self.certificate(keyID: "open", principals: [], after: 0, before: 1)
        #expect(Self.reason(data)
            == #"sign a user certificate that is not allmyram's day key, named "open", for any principal, good from 1970-01-01 00:00 until 1970-01-01 00:00"#)
    }

    @Test func manyPrincipalsAreCutShort() {
        let long = String(repeating: "u", count: 100)
        let principals = [long] + (2...30).map { "user\($0)" }
        let data = Self.certificate(keyID: "many", principals: principals, after: 0, before: 1)
        let listed = "\"" + long.prefix(60) + "…\", \"user2\", \"user3\" and 27 more"
        #expect(Self.reason(data)
            == #"sign a user certificate that is not allmyram's day key, named "many", for \#(listed), good from 1970-01-01 00:00 until 1970-01-01 00:00"#)
    }

    @Test func principalsThatDoNotParseAreNotRecognized() {
        var data = Self.certificate(keyID: "x", principals: ["a"], after: 0, before: 1)
        // The principals field's one string claims more bytes than it has.
        let principals = SSHWire.string(SSHWire.string("a"))
        let broken = SSHWire.string(Data([0, 0, 0, 9]) + Data("a".utf8))
        let range = try! #require(data.range(of: principals))
        data.replaceSubrange(range, with: broken)
        #expect(Self.reason(data) == Self.unrecognized)
    }

    /// A certificate as `ssh.Certificate.SignCert` hands it to the signer.
    static func certificate(
        type: String = "ssh-ed25519-cert-v01@openssh.com", certType: UInt32 = 1, keyID: String,
        principals: [String] = ["allmyram-day-key"], after: UInt64, before: UInt64
    ) -> Data {
        func u64(_ v: UInt64) -> Data { withUnsafeBytes(of: v.bigEndian) { Data($0) } }
        func u32(_ v: UInt32) -> Data { withUnsafeBytes(of: v.bigEndian) { Data($0) } }
        let empty = SSHWire.string(Data())
        let fields: [Data] = [
            SSHWire.string(type), SSHWire.string(Data(repeating: 7, count: 32)),
            SSHWire.string(Data(repeating: 9, count: 32)), u64(0), u32(certType), SSHWire.string(keyID),
            SSHWire.string(principals.map { SSHWire.string($0) }.reduce(Data(), +)), u64(after), u64(before),
            empty, empty, empty, SSHWire.string(Data(repeating: 3, count: 51)),
        ]
        return fields.reduce(Data(), +)
    }

    @Test func otherCertificateNamesItsKeyID() {
        let data = Self.certificate(keyID: "SHA256:abc", principals: ["deploy"], after: 1_797_000_000, before: 1_797_086_400)
        #expect(Self.reason(data)
            == #"sign a user certificate that is not allmyram's day key, named "SHA256:abc", for "deploy", good from 2026-12-11 14:40 until 2026-12-12 14:40"#)
    }

    @Test func eachPrincipalIsQuotedOnItsOwn() {
        let one = Self.certificate(keyID: "k", principals: ["deploy, root"], after: 1_797_000_000, before: 1_797_086_400)
        #expect(Self.reason(one).contains(#"for "deploy, root", good"#))
        let two = Self.certificate(keyID: "k", principals: ["deploy", "root"], after: 1_797_000_000, before: 1_797_086_400)
        #expect(Self.reason(two).contains(#"for "deploy", "root", good"#))
    }

    @Test func manyPrincipalsAreCounted() {
        let data = Self.certificate(keyID: "k", principals: ["a", "b", "c", "d", "e"], after: 1_797_000_000, before: 1_797_086_400)
        #expect(Self.reason(data).contains(#"for "a", "b", "c" and 2 more, good"#))
    }

    @Test func dayKeyShapedCertificateAYearAheadStillSaysItsDates() {
        let data = Self.certificate(keyID: "allmyram day key", after: 1_828_000_000, before: 1_828_086_400)
        #expect(Self.reason(data)
            == "renew allmyram's day key, good from 2027-12-05 09:46 until 2027-12-06 09:46")
    }

    /// The all-ones end is OpenSSH's "forever", the one end the verifier
    /// takes as never expiring.
    @Test func certificateWithNoEndSaysSo() {
        let data = Self.certificate(keyID: "forever", principals: ["deploy"], after: 0, before: UInt64.max)
        #expect(Self.reason(data)
            == #"sign a user certificate that is not allmyram's day key, named "forever", for "deploy", good from 1970-01-01 00:00 with no end"#)
    }

    @Test func certificateWithAnUnknownTypeIsNotRecognized() {
        let data = Self.certificate(type: "ssh-future-cert-v01@openssh.com", keyID: "x", after: 0, before: 1)
        #expect(Self.reason(data) == Self.unrecognized)
    }

    @Test func certificateWithTrailingBytesIsNotRecognized() {
        let data = Self.certificate(keyID: "x", after: 0, before: 1) + Data([0])
        #expect(Self.reason(data) == Self.unrecognized)
    }

    /// A finite end too late to format is still an end.
    @Test func validBeforePastTheYear9999IsFarInTheFuture() {
        for before in [UInt64.max - 1, UInt64(1) << 63, 253_402_300_800] {
            let data = Self.certificate(keyID: "far", principals: ["deploy"], after: 0, before: before)
            #expect(Self.reason(data)
                == #"sign a user certificate that is not allmyram's day key, named "far", for "deploy", good from 1970-01-01 00:00 until after the year 9999"#, "\(before)")
        }
    }

    @Test func dayKeyShapedCertificateWithNoEndSaysNoEnd() {
        let data = Self.certificate(keyID: "allmyram day key", after: 1_797_000_000, before: UInt64.max)
        #expect(Self.reason(data) == "renew allmyram's day key, good from 2026-12-11 14:40 with no end")
    }

    @Test func validAfterPastTheYear9999IsNotRecognized() {
        for after in [UInt64.max, UInt64.max - 1, UInt64(1) << 63, 253_402_300_800] {
            let data = Self.certificate(keyID: "far", after: after, before: UInt64.max)
            #expect(Self.reason(data) == Self.unrecognized, "\(after)")
        }
    }

    @Test func lastSecondOfYear9999IsFormatted() {
        let data = Self.certificate(keyID: "far", principals: ["deploy"], after: 0, before: 253_402_300_799)
        #expect(Self.reason(data)
            == #"sign a user certificate that is not allmyram's day key, named "far", for "deploy", good from 1970-01-01 00:00 until 9999-12-31 23:59"#)
    }
}
