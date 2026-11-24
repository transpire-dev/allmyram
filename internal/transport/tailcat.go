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
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/google/renameio/v2"
	"github.com/tailscale/tailcat"
	"tailscale.com/tailcfg"
	"tailscale.com/types/key"
)

// SSHPort is the port runners serve SSH on, inside the tailcat tunnel.
const SSHPort = 22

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

// keyToken matches the node keys, disco keys and pre-shared keys tailcat logs. The server's
// node key is part of its address, which is a secret, so only a prefix stays.
var keyToken = regexp.MustCompile(`\b(nodekey|discokey|psk):([0-9a-f]{4})[0-9a-f]*`)

// filterTailcatLog decides what of tailcat's library logging reaches our log.
// It drops verbose lines and NetworkMap dumps, and in the rest shortens the
// address (when known) and every node or disco key. Warnings, errors and
// connection-state lines (DERP connects, home DERP) pass through.
func filterTailcatLog(msg, addr string) (string, bool) {
	if verboseLine.MatchString(msg) || strings.HasPrefix(strings.TrimSpace(msg), "NetworkMap:") {
		return "", false
	}
	if addr != "" {
		msg = strings.ReplaceAll(msg, addr, addr[:logPrefixLen]+"…")
	}
	return keyToken.ReplaceAllString(msg, "$1:$2…"), true
}

// refuseDebugAddr errors when TS_DEBUG_ADDR is set: tailcat then prints the
// full connection info, pre-shared key included, via log.Printf, bypassing
// redactingLogf.
func refuseDebugAddr() error {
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

// Listen starts a tailcat server whose identity lives in keyFile (created if
// absent), accepting only the allowed client keys, and hands each connection
// to port 22 to onConn. It returns the server's address, also written to
// keyFile+".addr" (mode 0600), and serves until ctx is cancelled.
//
// allowed must not be empty: tailcat treats an empty list as "everyone".
//
// The DERP region (with its relay nodes) is chosen once, when the key is
// created, and saved with it, so the address is identical on every later start
// and no start after the first fetches the DERP map.
func Listen(ctx context.Context, keyFile string, allowed []key.NodePublic, onConn func(net.Conn)) (tailcat.Addr, error) {
	if err := refuseDebugAddr(); err != nil {
		return "", err
	}
	if len(allowed) == 0 {
		return "", errors.New("refusing to listen with an empty allow list: tailcat would admit every client")
	}
	saved, err := loadOrCreateServerKey(ctx, keyFile)
	if err != nil {
		return "", err
	}

	var secret atomic.Value
	srv := &tailcat.Server{
		Key:            saved.Private,
		PresharedKey:   saved.PresharedKey,
		Region:         saved.Region,
		AllowedClients: allowed,
		Logf:           redactingLogf(&secret),
		OnTCP: func(port uint16) func(net.Conn) {
			if port != SSHPort {
				return nil
			}
			return func(c net.Conn) { go onConn(c) }
		},
	}
	// Region is set, so Start has no DERP map fetch or region pick for ctx to
	// bound; ctx ends the server through Close below.
	if err := srv.Start(); err != nil {
		return "", fmt.Errorf("start tailcat server: %w", err)
	}
	go func() {
		<-ctx.Done()
		srv.Close()
	}()

	addr := srv.TailcatAddr()
	secret.Store(string(addr))
	if err := writeFileAtomic(keyFile+".addr", []byte(addr+"\n")); err != nil {
		srv.Close()
		return "", err
	}
	log.Printf("tailcat listening; address %s… saved to %s.addr", addr[:logPrefixLen], keyFile)
	return addr, nil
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
	k, err := loadClientKey(clientKeyPath)
	if err != nil {
		return key.NodePublic{}, err
	}
	return k.Public(), nil
}

// Dial connects to the runner at addr as the client identity in clientKeyFile
// (which must exist; ClientPublicKey creates it) and returns the raw stream
// to its SSH port. Closing the connection also shuts down the tunnel.
//
// tailcat's own log lines are discarded when logOut is nil; otherwise the ones
// filterTailcatLog keeps are written to it. A failed dial is always reported
// through the returned error.
func Dial(ctx context.Context, addr tailcat.Addr, clientKeyPath string, logOut io.Writer) (net.Conn, error) {
	if err := refuseDebugAddr(); err != nil {
		return nil, err
	}
	k, err := loadClientKey(clientKeyPath)
	if err != nil {
		return nil, err
	}
	client := tailcat.NewClient(addr)
	client.Key = k
	client.Logf = clientLogf(addr, logOut)
	conn, err := client.DialTCPPort(ctx, SSHPort)
	if err != nil {
		client.Close()
		return nil, fmt.Errorf("dial runner: %w", err)
	}
	return &clientConn{Conn: conn, client: client}, nil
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

// loadClientKey reads the client identity at path. A missing file satisfies
// errors.Is(err, fs.ErrNotExist).
func loadClientKey(path string) (key.NodePrivate, error) {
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
	k, err := loadClientKey(path)
	if !errors.Is(err, fs.ErrNotExist) {
		return k, err
	}
	k = key.NewNode()
	err = writeJSON(path, clientKeyFile{Private: k})
	if errors.Is(err, fs.ErrExist) {
		// Another process made it first; theirs is the identity.
		return loadClientKey(path)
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

// writeFileAtomic writes data to path with mode 0600 by creating a temporary
// file beside it and renaming it into place, so it never writes through an
// existing file or link at path.
func writeFileAtomic(path string, data []byte) error {
	// Not renameio.WriteFile: it always copies an existing file's mode, which
	// overrides WithStaticPermissions, and this file must end up 0600.
	f, err := renameio.NewPendingFile(path, renameio.WithTempDir(filepath.Dir(path)), renameio.WithStaticPermissions(0o600))
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	defer f.Cleanup()
	if _, err := f.Write(data); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := f.CloseAtomicallyReplace(); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}
