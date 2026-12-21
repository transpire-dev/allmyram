// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation

/// Words what the owner key is being asked to sign, for the macOS prompt.
/// The prompt reads "Hoard is trying to <reason>." (macOS supplies the name,
/// "is trying to" and the full stop), so a reason is a verb phrase.
///
/// The layouts are the ones internal/trust/signed.go signs (a domain tag,
/// then ssh strings) and an ssh certificate without its trailing signature
/// (OpenSSH's PROTOCOL.certkeys), which is what `ssh.Certificate.SignCert`
/// hands its signer.
public enum SigningRequest {
    static let unrecognized = "sign a request Hoard doesn't recognize"

    static let approvalTag = Data("allmyram-client-key-v1\0".utf8)
    static let revocationTag = Data("allmyram-revoke-v1\0".utf8)
    static let sinkRecordTag = Data("allmyram-sink-record-v1\0".utf8)

    /// 9999-12-31T23:59:59Z.
    static let lastFormattableSecond: UInt64 = 253_402_300_799

    static let dayKeyID = "allmyram day key"

    /// How many ssh strings a certificate's public key takes, by certificate
    /// type; the key's own fields are the only ones that differ between types.
    static let keyFieldCounts: [String: Int] = [
        "ssh-ed25519-cert-v01@openssh.com": 1,
        "ecdsa-sha2-nistp256-cert-v01@openssh.com": 2,
        "ecdsa-sha2-nistp384-cert-v01@openssh.com": 2,
        "ecdsa-sha2-nistp521-cert-v01@openssh.com": 2,
        "ssh-rsa-cert-v01@openssh.com": 2,
        "ssh-dss-cert-v01@openssh.com": 4,
        "sk-ssh-ed25519-cert-v01@openssh.com": 2,
        "sk-ecdsa-sha2-nistp256-cert-v01@openssh.com": 3,
    ]

    public static func reason(for data: Data, timeZone: TimeZone) -> String {
        recognizedReason(for: data, timeZone: timeZone) ?? unrecognized
    }

    private static func recognizedReason(for data: Data, timeZone: TimeZone) -> String? {
        if let body = body(of: data, after: approvalTag) {
            var reader = WireReader(body)
            guard reader.string() != nil, let key = reader.string(), !key.isEmpty, reader.isAtEnd else { return nil }
            return "approve the client key \(SSHWire.fingerprint(blob: key))"
        }
        if let body = body(of: data, after: revocationTag) {
            var reader = WireReader(body)
            guard reader.string() != nil, let key = reader.string(), !key.isEmpty, reader.isAtEnd else { return nil }
            return "revoke the client key \(SSHWire.fingerprint(blob: key)), for good"
        }
        if let body = body(of: data, after: sinkRecordTag) {
            var reader = WireReader(body)
            guard reader.string() != nil, reader.uint64() != nil, let node = reader.string(), reader.isAtEnd
            else { return nil }
            if node.allSatisfy({ $0 == 0 }) {
                return "stop allmyram's runners reporting to a sink, deleting telemetry they hold"
            }
            guard node.count == 32 else { return nil }
            return "change which sink allmyram's runners report to"
        }
        return certificateReason(data, timeZone: timeZone)
    }

    private static func body(of data: Data, after tag: Data) -> Data? {
        data.starts(with: tag) ? data.dropFirst(tag.count) : nil
    }

    private static func certificateReason(_ data: Data, timeZone: TimeZone) -> String? {
        var reader = WireReader(data)
        guard let typeBytes = reader.string(), let type = String(data: typeBytes, encoding: .utf8),
            let keyFields = keyFieldCounts[type], reader.string() != nil  // nonce
        else { return nil }
        for _ in 0..<keyFields where reader.string() == nil { return nil }
        guard reader.uint64() != nil, reader.uint32() != nil,  // serial, user or host
            let keyIDBytes = reader.string(), let keyID = String(data: keyIDBytes, encoding: .utf8),
            reader.string() != nil,  // principals
            let after = reader.uint64(), let before = reader.uint64(),
            reader.string() != nil, reader.string() != nil, reader.string() != nil,  // options, extensions, reserved
            reader.string() != nil,  // the signing key
            reader.isAtEnd
        else { return nil }
        // Dates past the year 9999 are what OpenSSH uses for "no end" (all ones);
        // a start that late means nothing, and nothing may format it.
        guard after <= lastFormattableSecond else { return nil }
        let validity = "good from \(time(after, timeZone)) " + (
            before > lastFormattableSecond ? "with no end" : "until \(time(before, timeZone))")
        if type == "ssh-ed25519-cert-v01@openssh.com", keyID == dayKeyID {
            return "renew allmyram's day key, \(validity)"
        }
        return "sign a certificate named \"\(keyID)\", \(validity)"
    }

    /// `yyyy-MM-dd HH:mm` in `timeZone`, from seconds since the epoch.
    private static func time(_ seconds: UInt64, _ timeZone: TimeZone) -> String {
        let formatter = DateFormatter()
        formatter.locale = Locale(identifier: "en_US_POSIX")
        formatter.calendar = Calendar(identifier: .gregorian)
        formatter.timeZone = timeZone
        formatter.dateFormat = "yyyy-MM-dd HH:mm"
        return formatter.string(from: Date(timeIntervalSince1970: TimeInterval(seconds)))
    }
}

/// Reads ssh wire fields in order; every read returns nil, without moving, when
/// the bytes run out.
private struct WireReader {
    private var rest: Data

    init(_ data: Data) { rest = Data(data) }

    var isAtEnd: Bool { rest.isEmpty }

    mutating func uint32() -> UInt32? {
        guard rest.count >= 4 else { return nil }
        let value = rest.prefix(4).reduce(UInt32(0)) { $0 << 8 | UInt32($1) }
        rest = rest.dropFirst(4)
        return value
    }

    mutating func uint64() -> UInt64? {
        guard rest.count >= 8 else { return nil }
        let value = rest.prefix(8).reduce(UInt64(0)) { $0 << 8 | UInt64($1) }
        rest = rest.dropFirst(8)
        return value
    }

    mutating func string() -> Data? {
        guard rest.count >= 4 else { return nil }
        let length = rest.prefix(4).reduce(0) { $0 << 8 | Int($1) }
        guard rest.count - 4 >= length else { return nil }
        let value = Data(rest.dropFirst(4).prefix(length))
        rest = Data(rest.dropFirst(4 + length))
        return value
    }
}
