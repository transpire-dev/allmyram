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
	// ConfigPath is the config's real path.
	ConfigPath string
	// KeyPath is the client's tailcat key file.
	KeyPath string
	// KID is the first 16 hex of sha256 of the client's tailcat public key:
	// one holder per client key.
	KID string
	// Dir is the holder's directory, ~/.config/allmyram/run/<KID>.
	Dir     string
	Members []Member
}

// Load reads the config at path and works out the tunnel's names for it.
func Load(path string) (*Setup, error) {
	real, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if real, err = filepath.EvalSymlinks(real); err != nil {
		return nil, err
	}
	cfg, err := laptopdir.ReadConfig(real)
	if err != nil {
		return nil, err
	}
	keyPath := laptopdir.DefaultsBeside(real)(cfg.TailcatKey, laptopdir.TailcatKeyFile)
	pub, err := transport.LoadClientPublicKey(keyPath)
	if err != nil {
		return nil, fmt.Errorf("the client's tailcat identity %s: %w", keyPath, err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	s := &Setup{ConfigPath: real, KeyPath: keyPath, KID: hash16(pub.String())}
	s.Dir = filepath.Join(home, ".config", "allmyram", "run", s.KID)
	add := func(name, addr string) {
		s.Members = append(s.Members, Member{Name: name, Address: addr, ID: hash16(pub.String(), real, name, addr)})
	}
	for name, e := range cfg.Runners {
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
