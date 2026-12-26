// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import Foundation
import HoardKit
import HoardUI
import UserNotifications

/// Tells the owner of each `Notice` with a notification. Permission is
/// asked once, the first time the app runs; macOS remembers the answer.
@MainActor
final class Notifications: NSObject, UNUserNotificationCenterDelegate {
    /// macOS is showing its question and the owner has not answered.
    private(set) var asking = false
    /// UNUserNotificationCenter needs a bundle: run as a bare binary, as
    /// with `swift run`, the app sends no notifications.
    private var available: Bool { Bundle.main.bundleIdentifier != nil }

    func setUp() {
        guard available else { return }
        let center = UNUserNotificationCenter.current()
        center.delegate = self
        Task {
            guard await center.notificationSettings().authorizationStatus == .notDetermined else { return }
            asking = true
            defer { asking = false }
            // Does not return until the owner answers.
            _ = try? await center.requestAuthorization(options: [.alert, .sound])
        }
    }

    func post(_ notice: Notice) {
        guard available else { return }
        guard let words = NoticeContent(notice, ViewClock()) else { return }
        let content = UNMutableNotificationContent()
        content.title = words.title
        content.body = words.body
        content.sound = words.sound ? .default : nil
        let request = UNNotificationRequest(identifier: words.identifier, content: content, trigger: nil)
        UNUserNotificationCenter.current().add(request) { _ in }
    }

    /// Shown also while the app is in front.
    nonisolated func userNotificationCenter(_ center: UNUserNotificationCenter, willPresent notification: UNNotification)
        async -> UNNotificationPresentationOptions {
        [.banner, .list, .sound]
    }
}
