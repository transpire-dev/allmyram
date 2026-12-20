// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build !race

package sink

// raceDetector is true when the tests run under Go's race detector, which
// makes the code it watches several times slower.
const raceDetector = false
