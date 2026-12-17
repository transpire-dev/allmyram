// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"

	"allmyram.org/internal/runner"
	"allmyram.org/internal/tartvm"
)

func prepareNative(ctx context.Context, cfg runner.Config) (runner.NativeBackend, error) {
	backend, err := tartvm.New(ctx, cfg.Tart, cfg.StateDir)
	if err != nil || backend == nil {
		return nil, err
	}
	return backend, nil
}
