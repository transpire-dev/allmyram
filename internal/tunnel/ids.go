// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package tunnel shares one tailcat Client per runner between every client
// process on a laptop. A runner keeps one WireGuard peer per node key, so two
// processes dialling it with the laptop's one client key take the session from
// each other (experiment 38). One hidden `allmyram tunnel` process per client
// key holds the tailcat Clients; client processes reach a runner by connecting
// to a Unix socket the process listens on for it, which carries nothing but
// the SSH bytes. See docs/superpowers/specs/2026-12-07-client-tunnel-sharing-design.md.
package tunnel

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"syscall"

	"tailscale.com/types/key"

	"allmyram.org/internal/laptopdir"
	"allmyram.org/internal/transport"
)

// maxSocketPath is what a Unix socket path may take: macOS allows 104 bytes
// including the terminating NUL, Linux 108.
const maxSocketPath = 103

// Member is a runner or sink the config names, with the id its socket carries.
type Member struct {
	Name, Address string
	// ID is the first 16 hex of sha256 of the client key, the config's real
	// path, the name and the address, so a member that is added or
	// re-addressed has a new socket and neither the name nor the address
	// shows in a path.
	ID string
}

// Setup is what the tunnel derives from one client config.
type Setup struct {
	// GivenPath is the config's path as the caller gave it, made absolute. The
	// holder is started with it, so it reads the same config and key lookup.
	GivenPath string
	// ConfigPath is the config's real path.
	ConfigPath string
	// KeyPath is the client's tailcat key file.
	KeyPath string
	// Key is the key read from KeyPath when the setup was loaded. A holder makes
	// every tailcat Client from it, so a key file replaced under a running
	// holder cannot give the old holder's directory a Client with a new key.
	Key key.NodePrivate
	// KID is the first 16 hex of sha256 of the client's tailcat public key:
	// one holder per client key.
	KID string
	// Dir is the holder's directory, ~/.config/allmyram/run/<KID>.
	Dir     string
	Members []Member
}

// Load reads the config at path and works out the tunnel's names for it. The
// client's tailcat key is the one the client itself uses: the config's
// tailcat_key, or tailcat.json beside the config as given (not beside the
// target of a symlink).
func Load(path string) (*Setup, error) {
	given, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	real, err := realPath(path)
	if err != nil {
		return nil, err
	}
	cfg, err := laptopdir.ReadConfig(real)
	if err != nil {
		return nil, err
	}
	keyPath := laptopdir.DefaultsBeside(given)(cfg.TailcatKey, laptopdir.TailcatKeyFile)
	priv, err := transport.LoadClientKey(keyPath)
	if err != nil {
		return nil, fmt.Errorf("the client's tailcat identity %s: %w", keyPath, err)
	}
	pub := priv.Public()
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	s := &Setup{GivenPath: given, ConfigPath: real, KeyPath: keyPath, Key: priv, KID: hash16(pub.String())}
	s.Dir = filepath.Join(home, ".config", "allmyram", "run", s.KID)
	add := func(name, addr string) {
		s.Members = append(s.Members, Member{Name: name, Address: addr, ID: hash16(pub.String(), real, name, addr)})
	}
	for name, e := range cfg.Runners {
		if _, both := cfg.Sinks[name]; both {
			return nil, fmt.Errorf("%s names %q both a runner and a sink; remove one", real, name)
		}
		add(name, e.Address)
	}
	for name, e := range cfg.Sinks {
		add(name, e.Address)
	}
	sort.Slice(s.Members, func(i, j int) bool { return s.Members[i].Name < s.Members[j].Name })
	return s, nil
}

// hash16 is the first 16 hex of sha256 over the length-prefixed parts.
func hash16(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(p)))
		h.Write(n[:])
		h.Write([]byte(p))
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// Member returns the member named name.
func (s *Setup) Member(name string) (Member, bool) {
	for _, m := range s.Members {
		if m.Name == name {
			return m, true
		}
	}
	return Member{}, false
}

// ByID returns the member whose socket id is id.
func (s *Setup) ByID(id string) (Member, bool) {
	for _, m := range s.Members {
		if m.ID == id {
			return m, true
		}
	}
	return Member{}, false
}

// SocketPath is the member's socket.
func (s *Setup) SocketPath(m Member) string { return filepath.Join(s.Dir, m.ID+".sock") }

// LockPath, ConfigFile and LogPath are the holder's other files in Dir.
func (s *Setup) LockPath() string   { return filepath.Join(s.Dir, "lock") }
func (s *Setup) ConfigFile() string { return filepath.Join(s.Dir, "config") }
func (s *Setup) LogPath() string    { return filepath.Join(s.Dir, "log") }

// CheckSocketPaths refuses a home directory so deep that a socket path would
// not fit.
func (s *Setup) CheckSocketPaths() error {
	for _, m := range s.Members {
		if p := s.SocketPath(m); len(p) > maxSocketPath {
			return fmt.Errorf("the tunnel's socket path %s is %d bytes, too long for a Unix socket (at most %d); use a shorter home directory", p, len(p), maxSocketPath)
		}
	}
	return nil
}

// EnsureDir creates Dir and its parent as 0700 directories, and refuses any
// that is a symlink, someone else's, or open to others: the holder's sockets
// carry a client's SSH traffic and are protected only by the directory.
func (s *Setup) EnsureDir() error {
	parent := filepath.Dir(s.Dir)
	if err := os.MkdirAll(filepath.Dir(parent), 0o700); err != nil {
		return err
	}
	for _, d := range []string{parent, s.Dir} {
		if err := os.Mkdir(d, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		info, err := os.Lstat(d)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			if info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("%s is a symlink; the tunnel's directory must be a real directory", d)
			}
			return fmt.Errorf("%s is not a directory", d)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s is a symlink; the tunnel's directory must be a real directory", d)
		}
		if st, ok := info.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
			return fmt.Errorf("%s belongs to another user", d)
		}
		if info.Mode().Perm() != 0o700 {
			return fmt.Errorf("%s has mode %04o; it holds the tunnel's sockets, so it must be 0700 (chmod 700 it)", d, info.Mode().Perm())
		}
	}
	return nil
}

// realPath resolves path's symlinks, "..", and a logical working directory
// (a $PWD that goes through a symlink), as the kernel does.
func realPath(path string) (string, error) {
	if !filepath.IsAbs(path) {
		wd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		if wd, err = filepath.EvalSymlinks(wd); err != nil {
			return "", err
		}
		path = wd + string(filepath.Separator) + path
	}
	return filepath.EvalSymlinks(path)
}
