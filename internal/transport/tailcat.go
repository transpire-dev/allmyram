// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package transport carries SSH between allmyram clients and runners over
// tailcat, Tailscale's userspace WireGuard library without a control plane.
//
// A tailcat address is a bearer capability (it embeds the server's keys), so it
// is written only to a 0600 file and never logged in full.
package transport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/tailscale/tailcat"
	"tailscale.com/tailcfg"
	"tailscale.com/types/key"
)

// SSHPort is the port runners serve SSH on, inside the tailcat tunnel.
const SSHPort = 22

// TelemetryPort is the port runners serve OTLP telemetry on, inside the
// tailcat tunnel.
const TelemetryPort uint16 = 4318

// logPrefixLen is how much of an address may appear in a log line.
const logPrefixLen = 12

// serverKeyFile is what Listen persists. The pre-shared key and region are
// part of the address, so all three must survive restarts for the address to
// stay valid.
type serverKeyFile struct {
	Private      key.NodePrivate
	PresharedKey tailcat.PresharedKey
	// Region is the expanded DERP region chosen when the key was created. It is
	// part of the address, so it is pinned here rather than refetched from the
	// DERP map, which Tailscale may change.
	Region *tailcfg.DERPRegion
}

type clientKeyFile struct {
	Private key.NodePrivate
}

// verboseLine matches tailscale's verbose-log markers ("[v1]", "[v2]"), which
// may follow a component prefix such as "wg: ".
var verboseLine = regexp.MustCompile(`(^|\s)\[v[12]\]`)

// udpBufferWarning matches magicsock's warning that it could not force-set
// its UDP socket buffers. magicsock first tries SO_RCVBUFFORCE and
// SO_SNDBUFFORCE, which always fail without CAP_NET_ADMIN, and allmyram's
// services never get that capability. It then sets SO_RCVBUF and SO_SNDBUF,
// which the kernel caps at net.core.rmem_max and net.core.wmem_max;
// allmyram-warden install raises those limits so that set gets the full size.
// magicsock still warns about the forced set on every socket bind, even when
// the buffers are full size, so the line is dropped.
var udpBufferWarning = regexp.MustCompile(`^magicsock: \[warning\] failed to force-set UDP (read|write) buffer size`)

// keyToken matches the node keys, disco keys and pre-shared keys tailcat logs. The server's
// node key is part of its address, which is a secret, so only a prefix stays.
var keyToken = regexp.MustCompile(`\b(nodekey|discokey|psk):([0-9a-f]{4})[0-9a-f]*`)

// filterTailcatLog decides what of tailcat's library logging reaches our log.
// It drops verbose lines, NetworkMap dumps and the UDP buffer warning, and in the rest shortens the
// address (when known) and every node or disco key. Warnings, errors and
// connection-state lines (DERP connects, home DERP) pass through.
func filterTailcatLog(msg, addr string) (string, bool) {
	if verboseLine.MatchString(msg) || udpBufferWarning.MatchString(msg) || strings.HasPrefix(strings.TrimSpace(msg), "NetworkMap:") {
		return "", false
	}
	return Redact(msg, tailcat.Addr(addr)), true
}

// Redact shortens the address (when known) and every node or disco key in a
// message that is going to a log.
func Redact(msg string, addr tailcat.Addr) string {
	if addr != "" && len(addr) > logPrefixLen {
		msg = strings.ReplaceAll(msg, string(addr), string(addr[:logPrefixLen])+"…")
	}
	return keyToken.ReplaceAllString(msg, "$1:$2…")
}

// RefuseDebugAddr errors when TS_DEBUG_ADDR is set: tailcat then prints the
// full connection info, pre-shared key included, via log.Printf, bypassing
// redactingLogf.
func RefuseDebugAddr() error {
	if os.Getenv("TS_DEBUG_ADDR") != "" {
		return errors.New("TS_DEBUG_ADDR is set; tailcat would log the full address and pre-shared key. Unset it")
	}
	return nil
}

// redactingLogf returns the log function handed to tailcat's Server. It
// applies filterTailcatLog with the address held in *secret (once known).
//
// TS_DEBUG_ADDR must never be set on runners: tailcat then prints connection
// details through log.Printf, bypassing this filter. Listen and Dial refuse to
// start when it is set.
func redactingLogf(secret *atomic.Value) func(format string, args ...any) {
	return func(format string, args ...any) {
		a, _ := secret.Load().(string)
		if msg, ok := filterTailcatLog(fmt.Sprintf(format, args...), a); ok {
			log.Print(msg)
		}
	}
}

// clientLogf returns the log function handed to tailcat's Client. A nil w
// discards everything, since tailcat's routine chatter (interface lists, DNS
// and WireGuard setup, DERP connects) would drown the job's own output;
// otherwise the lines that filterTailcatLog keeps go to w, one per line.
func clientLogf(addr tailcat.Addr, w io.Writer) func(format string, args ...any) {
	if w == nil {
		return func(string, ...any) {}
	}
	var mu sync.Mutex
	return func(format string, args ...any) {
		msg, ok := filterTailcatLog(fmt.Sprintf(format, args...), string(addr))
		if !ok {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		fmt.Fprintln(w, strings.TrimRight(msg, "\n"))
	}
}

// Listener is a running tailcat server.
type Listener struct {
	// Addr is the server's address, a secret: never log it in full.
	Addr tailcat.Addr
	srv  *tailcat.Server
}

// AllowClient admits the client key k, in addition to those given to Listen.
func (l *Listener) AllowClient(k key.NodePublic) {
	l.srv.AddAllowedClient(k)
}

// Listen starts a tailcat server whose identity lives in keyFile (created if
// absent), accepting only the allowed client keys, and dispatches each connection to
// the handler registered for its port, on its own goroutine; connections to
// other ports are refused. It serves until ctx is cancelled.
// The address is a secret: it is kept nowhere, and a keyFile+".addr" an older
// version saved is removed.
//
// allowed must not be empty: tailcat treats an empty list as "everyone".
//
// The DERP region (with its relay nodes) is chosen once, when the key is
// created, and saved with it, so the address is identical on every later start
// and no start after the first fetches the DERP map.
func Listen(ctx context.Context, keyFile string, allowed []key.NodePublic, handlers map[uint16]func(net.Conn)) (*Listener, error) {
	if err := RefuseDebugAddr(); err != nil {
		return nil, err
	}
	if len(allowed) == 0 {
		return nil, errors.New("refusing to listen with an empty allow list: tailcat would admit every client")
	}
	if err := os.Remove(keyFile + ".addr"); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	saved, err := loadOrCreateServerKey(ctx, keyFile)
	if err != nil {
		return nil, err
	}

	var secret atomic.Value
	srv := &tailcat.Server{
		Key:            saved.Private,
		PresharedKey:   saved.PresharedKey,
		Region:         saved.Region,
		AllowedClients: slices.Clone(allowed),
		Logf:           redactingLogf(&secret),
		OnTCP: func(port uint16) func(net.Conn) {
			h := handlers[port]
			if h == nil {
				return nil
			}
			return func(c net.Conn) { go h(c) }
		},
	}
	// Region is set, so Start has no DERP map fetch or region pick for ctx to
	// bound; ctx ends the server through Close below.
	if err := srv.Start(); err != nil {
		return nil, fmt.Errorf("start tailcat server: %w", err)
	}
	go func() {
		<-ctx.Done()
		srv.Close()
	}()

	addr := srv.TailcatAddr()
	secret.Store(string(addr))
	log.Printf("tailcat listening; address %s…", addr[:logPrefixLen])
	return &Listener{Addr: addr, srv: srv}, nil
}

// PeerIs reports whether c comes from the client with node key k: tailcat
// gives each client the address NodeAddr(k) inside the tunnel.
func PeerIs(c net.Conn, k key.NodePublic) bool {
	ap, err := netip.ParseAddrPort(c.RemoteAddr().String())
	return err == nil && ap.Addr() == NodeAddr(k)
}

// ClientPublicKey returns the node public key of the client identity in
// clientKeyFile, creating the identity if the file does not exist. Runners
// need it in their allow list.
func ClientPublicKey(clientKeyPath string) (key.NodePublic, error) {
	k, err := loadOrCreateClientKey(clientKeyPath)
	if err != nil {
		return key.NodePublic{}, err
	}
	return k.Public(), nil
}

// LoadClientPublicKey returns the node public key of the client identity in
// clientKeyPath, which must exist: it never creates one.
func LoadClientPublicKey(clientKeyPath string) (key.NodePublic, error) {
	k, err := LoadClientKey(clientKeyPath)
	if err != nil {
		return key.NodePublic{}, err
	}
	return k.Public(), nil
}

// Dial connects to the SSH port of a runner or sink; see DialPort.
func Dial(ctx context.Context, addr tailcat.Addr, clientKeyPath string, logOut io.Writer) (net.Conn, error) {
	return DialPort(ctx, addr, SSHPort, clientKeyPath, logOut)
}

// DialPort connects to the runner or sink at addr as the client identity in
// clientKeyPath (which must exist; ClientPublicKey creates it) and returns the
// raw stream to the given port. Closing the connection also shuts down the tunnel.
//
// tailcat's own log lines are discarded when logOut is nil; otherwise the ones
// filterTailcatLog keeps are written to it. A failed dial is always reported
// through the returned error.
func DialPort(ctx context.Context, addr tailcat.Addr, port uint16, clientKeyPath string, logOut io.Writer) (net.Conn, error) {
	if err := RefuseDebugAddr(); err != nil {
		return nil, err
	}
	k, err := LoadClientKey(clientKeyPath)
	if err != nil {
		return nil, err
	}
	client, err := NewClient(addr, k, logOut)
	if err != nil {
		return nil, err
	}
	conn, err := client.DialTCPPort(ctx, port)
	if err != nil {
		client.Close()
		return nil, fmt.Errorf("connect over tailcat: %w", err)
	}
	return &clientConn{Conn: conn, client: client}, nil
}

// NewClient makes the tailcat client for the server at addr, as the client
// identity k (see LoadClientKey). It starts nothing until the first dial, and
// the caller closes it. Log lines are handled as DialPort's are.
func NewClient(addr tailcat.Addr, k key.NodePrivate, logOut io.Writer) (*tailcat.Client, error) {
	if err := RefuseDebugAddr(); err != nil {
		return nil, err
	}
	client := tailcat.NewClient(addr)
	client.Key = k
	client.Logf = clientLogf(addr, logOut)
	return client, nil
}

// clientConn closes its tailcat client along with the connection.
type clientConn struct {
	net.Conn
	client *tailcat.Client
}

func (c *clientConn) Close() error {
	err := c.Conn.Close()
	c.client.Close()
	return err
}

// pickRegion returns the DERP region nearest this machine, expanded the way a
// tailcat server would expand it at start.
func pickRegion(ctx context.Context) (*tailcfg.DERPRegion, error) {
	ci := &tailcat.ConnInfo{RegionID: -1} // -1: pick by latency
	if err := ci.Expand(ctx, tailcat.ExpandForServer); err != nil {
		return nil, fmt.Errorf("pick DERP region: %w", err)
	}
	if len(ci.Region) != 1 {
		return nil, fmt.Errorf("pick DERP region: got %d regions, want 1", len(ci.Region))
	}
	return ci.Region[0], nil
}

// loadOrCreateServerKey returns the server identity in keyFile, creating and
// saving it (with a freshly chosen DERP region) if the file does not exist.
func loadOrCreateServerKey(ctx context.Context, keyFile string) (*serverKeyFile, error) {
	saved, err := loadServerKey(keyFile)
	if err != nil || saved != nil {
		return saved, err
	}
	region, err := pickRegion(ctx)
	if err != nil {
		return nil, err
	}
	// tailcat falls back to a random region when its latency check finds none
	// usable, and does not say so; log the choice so a far-away relay shows.
	log.Printf("tailcat DERP region %d (%s) chosen for the new address", region.RegionID, region.RegionName)
	saved = &serverKeyFile{
		Private:      key.NewNode(),
		PresharedKey: tailcat.NewPresharedKey(),
		Region:       region,
	}
	if err := writeJSON(keyFile, saved); err != nil {
		return nil, err
	}
	return saved, nil
}

func loadServerKey(path string) (*serverKeyFile, error) {
	var k serverKeyFile
	if err := readJSON(path, &k); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	if k.Private.IsZero() || k.PresharedKey.IsZero() || k.Region == nil || k.Region.RegionID == 0 {
		return nil, fmt.Errorf("%s is incomplete; delete it to create a new identity (this changes the address)", path)
	}
	return &k, nil
}

// LoadClientKey reads the client identity at path. A missing file satisfies
// errors.Is(err, fs.ErrNotExist).
func LoadClientKey(path string) (key.NodePrivate, error) {
	var k clientKeyFile
	if err := readJSON(path, &k); err != nil {
		return key.NodePrivate{}, err
	}
	if k.Private.IsZero() {
		return key.NodePrivate{}, fmt.Errorf("%s holds no key", path)
	}
	return k.Private, nil
}

func loadOrCreateClientKey(path string) (key.NodePrivate, error) {
	k, err := LoadClientKey(path)
	if !errors.Is(err, fs.ErrNotExist) {
		return k, err
	}
	k = key.NewNode()
	err = writeJSON(path, clientKeyFile{Private: k})
	if errors.Is(err, fs.ErrExist) {
		// Another process made it first; theirs is the identity.
		return LoadClientKey(path)
	}
	if err != nil {
		return key.NodePrivate{}, err
	}
	return k, nil
}

func readJSON(path string, v any) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%s has mode %04o; it holds secrets, so it must be 0600 (chmod 600 it)", path, info.Mode().Perm())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	return nil
}

// writeJSON creates path with mode 0600, refusing to overwrite an existing
// file (the error then satisfies errors.Is(err, fs.ErrExist)). The content
// is written to a temporary file first and linked into place, so a reader
// never sees path half written.
func writeJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".new-*") // created 0600
	if err != nil {
		return fmt.Errorf("create %s: %w", path, err)
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := os.Link(tmp.Name(), path); err != nil {
		return fmt.Errorf("create %s: %w", path, err)
	}
	return nil
}
