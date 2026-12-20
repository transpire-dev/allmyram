// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/netip"
	"os"
	"time"

	"allmyram.org/internal/egress"
)

// hostNetworksInterval is how often a Mac runner reads the Mac's networks
// for the VM's proxy. A network the Mac joins counts in the proxy at most
// this long after the Mac has an address on it. Reading them is one
// getifaddrs call; the file is rewritten only when they change.
const hostNetworksInterval = 2 * time.Second

// keepHostNetworks lists the Mac's networks, as read returns them, in the
// networks file at path, where the VM's proxy reads them for every request.
// It writes the file before it returns, so a VM started after it finds the
// list, and fails if it can't. It then checks every interval, until ctx is
// done, and closes the channel it returned when it stops. When read fails it
// removes the file: the proxy then refuses every request, rather than let a
// job reach a network the Mac has just joined.
func keepHostNetworks(ctx context.Context, path string, interval time.Duration, read func() ([]netip.Prefix, error), log *slog.Logger) (<-chan struct{}, error) {
	nets, err := read()
	if err != nil {
		return nil, fmt.Errorf("read the Mac's networks for the VM's proxy: %w", err)
	}
	if _, err := egress.SyncNetworksFile(path, nets); err != nil {
		return nil, fmt.Errorf("list the Mac's networks for the VM's proxy: %w", err)
	}
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		t := time.NewTicker(interval)
		defer t.Stop()
		failing := false
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			nets, err := read()
			if err != nil {
				if rerr := os.Remove(path); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
					err = errors.Join(err, rerr)
				}
				if !failing {
					log.Error("read the Mac's networks; the VM's proxy refuses every request until they can be read", "err", err)
				}
				failing = true
				continue
			}
			if failing {
				log.Info("read the Mac's networks again")
				failing = false
			}
			changed, err := egress.SyncNetworksFile(path, nets)
			if err != nil {
				log.Error("list the Mac's networks for the VM's proxy", "file", path, "err", err)
				continue
			}
			if changed {
				log.Info("listed the Mac's networks for the VM's proxy", "networks", len(nets))
			}
		}
	}()
	return stopped, nil
}
