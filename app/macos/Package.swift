// swift-tools-version: 6.2
// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Gavin Carothers
// (The tools version must be the first line, so the licence comes second.)

// The Mac app for allmyram. HoardKit is its core: the JSON of
// docs/reference/hoard-json.md, the `allmyram serve` child process, the
// client of its HTTP and WebSocket API, and the picture the views show.

import PackageDescription

let package = Package(
    name: "Hoard",
    // macOS 15 for Synchronization's Mutex; Observation needs 14.
    platforms: [.macOS(.v15)],
    products: [
        .library(name: "HoardKit", targets: ["HoardKit"]),
    ],
    targets: [
        .target(name: "HoardKit"),
        .testTarget(name: "HoardKitTests", dependencies: ["HoardKit"]),
    ]
)
