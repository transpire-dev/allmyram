// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Sample host focus without logging app names or capturing the screen.
// Run from the probe directory with swift focus.swift LOCAL_BASE.
import AppKit

guard CommandLine.arguments.count == 2 else {
    print("Usage: swift focus.swift LOCAL_BASE")
    exit(2)
}
let workspace = NSWorkspace.shared
guard let original = workspace.frontmostApplication else {
    print("No frontmost host application visible to this session")
    exit(2)
}
let experiment = Process()
experiment.executableURL = URL(fileURLWithPath: "/bin/bash")
experiment.arguments = ["run-offline", CommandLine.arguments[1]]
try experiment.run()
var samples = 0
var changed = 0
var missing = 0
var tartSamples = 0
while experiment.isRunning {
    RunLoop.current.run(until: Date(timeIntervalSinceNow: 0.1))
    samples += 1
    if let active = workspace.frontmostApplication {
        if active.bundleIdentifier == "com.github.cirruslabs.tart" { tartSamples += 1 }
        if active.processIdentifier != original.processIdentifier { changed += 1 }
    } else {
        missing += 1
    }
}
experiment.waitUntilExit()
print("Host focus samples: \(samples), changed: \(changed), unavailable: \(missing), Tart frontmost: \(tartSamples)")
guard experiment.terminationReason == .exit else { exit(1) }
if experiment.terminationStatus != 0 { exit(experiment.terminationStatus) }
if tartSamples != 0 || changed != 0 || missing != 0 || samples == 0 { exit(1) }
