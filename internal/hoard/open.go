// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hoard

import "allmyram.org/internal/owner"

var _ Laptop = (*owner.Laptop)(nil)

// Open is the Hoard of the laptop whose client config is configPath.
func Open(configPath string) (*Hoard, error) {
	l, err := owner.Open(configPath)
	if err != nil {
		return nil, err
	}
	return New(l.Dir, l), nil
}
