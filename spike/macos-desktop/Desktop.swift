// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

import SwiftUI

@main
struct Desktop: App {
    @State private var clicked = false

    var body: some Scene {
        MenuBarExtra("Desktop probe", systemImage: "display") {
            VStack {
                Button("Confirm click") { clicked = true }
                if clicked {
                    Text("Click received")
                }
            }.padding()
        }
        .menuBarExtraStyle(.window)
    }
}
