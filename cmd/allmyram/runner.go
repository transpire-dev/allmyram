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
	"slices"
	"syscall"

	"golang.org/x/crypto/ssh"
	"tailscale.com/types/key"

	"allmyram/internal/egress"
	"allmyram/internal/runner"
	"allmyram/internal/selfcheck"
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
	owner, hostKey, hostCert, err := loadSSHKeys(cfg)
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

	backend := warden.Client{Socket: cfg.WardenSocket}
	r := runner.New(cfg, backend)
	defer r.Close()
	if err := r.Reconcile(ctx); err != nil {
		return fmt.Errorf("reconcile runs left from before the restart: %w", err)
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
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

	srv, err := sshsrv.NewServer(sshsrv.Config{
		Name:        cfg.Name,
		Owner:       owner,
		HostKey:     hostKey,
		HostCert:    hostCert,
		Revocations: trust.NewRevocations(owner),
		Store:       discardStore{},
		Commands:    r.Commands(),
		Log:         slog.Default(),
	})
	if err != nil {
		return err
	}
	if _, err := transport.Listen(ctx, cfg.TailcatKeyFile(), allowed, func(c net.Conn) { srv.ServeConn(ctx, c) }); err != nil {
		return err
	}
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

// lanGateway is the host's IPv4 default gateway, read from the route table.
func lanGateway() (netip.Addr, error) {
	f, err := os.Open("/proc/net/route")
	if err != nil {
		return netip.Addr{}, fmt.Errorf("find the LAN gateway: %w", err)
	}
	defer f.Close()
	return selfcheck.DefaultGateway(f)
}

// discardStore saves nothing: until the runner keeps trust state, received
// revocations and host certificates last only until it restarts.
type discardStore struct{}

func (discardStore) SaveRevocations(*trust.Revocations) error { return nil }
func (discardStore) SaveHostCert(*ssh.Certificate) error      { return nil }

// loadSSHKeys reads the owner's public key (from the ca_public_key file),
// the runner's host key and its certificate, and checks that the
// certificate names this runner and certifies the host key.
func loadSSHKeys(cfg runner.Config) (ssh.PublicKey, ssh.Signer, *ssh.Certificate, error) {
	caText, err := os.ReadFile(cfg.CAPublicKey)
	if err != nil {
		return nil, nil, nil, err
	}
	caKey, _, _, _, err := ssh.ParseAuthorizedKey(caText)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%s: %w", cfg.CAPublicKey, err)
	}
	keyPEM, err := os.ReadFile(cfg.HostKey)
	if err != nil {
		return nil, nil, nil, err
	}
	hostKey, err := ssh.ParsePrivateKey(keyPEM)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%s: %w", cfg.HostKey, err)
	}
	certText, err := os.ReadFile(cfg.HostCert)
	if err != nil {
		return nil, nil, nil, err
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey(certText)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%s: %w", cfg.HostCert, err)
	}
	cert, ok := pub.(*ssh.Certificate)
	if !ok || cert.CertType != ssh.HostCert {
		return nil, nil, nil, fmt.Errorf("%s is not an SSH host certificate", cfg.HostCert)
	}
	if !slices.Contains(cert.ValidPrincipals, cfg.Name) {
		return nil, nil, nil, fmt.Errorf("%s certifies %v, not this runner's name %q", cfg.HostCert, cert.ValidPrincipals, cfg.Name)
	}
	if _, err := ssh.NewCertSigner(cert, hostKey); err != nil {
		return nil, nil, nil, fmt.Errorf("%s does not certify %s: %w", cfg.HostCert, cfg.HostKey, err)
	}
	return caKey, hostKey, cert, nil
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
