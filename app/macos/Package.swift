// swift-tools-version: 6.2
// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Gavin Carothers
// (The tools version must be the first line, so the licence comes second.)

// The Mac app for allmyram. HoardKit is its core: the JSON of
// docs/reference/hoard-json.md, the `allmyram serve` child process, the
// client of its HTTP and WebSocket API, and the picture the views show.
// HoardUI holds the view models, which decide every word, symbol and button
// the owner sees, and the SwiftUI views that draw them. Hoard is the app;
// HoardPreviews renders the views to PNG files from HoardFixtures' data.

import PackageDescription

let package = Package(
    name: "Hoard",
    // macOS 15 for Synchronization's Mutex; Observation needs 14.
    platforms: [.macOS(.v15)],
    products: [
        .library(name: "HoardKit", targets: ["HoardKit"]),
        .library(name: "HoardUI", targets: ["HoardUI"]),
        .executable(name: "Hoard", targets: ["Hoard"]),
        .executable(name: "HoardPreviews", targets: ["HoardPreviews"]),
    ],
    targets: [
        .target(name: "HoardKit"),
        .target(name: "HoardUI", dependencies: ["HoardKit"]),
        .target(name: "HoardFixtures", dependencies: ["HoardKit", "HoardUI"]),
        .executableTarget(name: "Hoard", dependencies: ["HoardKit", "HoardUI"]),
        .executableTarget(name: "HoardPreviews", dependencies: ["HoardKit", "HoardUI", "HoardFixtures"]),
        .testTarget(name: "HoardKitTests", dependencies: ["HoardKit"], exclude: ["Fixtures/signing"]),
        .testTarget(name: "HoardUITests", dependencies: ["HoardKit", "HoardUI", "HoardFixtures"]),
    ]
)
