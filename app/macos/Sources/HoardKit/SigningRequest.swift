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

    /// The one principal of a day key's certificate (internal/trust
    /// DayKeyPrincipal).
    static let dayKeyPrincipal = "allmyram-day-key"

    /// SSH_CERT_TYPE_USER and SSH_CERT_TYPE_HOST.
    static let userCertificate: UInt32 = 1
    static let hostCertificate: UInt32 = 2

    /// How many characters of a requester's own words the prompt shows.
    static let wordsShown = 60
    /// How many of a certificate's principals the prompt names.
    static let principalsShown = 3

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
        guard reader.uint64() != nil, let certType = reader.uint32(),  // serial, user or host
            let keyIDBytes = reader.string(), let keyID = String(data: keyIDBytes, encoding: .utf8),
            let principalsField = reader.string(), let principals = principals(principalsField),
            let after = reader.uint64(), let before = reader.uint64(),
            reader.string() != nil, reader.string() != nil, reader.string() != nil,  // options, extensions, reserved
            reader.string() != nil,  // the signing key
            reader.isAtEnd
        else { return nil }
        // The all-ones end is OpenSSH's "forever", and the only end the
        // verifier takes as never expiring. No date past 9999 formats
        // sensibly, which is Hoard's own limit: a finite end that late is
        // "after the year 9999", and a start that late makes the request
        // unrecognized.
        guard after <= lastFormattableSecond else { return nil }
        let end = switch before {
        case UInt64.max: "with no end"
        case (lastFormattableSecond + 1)...: "until after the year 9999"
        default: "until \(time(before, timeZone))"
        }
        let validity = "good from \(time(after, timeZone)) \(end)"
        // A day key is what a runner takes for one (internal/trust/verify.go
        // checkDayCert): a user certificate whose only principal is the day
        // key's. Its key ID and key type decide nothing.
        if certType == userCertificate, principals == [dayKeyPrincipal] {
            return "renew allmyram's day key, \(validity)"
        }
        let kind = switch certType {
        case userCertificate: "a user certificate"
        case hostCertificate: "a host certificate"
        default: "a certificate"
        }
        // Each principal in its own quotes, so one named "a, b" reads apart
        // from two; past three, only their count.
        var names = principals.prefix(principalsShown).map { "\"\(shown($0))\"" }.joined(separator: ", ")
        if principals.isEmpty { names = "any principal" }
        if principals.count > principalsShown { names += " and \(principals.count - principalsShown) more" }
        return "sign \(kind) that is not allmyram's day key, named \"\(shown(keyID))\", for \(names), \(validity)"
    }

    /// A certificate's principals field: ssh strings to its end.
    private static func principals(_ field: Data) -> [String]? {
        var reader = WireReader(field)
        var names: [String] = []
        while !reader.isAtEnd {
            guard let bytes = reader.string(), let name = String(data: bytes, encoding: .utf8) else { return nil }
            names.append(name)
        }
        return names
    }

    /// The requester's own words as the prompt may show them, inside its
    /// quotes: control and format characters (newlines, bidi overrides)
    /// become spaces, double quotes become single, and past `wordsShown`
    /// characters it is cut, so it can't pass for the prompt's own words.
    private static func shown(_ words: String) -> String {
        var tamed = String(String.UnicodeScalarView(words.unicodeScalars.map { scalar in
            switch scalar.properties.generalCategory {
            case .control, .format, .lineSeparator, .paragraphSeparator: " "
            default: scalar == "\"" ? "'" : scalar
            }
        }))
        if tamed.count > wordsShown { tamed = tamed.prefix(wordsShown) + "…" }
        return tamed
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
