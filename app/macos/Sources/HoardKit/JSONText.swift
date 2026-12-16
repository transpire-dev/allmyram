// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation

/// JSON kept as `serve` wrote it, to the byte: a member picked out of an
/// object, and the whole laid out for reading. Nothing is decoded and
/// encoded again, so key order and the text of every number, as a time in
/// nanoseconds too large for a Double, stay as served.
///
/// Both read JSON that is already known to be well formed; on other input
/// they give something, never a crash, but not anything useful.
public enum JSONText {
    private static let quote = UInt8(ascii: "\"")
    private static let backslash = UInt8(ascii: "\\")
    private static let openBrace = UInt8(ascii: "{")
    private static let closeBrace = UInt8(ascii: "}")
    private static let openBracket = UInt8(ascii: "[")
    private static let closeBracket = UInt8(ascii: "]")
    private static let comma = UInt8(ascii: ",")
    private static let colon = UInt8(ascii: ":")

    private static func isSpace(_ b: UInt8) -> Bool {
        b == 0x20 || b == 0x09 || b == 0x0A || b == 0x0D
    }

    /// `json` with one member or element a line, indented two spaces a
    /// level, and `": "` after each name. Every token is copied as written;
    /// only the whitespace between tokens changes.
    public static func indented(_ json: Data) -> String {
        let b = [UInt8](json)
        var out: [UInt8] = []
        out.reserveCapacity(b.count * 2)
        var depth = 0
        func newline() {
            out.append(0x0A)
            out.append(contentsOf: repeatElement(0x20, count: 2 * depth))
        }
        var i = 0
        while i < b.count {
            let c = b[i]
            switch c {
            case _ where isSpace(c):
                i += 1
            case quote:
                let end = stringEnd(b, from: i)
                out.append(contentsOf: b[i..<end])
                i = end
            case openBrace, openBracket:
                out.append(c)
                let close = c == openBrace ? closeBrace : closeBracket
                let next = skipSpace(b, from: i + 1)
                if next < b.count, b[next] == close {
                    // An empty object or array stays on its line: {} or [].
                    out.append(close)
                    i = next + 1
                } else {
                    depth += 1
                    newline()
                    i += 1
                }
            case closeBrace, closeBracket:
                depth = max(0, depth - 1)
                newline()
                out.append(c)
                i += 1
            case comma:
                out.append(c)
                newline()
                i += 1
            case colon:
                out.append(contentsOf: [colon, 0x20])
                i += 1
            default:
                out.append(c)
                i += 1
            }
        }
        return String(decoding: out, as: UTF8.self)
    }

    /// The bytes of the member `name` of the object `json` is, as written;
    /// nil when `json` is not an object or has no such member. The first
    /// is taken when the name comes twice.
    public static func member(_ name: String, of json: Data) -> Data? {
        let b = [UInt8](json)
        var i = skipSpace(b, from: 0)
        guard i < b.count, b[i] == openBrace else { return nil }
        i += 1
        while true {
            i = skipSpace(b, from: i)
            guard i < b.count, b[i] == quote else { return nil }
            let keyEnd = stringEnd(b, from: i)
            // Decoded, so a name written with escapes is still found.
            let key = try? JSONDecoder().decode(String.self, from: Data(b[i..<keyEnd]))
            i = skipSpace(b, from: keyEnd)
            guard i < b.count, b[i] == colon else { return nil }
            let start = skipSpace(b, from: i + 1)
            let end = valueEnd(b, from: start)
            // By scalar: Swift calls canonically equivalent strings equal.
            if let key, key.unicodeScalars.elementsEqual(name.unicodeScalars) { return Data(b[start..<end]) }
            i = skipSpace(b, from: end)
            guard i < b.count, b[i] == comma else { return nil }
            i += 1
        }
    }

    private static func skipSpace(_ b: [UInt8], from i: Int) -> Int {
        var i = i
        while i < b.count, isSpace(b[i]) { i += 1 }
        return i
    }

    /// Just past the closing quote of the string whose opening quote is at
    /// `i`, or the end of `b` for a string never closed.
    private static func stringEnd(_ b: [UInt8], from i: Int) -> Int {
        var j = i + 1
        while j < b.count {
            switch b[j] {
            case backslash: j += 2
            case quote: return j + 1
            default: j += 1
            }
        }
        return b.count
    }

    /// Just past the value that starts at `i`: a string, an object or array
    /// with all it holds, or a number or word up to what ends it.
    private static func valueEnd(_ b: [UInt8], from i: Int) -> Int {
        guard i < b.count else { return i }
        switch b[i] {
        case quote:
            return stringEnd(b, from: i)
        case openBrace, openBracket:
            var depth = 0
            var j = i
            while j < b.count {
                switch b[j] {
                case quote:
                    j = stringEnd(b, from: j)
                    continue
                case openBrace, openBracket:
                    depth += 1
                case closeBrace, closeBracket:
                    depth -= 1
                    if depth == 0 { return j + 1 }
                default:
                    break
                }
                j += 1
            }
            return b.count
        default:
            var j = i
            while j < b.count, !isSpace(b[j]), b[j] != comma, b[j] != closeBrace, b[j] != closeBracket { j += 1 }
            return j
        }
    }
}
