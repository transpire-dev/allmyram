// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package trust_test

import (
	"bytes"
	"crypto/sha512"
	"encoding/pem"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"golang.org/x/crypto/ssh"

	"allmyram.org/internal/trust"
	"allmyram.org/internal/trust/trusttest"
)

const interopNamespace = "allmyram-interop-test"

// To check a hardware signature, set ALLMYRAM_TEST_SSHSIG_DIR to a directory
// containing phone.pub, challenge and challenge.sig. Sign challenge with
// ssh-keygen -Y sign -f phone.pub -n allmyram-interop-test challenge.
// This test never contacts a live agent or requests biometric approval.
func TestHybridSSHSignature(t *testing.T) {
	dir := os.Getenv("ALLMYRAM_TEST_SSHSIG_DIR")
	if dir == "" {
		dir = t.TempDir()
		priv := filepath.Join(dir, "phone")
		trusttest.GenerateHybridOwner(t, priv)
		msg := filepath.Join(dir, "challenge")
		must(t, os.WriteFile(msg, []byte("allmyram hybrid interoperability test only\n"), 0600))
		cmd := exec.CommandContext(t.Context(), "ssh-keygen", "-Y", "sign", "-f", priv, "-n", interopNamespace, msg)
		cmd.Env = append(os.Environ(), "SSH_AUTH_SOCK=")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("sign: %v: %s", err, out)
		}
	}
	read := func(name string) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, name))
		must(t, err)
		return b
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey(read("phone.pub"))
	must(t, err)
	must(t, trust.CheckOwnerKeyType(pub))
	block, rest := pem.Decode(read("challenge.sig"))
	if block == nil || block.Type != "SSH SIGNATURE" || len(rest) != 0 || !bytes.HasPrefix(block.Bytes, []byte("SSHSIG")) {
		t.Fatal("invalid SSHSIG envelope")
	}
	var envelope struct {
		Version                   uint32
		Public                    []byte
		Namespace, Reserved, Hash string
		Signature                 []byte
	}
	must(t, ssh.Unmarshal(block.Bytes[6:], &envelope))
	if envelope.Version != 1 || envelope.Namespace != interopNamespace || envelope.Reserved != "" ||
		envelope.Hash != "sha512" || pub.Type() != "ssh-mldsa87-p384" || !bytes.Equal(envelope.Public, pub.Marshal()) {
		t.Fatal("unexpected signer or SSHSIG parameters")
	}
	var sig ssh.Signature
	must(t, ssh.Unmarshal(envelope.Signature, &sig))
	digest := sha512.Sum512(read("challenge"))
	body := ssh.Marshal(struct {
		Namespace, Reserved, Hash string
		Digest                    []byte
	}{interopNamespace, "", "sha512", digest[:]})
	message := append([]byte("SSHSIG"), body...)
	must(t, pub.Verify(message, &sig))
	t.Logf("verified %s %s", pub.Type(), ssh.FingerprintSHA256(pub))
	message[len(message)-1] ^= 1
	if pub.Verify(message, &sig) == nil {
		t.Fatal("accepted a changed challenge")
	}
}
