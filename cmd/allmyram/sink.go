// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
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

	"allmyram.org/internal/hosttrust"
	"allmyram.org/internal/otlplink"
	"allmyram.org/internal/runner"
	"allmyram.org/internal/sink"
	"allmyram.org/internal/sinkquery"
	"allmyram.org/internal/sshsrv"
	"allmyram.org/internal/transport"
	"allmyram.org/internal/trust"
	"allmyram.org/internal/version"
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
	// sinkCollectingMsg is what the sink logs once it serves; the Mac's
	// install waits for it.
	sinkCollectingMsg = "sink collecting"
)

func runSink(args []string, stderr io.Writer) int {
	fs := newFlagSet("sink", "to run the sink, which collects the runners' telemetry, on an always-on machine that joined through `sudo allmyram-warden install --role sink --name NAME --join` (`allmyram install --role sink --name NAME --join` on a Mac). It dials every runner the laptop listed, stores what they send as OTLP JSON lines in hourly files under --dir, and serves the laptop over tailcat, until SIGINT or SIGTERM. It needs no root.", stderr)
	name := fs.String("name", "", "the sink's name, as it joined")
	stateDir := fs.String("state-dir", "", "the state directory `allmyram join --sink` wrote: trust.json, host_key, host-cert.pub, revocations, tailcat-key.json, tailcat-client.json; the runner list is kept there as runners.json")
	dataDir := fs.String("dir", "", "the directory for the telemetry files (logs-*.jsonl, metrics-*.jsonl), created if missing")
	maxBytes := fs.Int64("max-bytes", 0, "delete the oldest telemetry files once --dir holds more than this many bytes; 0 for no limit")
	retention := fs.Duration("retention", 30*24*time.Hour, "delete telemetry files older than this")
	duckDB := fs.String("duckdb", "duckdb", "the DuckDB CLI the sink runs to answer the laptop's queries; a path, or a name found on the PATH. Without it the sink still collects, and queries fail saying so")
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
	err := serveSink(ctx, *name, *stateDir, sink.StoreOptions{Dir: *dataDir, Retention: *retention, MaxBytes: *maxBytes}, *duckDB)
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
		return fmt.Errorf("this sink has not joined (no %s): run %s", path, sinkInstallCommand("NAME"))
	}
	trustPath := filepath.Join(stateDir, hosttrust.TrustFileName)
	b, err := os.ReadFile(trustPath)
	if errors.Is(err, os.ErrNotExist) {
		return sinkState{}, notJoined(trustPath)
	}
	if err != nil {
		return sinkState{}, err
	}
	var st sinkState
	tf, owner, err := hosttrust.ParseMemberTrust(b)
	if err != nil {
		return sinkState{}, fmt.Errorf("%s: %w", trustPath, err)
	}
	st.owner = owner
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

// sinkOneAtATime are the commands one connection to the sink runs one at a
// time: a laptop's queries wait their turn rather than start DuckDB together.
var sinkOneAtATime = []string{"query"}

// serveSink runs the sink until ctx is done. duckDB is the DuckDB CLI that
// answers the laptop's queries.
func serveSink(ctx context.Context, name, stateDir string, storeOpts sink.StoreOptions, duckDB string) error {
	slog.Info("allmyram sink starting", "version", version.Version())
	st, err := loadSinkState(stateDir)
	if err != nil {
		return err
	}
	runnersPath := filepath.Join(stateDir, sinkRunnersFile)
	runners, err := sink.LoadRunners(runnersPath)
	if err != nil {
		return err
	}
	log := slog.Default()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// The hub is made before the store, which hands it each batch it writes.
	hub := sink.NewHub(sink.HubOptions{Log: log})
	go hub.Run(ctx)
	storeOpts.Hub = hub
	store, err := sink.OpenStore(storeOpts)
	if err != nil {
		return err
	}
	querier := &sink.Querier{Dir: storeOpts.Dir, DuckDB: duckDB}
	warnIfNoDuckDB(log, querier)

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
		Commands:    sinkCommands(ctx, runnersPath, pool, hub, log, querier.Run, sinkQueryLimits),
		OneAtATime:  sinkOneAtATime,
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
	log.Info(sinkCollectingMsg, "runners", len(runners))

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

// warnIfNoDuckDB logs a warning when q cannot find DuckDB. The sink still
// collects; only its queries fail until DuckDB is installed.
func warnIfNoDuckDB(log *slog.Logger, q *sink.Querier) {
	if err := q.CheckDuckDB(); err != nil {
		log.Warn("sink: the laptop's queries will fail until DuckDB is installed", "err", err)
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

// queryLimits bound a query on the sink: slotWait its wait for one of
// sink.MaxConcurrentQueries slots, whole its wait and its run together.
type queryLimits struct{ slotWait, whole time.Duration }

// sinkQueryLimits are the limits the sink serves queries with.
var sinkQueryLimits = queryLimits{slotWait: sink.QuerySlotWait, whole: sink.QueryTimeLimit}

// queryFunc answers one validated query with JSON lines.
type queryFunc func(ctx context.Context, req sinkquery.Request) ([]byte, error)

// sinkCommands returns the commands the sink serves the laptop, besides
// sshsrv's built-in ones:
//
//	runner-list           the whole runner list as JSON on stdin; saves it and applies it
//	query NAME [ARG...]   a named query over the telemetry; rows as JSON lines
//	follow                what hub hears, as it hears it; sinkquery.FollowLines
//
// Collectors the list starts run until ctx is done. A query waits for a
// slot and runs within limits.
func sinkCommands(ctx context.Context, runnersPath string, pool *sink.Pool, hub *sink.Hub, log *slog.Logger, query queryFunc, limits queryLimits) map[string]sshsrv.Handler {
	// mu keeps the saved list and the applied one the same when two lists
	// arrive at once.
	var mu sync.Mutex
	// slots holds a token for each query running, across every connection.
	slots := make(chan struct{}, sink.MaxConcurrentQueries)
	return map[string]sshsrv.Handler{
		"query": func(ctx context.Context, s sshsrv.Session) error {
			req, err := sinkquery.Parse(s.Args(), s.Stdin())
			if err != nil {
				return err
			}
			start := time.Now()
			out, err := runQuery(ctx, slots, query, req, limits)
			attrs := []any{"query", req.Name, "client", s.KeyID(), "took", time.Since(start)}
			if err != nil {
				log.Info("query failed", append(attrs, "err", err)...)
				return err
			}
			log.Info("query answered", append(attrs, "bytes", len(out))...)
			_, err = s.Stdout().Write(out)
			return err
		},
		sinkquery.FollowCommand: func(ctx context.Context, s sshsrv.Session) error {
			if len(s.Args()) != 0 {
				return errors.New("usage: follow")
			}
			w := &followerWriter{s: s, joined: func() { log.Info("follower joined", "client", s.KeyID()) }}
			err := hub.Serve(ctx, w)
			switch {
			case errors.Is(err, sinkquery.ErrTooManyFollowers):
				log.Info("follower refused", "client", s.KeyID(), "reason", err)
			case err == nil:
				log.Info("follower left", "client", s.KeyID(), "reason", "the session ended")
			default:
				log.Info("follower left", "client", s.KeyID(), "reason", err)
			}
			return err
		},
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

// followerWriter is a follower's stream for the hub: it writes to the
// session's stdout, and closing it closes the session, which ends a write
// blocked on a laptop that does not read. The hub's first write, the
// snapshot, is when the follower has joined, so it calls joined then.
type followerWriter struct {
	s      sshsrv.Session
	joined func()
	once   sync.Once
}

func (w *followerWriter) Write(p []byte) (int, error) {
	w.once.Do(w.joined)
	return w.s.Stdout().Write(p)
}

func (w *followerWriter) Close() error { return w.s.Close() }

// errBusy is a query's answer when no slot came free in time.
var errBusy = errors.New("query: the sink is busy with other queries; try again")

// runQuery answers req with query once it holds one of slots, within
// limits, and gives each way it can fail its one line for the laptop.
func runQuery(ctx context.Context, slots chan struct{}, query queryFunc, req sinkquery.Request, limits queryLimits) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, limits.whole)
	defer cancel()
	waited := time.NewTimer(limits.slotWait)
	defer waited.Stop()
	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	case <-waited.C:
		return nil, errBusy
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, errBusy
		}
		// The session closed while waiting: no one reads the answer.
		return nil, fmt.Errorf("query %s: %w", req.Name, ctx.Err())
	}
	out, err := query(ctx, req)
	switch {
	case err == nil:
		return out, nil
	case errors.Is(err, sink.ErrNoDuckDB):
		return nil, fmt.Errorf("query: %w", err)
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return nil, fmt.Errorf("query %s: took longer than %v, so the sink stopped it", req.Name, limits.whole)
	default:
		return nil, fmt.Errorf("query %s: %w", req.Name, err)
	}
}
