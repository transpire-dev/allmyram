// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import Testing
@testable import HoardKit

@Suite struct JSONTextTests {
    func indented(_ s: String) -> String { JSONText.indented(Data(s.utf8)) }
    func member(_ name: String, _ s: String) -> String? {
        JSONText.member(name, of: Data(s.utf8)).map { String(decoding: $0, as: UTF8.self) }
    }

    @Test func nestedObjectsAndArraysGoOneMemberALineInTheirOrder() {
        #expect(indented(#"{"z":1,"a":{"m":[1,2,{"q":null}],"b":true},"e":[],"o":{}}"#) == """
        {
          "z": 1,
          "a": {
            "m": [
              1,
              2,
              {
                "q": null
              }
            ],
            "b": true
          },
          "e": [],
          "o": {}
        }
        """)
    }

    @Test func stringsAreKeptAsWrittenBracesQuotesAndEscapesIncluded() {
        let s = #"{"a":"{[,:]}","b":"say \"hi\", {x}","c":"back\\","d":"\u00e9\n\t","e":"\\\""}"#
        #expect(indented(s) == #"""
        {
          "a": "{[,:]}",
          "b": "say \"hi\", {x}",
          "c": "back\\",
          "d": "\u00e9\n\t",
          "e": "\\\""
        }
        """#)
    }

    @Test func numbersKeepTheirTextLargeIntegersIncluded() {
        let s = #"{"t":1797343620250000001,"big":18446744073709551616,"f":487.50,"e":1E+3,"n":-0.000}"#
        #expect(indented(s) == """
        {
          "t": 1797343620250000001,
          "big": 18446744073709551616,
          "f": 487.50,
          "e": 1E+3,
          "n": -0.000
        }
        """)
    }

    @Test func whitespaceAsServedIsReplaced() {
        #expect(indented("  {\n\t\"a\" :  [ 1 ,\r\n 2 ] , \"b\":\"x y\" }\n") == """
        {
          "a": [
            1,
            2
          ],
          "b": "x y"
        }
        """)
    }

    @Test func aMemberIsTakenAsWrittenWhateverComesBeforeIt() {
        let body = #"{"sink":{"run":"not this","x":[{"run":1}]},"run":{"key":"k","n":12345678901234567890,"s":"}\""},"after":1}"#
        #expect(member("run", body) == #"{"key":"k","n":12345678901234567890,"s":"}\""}"#)
        #expect(member("after", body) == "1")
        #expect(member("missing", body) == nil)
    }

    @Test func aMemberNameWrittenWithEscapesIsFound() {
        // A raw string: the JSON holds the escape for u, six characters.
        #expect(member("run", #"{"r\u0075n" : [1, 2] }"#) == "[1, 2]")
    }

    @Test func namesThatDifferInTheirScalarsAreDifferentMembers() {
        // e and a combining acute, then a precomposed é: Swift calls the
        // two equal, JSON does not.
        #expect(member("\u{E9}", #"{"e\u0301":1,"\u00e9":2}"#) == "2")
    }

    @Test func onlyATopLevelObjectHasMembers() {
        #expect(member("run", #"[{"run":1}]"#) == nil)
        #expect(member("run", #""run""#) == nil)
        #expect(member("run", "") == nil)
    }
}
