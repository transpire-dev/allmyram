// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package hosttrust holds the root-side steps of joining a host: checking the
// invite, making the SSH host key, and verifying and writing trust.json. Both
// `allmyram install-step` and the Go installer use it.
package hosttrust

import (
	"bufio"
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/renameio/v2"
	"golang.org/x/crypto/ssh"

	"allmyram.org/internal/join"
	"allmyram.org/internal/runner"
	"allmyram.org/internal/trust"
)

// TrustFileName is the name of a member's trust settings file.
const TrustFileName = "trust.json"

// The modes of trust.json. On Linux root owns it and the runner's group
// reads it; on a Mac the runner runs as the file's owner, so a group bit
// would only let others read it.
const (
	LinuxTrustMode os.FileMode = 0o640
	MacTrustMode   os.FileMode = 0o600
)

// CheckInvite reads the invite from the first line of r and checks its form,
// without the network.
func CheckInvite(r io.Reader) (join.Invite, error) {
	line, err := bufio.NewReader(io.LimitReader(r, join.MaxMessage)).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return join.Invite{}, fmt.Errorf("read the invite: %w", err)
	}
	if strings.TrimSpace(line) == "" {
		return join.Invite{}, errors.New("no invite on stdin")
	}
	return join.ParseInvite(line)
}

// GenerateHostKey writes a new ed25519 SSH host key to out (0600) and its
// public key to out.pub (0644), refusing to overwrite either.
func GenerateHostKey(out string) error {
	pub, priv, err := NewHostKeyPair()
	if err != nil {
		return err
	}
	return CreatePair(out+".pub", pub, 0o644, out, priv)
}

// NewHostKeyPair makes an ed25519 SSH host key, returning its public half as
// an authorized-key line and its private half in PEM.
func NewHostKeyPair() (pub, priv []byte, err error) {
	pubKey, privKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	block, err := ssh.MarshalPrivateKey(privKey, "allmyram")
	if err != nil {
		return nil, nil, err
	}
	sshPub, err := ssh.NewPublicKey(pubKey)
	if err != nil {
		return nil, nil, err
	}
	return ssh.MarshalAuthorizedKey(sshPub), pem.EncodeToMemory(block), nil
}

// WriteTrust verifies bundle against the invite and this runner's name and
// host key, and writes etc/trust.json, 0640 with group gid (-1 leaves the
// group as the process's own). A valid peer replaces the laptop's address as
// the egress self-check's tailnet peer.
func WriteTrust(etc, name string, hostKey ssh.PublicKey, inv join.Invite, bundle []byte, peer netip.Addr, gid int) error {
	tf, err := join.VerifyBundle(inv, bundle, name, hostKey, trust.RoleRunner)
	if err != nil {
		return err
	}
	if peer.IsValid() {
		tf.EgressCheckTailnetPeer = peer.String()
	}
	_, err = WriteTrustFile(etc, tf, LinuxTrustMode, gid)
	return err
}

// SetTailnetPeer sets the egress self-check's tailnet peer in etc/trust.json,
// keeping the rest, with the mode and group WriteTrust gives.
func SetTailnetPeer(etc string, peer netip.Addr, gid int) error {
	_, err := SetPeerFile(etc, peer.String(), LinuxTrustMode, gid)
	return err
}

// SetPeerFile sets the egress self-check's tailnet peer in dir/trust.json,
// keeping the rest, writes it with mode and group gid, and returns its path.
func SetPeerFile(dir, peer string, mode os.FileMode, gid int) (string, error) {
	path := filepath.Join(dir, TrustFileName)
	b, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("%w (join first: install.sh --join, or allmyram install --join on a Mac)", err)
	}
	var tf runner.TrustFile
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&tf); err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	tf.EgressCheckTailnetPeer = peer
	return WriteTrustFile(dir, tf, mode, gid)
}

// SinkOwnerKey verifies a sink's trust bundle against the invite and the
// sink's name and host key, and returns the owner key it names.
func SinkOwnerKey(inv join.Invite, bundle []byte, name string, hostKey ssh.PublicKey) (ssh.PublicKey, error) {
	tf, err := join.VerifyBundle(inv, bundle, name, hostKey, trust.RoleSink)
	if err != nil {
		return nil, err
	}
	owner, _, _, _, err := ssh.ParseAuthorizedKey([]byte(tf.OwnerPublicKey))
	return owner, err
}

// ParseMemberTrust decodes a member's trust.json, refusing unknown fields,
// checks it as role's (a sink's has no egress-check peer), and returns it
// with its owner key.
func ParseMemberTrust(b []byte, role trust.Role) (runner.TrustFile, ssh.PublicKey, error) {
	var tf runner.TrustFile
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&tf); err != nil {
		return runner.TrustFile{}, nil, err
	}
	validate := tf.Validate
	if role == trust.RoleSink {
		validate = tf.ValidateSink
	}
	if err := validate(); err != nil {
		return runner.TrustFile{}, nil, err
	}
	owner, _, _, _, err := ssh.ParseAuthorizedKey([]byte(tf.OwnerPublicKey))
	if err != nil {
		return runner.TrustFile{}, nil, err
	}
	return tf, owner, nil
}

// WriteTrustFile validates tf and writes it to dir/trust.json with mode and,
// unless gid is -1, group gid, and returns the file's path.
func WriteTrustFile(dir string, tf runner.TrustFile, mode os.FileMode, gid int) (string, error) {
	if err := tf.Validate(); err != nil {
		return "", err
	}
	b, err := json.Marshal(tf)
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, TrustFileName)
	return path, writeFileAtomic(path, append(b, '\n'), mode, gid)
}

// CreatePair writes a public file (pubMode) and then a private file (0600),
// each to a new path. If either write fails, nothing this call created
// remains, so the command can be rerun. The private file goes last so a
// secret never exists without its public half.
func CreatePair(pubPath string, pub []byte, pubMode os.FileMode, privPath string, priv []byte) error {
	if err := createExclusive(pubPath, pub, pubMode); err != nil {
		return err
	}
	if err := createExclusive(privPath, priv, 0o600); err != nil {
		os.Remove(pubPath) // we created it: O_EXCL
		return err
	}
	return nil
}

// createExclusive writes data to a new file at path, failing if it exists.
func createExclusive(path string, data []byte, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%s already exists; refusing to overwrite it", path)
		}
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(path)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(path)
		return err
	}
	return nil
}

// WriteFileAtomic writes data to path through a temp file and rename, so a
// reader never sees a partial file. It replaces an existing file.
func WriteFileAtomic(path string, data []byte, mode os.FileMode) error {
	return writeFileAtomic(path, data, mode, -1)
}

// writeFileAtomic is WriteFileAtomic that also gives the file group gid
// (unless -1) before it replaces path, so the file is never visible with the
// wrong group.
func writeFileAtomic(path string, data []byte, mode os.FileMode, gid int) error {
	// Not renameio.WriteFile: it keeps an existing file's mode instead of mode.
	f, err := renameio.NewPendingFile(path, renameio.WithTempDir(filepath.Dir(path)), renameio.WithStaticPermissions(mode))
	if err != nil {
		return err
	}
	defer f.Cleanup()
	if gid != -1 {
		if err := f.Chown(-1, gid); err != nil {
			return err
		}
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	return f.CloseAtomicallyReplace()
}
