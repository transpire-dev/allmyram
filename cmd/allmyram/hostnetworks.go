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
// done, and closes the channel it returned when it stops. When it can't read
// the networks or write the file it removes the file: the proxy then refuses
// every request, rather than let a job reach a network the Mac has just
// joined.
func keepHostNetworks(ctx context.Context, path string, interval time.Duration, read func() ([]netip.Prefix, error), log *slog.Logger) (<-chan struct{}, error) {
	if _, err := syncHostNetworks(path, read); err != nil {
		return nil, fmt.Errorf("list the Mac's networks for the VM's proxy: %w", err)
	}
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		t := time.NewTicker(interval)
		defer t.Stop()
		// What the proxy reads now. Each change is logged once, not every
		// interval.
		const (
			listed    = iota // the current list
			withdrawn        // no list: the proxy refuses every request
			stale            // an old list neither replaced nor removed
		)
		state := listed
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			changed, err := syncHostNetworks(path, read)
			if err != nil {
				// A list that may be out of date must not stay where the proxy
				// reads it.
				next := withdrawn
				if rerr := os.Remove(path); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
					next, err = stale, errors.Join(err, rerr)
				}
				if next != state {
					if next == stale {
						log.Error("list the Mac's networks for the VM's proxy, or remove the old list; the proxy may still use it", "file", path, "err", err)
					} else {
						log.Error("list the Mac's networks for the VM's proxy; it refuses every request until they are listed", "file", path, "err", err)
					}
				}
				state = next
				continue
			}
			if state != listed {
				log.Info("listed the Mac's networks for the VM's proxy again")
				state = listed
			} else if changed {
				log.Info("listed the Mac's networks for the VM's proxy", "file", path)
			}
		}
	}()
	return stopped, nil
}

// syncHostNetworks reads the Mac's networks and makes the file at path list
// them, reporting whether it wrote.
func syncHostNetworks(path string, read func() ([]netip.Prefix, error)) (bool, error) {
	nets, err := read()
	if err != nil {
		return false, fmt.Errorf("read the Mac's networks: %w", err)
	}
	return egress.SyncNetworksFile(path, nets)
}
