// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build !linux

package runner

// canReflink is pads_linux.go's for the developers' Macs, where the
// runner's tests run: pads there are always plain copies.
func canReflink(dir string) bool { return false }

// syncfs is a no-op off Linux, where runners don't run.
func syncfs(dir string) error { return nil }

// fsTypeName names the type of the filesystem holding dir, for the log.
func fsTypeName(dir string) string { return "not Linux" }
