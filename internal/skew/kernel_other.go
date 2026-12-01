// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build !linux

package skew

// KernelSynced is nil here: x/sys offers no unprivileged way to ask this
// kernel whether it keeps the clock in sync (no Adjtimex outside Linux), so
// the clock is measured instead.
var KernelSynced func() (bool, error)
