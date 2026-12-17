// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build !darwin

package main

import (
	"context"
	"errors"

	"allmyram.org/internal/runner"
)

func prepareNative(_ context.Context, cfg runner.Config) (runner.NativeBackend, error) {
	if cfg.Tart != "" {
		return nil, errors.New("Tart requires a Mac runner")
	}
	return nil, nil
}
