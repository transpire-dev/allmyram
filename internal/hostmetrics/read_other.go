// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build !linux && !darwin

package hostmetrics

import "errors"

// Read is only implemented on Linux and macOS.
func Read(Paths) (Sample, error) {
	return Sample{}, errors.ErrUnsupported
}
