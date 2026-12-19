// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Testing
@testable import HoardUI

@Suite struct AppVersionTests {
    @Test func aReleaseIsNamedAsItsTagIs() {
        #expect(AppVersion.text(["CFBundleShortVersionString": "0.1.3"]) == "Hoard v0.1.3")
    }

    @Test func aBuildThatIsNoReleaseSaysSo() {
        #expect(AppVersion.text(["CFBundleShortVersionString": "0.0.0"]) == "Hoard, not a release")
    }

    @Test func noVersionIsNotMadeUp() {
        #expect(AppVersion.text([:]) == nil)
        #expect(AppVersion.text(nil) == nil)
    }
}
