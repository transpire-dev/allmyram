package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"
	"tailscale.com/types/key"

	"allmyram/internal/egress"
	"allmyram/internal/runner"
	"allmyram/internal/selfcheck"
	"allmyram/internal/skew"
	"allmyram/internal/sshsrv"
	"allmyram/internal/transport"
	"allmyram/internal/trust"
	"allmyram/internal/warden"
)

func runRunner(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("runner", "to run the runner service on a host that lends its idle time (systemd starts it as allmyram-runner). It stops runs left from before a restart, then serves clients over tailcat and runs the egress proxy until SIGINT or SIGTERM.", stderr)
	configPath := fs.String("config", "/etc/allmyram/runner.json", "runner config file (JSON; see runner.Config)")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := serveRunner(ctx, *configPath, stdout); err != nil {
		fmt.Fprintf(stderr, "allmyram runner: %v\n", err)
		return 1
	}
	return 0
}

// serveRunner runs the runner until ctx is done. Proxy decisions go to
// proxyLog as JSON lines.
func serveRunner(ctx context.Context, configPath string, proxyLog io.Writer) error {
	cfg, err := runner.LoadConfig(configPath)
	if err != nil {
		return err
	}
	hostKey, err := loadHostKey(cfg.HostKey)
	if err != nil {
		return err
	}
	hostCert, revs, err := runner.LoadTrustState(cfg)
	if err != nil {
		return err
	}
	allowed, err := parseNodeKeys(cfg.Allowed)
	if err != nil {
		return err
	}
	proxyAddr, err := netip.ParseAddrPort(cfg.ProxyListen)
	if err != nil {
		return fmt.Errorf("proxy_listen: %w", err)
	}
	sinkRecord, err := runner.LoadSinkRecord(cfg)
	if err != nil {
		return err
	}

	backend := warden.Client{Socket: cfg.WardenSocket}
	r := runner.New(cfg, backend)
	defer r.Close()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	tel, err := startTelemetry(ctx, cfg, r, sinkRecord, buildVersion())
	if err != nil {
		return fmt.Errorf("telemetry: %w", err)
	}
	defer func() { cancel(); tel.Wait() }()
	// The runner's own lines also go to the sink. The default logger is
	// left alone: install.sh reads the egress self-check verdict from the
	// journal in its format, and the log package's output (tailcat's) is
	// not the runner's.
	r.SetLog(slog.New(tel.Handler(slog.Default().Handler())))
	if err := r.Reconcile(ctx); err != nil {
		return fmt.Errorf("reconcile runs left from before the restart: %w", err)
	}

	proxy := &egress.Proxy{
		Listen:   proxyAddr,
		Resolver: net.DefaultResolver,
		Dial:     (&net.Dialer{}).DialContext,
		Log:      proxyLog,
		RunIDFor: r.RunIDFor,
	}
	proxyErr := make(chan error, 1)
	go func() { proxyErr <- proxy.Serve(ctx) }()

	// The runner takes no jobs until the check passes, so it can start
	// serving at once. The probe job's only way out is the proxy above.
	// serveRunner waits for it to return: cancelling ctx makes it stop the
	// probe job, which must finish before the process goes.
	egressDone := make(chan struct{})
	defer func() { cancel(); <-egressDone }()
	go func() {
		defer close(egressDone)
		check := func(ctx context.Context) (selfcheck.Report, error) {
			gw, err := lanGateway()
			if err != nil {
				return selfcheck.Report{}, err
			}
			return selfcheck.Run(ctx, backend, r, cfg.StagingRoot, gw.String(), cfg.EgressCheckTailnetPeer)
		}
		watchEgress(ctx, r, slog.Default(), func(ctx context.Context) (selfcheck.Report, error) {
			return retryWhileWardenDown(ctx, check, wardenDownInterval, wardenDownLimit)
		}, egressCheckInterval, egressRetryInterval)
	}()

	clock := newRunnerClock(cfg)
	go clock.Run(ctx)

	srv, err := sshsrv.NewServer(sshsrv.Config{
		Role:        trust.RoleRunner,
		Name:        cfg.Name,
		Owner:       cfg.Owner,
		HostKey:     hostKey,
		HostCert:    hostCert,
		Revocations: revs,
		Store:       runner.FileStore{Config: cfg},
		Commands:    r.Commands(),
		Log:         slog.Default(),
		// Clients learn from the banner how far this runner's clock is
		// off, and a refusal that looks like clock trouble has it checked.
		ClockOffset:     clock.Offset,
		OnSkewedRefusal: clock.Disagreed,
		SinkRecord:      sinkRecord,
		OnSinkRecord:    tel.Apply,
	})
	if err != nil {
		return err
	}
	ln, err := transport.Listen(ctx, cfg.TailcatKeyFile(), allowed, map[uint16]func(net.Conn){
		transport.SSHPort:       func(c net.Conn) { srv.ServeConn(ctx, c) },
		transport.TelemetryPort: tel.Accept,
	})
	if err != nil {
		return err
	}
	tel.SetListener(ln)
	select {
	case <-ctx.Done():
		return nil
	case err := <-proxyErr:
		if err == nil {
			err = errors.New("stopped unexpectedly")
		}
		return fmt.Errorf("egress proxy: %w", err)
	}
}

// newRunnerClock makes the runner's check of its own clock from runner.json's
// ntp_server.
func newRunnerClock(cfg runner.Config) *skew.RunnerClock {
	return &skew.RunnerClock{
		Server:       skew.NTPServer(cfg.NTPServer),
		Query:        skew.QueryNTP,
		KernelSynced: skew.KernelSynced,
		Now:          time.Now,
		Log:          slog.Default(),
	}
}

// lanGateway is the host's IPv4 default gateway, read from the route table.
func lanGateway() (netip.Addr, error) {
	f, err := os.Open("/proc/net/route")
	if err != nil {
		return netip.Addr{}, fmt.Errorf("find the LAN gateway: %w", err)
	}
	defer f.Close()
	return selfcheck.DefaultGateway(f)
}

// loadHostKey reads the runner's SSH host private key. Its certificate is
// checked by sshsrv.NewServer.
func loadHostKey(path string) (ssh.Signer, error) {
	keyPEM, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	key, err := ssh.ParsePrivateKey(keyPEM)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return key, nil
}

// parseNodeKeys parses "nodekey:<hex>" client keys.
func parseNodeKeys(ss []string) ([]key.NodePublic, error) {
	keys := make([]key.NodePublic, 0, len(ss))
	for _, s := range ss {
		var k key.NodePublic
		if err := k.UnmarshalText([]byte(s)); err != nil {
			return nil, fmt.Errorf("allowed: %q is not a node key (nodekey:...): %w", s, err)
		}
		keys = append(keys, k)
	}
	return keys, nil
}
