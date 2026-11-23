//go:build linux

// Command allmyram-helper is the only part of allmyram that can reach
// containerd. It runs as its own unprivileged user, listens on a unix socket
// for the runner, and starts, inspects and stops confined job pods.
//
//	allmyram-helper [-config /etc/allmyram/helper.json]
//
// The config file is a JSON object with the fields of helper.ServerConfig.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"allmyram/internal/helper"
)

func main() {
	configPath := flag.String("config", "/etc/allmyram/helper.json", "path to the helper's JSON config")
	flag.Parse()
	if err := run(*configPath); err != nil {
		fmt.Fprintln(os.Stderr, "allmyram-helper:", err)
		os.Exit(1)
	}
}

func run(configPath string) error {
	b, err := os.ReadFile(configPath)
	if err != nil {
		return err
	}
	var cfg helper.ServerConfig
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return fmt.Errorf("%s: %w", configPath, err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return helper.Serve(ctx, cfg)
}
