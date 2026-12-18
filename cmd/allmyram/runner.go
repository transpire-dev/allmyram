// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"
	"tailscale.com/types/key"

	"allmyram.org/internal/egress"
	"allmyram.org/internal/limavm"
	"allmyram.org/internal/preflight"
	"allmyram.org/internal/runner"
	"allmyram.org/internal/selfcheck"
	"allmyram.org/internal/skew"
	"allmyram.org/internal/sshsrv"
	"allmyram.org/internal/transport"
	"allmyram.org/internal/trust"
	"allmyram.org/internal/version"
	"allmyram.org/internal/vmimage"
	"allmyram.org/internal/vmpayload"
	"allmyram.org/internal/warden"
)

func runRunner(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("runner", "to run the runner service on a host that lends its idle time: on Linux systemd starts it as allmyram-runner, and on a Mac launchd starts it as the LaunchAgent name.allmyram.runner. It stops runs left from before a restart, then serves clients over tailcat until SIGINT or SIGTERM. On Linux it also runs the egress proxy; on a Mac its Lima VM runs the proxy.", stderr)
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
	slog.Info("allmyram runner starting", "version", version.Version())
	cfg, err := runner.LoadConfig(configPath)
	if err != nil {
		return err
	}
	if err := checkHostTools(ctx, cfg, slog.Default(), hostToolsHold); err != nil {
		// Stopped during the check or its hold: a clean exit, so that systemd
		// doesn't restart a runner that was asked to stop.
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	id, err := loadRunnerIdentity(cfg)
	if err != nil {
		return err
	}
	if cfg.Backend == runner.BackendLima {
		return serveLimaRunner(ctx, configPath, cfg, id)
	}
	if cfg.Backend == runner.BackendMacOS {
		native, err := prepareNative(ctx, cfg)
		if err != nil {
			return err
		}
		if native == nil {
			return errors.New("macOS-only runner requires Tart")
		}
		return serveMacRunner(ctx, cfg, id, runner.New(cfg, nil), native, nil)
	}
	proxyAddr, err := netip.ParseAddrPort(cfg.ProxyListen)
	if err != nil {
		return fmt.Errorf("proxy_listen: %w", err)
	}
	sinkRecord := runner.LoadSinkRecord(cfg, slog.Default())

	backend := warden.Client{Socket: cfg.WardenSocket}
	r := runner.New(cfg, backend)

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// The tailcat listener carries the sink's connection, which must outlast
	// ctx until stopRunner has shipped the stopped runs' ends.
	lnCtx, closeListener := context.WithCancel(context.WithoutCancel(ctx))
	defer closeListener()
	tel := startTelemetry(cfg, r, sinkRecord, version.Version())
	// Stops the runs, then telemetry, which ships their ends.
	defer stopRunner(r, tel)
	// The runner's own lines also go to the sink. The default logger is
	// left alone: allmyram-warden install reads the egress self-check verdict from the
	// journal in its format, and the log package's output (tailcat's) is
	// not the runner's.
	r.SetLog(slog.New(tel.Handler(slog.Default().Handler())))
	if err := r.Reconcile(ctx); err != nil {
		return fmt.Errorf("reconcile runs left from before the restart: %w", err)
	}
	r.DropArtifactsOf(revokedKeys(id.revs))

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
			hostAddrs, err := selfcheck.HostAddrs()
			if err != nil {
				return selfcheck.Report{}, err
			}
			return selfcheck.Run(ctx, backend, r, cfg.StagingRoot, gw.String(), hostAddrs)
		}
		watchEgress(ctx, r, slog.Default(), func(ctx context.Context) (selfcheck.Report, error) {
			return retryWhileWardenDown(ctx, check, wardenDownInterval, wardenDownLimit)
		}, egressCheckInterval, egressRetryInterval)
	}()

	if err := listenForClients(ctx, lnCtx, cfg, r, id, tel, sinkRecord); err != nil {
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

// hostToolsHold is how long a runner whose host tools refuse waits before it
// exits. systemd restarts the runner 5 seconds after it fails and launchd 10
// seconds after it exits; without the wait each restart would log the same
// refusal again. A fixed host is noticed at the next start.
var hostToolsHold = time.Minute

// checkHostTools checks the host tools the runner runs, as it will run them:
// git from its own PATH and, on a Mac, limactl at cfg.Limactl. It logs each
// problem, and when one refuses it waits hold (or until ctx ends) and returns
// the refusal.
func checkHostTools(ctx context.Context, cfg runner.Config, log *slog.Logger, hold time.Duration) error {
	limactl := ""
	if cfg.Backend == runner.BackendLima {
		limactl = cfg.Limactl
	}
	problems := preflight.Check(ctx, os.Environ(), limactl)
	// A stop while a tool was answering is a stop: the tool's failure to
	// answer says nothing about it.
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, p := range problems {
		if p.Refuse {
			log.Error(selfcheck.HostToolsRefusedMsg, "problem", p.Message)
		} else {
			log.Warn(hostToolsWarnMsg, "problem", p.Message)
		}
	}
	err := preflight.Refusal(problems)
	if err == nil {
		return nil
	}
	select {
	case <-ctx.Done():
	case <-time.After(hold):
	}
	return err
}

const hostToolsWarnMsg = "host tools: warning"

// runnerIdentity is what the runner proves itself and admits clients with:
// its host key and the owner-signed certificate and revocations it holds,
// and the node keys of the clients allowed to connect.
type runnerIdentity struct {
	hostKey  ssh.Signer
	hostCert *ssh.Certificate
	revs     *trust.Revocations
	allowed  []key.NodePublic
}

// revokedKeys returns the client keys revs revokes, so that the runner
// deletes their runs' artifacts at start: a revocation that arrived while
// a run was ending, or before a restart, finds them then.
func revokedKeys(revs *trust.Revocations) []ssh.PublicKey {
	var keys []ssh.PublicKey
	for _, r := range revs.List() {
		keys = append(keys, r.Key)
	}
	return keys
}

// loadRunnerIdentity reads the runner's identity from cfg and its state
// directory.
func loadRunnerIdentity(cfg runner.Config) (runnerIdentity, error) {
	var id runnerIdentity
	var err error
	if id.hostKey, err = loadHostKey(cfg.HostKey); err != nil {
		return id, err
	}
	if id.hostCert, id.revs, err = runner.LoadTrustState(cfg); err != nil {
		return id, err
	}
	if id.allowed, err = parseNodeKeys(cfg.Allowed); err != nil {
		return id, err
	}
	return id, nil
}

// listenForClients serves r's commands to the allowed clients over tailcat,
// and the runner's telemetry tel to its sink, until ctx is done. The tailcat
// listener itself runs until lnCtx is done, so that telemetry can still reach
// the sink while the runner stops. sinkRecord is the sink record the runner
// holds, or nil. It also starts the runner's check of its own clock.
func listenForClients(ctx, lnCtx context.Context, cfg runner.Config, r *runner.Runner, id runnerIdentity, tel *runnerTelemetry, sinkRecord *trust.SinkRecord) error {
	clock := newRunnerClock(cfg)
	go clock.Run(ctx)

	srv, err := sshsrv.NewServer(sshsrv.Config{
		Role:        trust.RoleRunner,
		Name:        cfg.Name,
		Owner:       cfg.Owner,
		HostKey:     id.hostKey,
		HostCert:    id.hostCert,
		Revocations: id.revs,
		Store:       runner.FileStore{Config: cfg},
		Commands:    r.Commands(),
		Log:         slog.Default(),
		// Clients learn from the banner how far this runner's clock is
		// off, and a refusal that looks like clock trouble has it checked.
		ClockOffset:     clock.Offset,
		OnSkewedRefusal: clock.Disagreed,
		SinkRecord:      sinkRecord,
		OnSinkRecord:    tel.Apply,
		OnRevoked:       r.DropArtifactsOf,
	})
	if err != nil {
		return err
	}
	// A first start picks its DERP region under Listen's context, so ctx
	// must be able to end that; once Listen returns, only lnCtx ends the
	// listener.
	setupCtx, cancelSetup := context.WithCancel(lnCtx)
	stopWatching := context.AfterFunc(ctx, cancelSetup)
	ln, err := transport.Listen(setupCtx, cfg.TailcatKeyFile(), id.allowed, map[uint16]func(net.Conn){
		transport.SSHPort:       func(c net.Conn) { srv.ServeConn(ctx, c) },
		transport.TelemetryPort: tel.Accept,
	})
	stopWatching()
	if err != nil {
		return err
	}
	tel.SetListener(ln)
	return nil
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

// prepareShareDirs makes the share and its directories, mode 0700, and
// tightens any that already exist with another mode. The runner stages a
// run's workspace before the Create that starts the VM, so they must exist
// before the VM ever has. They hold staged workspaces, logs and the pod map,
// and the VM enforces no permission bits on the share
// (docs/experiments/18-crossing-into-lima-vm.md), so wider bits would only
// open them to the Mac's other users. A running workspace is on the VM's own
// disk.
func prepareShareDirs(cfg runner.Config) error {
	for _, dir := range []string{cfg.ShareDir(), cfg.StagingRoot, filepath.Join(cfg.ShareDir(), "logs"), cfg.PodMapDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("prepare the VM's share: %w", err)
		}
		fi, err := os.Stat(dir)
		if err != nil {
			return fmt.Errorf("prepare the VM's share: %w", err)
		}
		if fi.Mode().Perm() != 0o700 {
			if err := os.Chmod(dir, 0o700); err != nil {
				return fmt.Errorf("prepare the VM's share: %w", err)
			}
		}
	}
	return nil
}

// ownerRegistries reads the owner's registry allowlist, <stateDir>/registries,
// which goes into the VM's warden.json. It is nil when there is none, and the
// warden's defaults apply; a file that names no registry allows none.
func ownerRegistries(stateDir string) ([]string, error) {
	path := filepath.Join(stateDir, "registries")
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the registry allowlist: %w", err)
	}
	registries, err := parseRegistries(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return registries, nil
}

var registryRE = regexp.MustCompile(`^[A-Za-z0-9.-]+(:[0-9]+)?$`)

// parseRegistries reads a registry allowlist as allmyram-warden install
// does: one host[:port] per line, after its # comment and spaces are gone.
// The list is never nil.
func parseRegistries(text []byte) ([]string, error) {
	registries := []string{}
	sc := bufio.NewScanner(bytes.NewReader(text))
	for sc.Scan() {
		line, _, _ := strings.Cut(sc.Text(), "#")
		line = strings.Join(strings.Fields(line), "")
		if line == "" {
			continue
		}
		if !registryRE.MatchString(line) {
			return nil, fmt.Errorf("%s is not a registry host[:port]", line)
		}
		registries = append(registries, line)
	}
	return registries, sc.Err()
}

// downloadTimeout bounds one download, such as the VM image's 272 MB:
// 30 minutes allows down to about 1.2 Mbit/s.
const downloadTimeout = 30 * time.Minute

// The runner's lines around fetching the VM image on a first start;
// `allmyram install` waits for the second after the first.
const (
	vmImageDownloadingMsg = "downloading the VM image"
	vmImageReadyMsg       = "VM image ready"
	nativeReadyMsg        = "native macOS runner ready"
)

// httpFetch GETs rawURL and returns the body of a 200; any other status is
// an error, and a 200 with a web page (Content-Type text/html) is
// vmimage.ErrWebPage. Its errors leave out rawURL, which the caller names.
func httpFetch(ctx context.Context, rawURL string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := (&http.Client{Timeout: downloadTimeout}).Do(req)
	if err != nil {
		// The client's *url.Error repeats the method and URL.
		var ue *url.Error
		if errors.As(err, &ue) {
			return nil, ue.Err
		}
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("status %s", resp.Status)
	}
	if ct := resp.Header.Get("Content-Type"); strings.HasPrefix(strings.ToLower(ct), "text/html") {
		resp.Body.Close()
		return nil, fmt.Errorf("%w (Content-Type %s)", vmimage.ErrWebPage, ct)
	}
	return resp.Body, nil
}

// vmStopTimeout bounds stopping the VM when the runner exits.
const vmStopTimeout = 2 * time.Minute

// serveLimaRunner runs a Mac runner, whose sandboxes are in a Lima VM it
// owns, until ctx is done. It starts no egress proxy (the VM runs it) and no
// periodic self-check: the backend checks the VM on each start, before
// admitting a run into it.
func serveLimaRunner(ctx context.Context, configPath string, cfg runner.Config, id runnerIdentity) error {
	// Reap any guest even if Lima setup or shutdown fails.
	native, nativeErr := prepareNative(ctx, cfg)
	cacheDir := filepath.Join(cfg.StateDir, "cache")
	vm, err := limavm.New(limavm.Config{
		Limactl: cfg.Limactl, Home: cfg.LimaHome(), ShareDir: cfg.ShareDir(), BinDir: cfg.VMBinDir(),
		Image: vmimage.Raw(cacheDir), ImageSHA512: vmimage.SHA512, CPUs: cfg.VMCPUs, Memory: cfg.VMMemory,
	})
	if err != nil {
		return fmt.Errorf("%s: %w", configPath, err)
	}
	registries, err := ownerRegistries(cfg.StateDir)
	if err != nil {
		return err
	}
	shareMac := cfg.ShareDir()
	vmWarden := warden.Client{Socket: vm.WardenSocket()}
	// The probe goes straight to the VM's warden: the backend runs this check
	// from its Create, holding its lock, so a probe through the backend would
	// wait on itself.
	probeBackend := limavm.NewWardenView(vmWarden, shareMac, limavm.GuestShare)
	// The check needs the runner, to track its probe and open its gate, and
	// the runner needs the backend, which needs the check. The backend runs
	// the check only from a Create, so r is set by then.
	var r *runner.Runner
	runCheck := func(ctx context.Context) (selfcheck.Report, error) {
		gw, err := lanGateway()
		if err != nil {
			return selfcheck.Report{}, err
		}
		hostAddrs, err := selfcheck.HostAddrs()
		if err != nil {
			return selfcheck.Report{}, err
		}
		// The Mac as the VM sees it: a job must not reach it there either.
		vmGateway, err := vm.Gateway(ctx)
		if err != nil {
			return selfcheck.Report{}, err
		}
		hostAddrs = append(hostAddrs, vmGateway)
		return retryWhileWardenDown(ctx, func(ctx context.Context) (selfcheck.Report, error) {
			return selfcheck.Run(ctx, probeBackend, r, cfg.StagingRoot, gw.String(), hostAddrs)
		}, wardenDownInterval, wardenDownLimit)
	}
	backend := limavm.NewBackend(vm, vmWarden, func(ctx context.Context) error {
		return vmEgressChecker(runCheck, r, slog.Default())(ctx)
	}, cfg.VMIdleStop, shareMac, limavm.GuestShare)

	// No sandbox from before may outlive the restart, and stopping the VM
	// stops them all. This comes first, so that a failed download below
	// still leaves no VM running.
	if err := errors.Join(nativeErr, backend.StopIfRunning(ctx)); err != nil {
		return fmt.Errorf("prepare Mac runner VMs: %w", err)
	}
	// Runs after r.Close, which stops the runs: a VM with nothing to do
	// should not hold the Mac's memory until the runner's next start.
	defer func() {
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), vmStopTimeout)
		defer cancel()
		if err := backend.StopIfRunning(sctx); err != nil {
			slog.Error("stop the VM", "err", err)
		}
	}()

	// New only checks the config; the VM is created later, on its first
	// start, from the pinned image and vm-bin. The image comes from the
	// cache once it is there. Assembling vm-bin on every start keeps it
	// matching this binary, and an upgrade's new contents change the VM's
	// build hash, which recreates the VM.
	fetch := func(ctx context.Context, url string) (io.ReadCloser, error) {
		slog.Info(vmImageDownloadingMsg, "url", url)
		return httpFetch(ctx, url)
	}
	if _, err := vmimage.Ensure(ctx, cacheDir, fetch); err != nil {
		return err
	}
	slog.Info(vmImageReadyMsg)
	if err := vmpayload.Assemble(ctx, cfg.VMBinDir(), vmpayload.WardenConfig(registries)); err != nil {
		return err
	}
	if err := prepareShareDirs(cfg); err != nil {
		return err
	}

	r = runner.New(cfg, backend)
	return serveMacRunner(ctx, cfg, id, r, native, backend)
}

// A native-only runner has no Linux VM to prepare, warm or probe.
func serveMacRunner(ctx context.Context, cfg runner.Config, id runnerIdentity, r *runner.Runner, native runner.NativeBackend, linux warmer) error {
	sinkRecord := runner.LoadSinkRecord(cfg, slog.Default())
	if native != nil {
		if err := r.EnableMacOS(native); err != nil {
			r.Close()
			return err
		}
	}
	// Telemetry as on Linux; it sets r's hooks, so it starts before
	// Reconcile. Host readings are Linux-only (hostmetrics), so a Mac's
	// heartbeats carry none.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// The tailcat listener carries the sink's connection, which must outlast
	// ctx until stopRunner has shipped the stopped runs' ends.
	lnCtx, closeListener := context.WithCancel(context.WithoutCancel(ctx))
	defer closeListener()
	tel := startTelemetry(cfg, r, sinkRecord, version.Version())
	// Stops the runs, then telemetry, which ships their ends.
	defer stopRunner(r, tel)
	// The runner's own lines also go to the sink. The default logger is
	// left alone: `allmyram install` reads the start-up verdict from the log
	// in its format.
	r.SetLog(slog.New(tel.Handler(slog.Default().Handler())))
	if err := r.Reconcile(ctx); err != nil {
		return fmt.Errorf("reconcile runs left from before the restart: %w", err)
	}
	r.DropArtifactsOf(revokedKeys(id.revs))
	// Lima checks egress on each boot. A native guest checks its own
	// isolation before it receives a snapshot and never opens the Linux gate.
	if linux != nil {
		r.SetEgressReady(true)
		warmCtx, cancelWarm := context.WithCancel(ctx)
		waitWarm := warmInBackground(warmCtx, linux, slog.Default())
		defer func() { cancelWarm(); waitWarm() }()
	}

	if err := listenForClients(ctx, lnCtx, cfg, r, id, tel, sinkRecord); err != nil {
		return err
	}
	if linux == nil {
		slog.Info(nativeReadyMsg)
	}
	<-ctx.Done()
	return nil
}

// warmer readies a backend before any run asks for it; *limavm.Backend is one.
type warmer interface {
	Warm(ctx context.Context) error
}

// warmInBackground runs w.Warm(ctx) in its own goroutine and logs a failure;
// one cut short by ctx ending is the runner stopping, and is not. The
// function it returns waits for Warm to return.
func warmInBackground(ctx context.Context, w warmer, log *slog.Logger) (wait func()) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		err := w.Warm(ctx)
		switch {
		case err == nil:
		case ctx.Err() != nil:
			log.Info("start-up egress self-check of the VM cut short: the runner is stopping", "err", err)
		default:
			// The macOS install waits for this message. Warm returns only
			// after the backend's rebuild and second check, so it is the
			// final outcome; each run will start and check the VM again.
			log.Error(selfcheck.StartupCheckFailedMsg, "err", err)
		}
	}()
	return func() { <-done }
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
