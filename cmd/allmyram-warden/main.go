// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

// Command allmyram-warden is the only part of allmyram that can reach
// containerd. It runs as its own unprivileged user, listens on a unix socket
// for the runner, and starts, inspects and stops confined job pods.
//
//	allmyram-warden [-config /etc/allmyram/warden.json]
//
// The config file is a JSON object with the fields of warden.ServerConfig.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"allmyram.org/internal/sdnotify"
	"allmyram.org/internal/warden"
)

func main() {
	configPath := flag.String("config", "/etc/allmyram/warden.json", "path to the warden's JSON config")
	flag.Parse()
	if err := run(*configPath); err != nil {
		fmt.Fprintln(os.Stderr, "allmyram-warden:", err)
		os.Exit(1)
	}
}

func run(configPath string) error {
	b, err := os.ReadFile(configPath)
	if err != nil {
		return err
	}
	cfg, err := warden.ParseConfig(b)
	if err != nil {
		return fmt.Errorf("%s: %w", configPath, err)
	}
	// allmyram-warden.service is Type=notify, so the runner starts only once
	// the warden's socket takes connections. If the notification fails,
	// systemd fails the start when its timeout passes; this says why.
	cfg.Ready = func() {
		if err := sdnotify.Ready(); err != nil {
			slog.Error("tell systemd the warden is ready", "err", err)
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return warden.Serve(ctx, cfg)
}
