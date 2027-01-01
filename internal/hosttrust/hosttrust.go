// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package hosttrust holds the root-side steps of joining a host: checking the
// invite, making the SSH host key, and verifying and writing trust.json. Both
// the Go installer uses it.
package hosttrust

import (
	"bufio"
	"bytes"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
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
	const maxInvite = 64 << 10
	line, err := bufio.NewReader(io.LimitReader(r, maxInvite)).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return join.Invite{}, fmt.Errorf("read the invite: %w", err)
	}
	if strings.TrimSpace(line) == "" {
		return join.Invite{}, errors.New("no invite on stdin")
	}
	return join.ParseInvite(line)
}

// GenerateHostKey writes a new hybrid SSH host key to out (0600) and its
// public key to out.pub (0644), refusing to overwrite either.
func GenerateHostKey(out string) error {
	pub, priv, err := NewHostKeyPair()
	if err != nil {
		return err
	}
	return CreatePair(out+".pub", pub, 0o644, out, priv)
}

// NewHostKeyPair makes a hybrid SSH host key, returning its public half as
// an authorized-key line and its private half in PEM.
func NewHostKeyPair() (pub, priv []byte, err error) {
	privKey, err := ssh.GenerateCompositeKey(ssh.KeyAlgoMLDSA87P384)
	if err != nil {
		return nil, nil, err
	}
	block, err := ssh.MarshalPrivateKey(privKey, "allmyram")
	if err != nil {
		return nil, nil, err
	}
	sshPub, err := ssh.NewPublicKey(privKey.Public())
	if err != nil {
		return nil, nil, err
	}
	return ssh.MarshalAuthorizedKey(sshPub), pem.EncodeToMemory(block), nil
}

// CheckStoredHostKey checks the pair an upgrade will reuse. On a fresh
// install the installer generates the pair after preflight.
func CheckStoredHostKey(path string) error {
	priv, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	pub, err := os.ReadFile(path + ".pub")
	if err == nil {
		_, err = CheckHostKeyPair(priv, pub)
	}
	if err != nil {
		return fmt.Errorf("stored host key %s: %w. Back up the existing identity for rollback, then install a new ssh-mldsa87-p384 key with --host-key FILE and --join using a fresh invite", path, err)
	}
	return nil
}

// CheckHostKeyPair verifies a host key and its .pub file.
func CheckHostKeyPair(priv, pub []byte) (ssh.PublicKey, error) {
	signer, err := ssh.ParsePrivateKey(priv)
	if err != nil {
		return nil, fmt.Errorf("not an unencrypted OpenSSH private key: %w", err)
	}
	if signer.PublicKey().Type() != ssh.KeyAlgoMLDSA87P384 {
		return nil, errors.New("expected an ssh-mldsa87-p384 host key")
	}
	want, _, _, _, err := ssh.ParseAuthorizedKey(pub)
	if err != nil {
		return nil, fmt.Errorf("its .pub file is not a public key: %w", err)
	}
	if !bytes.Equal(signer.PublicKey().Marshal(), want.Marshal()) {
		return nil, errors.New("the .pub file is not its public half (the certificate must be signed for the key the runner holds)")
	}
	return want, nil
}

// WriteTrust verifies bundle against the invite and this runner's name and
// host key, and writes etc/trust.json, 0640 with group gid (-1 leaves the
// group as the process's own).
func WriteTrust(etc, name string, hostKey ssh.PublicKey, inv join.Invite, bundle []byte, gid int) error {
	tf, err := join.VerifyBundle(inv, bundle, name, hostKey, trust.RoleRunner)
	if err != nil {
		return err
	}
	_, err = WriteTrustFile(etc, tf, LinuxTrustMode, gid)
	return err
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
// checks it, and returns it with its owner key.
func ParseMemberTrust(b []byte) (runner.TrustFile, ssh.PublicKey, error) {
	var tf runner.TrustFile
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&tf); err != nil {
		return runner.TrustFile{}, nil, err
	}
	if err := tf.Validate(); err != nil {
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
