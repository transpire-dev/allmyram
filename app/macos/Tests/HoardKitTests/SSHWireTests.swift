// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import Testing
@testable import HoardKit

/// The ssh encodings of a P-256 key and its signature (RFC 4251, 5656).
@Suite struct SSHWireTests {
    @Test func fingerprintMatchesSshKeygen() throws {
        let key = SoftwareOwnerKey(prompts: false)
        let blob = SSHWire.publicKeyBlob(key.publicKeyX963)
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("hoard-sshwire-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: dir) }
        let file = dir.appendingPathComponent("key.pub")
        try "ecdsa-sha2-nistp256 \(blob.base64EncodedString()) test\n".write(to: file, atomically: true, encoding: .utf8)

        let p = Process()
        p.executableURL = URL(fileURLWithPath: "/usr/bin/ssh-keygen")
        p.arguments = ["-lf", file.path]
        let out = Pipe()
        p.standardOutput = out
        try p.run()
        let text = String(decoding: out.fileHandleForReading.readDataToEndOfFile(), as: UTF8.self)
        p.waitUntilExit()
        #expect(p.terminationStatus == 0)
        let reported = try #require(text.split(separator: " ").first { $0.hasPrefix("SHA256:") })
        #expect(String(reported) == SSHWire.fingerprint(key.publicKeyX963))
        #expect(SSHWire.fingerprint(blob: blob) == SSHWire.fingerprint(key.publicKeyX963))
    }

    @Test func publicKeyBlobLayout() {
        let q = Data([0x04] + [UInt8](repeating: 7, count: 64))
        let blob = SSHWire.publicKeyBlob(q)
        var expected = Data([0, 0, 0, 19]) + Data("ecdsa-sha2-nistp256".utf8)
        expected += Data([0, 0, 0, 8]) + Data("nistp256".utf8)
        expected += Data([0, 0, 0, 65]) + q
        #expect(blob == expected)
    }

    @Test func signatureBlobMpints() {
        // r has its top bit set, so it needs a leading zero; s has leading
        // zero bytes, which an mpint trims.
        let r = Data([0x80] + [UInt8](repeating: 1, count: 31))
        let s = Data([0, 0] + [UInt8](repeating: 2, count: 30))
        let blob = SSHWire.signatureBlob(rawRS: r + s)

        let rEnc = Data([0, 0, 0, 33, 0]) + r
        let sEnc = Data([0, 0, 0, 30]) + Data(repeating: 2, count: 30)
        let inner = rEnc + sEnc
        var expected = Data([0, 0, 0, 19]) + Data("ecdsa-sha2-nistp256".utf8)
        expected += Data([0, 0, 0, UInt8(inner.count)]) + inner
        #expect(blob == expected)
    }

    @Test func zeroScalarIsAnEmptyMpint() {
        let blob = SSHWire.signatureBlob(rawRS: Data(repeating: 0, count: 64))
        #expect(blob.suffix(8) == Data([0, 0, 0, 0, 0, 0, 0, 0]))
    }
}
