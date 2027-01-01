// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package client is the laptop half of allmyram: it sends a working tree's
// snapshot to a runner, submits a job, and follows its output to the end,
// reattaching from where it left off when the connection drops.
package client

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"filippo.io/age"
	"golang.org/x/crypto/ssh"

	"allmyram.org/internal/crilog"
	"allmyram.org/internal/laptopdir"
	"allmyram.org/internal/ledger"
	"allmyram.org/internal/runner"
	"allmyram.org/internal/skew"
	"allmyram.org/internal/snapshot"
	"allmyram.org/internal/transport"
	"allmyram.org/internal/trust"
	"allmyram.org/internal/tunnel"
	"allmyram.org/internal/version"
	"allmyram.org/job"
)

// Exit statuses of run and attach that are not the job's own.
const (
	// ExitFailed is allmyram's own failure: the job's exit status is unknown
	// or the job never ran.
	ExitFailed = 125
	// ExitRunnerLost means the runner restarted under the run, or could not
	// be reached for so long that the client gave up.
	ExitRunnerLost = 126
	// ExitIdle means the runner stopped a serving run because nothing used
	// a forward for its idle length.
	ExitIdle = 122
	// ExitDiskFull means the runner stopped the job because its disk was
	// nearly full.
	ExitDiskFull = 123
	// ExitTimedOut means the runner stopped the job at its time limit, the
	// status timeout(1) uses.
	ExitTimedOut = 124
	// ExitCancelled means someone cancelled the run.
	ExitCancelled = 130
)

// Environment variables that `run` sets for `git-ssh`, which git starts.
const (
	RunnerEnv = "ALLMYRAM_RUNNER"
	ConfigEnv = "ALLMYRAM_CONFIG"
	// VerboseEnv, when "1", makes `git-ssh` print tailcat's log lines as
	// `run --verbose` does.
	VerboseEnv = "ALLMYRAM_VERBOSE"
)

// gitHost is the host part of the scp-like remote URL allmyram:<repo key>.
const gitHost = "allmyram"

// dialRunner, when set, is the dialer every client uses in place of the
// tunnel (see Options.Dial). This package's tests set it to loopback TCP,
// which reaches the git-ssh child processes they start.
var dialRunner func(ctx context.Context, addr, tailcatKey string, tailcatLog io.Writer) (net.Conn, error)

// Options are the choices a caller makes for a Client.
type Options struct {
	// SignHost certifies a member's host key under its name, in its role
	// (a runner's or a sink's), for HostLifetime. When set, a connection that finds under HostRenewBefore
	// left on the runner's host certificate sends it a new one.
	SignHost func(hostKey ssh.PublicKey, name string, role trust.Role) (*ssh.Certificate, error)
	// RelaxHostExpiry accepts an expired host certificate (and one from an
	// expired day key), every other check still applying, so a runner can be
	// reached to renew it. Only `allmyram renew` sets it.
	RelaxHostExpiry bool
	// Warn receives one line for each thing that went wrong without failing
	// the call: a revocation sync, a sink record swap, a host certificate
	// renewal, the expiry cache. nil discards them.
	Warn io.Writer
	// Dial opens the raw stream to a runner's SSH port. nil means the tunnel
	// (tunnel.Dial), through which every client process on the laptop shares
	// one tailcat Client per runner; tests reach in-process runners through
	// this.
	Dial func(ctx context.Context, addr, tailcatKey string, logOut io.Writer) (net.Conn, error)
	// Refresh renews the client certificate on disk. The client calls it
	// before connecting once the certificate it loaded has expired, as it does
	// when a long run or attach outlives its day key. nil means the client
	// only picks up a certificate something else renewed.
	Refresh func(ctx context.Context) error
	// Now is the laptop's clock for certificates and artifact keys.
	// nil means time.Now.
	Now func() time.Time
	// LaptopOffset reports how far the laptop's clock is from true time. It
	// is asked only when a runner's clock is more than skew.WarnBeyond from
	// the laptop's, and may measure (see skew.LaptopOffset). nil means
	// unknown.
	LaptopOffset func() skew.Offset
}

// Client talks to one runner, or to a sink.
type Client struct {
	name string
	// role is the member's role: a runner's, or a sink's when client.json
	// lists name under sinks. Its host certificate must state it.
	role       trust.Role
	runner     laptopdir.RunnerEntry
	dir        laptopdir.Dir
	configPath string
	owner      ssh.PublicKey // owner.pub, which every certificate chains to
	hostKey    ssh.PublicKey // the runner's host key pinned in client.json
	tailcatKey string
	// The client certificate and its key's files, and refresh, which renews
	// the certificate on disk (see Options.Refresh).
	keyPath, certPath string
	refresh           func(ctx context.Context) error
	// now is the laptop's clock (see Options.Now). Timeouts use real time.
	now func() time.Time
	// laptopOffset is Options.LaptopOffset, never nil.
	laptopOffset func() skew.Offset
	// skewWarned is set once the client has warned that the runner's clock
	// is off, so a long attach warns only once.
	skewWarned atomic.Bool

	// idMu guards the identity loaded from keyPath and certPath: auth
	// presents cert, which certifies clientKey.
	idMu      sync.Mutex
	clientKey ssh.PublicKey
	cert      *ssh.Certificate
	auth      ssh.Signer
	signHost  func(hostKey ssh.PublicKey, name string, role trust.Role) (*ssh.Certificate, error)
	relax     bool
	warn      io.Writer
	dial      func(ctx context.Context, addr, tailcatKey string, logOut io.Writer) (net.Conn, error)
	// tailcatLog receives tailcat's connection log lines; nil discards them.
	tailcatLog io.Writer

	// Reconnecting: waits grow from retryMin to retryMax; the client gives
	// up when it has heard nothing from the runner for giveUp.
	retryMin, retryMax, giveUp time.Duration
	// A connection whose keepalive goes unanswered for keepaliveTimeout is
	// closed, so a laptop waking from sleep reconnects instead of waiting on
	// a connection that is gone.
	keepaliveEvery, keepaliveTimeout time.Duration
	// trustTimeout bounds the exchange apart from the upload allowance. A
	// runner that accepts sessions but never answers cannot hold up the
	// command.
	trustTimeout time.Duration

	// abort, when done, stops the wait for a cancel to be confirmed;
	// cancelTimeout bounds that wait. See AbortWaitOn.
	abort         context.Context
	cancelTimeout time.Duration
	// finalOutputTimeout bounds each of the reads after a confirmed cancel:
	// the attach for the run's last output, and the status asked for when
	// that fails.
	finalOutputTimeout time.Duration

	// forwardProbeEvery is how long a forward waits between tries while the
	// run's port does not answer yet, and forwardStatusEvery how often it
	// then asks how the run stands. forwardOpenTimeout bounds a local
	// connection's wait for the runner and the port, and each such question.
	forwardProbeEvery, forwardStatusEvery, forwardOpenTimeout time.Duration

	// artifactsDir is where fetched artifacts go (see SetArtifactsDir).
	artifactsDir string

	// appendLedger writes a line to the laptop's run ledger; nil in a
	// Client not made by Load, which records nothing. ledgerWarned is set
	// once record has warned that the ledger could not be written.
	// ledgerWriteFailed is set once a line could not be written; a failed
	// compression after a written line does not set it.
	appendLedger      func(ledger.Line) error
	ledgerWarned      atomic.Bool
	ledgerWriteFailed atomic.Bool
}

// Load reads the client config at path and prepares a client for the runner,
// or the sink, it calls name. It checks the client certificate against
// owner.pub and the laptop's revocations, so a credential the member would
// refuse fails here, before dialling.
func Load(path, name string, opts Options) (*Client, error) {
	dir, err := laptopdir.Open(path)
	if err != nil {
		return nil, err
	}
	cfg, err := dir.ReadConfig()
	if err != nil {
		return nil, err
	}
	entry, isRunner := cfg.Runners[name]
	sink, isSink := cfg.Sinks[name]
	role := trust.RoleRunner
	switch {
	case name == "" || !isRunner && !isSink:
		return nil, fmt.Errorf("%s names no runner or sink %q", path, name)
	case isRunner && isSink:
		return nil, fmt.Errorf("%s names %q both a runner and a sink; remove one", path, name)
	case isSink:
		role = trust.RoleSink
		entry = laptopdir.RunnerEntry{Address: sink.Address, HostKey: sink.HostKey}
	}
	if entry.Address == "" {
		return nil, fmt.Errorf("%s: %s %q has no address", path, role, name)
	}
	hostKey, err := parseHostKey(entry.HostKey)
	if err != nil {
		return nil, fmt.Errorf("%s: %s %q: host_key: %w", path, role, name, err)
	}
	owner, err := dir.OwnerPub()
	if err != nil {
		return nil, err
	}
	revoked, err := dir.Revocations()
	if err != nil {
		return nil, err
	}
	orDefault := laptopdir.DefaultsBeside(path)
	keyPath, certPath := orDefault(cfg.ClientKey, laptopdir.ClientKeyFile), orDefault(cfg.ClientCert, laptopdir.ClientCertFile)
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	laptopOffset := opts.LaptopOffset
	if laptopOffset == nil {
		laptopOffset = func() skew.Offset { return skew.Offset{} }
	}
	auth, err := loadClientIdentity(path, keyPath, certPath, owner, revoked, now())
	if err != nil {
		return nil, err
	}
	tailcatKey := orDefault(cfg.TailcatKey, laptopdir.TailcatKeyFile)
	if err := checkTailcatKey(tailcatKey, path); err != nil {
		return nil, err
	}
	warn, dial := opts.Warn, opts.Dial
	if warn == nil {
		warn = io.Discard
	}
	if dial == nil {
		dial = dialRunner
	}
	if dial == nil {
		dial = func(ctx context.Context, _, _ string, logOut io.Writer) (net.Conn, error) {
			return tunnel.Dial(ctx, path, name, logOut)
		}
	}
	return &Client{
		name: name, role: role, runner: entry, dir: dir, configPath: path,
		owner: owner, hostKey: hostKey,
		clientKey: auth.PublicKey().(*ssh.Certificate).Key, cert: auth.PublicKey().(*ssh.Certificate), auth: auth,
		tailcatKey: tailcatKey, keyPath: keyPath, certPath: certPath, refresh: opts.Refresh, now: now, laptopOffset: laptopOffset,
		signHost: opts.SignHost, relax: opts.RelaxHostExpiry, warn: warn, dial: dial,
		retryMin: time.Second, retryMax: 30 * time.Second, giveUp: 10 * time.Minute,
		keepaliveEvery: 15 * time.Second, keepaliveTimeout: 15 * time.Second, trustTimeout: trustExchangeTimeout,
		abort: context.Background(), cancelTimeout: defaultCancelTimeout, finalOutputTimeout: defaultFinalOutputTimeout,
		forwardProbeEvery: 2 * time.Second, forwardStatusEvery: 5 * time.Second, forwardOpenTimeout: 10 * time.Second,
		appendLedger: ledger.Open(dir).Append,
	}, nil
}

// record appends line, from this client's runner, to the run ledger. A
// ledger that cannot be written must not fail or change a run, so record
// only warns, on the first failure of the Client's life.
func (c *Client) record(line ledger.Line) {
	if c.appendLedger == nil {
		return
	}
	line.Runner = c.name
	err := c.appendLedger(line)
	if err != nil && !errors.Is(err, ledger.ErrCompress) {
		c.ledgerWriteFailed.Store(true)
	}
	if err == nil || !c.ledgerWarned.CompareAndSwap(false, true) {
		return
	}
	dir := c.dir.File("ledger")
	if errors.Is(err, ledger.ErrCompress) {
		// The line itself was written.
		fmt.Fprintf(c.warn, "allmyram: warning: could not compress finished weeks of the run ledger in %s: %v\n", dir, err)
		return
	}
	fmt.Fprintf(c.warn, "allmyram: warning: could not write the run ledger in %s: %v; runs are not being recorded\n", dir, err)
}

// repoDetailsTimeout bounds the git calls that fill a submit line's repo
// path and origin, so a hung git cannot hold up the submit for long.
var repoDetailsTimeout = 5 * time.Second

// submitRecord is the ledger's account of the job req submitted as
// snapshot sha. A repo detail that cannot be found is left empty: the
// record never stops a run. The repo details cost two git calls, so they
// are left empty too when the Client has no ledger or a write to it has
// already failed.
func (c *Client) submitRecord(ctx context.Context, req RunRequest, repo, branch, sha string) *ledger.Submit {
	s := ledger.SubmitOf(req.Job)
	s.RepoKey, s.Branch, s.Snapshot, s.ClientVersion = repo, branch, sha, version.Version()
	s.Service, s.ComposeFiles = req.Service, req.ComposeFiles
	if req.Serve != nil {
		s.Serve = &ledger.Serve{Ports: req.Serve.Ports, Idle: req.Serve.Idle.String()}
	}
	if c.appendLedger == nil || c.ledgerWriteFailed.Load() {
		return s
	}
	// An interrupt here still lets the submit go, so it must not blank
	// what the ledger says of it.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), repoDetailsTimeout)
	defer cancel()
	if top, err := snapshot.TopLevel(ctx, req.Dir); err == nil {
		s.RepoPath = top
	}
	if origin, err := snapshot.OriginURL(ctx, req.Dir); err == nil {
		s.Origin = origin
	}
	return s
}

// defaultCancelTimeout bounds the wait for a runner to confirm a cancel. The
// runner itself answers within its stop wait (70s), so this leaves room for
// connecting.
const defaultCancelTimeout = 90 * time.Second

// defaultFinalOutputTimeout bounds reading a cancelled run's last output
// and how it ended, once the runner has confirmed the cancel.
const defaultFinalOutputTimeout = 30 * time.Second

// AbortWaitOn makes Run and Attach stop waiting for a cancel to be
// confirmed once abort is done (a second Ctrl-C; see NotifyInterrupts).
func (c *Client) AbortWaitOn(abort context.Context) { c.abort = abort }

// member names the member for messages, by its kind and name: runner
// "smaug", or sink "collector".
func (c *Client) member() string { return fmt.Sprintf("%s %q", c.role, c.name) }

// Interrupts turns SIGINT and SIGTERM into the two steps of stopping `run`
// or `attach`. The first ends Cancel: pass it as Run's or Attach's context,
// and they cancel the run and wait for the runner to confirm. A second ends
// Abort: pass it to AbortWaitOn, and that wait stops at once.
type Interrupts struct {
	Cancel, Abort context.Context
	stop          func()
}

// NotifyInterrupts starts catching SIGINT and SIGTERM until Stop.
func NotifyInterrupts() *Interrupts {
	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	cancelCtx, cancel := context.WithCancel(context.Background())
	abortCtx, abort := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		for first := true; ; first = false {
			select {
			case <-sigs:
			case <-done:
				return
			}
			if first {
				cancel()
				continue
			}
			abort()
			return
		}
	}()
	var once sync.Once
	return &Interrupts{Cancel: cancelCtx, Abort: abortCtx, stop: func() {
		once.Do(func() {
			signal.Stop(sigs)
			close(done)
			cancel()
			abort()
		})
	}}
}

// Stop stops catching the signals.
func (i *Interrupts) Stop() { i.stop() }

// LogTailcat sends tailcat's connection log lines (filtered, with keys
// shortened) to w. Without it they are discarded; errors reach the caller
// regardless.
func (c *Client) LogTailcat(w io.Writer) { c.tailcatLog = w }

// ClientKey returns the client's tailcat node key ("nodekey:<hex>"),
// creating the identity (0600) if it doesn't exist yet.
// It lives where the config at configPath says (tailcat_key), or in
// tailcat.json beside it, including when the config doesn't exist yet.
func ClientKey(configPath string) (string, error) {
	cfg, err := laptopdir.ReadConfig(configPath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	path := laptopdir.DefaultsBeside(configPath)(cfg.TailcatKey, "tailcat.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	k, err := transport.ClientPublicKey(path)
	if err != nil {
		return "", err
	}
	return k.String(), nil
}

// checkTailcatKey requires the client's tailcat identity at path, named by
// the config at configPath, to exist and load. A runner accepts the identity
// it met when it joined, so a new one would fail every connection as if the
// runner were down; rejoining the runners is the way to replace it.
func checkTailcatKey(path, configPath string) error {
	if err := laptopdir.CheckPrivate(path, "the client's tailcat private key"); errors.Is(err, fs.ErrNotExist) {
		return missingTailcatKey(path, configPath)
	} else if err != nil {
		return err
	}
	if _, err := transport.LoadClientPublicKey(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return missingTailcatKey(path, configPath)
		}
		return fmt.Errorf("the client's tailcat identity: %w", err)
	}
	return nil
}

func missingTailcatKey(path, configPath string) error {
	return fmt.Errorf("the client's tailcat identity %s does not exist; rejoin each runner and sink: run `%s` here (`%s` for a sink), which creates the identity, and `sudo allmyram-warden install --name NAME --join` on the runner (`allmyram install --join` on a Mac) or `sudo allmyram-warden install --role sink --name NAME --join` on the sink (`allmyram install --role sink --name NAME --join` on a Mac)", path, laptopdir.Command(configPath, "invite"), laptopdir.Command(configPath, "invite", "--sink"))
}

func readPublicKey(path string) (ssh.PublicKey, error) {
	text, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	k, _, _, _, err := ssh.ParseAuthorizedKey(text)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return k, nil
}

// parseHostKey parses a pinned host key: one plain key as an authorized-key
// line.
func parseHostKey(line string) (ssh.PublicKey, error) {
	if strings.TrimSpace(line) == "" {
		return nil, errors.New("missing; rejoin it to pin its host key")
	}
	k, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil {
		return nil, err
	}
	if _, ok := k.(*ssh.Certificate); ok {
		return nil, errors.New("is a certificate; it must be the plain host key")
	}
	if k.Type() != ssh.KeyAlgoMLDSA87P384 {
		return nil, errors.New("expected an ssh-mldsa87-p384 host key")
	}
	return k, nil
}

// loadClientIdentity returns a signer that presents the client certificate,
// refusing one the runner would refuse with no reason given: not valid at
// now, not chaining to owner, or for a key the laptop holds a revocation of.
func loadClientIdentity(configPath, keyPath, certPath string, owner ssh.PublicKey, revoked *trust.Revocations, now time.Time) (ssh.Signer, error) {
	if err := laptopdir.CheckPrivate(keyPath, "the client's SSH private key"); err != nil {
		return nil, err
	}
	keyPEM, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, err
	}
	key, err := ssh.ParsePrivateKey(keyPEM)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", keyPath, err)
	}
	if key.PublicKey().Type() != ssh.KeyAlgoMLDSA87P384 {
		return nil, fmt.Errorf("%s: expected an ssh-mldsa87-p384 client key", keyPath)
	}
	pub, err := readPublicKey(certPath)
	if err != nil {
		return nil, err
	}
	cert, ok := pub.(*ssh.Certificate)
	if !ok || cert.CertType != ssh.UserCert {
		return nil, fmt.Errorf("%s is not an SSH client certificate", certPath)
	}
	if before := time.Unix(int64(cert.ValidBefore), 0); !now.Before(before) {
		// It lasts as long as the day key that signed it: a new day key mends it.
		return nil, laptopdir.DayKeyError(laptopdir.DayKeyEnded, fmt.Sprintf("client certificate %s expired at %s; run an allmyram command at a terminal, or `%s`, to renew it", certPath, before.Format(time.DateTime), laptopdir.Command(configPath, "renew-day-key")))
	}
	if after := time.Unix(int64(cert.ValidAfter), 0); now.Before(after) {
		return nil, fmt.Errorf("client certificate %s is not valid until %s", certPath, after.Format(time.DateTime))
	}
	if revoked.Has(cert.Key) {
		return nil, fmt.Errorf("the laptop holds a revocation of its own client key %s; run `%s` to replace it", ssh.FingerprintSHA256(cert.Key), laptopdir.Command(configPath, "rotate-client-key"))
	}
	if _, err := trust.CheckClientCert(owner, cert, now, nil); err != nil {
		return nil, fmt.Errorf("client certificate %s: %w; run `%s` to see what is wrong", certPath, err, laptopdir.Command(configPath, "info"))
	}
	signer, err := ssh.NewCertSigner(cert, key)
	if err != nil {
		return nil, fmt.Errorf("%s does not certify %s: %w", certPath, keyPath, err)
	}
	return signer, nil
}

// identity returns the signer to present in the next handshake. Once the
// certificate it holds has expired, as it does when a run outlives its day
// key, it has refresh renew it. It takes up the certificate on disk whenever
// that is no longer the one it holds, whoever renewed it, unless that one
// fails to load or ends sooner while the one held is still valid.
func (c *Client) identity(ctx context.Context) (ssh.Signer, error) {
	c.idMu.Lock()
	defer c.idMu.Unlock()
	ends := time.Unix(int64(c.cert.ValidBefore), 0)
	expired := !c.now().Before(ends)
	if expired && c.refresh != nil {
		if err := c.refresh(ctx); err != nil {
			return nil, renewError{fmt.Errorf("renew the client certificate, which expired at %s: %w", ends.Format(time.DateTime), err)}
		}
	}
	if !expired {
		if onDisk, err := readPublicKey(c.certPath); err == nil && bytes.Equal(onDisk.Marshal(), c.cert.Marshal()) {
			return c.auth, nil
		}
	}
	revoked, err := c.dir.Revocations()
	var auth ssh.Signer
	if err == nil {
		auth, err = loadClientIdentity(c.configPath, c.keyPath, c.certPath, c.owner, revoked, c.now())
	}
	switch {
	case err == nil && (expired || auth.PublicKey().(*ssh.Certificate).ValidBefore >= c.cert.ValidBefore):
		c.cert = auth.PublicKey().(*ssh.Certificate)
		c.clientKey, c.auth = c.cert.Key, auth
		return auth, nil
	case !expired:
		return c.auth, nil
	}
	return nil, renewError{err}
}

// ownKey is the client key the laptop presents now.
func (c *Client) ownKey() ssh.PublicKey {
	c.idMu.Lock()
	defer c.idMu.Unlock()
	return c.clientKey
}

// certExpiry is when the certificate the client presents now expires.
func (c *Client) certExpiry() time.Time {
	c.idMu.Lock()
	defer c.idMu.Unlock()
	return time.Unix(int64(c.cert.ValidBefore), 0)
}

// renewError is a client certificate that expired and could not be renewed
// or reloaded; connecting would only be refused.
type renewError struct{ err error }

func (e renewError) Error() string { return e.err.Error() }
func (e renewError) Unwrap() error { return e.err }

// permanentError is a failure that retrying cannot fix: the runner refused
// the request, or the runner is not who it should be.
type permanentError struct{ err error }

func (e permanentError) Error() string { return e.err.Error() }
func (e permanentError) Unwrap() error { return e.err }

func permanent(err error) error { return permanentError{err} }

func isPermanent(err error) bool {
	var p permanentError
	return errors.As(err, &p)
}

// networkError reports whether a handshake failed because the connection
// did; any other handshake failure (a host certificate that doesn't check
// out, a refused client certificate) is permanent.
func networkError(err error) bool {
	var opErr *net.OpError
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, net.ErrClosed) || errors.Is(err, os.ErrDeadlineExceeded) ||
		errors.Is(err, syscall.ECONNRESET) || errors.As(err, &opErr)
}

const handshakeTimeout = 30 * time.Second

// gitKeepaliveTimeout replaces the usual keepalive timeout on git's
// connection. A keepalive reply queues behind up to a channel window (2 MiB)
// of pack data, which takes longer than 15s below about 140 KB/s, so the usual
// timeout would kill a healthy push over a slow relay. Nothing reconnects
// git's connection, so a short timeout only turns a hang into a failure.
const gitKeepaliveTimeout = 5 * time.Minute

// connect dials the runner, completes the SSH handshake and exchanges trust
// state with it (see exchangeTrust), warning about any step of that which
// fails. onReply is called for each answered keepalive.
func (c *Client) connect(ctx context.Context, onReply func()) (*ssh.Client, error) {
	client, hostCert, err := c.handshake(ctx, onReply)
	if err != nil {
		return nil, err
	}
	syncErr, sinkErr, renewErr := c.exchangeTrust(ctx, client, hostCert, false)
	if err := ctx.Err(); err != nil {
		// The exchange was cut short by the caller, not by the runner.
		client.Close()
		return nil, err
	}
	c.warnIf(syncErr)
	c.warnIf(sinkErr)
	c.warnIf(renewErr)
	return client, nil
}

// handshake dials the runner and completes the SSH handshake. The runner
// must present a host certificate that chains to owner.pub, names it as the
// config does and certifies the host key pinned for it. It returns the
// certificate it presented.
func (c *Client) handshake(ctx context.Context, onReply func()) (*ssh.Client, *ssh.Certificate, error) {
	// Checked on every connect, not only at Load: Dial would quietly make a
	// new identity if the file had gone, and that fails like a dead runner.
	if err := checkTailcatKey(c.tailcatKey, c.configPath); err != nil {
		return nil, nil, permanent(err)
	}
	auth, err := c.identity(ctx)
	if err != nil {
		return nil, nil, permanent(err)
	}
	conn, err := c.dial(ctx, c.runner.Address, c.tailcatKey, c.tailcatLog)
	if errors.Is(err, fs.ErrNotExist) { // the identity went after the check
		return nil, nil, permanent(missingTailcatKey(c.tailcatKey, c.configPath))
	}
	if err != nil {
		return nil, nil, fmt.Errorf("could not reach %s: %w", c.member(), err)
	}
	var hostErr error
	var presented *ssh.Certificate
	// The runner's banner states its time, before it judges the client
	// certificate by that time.
	var gap time.Duration
	var runnerOff skew.Offset
	var heardTime bool
	cfg := &ssh.ClientConfig{
		HostKeyAlgorithms: []string{ssh.CertAlgoMLDSA87P384},
		User:              trust.ClientPrincipal,
		Auth:              []ssh.AuthMethod{ssh.PublicKeys(auth)},
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			cert, ok := key.(*ssh.Certificate)
			if !ok {
				hostErr = errors.New("it presented a plain host key, not a host certificate")
				return hostErr
			}
			presented = cert
			hostErr = trust.CheckHostCert(c.owner, cert, c.now(), trust.HostCheck{Name: c.name, HostKey: c.hostKey, Role: c.role, IgnoreExpiry: c.relax})
			return hostErr
		},
		BannerCallback: func(msg string) error {
			if at, off, ok := skew.ParseBanner(msg); ok {
				gap, runnerOff, heardTime = skew.Gap(at, c.now()), off, true
			}
			return nil
		},
	}
	conn.SetDeadline(time.Now().Add(handshakeTimeout))
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	sc, chans, reqs, err := ssh.NewClientConn(conn, net.JoinHostPort(c.name, "22"), cfg)
	stop()
	if err == nil && ctx.Err() != nil {
		sc.Close()
		err = ctx.Err()
	}
	if err != nil {
		conn.Close()
		if hostErr != nil {
			return nil, nil, permanent(c.hostCheckError(hostErr, presented))
		}
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		if networkError(err) {
			return nil, nil, fmt.Errorf("lost the connection to %s during the handshake: %w", c.member(), err)
		}
		// Blame the clocks only when, by the runner's clock, the certificate
		// presented or its day key is outside its validity: a runner whose
		// clock is off can still refuse for another reason, such as a
		// revoked key.
		if heardTime && skew.Beyond(gap, trust.Skew) && outsideValidityAt(auth.PublicKey().(*ssh.Certificate), c.now().Add(gap)) {
			what, fixOn := c.explainGap(gap, runnerOff)
			return nil, nil, permanent(fmt.Errorf("%s refused the client certificate, and %s, more than the %v certificates allow; set the clock right on %s: %w",
				c.member(), what, trust.Skew, fixOn, err))
		}
		if heardTime {
			c.warnSkew(gap, runnerOff)
		}
		if expires := c.certExpiry(); expires.Sub(c.now()) < trust.Skew {
			// The runner's clock may be ahead of the laptop's and already
			// past the certificate's end; it is renewed on a later attempt,
			// once it has expired here too.
			return nil, nil, fmt.Errorf("%s refused the client certificate, which expires at %s: %w", c.member(), expires.Format(time.DateTime), err)
		}
		return nil, nil, permanent(fmt.Errorf("%s refused the connection: %w; run `%s` to check the client certificate, and if its key is revoked, `%s` to replace it", c.member(), err, c.command("info"), c.command("rotate-client-key")))
	}
	conn.SetDeadline(time.Time{})
	if heardTime {
		c.warnSkew(gap, runnerOff)
	}
	client := ssh.NewClient(sc, chans, reqs)
	go c.keepalive(client, onReply)
	return client, presented, nil
}

// outsideValidityAt reports whether cert or the day-key certificate it
// carries is not valid at at.
func outsideValidityAt(cert *ssh.Certificate, at time.Time) bool {
	certs := []*ssh.Certificate{cert}
	if day, err := trust.DayCertOf(cert); err == nil {
		certs = append(certs, day)
	}
	for _, c := range certs {
		if at.Before(time.Unix(int64(c.ValidAfter), 0)) || !at.Before(time.Unix(int64(c.ValidBefore), 0)) {
			return true
		}
	}
	return false
}

// explainGap says how far the runner's clock is from the laptop's and, from
// the runner's offset and the laptop's own (measured now, if need be), which
// machine's clock to set right.
func (c *Client) explainGap(gap time.Duration, runnerOff skew.Offset) (what, fixOn string) {
	return skew.Explain(c.member(), gap, runnerOff, c.laptopOffset())
}

// warnSkew warns, once for this client, when the runner's clock is more than
// skew.WarnBeyond from the laptop's.
func (c *Client) warnSkew(gap time.Duration, runnerOff skew.Offset) {
	if !skew.Beyond(gap, skew.WarnBeyond) || c.skewWarned.Swap(true) {
		return
	}
	what, fixOn := c.explainGap(gap, runnerOff)
	fmt.Fprintf(c.warn, "allmyram: warning: %s; certificates fail once the gap passes %v, so set the clock right on %s\n",
		what, trust.Skew, fixOn)
}

// hostCheckError explains a runner failing its host check.
func (c *Client) hostCheckError(err error, presented *ssh.Certificate) error {
	err = fmt.Errorf("%s failed its host check (its certificate must chain to owner.pub, name %q and certify the host key pinned in client.json): %w", c.member(), c.name, err)
	if presented != nil && !c.relax && !c.now().Before(time.Unix(int64(presented.ValidBefore), 0)) {
		err = fmt.Errorf("%w; renew it with `%s`", err, c.command("renew", c.name))
	}
	return err
}

// command is the command line to tell the user to run for this client's
// laptop: it names the config the client was loaded from unless that is the
// default.
func (c *Client) command(sub string, args ...string) string {
	return laptopdir.Command(c.configPath, sub, args...)
}

// keepalive closes client if the runner stops answering.
func (c *Client) keepalive(client *ssh.Client, onReply func()) {
	done := make(chan struct{})
	go func() {
		client.Wait()
		close(done)
	}()
	tick := time.NewTicker(c.keepaliveEvery)
	defer tick.Stop()
	for {
		select {
		case <-done:
			return
		case <-tick.C:
		}
		reply := make(chan error, 1)
		go func() {
			_, _, err := client.SendRequest("keepalive@openssh.com", true, nil)
			reply <- err
		}()
		timeout := time.NewTimer(c.keepaliveTimeout)
		select {
		case err := <-reply:
			timeout.Stop()
			if err != nil {
				client.Close()
				return
			}
			if onReply != nil {
				onReply()
			}
		case <-timeout.C:
			client.Close()
			return
		case <-done:
			timeout.Stop()
			return
		}
	}
}

// call runs command on the runner once and returns its stdout. A non-zero
// exit is the runner refusing, and the error carries what it said.
func (c *Client) call(ctx context.Context, command string, stdin io.Reader) ([]byte, error) {
	client, err := c.connect(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer client.Close()
	stop := context.AfterFunc(ctx, func() { client.Close() })
	defer stop()
	return c.callOn(ctx, client, command, stdin)
}

// callOn is call over a connection the caller holds, which stays open when ctx
// ends the command.
func (c *Client) callOn(ctx context.Context, client *ssh.Client, command string, stdin io.Reader) ([]byte, error) {
	sess, err := client.NewSession()
	if err != nil {
		return nil, fmt.Errorf("lost the connection to %s: %w", c.member(), err)
	}
	defer sess.Close()
	defer context.AfterFunc(ctx, func() { sess.Close() })()
	var stdout, stderr bytes.Buffer
	sess.Stdin, sess.Stdout, sess.Stderr = stdin, &stdout, &limitedBuffer{buf: &stderr, max: 64 << 10}
	if err := sess.Run(command); err != nil {
		return nil, sessionError(c.member(), err, stderr.String())
	}
	return stdout.Bytes(), nil
}

// refusalError is the runner ending a command with a non-zero exit. It
// usually means no, but a runner shutting down also ends commands that way,
// so retry treats a refusal as final only when a fresh connection repeats it.
type refusalError struct {
	err    error
	status int // the command's exit status
}

func (e refusalError) Error() string { return e.err.Error() }
func (e refusalError) Unwrap() error { return e.err }

// sessionError turns a failed command on member into a refusal when it
// answered, and into a retryable error when the connection broke.
func sessionError(member string, err error, stderr string) error {
	var exit *ssh.ExitError
	if errors.As(err, &exit) {
		msg := strings.TrimSpace(stderr)
		if msg == "" {
			msg = fmt.Sprintf("exit status %d", exit.ExitStatus())
		}
		return refusalError{fmt.Errorf("%s: %s", member, version.AddLocal(msg)), exit.ExitStatus()}
	}
	return fmt.Errorf("lost the connection to %s: %w", member, err)
}

// limitedBuffer keeps the first max bytes written to it and drops the rest.
type limitedBuffer struct {
	buf *bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if room := l.max - l.buf.Len(); room > 0 {
		l.buf.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

// Status writes the run's state, as the runner reports it in JSON, to stdout.
func (c *Client) Status(ctx context.Context, runID string, stdout io.Writer) error {
	out, err := c.call(ctx, "status "+runID, nil)
	if err != nil {
		return err
	}
	_, err = stdout.Write(out)
	return err
}

// Cancel stops the run.
func (c *Client) Cancel(ctx context.Context, runID string) error {
	_, err := c.call(ctx, "cancel "+runID, nil)
	return err
}

// RunRequest is one `allmyram run`.
type RunRequest struct {
	Dir  string  // inside the git working tree to snapshot
	Job  job.Job // the job to run on the snapshot
	Self string  // the allmyram executable, which git runs as its ssh

	// Service and ComposeFiles name the Compose service and files the job
	// came from, the files from the repo's top level; empty for a job from
	// the flags alone. Only the ledger records them; the runner gets the job.
	Service      string
	ComposeFiles []string

	// Detach returns once the runner has answered the submit, with the run
	// ID alone on stdout, and leaves the run going without following it.
	Detach bool

	// Serve, if set, is the ports the run serves and its idle length.
	Serve *runner.Serve
}

// Run snapshots the working tree, sends it to the runner, runs the job and
// follows its output, returning the exit status for `allmyram run`: the
// job's own, or one of the Exit constants with the reason on stderr. A
// detached run returns 0 once the runner has started it; an interrupt before
// then still cancels it, since its caller has no run ID to follow or cancel.
func (c *Client) Run(ctx context.Context, req RunRequest, stdout, stderr io.Writer) int {
	fail := func(err error) int {
		fmt.Fprintf(stderr, "allmyram run: %v\n", err)
		return ExitFailed
	}
	if err := req.Job.Validate(); err != nil {
		return fail(err)
	}
	branch, err := snapshot.CurrentBranch(ctx, req.Dir)
	if err != nil {
		return fail(fmt.Errorf("find the current branch: %w", err))
	}
	if err := job.ValidBranch(branch); err != nil {
		return fail(fmt.Errorf("the current branch name is unusable: %w", err))
	}
	// Private keys may live outside the config directory. Keep them and
	// decrypted output out of the job workspace.
	sha, err := snapshot.Take(ctx, req.Dir, "allmyram run", c.artifactsRoot(), c.dir.Path, c.keyPath, c.tailcatKey)
	if err != nil {
		return fail(fmt.Errorf("snapshot the working tree: %w", err))
	}
	if err := snapshot.CheckPrivateKeys(ctx, req.Dir, sha, c.keyPath, c.tailcatKey); err != nil {
		return fail(err)
	}
	repo, err := snapshot.RepoKey(ctx, req.Dir)
	if err != nil {
		return fail(err)
	}
	lfs, err := snapshot.LFSPaths(ctx, req.Dir, sha)
	if err != nil {
		return fail(fmt.Errorf("check the snapshot for Git LFS paths: %w", err))
	}
	if len(lfs) > 0 {
		return fail(fmt.Errorf("the working tree has Git LFS paths, which runners cannot fetch: %s", strings.Join(lfs, ", ")))
	}
	if err := c.sendSnapshot(ctx, req.Dir, req.Self, repo, sha); err != nil {
		return fail(err)
	}

	ids, expires, err := c.artifactKeys(true)
	if err != nil {
		return fail(fmt.Errorf("prepare artifact key: %w", err))
	}
	key := newIdempotencyKey()
	submit, err := json.Marshal(runner.SubmitRequest{
		Job: req.Job, Repo: repo, Snapshot: sha, IdempotencyKey: key, Branch: branch, Serve: req.Serve,
		ArtifactKeyExpires: expires,
		ArtifactRecipient:  ids[0].(*age.HybridIdentity).Recipient().String(),
	})
	if err != nil {
		return fail(err)
	}
	// Recorded before sending: a run whose submit reply is lost still has
	// its submit in the ledger.
	c.record(ledger.Line{Kind: ledger.KindSubmit, Key: key, Submit: c.submitRecord(ctx, req, repo, branch, sha)})
	f := &follower{c: c, key: key, stdout: stdout, stderr: stderr, offsets: map[string]int64{}}
	if req.Detach {
		// A detached run's stdout carries its run ID alone: should an
		// interrupt before the handoff find the job finished, its output
		// is left for attach.
		f.stdout = io.Discard
	}
	// The runner starts the run (the image pull included) before it
	// answers, so an interrupt here must not drop the submit: the run would
	// go on unseen. The submit is bounded only by a second interrupt, and an
	// interrupted one is then cancelled by its run ID.
	submitCtx := c.abort
	stopNotice := context.AfterFunc(ctx, func() {
		fmt.Fprintf(stderr, "allmyram: interrupted; waiting for runner %q to answer the submit, so the run can be cancelled (interrupt again to stop waiting)\n", c.name)
	})
	var runID string
	var refused error // the last attempt's refusal, if it was refused
	err = f.retry(submitCtx, func() error {
		// The same idempotency key every time: a submit whose reply was lost
		// returns the run it started rather than starting another.
		out, err := c.call(submitCtx, "submit", bytes.NewReader(submit))
		var r refusalError
		if errors.As(err, &r) {
			// A runner from before serving runs refuses the field itself.
			if req.Serve != nil && strings.Contains(err.Error(), `unknown field "serve"`) {
				r.err = fmt.Errorf("%s is too old to serve previews; upgrade it", c.member())
				err = r
			}
			refused = err
		} else {
			refused = nil // only the last answer counts
		}
		if err != nil {
			return err
		}
		var reply struct {
			RunID string `json:"run_id"`
		}
		if err := json.Unmarshal(out, &reply); err != nil || reply.RunID == "" {
			return permanent(fmt.Errorf("runner %q sent an unreadable submit reply %q", c.name, out))
		}
		runID = reply.RunID
		f.heardNow()
		return nil
	})
	stopNotice() // the notice is about the submit, which is over
	if err != nil && ctx.Err() != nil && !isPermanent(err) && refused != nil {
		// The runner answered with a refusal, so no run is going.
		c.recordRefused(key, refused)
		fmt.Fprintf(stderr, "allmyram: interrupted; runner %q refused the run: %v\n", c.name, refused)
		return ExitFailed
	}
	if err != nil && ctx.Err() != nil && !isPermanent(err) {
		fmt.Fprintf(stderr, "allmyram: interrupted before runner %q answered the submit, so a run may have started there that this client can't name or cancel; it stops at its time limit, and the runner's log names it (journalctl -u allmyram-runner)\n", c.name)
		return ExitRunnerLost
	}
	if err != nil {
		if errors.As(err, new(refusalError)) {
			c.recordRefused(key, err)
		}
		return f.failed(err)
	}
	f.runID = runID
	c.record(ledger.Line{Kind: ledger.KindStarted, Key: key, RunID: runID})
	if ctx.Err() != nil {
		return f.cancelRun()
	}
	if req.Detach {
		return f.detach(ctx, stdout)
	}
	return f.follow(ctx)
}

// detach hands a run the runner has accepted over to later commands: it
// prints the run ID alone on stdout and returns 0. A run that has already
// failed to start, as a submit retried after a refusal finds it, is
// concluded instead, as an attached run would be. A run still waiting for
// its services may yet fail to start; status and attach say so.
func (f *follower) detach(ctx context.Context, stdout io.Writer) int {
	follow := f.c.command("attach", "--runner", f.c.name, f.runID)
	out, err := f.c.call(ctx, "status "+f.runID, nil)
	if ctx.Err() != nil {
		return f.cancelRun()
	}
	var st finalLine
	switch {
	case err != nil:
		fmt.Fprintf(f.stderr, "allmyram: warning: could not check that run %s started (%v)\n", f.runID, err)
	case json.Unmarshal(out, &st) == nil && st.Reason == "StartFailed":
		return f.conclude(ctx, st)
	}
	if _, err := fmt.Fprintln(stdout, f.runID); err != nil {
		fmt.Fprintf(f.stderr, "allmyram: could not write run %s's ID (%v); the run goes on: follow it with: %s\n", f.runID, err, follow)
		return ExitFailed
	}
	fmt.Fprintf(f.stderr, "allmyram: run %s goes on without this client; follow it with: %s\n", f.runID, follow)
	return 0
}

// recordRefused records in the ledger that the runner refused the submit
// with key, so no run exists. A submit given up on, or interrupted with no
// answer, may have started one, and stays a submit with no reply.
func (c *Client) recordRefused(key string, refusal error) {
	c.record(ledger.Line{Kind: ledger.KindEnded, Key: key, End: &ledger.End{
		Reason: ledger.ReasonRefused, Detail: refusal.Error(), From: ledger.FromClient,
	}})
}

// Attach follows a run's output from its start and returns as Run does.
func (c *Client) Attach(ctx context.Context, runID string, stdout, stderr io.Writer) int {
	f := &follower{c: c, runID: runID, stdout: stdout, stderr: stderr, offsets: map[string]int64{}, lastHeard: time.Now()}
	return f.follow(ctx)
}

// sendSnapshot pushes commit sha to the runner's repo for repo key, at
// refs/allmyram/<sha>. It uses git send-pack, which runs none of the client
// repo's hooks, with this executable as git's ssh.
func (c *Client) sendSnapshot(ctx context.Context, dir, self, repo, sha string) error {
	// --no-signed: the runner does not accept signed pushes. send-pack does
	// not read push.gpgSign today (git push does), so this guards against a
	// git release that starts to, which would fail every run.
	cmd := exec.CommandContext(ctx, "git", "send-pack", "--no-signed", gitHost+":"+repo, sha+":refs/allmyram/"+sha)
	cmd.Dir = dir
	cmd.Env = c.sendPackEnv(os.Environ(), self)
	if out, err := runCapturingOutput(cmd, c.tailcatLog); err != nil {
		return fmt.Errorf("sending the snapshot to runner %q was interrupted (%w), so nothing was submitted; rerun to try again. git said:\n%s", c.name, err, strings.TrimSpace(out))
	}
	return nil
}

// runCapturingOutput runs cmd and returns its stdout and stderr together, for
// an error message. git-ssh's stderr, tailcat's log when verbose, is git's
// stderr; when live is not nil that stderr also goes to live as it arrives.
// os/exec copies stdout and stderr in separate goroutines, so both go through
// one lock. live is written only from here: git-ssh is a separate process, so
// nothing else in this one writes tailcat's log during the push.
func runCapturingOutput(cmd *exec.Cmd, live io.Writer) (string, error) {
	var out bytes.Buffer
	var mu sync.Mutex
	cmd.Stdout = &lockedWriter{mu: &mu, w: &out}
	cmd.Stderr = &lockedWriter{mu: &mu, w: &out, live: live}
	err := cmd.Run()
	mu.Lock()
	defer mu.Unlock()
	return out.String(), err
}

// lockedWriter writes to w, and to live when set, holding mu.
type lockedWriter struct {
	mu   *sync.Mutex
	w    io.Writer
	live io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.live != nil {
		_, _ = l.live.Write(p) // best effort: the user's terminal must not fail the push
	}
	return l.w.Write(p)
}

// sendPackEnv is the environment for git send-pack: base with the variables
// git-ssh reads set, replacing any inherited values. VerboseEnv is always
// explicit, 1 or 0.
func (c *Client) sendPackEnv(base []string, self string) []string {
	own := map[string]string{
		"GIT_SSH_COMMAND": shellQuote(self) + " git-ssh",
		// simple: git passes only "HOST COMMAND", no OpenSSH options.
		"GIT_SSH_VARIANT": "simple",
		RunnerEnv:         c.name,
		ConfigEnv:         c.configPath,
		VerboseEnv:        "0",
	}
	if c.tailcatLog != nil {
		own[VerboseEnv] = "1"
	}
	env := make([]string, 0, len(base)+len(own))
	for _, kv := range base {
		if k, _, _ := strings.Cut(kv, "="); own[k] == "" {
			env = append(env, kv)
		}
	}
	for k, v := range own {
		env = append(env, k+"="+v)
	}
	return env
}

// shellQuote quotes s for sh, which runs GIT_SSH_COMMAND.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func newIdempotencyKey() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// follower prints one run's output and keeps track of how much of each
// stream it has printed, so a reattach resumes exactly there.
type follower struct {
	c       *Client
	key     string // the submit's idempotency key; "" when attached by run ID
	runID   string
	stdout  io.Writer
	stderr  io.Writer
	offsets map[string]int64
	// says begins each line retry prints; "" is "allmyram".
	says string

	lastHeard     time.Time    // the last output or reply from the runner
	keepaliveSeen atomic.Int64 // unix nanos of the last answered keepalive
	// inOutage is set from a failed attempt until the runner is heard from
	// again; lastLost is lastHeard as the latest outage began.
	inOutage bool
	lastLost time.Time
}

// heardNow records hearing from the runner, which ends any outage.
func (f *follower) heardNow() {
	f.lastHeard, f.inOutage = time.Now(), false
}

// heardKeepalive counts an answered keepalive as hearing from the runner.
func (f *follower) heardKeepalive() {
	if t := time.Unix(0, f.keepaliveSeen.Load()); t.After(f.lastHeard) {
		f.lastHeard = t
	}
}

// retry runs attempt until it succeeds or fails permanently, waiting between
// attempts with growing delays, and gives up when the runner has been silent
// for the client's giveUp. A refusal is final when the next attempt, on a
// fresh connection, is refused too.
func (f *follower) retry(ctx context.Context, attempt func() error) error {
	delay := f.c.retryMin
	refusedBefore := false
	for {
		err := attempt()
		if err == nil || isPermanent(err) || ctx.Err() != nil {
			return err
		}
		var refused refusalError
		if errors.As(err, &refused) {
			if refusedBefore {
				return permanent(err)
			}
			refusedBefore = true
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(f.c.retryMin):
			}
			continue
		}
		refusedBefore = false
		if f.lastHeard.IsZero() {
			f.lastHeard = time.Now() // nothing heard yet: count from the first failure
		}
		f.heardKeepalive()
		if time.Since(f.lastHeard) >= f.c.giveUp {
			return gaveUpError{err}
		}
		if !f.inOutage {
			f.inOutage, f.lastLost, delay = true, f.lastHeard, f.c.retryMin
			fmt.Fprintf(f.stderr, "%s: %v; reconnecting\n", cmp.Or(f.says, "allmyram"), err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
		delay = min(2*delay, f.c.retryMax)
	}
}

// gaveUpError is retry giving up on an unreachable runner.
type gaveUpError struct{ err error }

func (e gaveUpError) Error() string { return e.err.Error() }

// failed reports an error that ended Run or Attach and returns the exit status.
func (f *follower) failed(err error) int {
	var gave gaveUpError
	switch {
	case errors.As(err, &gave):
		heard := f.lastHeard.Format(time.DateTime + " MST")
		if f.runID == "" {
			fmt.Fprintf(f.stderr, "allmyram: gave up on runner %q after %v without contact (last heard from it at %s; %v); the job may or may not have been submitted\n",
				f.c.name, f.c.giveUp, heard, gave.err)
		} else {
			fmt.Fprintf(f.stderr, "allmyram: gave up on runner %q after %v without contact (last heard from it at %s; %v); run %s may still be running there. Reattach with: %s\n",
				f.c.name, f.c.giveUp, heard, gave.err, f.runID, f.c.command("attach", "--runner", f.c.name, f.runID))
		}
		return ExitRunnerLost
	case errors.As(err, new(renewError)) && f.runID != "":
		fmt.Fprintf(f.stderr, "allmyram: %v; run %s may still be running on runner %q. Once the certificate is renewed, reattach with: %s\n",
			err, f.runID, f.c.name, f.c.command("attach", "--runner", f.c.name, f.runID))
		return ExitFailed
	default:
		fmt.Fprintf(f.stderr, "allmyram: %v\n", err)
		return ExitFailed
	}
}

// finalLine is attach's last line.
type finalLine struct {
	State           runner.State `json:"state"`
	ExitCode        int          `json:"exit_code"`
	Reason          string       `json:"reason"`
	Detail          string       `json:"detail"` // why a StartFailed run did not start, or an Idle one was stopped
	OutputTruncated bool         `json:"output_truncated"`
	// OutputMayBeIncomplete: the runner could not stop the run's sandbox in
	// time to be sure it had sent all of the output.
	OutputMayBeIncomplete bool `json:"output_may_be_incomplete"`
	// OutputRemoved: the runner deleted the run's output to free disk
	// space, so none came.
	OutputRemoved bool `json:"output_removed"`
	// Pads is what became of each of the job's pads; PadsPending says the
	// runner was still publishing them when it sent this line.
	Pads        []runner.PadResult `json:"pads,omitempty"`
	PadsPending bool               `json:"pads_pending,omitempty"`
	// Usage is what the run used; nil from a runner that does not measure it.
	Usage *runner.RunUsage `json:"usage,omitempty"`
	// Artifacts is what became of the run's artifacts, sent only to the
	// laptop that submitted it; ArtifactsPending says the runner was still
	// archiving them when it sent this line.
	Artifacts        *runner.ArtifactsResult `json:"artifacts,omitempty"`
	ArtifactsPending bool                    `json:"artifacts_pending,omitempty"`
}

// follow attaches to the run, reattaching after disconnects, until the run
// ends, and returns the exit status.
func (f *follower) follow(ctx context.Context) int {
	var final finalLine
	err := f.retry(ctx, func() error {
		fl, err := f.attachOnce(ctx)
		if err == nil {
			final = fl
		}
		return err
	})
	if err == nil {
		// The run's end arrived, even if a signal came in after it.
		return f.conclude(ctx, final)
	}
	if ctx.Err() != nil {
		return f.cancelRun()
	}
	return f.failed(err)
}

// cancelRun cancels the run after an interrupt and waits, up to the
// client's cancel timeout or a second interrupt, for the runner to confirm.
// Confirmed, it prints what the job wrote while it was being stopped and
// reports how the run ended (130 when the cancel ended it); otherwise it says
// the run may still be running, how to get back to it, and returns
// ExitRunnerLost.
func (f *follower) cancelRun() int {
	fmt.Fprintf(f.stderr, "allmyram: interrupted; cancelling run %s on runner %q (interrupt again to stop waiting)\n", f.runID, f.c.name)
	ctx, cancel := context.WithTimeout(f.c.abort, f.c.cancelTimeout)
	defer cancel()
	if err := f.c.Cancel(ctx, f.runID); err != nil {
		// A cancel fails while an ended run's sandbox is still being
		// stopped. That teardown may have finished since.
		var st struct {
			finalLine            // how the run ended, once it has
			TeardownPending bool `json:"teardown_pending"`
		}
		out, serr := f.c.call(ctx, "status "+f.runID, nil)
		ended := serr == nil && json.Unmarshal(out, &st) == nil && (st.State == runner.Exited || st.State == runner.Stopped)
		switch {
		case ended && st.TeardownPending:
			// Nothing of the job runs on, but the runner still has work to do.
			f.recordEnded(st.finalLine)
			fmt.Fprintf(f.stderr, "allmyram: run %s has already ended (%s), but runner %q could not stop its sandbox yet and keeps trying (%v)\n", f.runID, st.Reason, f.c.name, err)
			return ExitRunnerLost
		case !ended:
			hint := fmt.Sprintf("it may still be running. Reattach with: %s (or stop it with: %s)", f.c.command("attach", "--runner", f.c.name, f.runID), f.c.command("cancel", "--runner", f.c.name, f.runID))
			if f.c.abort.Err() != nil {
				fmt.Fprintf(f.stderr, "allmyram: stopped waiting for runner %q to confirm that run %s is cancelled; %s\n", f.c.name, f.runID, hint)
			} else {
				fmt.Fprintf(f.stderr, "allmyram: could not confirm that run %s on runner %q was cancelled (%v); %s\n", f.runID, f.c.name, err, hint)
			}
			return ExitRunnerLost
		}
	}
	// The run has ended and its sandbox is stopped: by this cancel, or on
	// its own just before. The rest of its output is all on the runner.
	// The cancel may have used most of its timeout, so reading the rest
	// gets its own; a second interrupt still ends it.
	rctx, rcancel := context.WithTimeout(f.c.abort, f.c.finalOutputTimeout)
	defer rcancel()
	final, err := f.attachOnce(rctx)
	if err == nil {
		return f.conclude(f.c.abort, final)
	}
	if f.c.abort.Err() == nil {
		fmt.Fprintf(f.stderr, "allmyram: warning: could not read what run %s wrote after the interrupt (%v)\n", f.runID, err)
	}
	// The attach may have used all of its time waiting for the run's
	// artifacts to be archived, so the status gets time of its own.
	sctx, scancel := context.WithTimeout(f.c.abort, f.c.finalOutputTimeout)
	defer scancel()
	var st struct {
		finalLine
		TeardownPending bool `json:"teardown_pending"`
	}
	if out, serr := f.c.call(sctx, "status "+f.runID, nil); serr == nil && json.Unmarshal(out, &st) == nil && st.Reason != "" {
		if st.TeardownPending && st.Artifacts == nil {
			// Status does not say whether artifacts are to come, nor
			// whether this laptop may fetch them.
			fmt.Fprintf(f.stderr, "allmyram: runner %q may still be archiving run %s's artifacts; fetch any with: %s\n",
				f.c.name, f.runID, f.c.command("artifacts", "--runner", f.c.name, f.runID))
		}
		return f.conclude(f.c.abort, st.finalLine)
	}
	fmt.Fprintf(f.stderr, "allmyram: run %s was cancelled\n", f.runID)
	return ExitCancelled
}

// attachOnce attaches from the current offsets and prints frames until the
// final line or a disconnect.
func (f *follower) attachOnce(ctx context.Context) (finalLine, error) {
	client, err := f.c.connect(ctx, func() { f.keepaliveSeen.Store(time.Now().UnixNano()) })
	if err != nil {
		return finalLine{}, err
	}
	defer client.Close()
	stop := context.AfterFunc(ctx, func() { client.Close() })
	defer stop()
	sess, err := client.NewSession()
	if err != nil {
		return finalLine{}, fmt.Errorf("lost the connection to runner %q: %w", f.c.name, err)
	}
	defer sess.Close()
	out, err := sess.StdoutPipe()
	if err != nil {
		return finalLine{}, err
	}
	var stderr bytes.Buffer
	sess.Stderr = &limitedBuffer{buf: &stderr, max: 64 << 10}
	command := fmt.Sprintf("attach %s %d %d", f.runID, f.offsets["stdout"], f.offsets["stderr"])
	if err := sess.Start(command); err != nil {
		return finalLine{}, fmt.Errorf("lost the connection to runner %q: %w", f.c.name, err)
	}

	dec := json.NewDecoder(bufio.NewReader(out))
	for {
		var line struct {
			crilog.Frame
			finalLine
		}
		err := dec.Decode(&line)
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || isNetClosed(err) {
				// The stream ended without a final line: the runner refused,
				// or the connection broke.
				werr := sess.Wait()
				if werr == nil {
					return finalLine{}, permanent(fmt.Errorf("runner %q ended attach without the run's final status", f.c.name))
				}
				return finalLine{}, sessionError(f.c.member(), werr, stderr.String())
			}
			return finalLine{}, permanent(fmt.Errorf("runner %q sent unreadable output: %w", f.c.name, err))
		}
		f.heardNow()
		switch {
		case line.Stream != "":
			if err := f.print(line.Frame); err != nil {
				return finalLine{}, permanent(err)
			}
		case line.State != "":
			return line.finalLine, nil
		default:
			return finalLine{}, permanent(fmt.Errorf("runner %q sent an unrecognised line", f.c.name))
		}
	}
}

func isNetClosed(err error) bool {
	return errors.Is(err, net.ErrClosed) || errors.Is(err, fs.ErrClosed)
}

// print writes the part of frame not printed yet to its local stream.
func (f *follower) print(frame crilog.Frame) error {
	var w io.Writer
	switch frame.Stream {
	case "stdout":
		w = f.stdout
	case "stderr":
		w = f.stderr
	default:
		return fmt.Errorf("runner %q sent output for unknown stream %q", f.c.name, frame.Stream)
	}
	have := f.offsets[frame.Stream]
	end := frame.Offset + int64(len(frame.Data))
	if frame.Offset > have {
		return fmt.Errorf("runner %q skipped %s bytes %d to %d of run %s", f.c.name, frame.Stream, have, frame.Offset, f.runID)
	}
	if end <= have {
		return nil // already printed before a reattach
	}
	n, err := w.Write(frame.Data[have-frame.Offset:])
	f.offsets[frame.Stream] = have + int64(n)
	if err != nil {
		return fmt.Errorf("write the run's %s: %w", frame.Stream, err)
	}
	return nil
}

// recordEnded records in the ledger that this client saw the run end so.
func (f *follower) recordEnded(final finalLine) {
	f.c.record(ledger.Line{Kind: ledger.KindEnded, Key: f.key, RunID: f.runID, End: &ledger.End{
		State: string(final.State), Reason: final.Reason, ExitCode: final.ExitCode,
		Detail: final.Detail, Usage: ledgerUsage(final.Usage), Artifacts: ledgerArtifacts(final.Artifacts),
		From: ledger.FromClient,
	}})
}

// ledgerUsage is the runner's usage report as the ledger keeps it.
func ledgerUsage(u *runner.RunUsage) *ledger.Usage {
	if u == nil {
		return nil
	}
	lu := &ledger.Usage{MemoryPeakBytes: u.MemoryPeakBytes, CPUSeconds: u.CPUSeconds}
	if d := u.Discarded; d != nil {
		lu.Discarded = &ledger.Discarded{
			TmpPeakBytes: d.TmpPeakBytes, OverlayPeakBytes: d.OverlayPeakBytes, LargestTruncated: d.LargestTruncated,
		}
		for _, l := range d.Largest {
			lu.Discarded.Largest = append(lu.Discarded.Largest, ledger.DirUsage{Path: l.Path, Bytes: l.Bytes, Memory: l.Memory})
		}
	}
	return lu
}

// conclude reports how the run ended, fetches its artifacts (until ctx is
// done), and returns the exit status.
func (f *follower) conclude(ctx context.Context, final finalLine) int {
	f.recordEnded(final)
	if final.OutputTruncated {
		fmt.Fprintf(f.stderr, "allmyram: warning: run %s's output ended mid-line; that unfinished last line was not delivered\n", f.runID)
	}
	if final.OutputMayBeIncomplete {
		fmt.Fprintf(f.stderr, "allmyram: warning: runner %q could not stop run %s's sandbox, so its output may be incomplete; the runner keeps trying to stop it\n", f.c.name, f.runID)
	}
	if final.OutputRemoved {
		fmt.Fprintf(f.stderr, "allmyram: warning: runner %q deleted run %s's output to free disk space\n", f.c.name, f.runID)
	}
	f.reportUsage(final.Usage)
	f.warnOfPads(final)
	f.reportArtifacts(ctx, final)
	switch {
	case final.ownExit() && final.ExitCode >= 0 && final.ExitCode <= 255:
		if final.Reason == "OOMKilled" {
			fmt.Fprintf(f.stderr, "allmyram: run %s was killed for running out of memory\n", f.runID)
		}
	case final.ownExit():
		fmt.Fprintf(f.stderr, "allmyram: run %s exited with status %d, which is out of range for an exit status\n", f.runID, final.ExitCode)
	case final.Reason == "RunnerRestarted":
		heard := f.lastHeard
		if !f.lastLost.IsZero() {
			heard = f.lastLost
		}
		fmt.Fprintf(f.stderr, "allmyram: runner %q restarted and stopped run %s; last heard from it at %s\n",
			f.c.name, f.runID, heard.Format(time.DateTime+" MST"))
	case final.Reason == "TimedOut":
		fmt.Fprintf(f.stderr, "allmyram: run %s was stopped at its time limit\n", f.runID)
	case final.Reason == "DiskFull":
		fmt.Fprintf(f.stderr, "allmyram: run %s was stopped because runner %q's disk was nearly full\n", f.runID, f.c.name)
	case final.Reason == "Idle":
		// The detail names the idle length, which this client may not know:
		// attach follows a run it did not submit.
		fmt.Fprintf(f.stderr, "allmyram: run %s was stopped because %s\n", f.runID, final.Detail)
	case final.Reason == "Cancelled":
		fmt.Fprintf(f.stderr, "allmyram: run %s was cancelled\n", f.runID)
	case final.Reason == "StartFailed" && final.Detail != "":
		fmt.Fprintf(f.stderr, "allmyram: run %s failed to start on runner %q: %s\n", f.runID, f.c.name, final.Detail)
	case final.Reason == "StartFailed":
		fmt.Fprintf(f.stderr, "allmyram: run %s failed to start on runner %q (details in the runner's log)\n", f.runID, f.c.name)
	default:
		fmt.Fprintf(f.stderr, "allmyram: run %s ended %s (%s) without an exit status of its own\n", f.runID, final.State, final.Reason)
	}
	return final.exitStatus()
}

// ownExit reports whether the job ended by itself, so that ExitCode is its own.
func (l finalLine) ownExit() bool {
	return l.State == runner.Exited && (l.Reason == "Completed" || l.Reason == "Error" || l.Reason == "OOMKilled")
}

// exitStatus is the client's exit status for a run that ended so.
func (l finalLine) exitStatus() int {
	switch {
	case l.ownExit() && l.ExitCode >= 0 && l.ExitCode <= 255:
		return l.ExitCode
	case l.ownExit():
		return ExitFailed
	}
	switch l.Reason {
	case "RunnerRestarted":
		return ExitRunnerLost
	case "TimedOut":
		return ExitTimedOut
	case "DiskFull":
		return ExitDiskFull
	case "Idle":
		return ExitIdle
	case "Cancelled":
		return ExitCancelled
	}
	return ExitFailed
}

// warnOfPads prints a warning for each pad that needs one. The over-size
// warning names the soft maximum the runner measured the pad against; when
// the runner reports none, it gives the size alone.
func (f *follower) warnOfPads(final finalLine) {
	warnedCopy := false
	for _, p := range final.Pads {
		if p.OverSoftMax {
			of := ""
			if p.SoftMaxBytes > 0 {
				of = " of " + FormatBytes(p.SoftMaxBytes)
			}
			fmt.Fprintf(f.stderr, "allmyram: warning: pad %q is %s, over its soft maximum%s; it is first in line for clean-up\n", p.Name, FormatBytes(p.Bytes), of)
		}
		if p.Copied && !warnedCopy {
			warnedCopy = true
			fmt.Fprintf(f.stderr, "allmyram: warning: pad %q was a plain copy: this runner's filesystem can't clone, so pads are slower and use full disk\n", p.Name)
		}
		if p.Error != "" {
			fmt.Fprintf(f.stderr, "allmyram: warning: pad %q was not published: %s\n", p.Name, p.Error)
		}
	}
	if final.PadsPending {
		fmt.Fprintf(f.stderr, "allmyram: pads are still being published on runner %q; see %s\n", f.c.name, f.c.command("status", "--runner", f.c.name, f.runID))
	}
}

// FormatBytes writes n with a binary unit, such as 3.0 GiB.
func FormatBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	v, suffix := float64(n), ""
	for _, suffix = range []string{"KiB", "MiB", "GiB", "TiB"} {
		v /= unit
		if v < unit {
			break
		}
	}
	return fmt.Sprintf("%.1f %s", v, suffix)
}

// GitSSH is git's ssh for `allmyram run`: git runs it as
// "allmyram git-ssh allmyram <command>", and it runs the command on the
// runner named by ALLMYRAM_RUNNER (from the config in ALLMYRAM_CONFIG, or the
// default), piping stdin and stdout. It returns the command's exit status,
// or 255 when it could not run it, as ssh does. setup, when not nil, is called
// with the config's path before the client is loaded, and returns its Options.
func GitSSH(args []string, stdin io.Reader, stdout, stderr io.Writer, setup func(configPath string) (Options, error)) int {
	fail := func(err error) int {
		fmt.Fprintf(stderr, "allmyram git-ssh: %v\n", err)
		return 255
	}
	if len(args) < 2 {
		return fail(errors.New("usage: allmyram git-ssh HOST COMMAND... (git runs this; see allmyram run)"))
	}
	if args[0] != gitHost {
		return fail(fmt.Errorf("host must be %q, got %q", gitHost, args[0]))
	}
	name := os.Getenv(RunnerEnv)
	if name == "" {
		return fail(fmt.Errorf("%s is not set; allmyram run sets it", RunnerEnv))
	}
	path := os.Getenv(ConfigEnv)
	if path == "" {
		var err error
		if path, err = laptopdir.DefaultConfigPath(); err != nil {
			return fail(err)
		}
	}
	var opts Options
	if setup != nil {
		var err error
		if opts, err = setup(path); err != nil {
			return fail(err)
		}
	}
	c, err := Load(path, name, opts)
	if err != nil {
		return fail(err)
	}
	c.keepaliveTimeout = gitKeepaliveTimeout
	if os.Getenv(VerboseEnv) == "1" {
		c.LogTailcat(stderr)
	}
	ctx := context.Background()
	client, err := c.connect(ctx, nil)
	if err != nil {
		return fail(err)
	}
	defer client.Close()
	sess, err := client.NewSession()
	if err != nil {
		return fail(err)
	}
	defer sess.Close()
	sess.Stdin, sess.Stdout, sess.Stderr = stdin, stdout, stderr
	if err := sess.Run(strings.Join(args[1:], " ")); err != nil {
		var exit *ssh.ExitError
		if errors.As(err, &exit) {
			return exit.ExitStatus()
		}
		return fail(err)
	}
	return 0
}
