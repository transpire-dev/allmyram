package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/tailscale/tailcat"
	"golang.org/x/crypto/ssh"
	"tailscale.com/types/key"

	"allmyram/internal/otlplink"
	"allmyram/internal/runner"
	"allmyram/internal/sink"
	"allmyram/internal/sshsrv"
	"allmyram/internal/transport"
	"allmyram/internal/trust"
)

const (
	// sinkServerKeyFile is the tailcat server identity the laptop reaches the
	// sink's sshsrv at; sinkClientKeyFile (join.go) is the one it dials
	// runners as.
	sinkServerKeyFile = "tailcat-key.json"
	sinkRunnersFile   = "runners.json"
	// maxRunnerListBytes bounds the runner list the laptop pushes.
	maxRunnerListBytes = 64 << 10
	sinkPruneInterval  = time.Hour
)

func runSink(args []string, stderr io.Writer) int {
	fs := newFlagSet("sink", "to run the sink, which collects the runners' telemetry, on an always-on machine that joined with `allmyram join --sink`. It dials every runner the laptop listed, stores what they send as OTLP JSON lines in hourly files under --dir, and serves the laptop over tailcat, until SIGINT or SIGTERM. It needs no root.", stderr)
	name := fs.String("name", "", "the sink's name, as it joined")
	stateDir := fs.String("state-dir", "", "the state directory `allmyram join --sink` wrote: trust.json, host_key, host-cert.pub, revocations, tailcat-key.json, tailcat-client.json; the runner list is kept there as runners.json")
	dataDir := fs.String("dir", "", "the directory for the telemetry files (logs-*.jsonl, metrics-*.jsonl), created if missing")
	maxBytes := fs.Int64("max-bytes", 0, "delete the oldest telemetry files once --dir holds more than this many bytes; 0 for no limit")
	retention := fs.Duration("retention", 30*24*time.Hour, "delete telemetry files older than this")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if !requireFlags(fs, stderr, requiredFlag{"name", *name}, requiredFlag{"state-dir", *stateDir}, requiredFlag{"dir", *dataDir}) {
		return 2
	}
	if *retention <= 0 {
		fmt.Fprintln(stderr, "allmyram sink: --retention must be positive")
		return 2
	}
	if *maxBytes < 0 {
		fmt.Fprintln(stderr, "allmyram sink: --max-bytes must not be negative")
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	err := serveSink(ctx, *name, *stateDir, sink.StoreOptions{Dir: *dataDir, Retention: *retention, MaxBytes: *maxBytes})
	if err != nil {
		fmt.Fprintf(stderr, "allmyram sink: %v\n", err)
		return 1
	}
	return 0
}

// sinkState is what a sink's join left in its state directory.
type sinkState struct {
	owner       ssh.PublicKey
	allowed     []key.NodePublic
	hostKey     ssh.Signer
	hostCert    *ssh.Certificate
	revocations *trust.Revocations
}

// loadSinkState reads and checks the sink's trust.json, host key, host
// certificate and revocations from stateDir.
func loadSinkState(stateDir string) (sinkState, error) {
	notJoined := func(path string) error {
		return fmt.Errorf("this sink has not joined: run `allmyram join --sink` (no %s)", path)
	}
	trustPath := filepath.Join(stateDir, trustFileName)
	b, err := os.ReadFile(trustPath)
	if errors.Is(err, os.ErrNotExist) {
		return sinkState{}, notJoined(trustPath)
	}
	if err != nil {
		return sinkState{}, err
	}
	var tf runner.TrustFile
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&tf); err != nil {
		return sinkState{}, fmt.Errorf("%s: %w", trustPath, err)
	}
	if err := tf.ValidateSink(); err != nil {
		return sinkState{}, fmt.Errorf("%s: %w", trustPath, err)
	}
	var st sinkState
	// ValidateSink has checked the owner key parses.
	st.owner, _, _, _, _ = ssh.ParseAuthorizedKey([]byte(tf.OwnerPublicKey))
	if st.allowed, err = parseNodeKeys(tf.Allowed); err != nil {
		return sinkState{}, err
	}
	cfg := runner.Config{StateDir: stateDir, Owner: st.owner}
	if _, err := os.Stat(cfg.HostCertFile()); errors.Is(err, os.ErrNotExist) {
		return sinkState{}, notJoined(cfg.HostCertFile())
	}
	if st.hostCert, st.revocations, err = runner.LoadTrustState(cfg); err != nil {
		return sinkState{}, err
	}
	if st.hostKey, err = loadHostKey(filepath.Join(stateDir, sinkHostKeyFile)); err != nil {
		return sinkState{}, err
	}
	return st, nil
}

// serveSink runs the sink until ctx is done.
func serveSink(ctx context.Context, name, stateDir string, storeOpts sink.StoreOptions) error {
	st, err := loadSinkState(stateDir)
	if err != nil {
		return err
	}
	runnersPath := filepath.Join(stateDir, sinkRunnersFile)
	runners, err := sink.LoadRunners(runnersPath)
	if err != nil {
		return err
	}
	store, err := sink.OpenStore(storeOpts)
	if err != nil {
		return err
	}
	log := slog.Default()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	clientKeyPath := filepath.Join(stateDir, sinkClientKeyFile)
	pool := &sink.Pool{
		Dial: func(ctx context.Context, addr tailcat.Addr) (net.Conn, error) {
			return transport.DialPort(ctx, addr, transport.TelemetryPort, clientKeyPath, nil)
		},
		Handle: storeBatch(store),
		Log:    log,
	}
	// Stopping every collector waits for them to finish.
	defer pool.Set(ctx, nil)
	pool.Set(ctx, runners)

	srv, err := sshsrv.NewServer(sshsrv.Config{
		Role:        trust.RoleSink,
		Name:        name,
		Owner:       st.owner,
		HostKey:     st.hostKey,
		HostCert:    st.hostCert,
		Revocations: st.revocations,
		Store:       runner.FileStore{Config: runner.Config{StateDir: stateDir}},
		Commands:    sinkCommands(ctx, runnersPath, pool, log),
		Log:         log,
	})
	if err != nil {
		return err
	}
	if _, err := transport.Listen(ctx, filepath.Join(stateDir, sinkServerKeyFile), st.allowed, map[uint16]func(net.Conn){
		transport.SSHPort: func(c net.Conn) { srv.ServeConn(ctx, c) },
	}); err != nil {
		return err
	}
	log.Info("sink collecting", "runners", len(runners))

	prune := time.NewTicker(sinkPruneInterval)
	defer prune.Stop()
	for {
		if err := store.Prune(); err != nil {
			log.Warn("sink: pruning old telemetry files failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-prune.C:
		}
	}
}

// storeBatch is the collectors' Handle: it appends a batch to store,
// reporting a body that does not parse as malformed, so the runner drops it
// rather than retrying.
func storeBatch(store *sink.Store) func(runner, kind string, body []byte) error {
	return func(runner, kind string, body []byte) error {
		err := store.Append(runner, kind, body)
		if errors.Is(err, sink.ErrMalformed) {
			return fmt.Errorf("%w: %w", otlplink.ErrMalformed, err)
		}
		return err
	}
}

// sinkCommands returns the commands the sink serves the laptop, besides
// sshsrv's built-in ones:
//
//	runner-list   the whole runner list as JSON on stdin; saves it and applies it
//
// Collectors the list starts run until ctx is done.
func sinkCommands(ctx context.Context, runnersPath string, pool *sink.Pool, log *slog.Logger) map[string]sshsrv.Handler {
	// mu keeps the saved list and the applied one the same when two lists
	// arrive at once.
	var mu sync.Mutex
	return map[string]sshsrv.Handler{
		"runner-list": func(_ context.Context, s sshsrv.Session) error {
			if len(s.Args()) != 0 {
				return errors.New("usage: runner-list (with the list as JSON on stdin)")
			}
			b, err := io.ReadAll(io.LimitReader(s.Stdin(), maxRunnerListBytes+1))
			if err != nil {
				return fmt.Errorf("runner-list: %w", err)
			}
			if len(b) > maxRunnerListBytes {
				return fmt.Errorf("runner-list: the list is larger than %d bytes", maxRunnerListBytes)
			}
			rs, err := sink.ParseRunners(b)
			if err != nil {
				return err
			}
			mu.Lock()
			defer mu.Unlock()
			if err := sink.SaveRunners(runnersPath, rs); err != nil {
				return fmt.Errorf("runner-list: %w", err)
			}
			pool.Set(ctx, rs)
			log.Info("runner list applied", "client", s.KeyID(), "runners", len(rs))
			return nil
		},
	}
}
