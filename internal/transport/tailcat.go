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
	"io/fs"
	"log"
	"net"
	"os"
	"strings"
	"sync/atomic"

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
	RegionID     tailcfg.DERPRegionID
}

type clientKeyFile struct {
	Private key.NodePrivate
}

// redactingLogf returns a log function for tailcat that shortens the address
// held in *secret (once known) wherever it appears.
func redactingLogf(secret *atomic.Value) func(format string, args ...any) {
	return func(format string, args ...any) {
		msg := fmt.Sprintf(format, args...)
		if a, _ := secret.Load().(string); a != "" {
			msg = strings.ReplaceAll(msg, a, a[:logPrefixLen]+"…")
		}
		log.Print(msg)
	}
}

// Listen starts a tailcat server whose identity lives in keyFile (created if
// absent), accepting only the allowed client keys, and hands each connection
// to port 22 to onConn. It returns the server's address, also written to
// keyFile+".addr" (mode 0600), and serves until ctx is cancelled.
//
// The DERP region is chosen once, when the key is created, and saved with it,
// so the address is identical on every later start.
func Listen(ctx context.Context, keyFile string, allowed []key.NodePublic, onConn func(net.Conn)) (tailcat.Addr, error) {
	saved, err := loadServerKey(keyFile)
	if err != nil {
		return "", err
	}
	isNew := saved == nil
	if isNew {
		// A tailcat address does not record the numeric DERP region, so the
		// region is picked here, where its ID is known, and saved with the key.
		region, err := pickRegion(ctx)
		if err != nil {
			return "", err
		}
		saved = &serverKeyFile{
			Private:      key.NewNode(),
			PresharedKey: tailcat.NewPresharedKey(),
			RegionID:     region,
		}
	}

	var secret atomic.Value
	srv := &tailcat.Server{
		Key:            saved.Private,
		PresharedKey:   saved.PresharedKey,
		RegionID:       saved.RegionID,
		AllowedClients: allowed,
		Logf:           redactingLogf(&secret),
		OnTCP: func(port uint16) func(net.Conn) {
			if port != SSHPort {
				return nil
			}
			return func(c net.Conn) { go onConn(c) }
		},
	}
	if err := srv.Start(); err != nil {
		return "", fmt.Errorf("start tailcat server: %w", err)
	}
	go func() {
		<-ctx.Done()
		srv.Close()
	}()

	addr := srv.TailcatAddr()
	secret.Store(string(addr))
	if isNew {
		if err := writeJSON(keyFile, saved); err != nil {
			srv.Close()
			return "", err
		}
	}
	if err := os.WriteFile(keyFile+".addr", []byte(addr+"\n"), 0o600); err != nil {
		srv.Close()
		return "", fmt.Errorf("write address file: %w", err)
	}
	if err := os.Chmod(keyFile+".addr", 0o600); err != nil { // WriteFile keeps the mode of an existing file
		srv.Close()
		return "", fmt.Errorf("chmod address file: %w", err)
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

// Dial connects to the runner at addr as the client identity in clientKeyFile
// (created if absent) and returns the raw stream to its SSH port. Closing the
// connection also shuts down the tunnel.
func Dial(ctx context.Context, addr tailcat.Addr, clientKeyPath string) (net.Conn, error) {
	k, err := loadOrCreateClientKey(clientKeyPath)
	if err != nil {
		return nil, err
	}
	var secret atomic.Value
	secret.Store(string(addr))
	client := tailcat.NewClient(addr)
	client.Key = k
	client.Logf = redactingLogf(&secret)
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

// pickRegion returns the DERP region nearest this machine.
func pickRegion(ctx context.Context) (tailcfg.DERPRegionID, error) {
	dm, err := tailcat.FetchDERPMap(ctx, tailcat.ExpandForServer)
	if err != nil {
		return 0, fmt.Errorf("fetch DERP map: %w", err)
	}
	region, err := tailcat.PickBestRegion(ctx, dm)
	if err != nil {
		return 0, fmt.Errorf("pick DERP region: %w", err)
	}
	return region, nil
}

func loadServerKey(path string) (*serverKeyFile, error) {
	var k serverKeyFile
	if err := readJSON(path, &k); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	if k.Private.IsZero() || k.RegionID == 0 {
		return nil, fmt.Errorf("%s is incomplete; delete it to create a new identity (this changes the address)", path)
	}
	return &k, nil
}

func loadOrCreateClientKey(path string) (key.NodePrivate, error) {
	var k clientKeyFile
	err := readJSON(path, &k)
	switch {
	case err == nil:
		if k.Private.IsZero() {
			return key.NodePrivate{}, fmt.Errorf("%s holds no key", path)
		}
		return k.Private, nil
	case errors.Is(err, fs.ErrNotExist):
		k.Private = key.NewNode()
		if err := writeJSON(path, k); err != nil {
			return key.NodePrivate{}, err
		}
		return k.Private, nil
	default:
		return key.NodePrivate{}, err
	}
}

func readJSON(path string, v any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	return nil
}

// writeJSON creates path with mode 0600, refusing to overwrite an existing file.
func writeJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create %s: %w", path, err)
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return fmt.Errorf("write %s: %w", path, err)
	}
	return f.Close()
}
