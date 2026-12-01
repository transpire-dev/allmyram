// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build !linux

package hostmetrics

import "errors"

// Read is only implemented on Linux.
func Read(Paths) (Sample, error) {
	return Sample{}, errors.ErrUnsupported
}
