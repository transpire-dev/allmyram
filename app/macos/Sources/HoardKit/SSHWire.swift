// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import CryptoKit
import Foundation

/// The ssh wire encodings (RFC 4251) of an `ecdsa-sha2-nistp256` key and
/// signature (RFC 5656).
public enum SSHWire {
    static let keyType = "ecdsa-sha2-nistp256"

    /// A uint32 length, then the bytes.
    static func string(_ bytes: Data) -> Data {
        var length = UInt32(bytes.count).bigEndian
        return Data(bytes: &length, count: 4) + bytes
    }

    static func string(_ text: String) -> Data {
        string(Data(text.utf8))
    }

    /// An unsigned integer as an ssh mpint: no leading zero bytes, and one
    /// zero byte in front when the top bit is set so it doesn't read as
    /// negative.
    static func mpint(_ value: Data) -> Data {
        let trimmed = value.drop { $0 == 0 }
        guard let first = trimmed.first else { return string(Data()) }
        return string(first & 0x80 != 0 ? Data([0]) + trimmed : Data(trimmed))
    }

    /// The public key as ssh sends it: type, curve name, then the point `Q`
    /// (`0x04 || X || Y`).
    static func publicKeyBlob(_ x963: Data) -> Data {
        string(keyType) + string("nistp256") + string(x963)
    }

    /// What `ssh-keygen -l` prints for a public key blob of any type.
    public static func fingerprint(blob: Data) -> String {
        let digest = Data(SHA256.hash(data: blob)).base64EncodedString()
        return "SHA256:" + digest.replacing("=", with: "")
    }

    public static func fingerprint(_ x963: Data) -> String {
        fingerprint(blob: publicKeyBlob(x963))
    }

    /// A signature as ssh sends it, from CryptoKit's raw `r || s`.
    static func signatureBlob(rawRS: Data) -> Data {
        let half = rawRS.count / 2
        let r = rawRS.prefix(half)
        let s = rawRS.suffix(rawRS.count - half)
        return string(keyType) + string(mpint(Data(r)) + mpint(Data(s)))
    }
}

/// Reads ssh wire fields in order; every read returns nil, without moving, when
/// the bytes run out.
struct WireReader {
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
