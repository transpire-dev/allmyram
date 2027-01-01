// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation

/// Hoard's own version, as the Hoard tab shows it.
public enum AppVersion {
    /// This app's, or nil when it runs outside an app bundle.
    public static var current: String? { text(Bundle.main.infoDictionary) }

    /// "Hoard v0.1.3", as the release's tag names it. Every build but a
    /// release is 0.0.0.
    static func text(_ info: [String: Any]?) -> String? {
        // The numeric bundle version omits the beta suffix.
        guard let version = (info?["AllmyramVersion"] ?? info?["CFBundleShortVersionString"]) as? String else { return nil }
        return version == "0.0.0" ? "Hoard, not a release" : "Hoard v\(version)"
    }
}
