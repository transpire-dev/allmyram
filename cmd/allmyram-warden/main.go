// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

// Command allmyram-warden is the only part of allmyram that can reach
// containerd. It runs as its own unprivileged user, listens on a unix socket
// for the runner, and starts, inspects and stops confined job pods. Run as
// root with install, it installs allmyram on the host.
//
//	allmyram-warden [-config /etc/allmyram/warden.json]
//	sudo allmyram-warden install [flags]
//
// The config file is a JSON object with the fields of warden.ServerConfig.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"allmyram.org/internal/probebin"
	"allmyram.org/internal/sdnotify"
	"allmyram.org/internal/version"
	"allmyram.org/internal/warden"
)

const usage = `usage:
  allmyram-warden [-config FILE]     serve the runner (what allmyram-warden.service runs)
  sudo allmyram-warden install [flags]  install allmyram on this host (install -h for its flags)
  sudo allmyram-warden uninstall [--role runner|sink] [--purge]  remove what install added
  allmyram-warden --version          print this binary's version
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

// run dispatches on the first argument: a subcommand, or the server's flags.
func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case "install":
			return install(args[1:], stdin, stdout, stderr)
		case "uninstall":
			return uninstall(args[1:], stdout, stderr)
		case "--version", "-version":
			if len(args) > 1 {
				fmt.Fprintf(stderr, "allmyram-warden: --version takes no arguments\n%s", usage)
				return 2
			}
			fmt.Fprint(stdout, version.Describe("allmyram-warden"))
			return 0
		}
		if len(args[0]) > 0 && args[0][0] != '-' {
			fmt.Fprintf(stderr, "allmyram-warden: unknown command %q\n%s", args[0], usage)
			return 2
		}
	}
	fs := flag.NewFlagSet("allmyram-warden", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, usage, "\nflags:\n")
		fs.PrintDefaults()
	}
	configPath := fs.String("config", "/etc/allmyram/warden.json", "path to the warden's JSON config")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "allmyram-warden: unexpected arguments: %v\n%s", fs.Args(), usage)
		return 2
	}
	if err := serve(*configPath); err != nil {
		fmt.Fprintln(stderr, "allmyram-warden:", err)
		return 1
	}
	return 0
}

func serve(configPath string) error {
	slog.Info("allmyram-warden starting", "version", version.Version())
	b, err := os.ReadFile(configPath)
	if err != nil {
		return err
	}
	cfg, err := warden.ParseConfig(b)
	if err != nil {
		return fmt.Errorf("%s: %w", configPath, err)
	}
	cfg.Probe, err = probebin.Binary()
	if err != nil {
		// Jobs run without it, and the warden says so at start.
		slog.Warn("not mounting the probe in jobs", "err", err)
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
