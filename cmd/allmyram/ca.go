package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"allmyram/internal/ca"

	"golang.org/x/crypto/ssh"
)

// runnerNameRE is a DNS label, like service names.
var runnerNameRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

const (
	caKeyFile = "ca"
	caPubFile = "ca.pub"
)

const caUsage = `usage: allmyram ca <init|sign-client|sign-host> [flags]

  init          create the root CA key pair in a new directory
  sign-client   sign a client public key (24 hour certificate)
  sign-host     sign a runner's host public key (30 day certificate)

Run "allmyram ca <subcommand> -h" for details.
`

func runCA(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, caUsage)
		return 2
	}
	switch args[0] {
	case "init":
		return runCAInit(args[1:], stdout, stderr)
	case "sign-client":
		return runCASign(args[1:], stdout, stderr, false)
	case "sign-host":
		return runCASign(args[1:], stdout, stderr, true)
	default:
		fmt.Fprintf(stderr, "allmyram ca: unknown subcommand %q\n%s", args[0], caUsage)
		return 2
	}
}

func runCAInit(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("ca init", "once, on the owner's machine, to create the root CA. It refuses to overwrite an existing CA; keep the directory private and backed up.", stderr)
	dir := fs.String("dir", "", "directory to create the CA in (holds `ca` and `ca.pub`)")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if !requireFlags(fs, stderr, requiredFlag{"dir", *dir}) {
		return 2
	}

	keyPath, pubPath := filepath.Join(*dir, caKeyFile), filepath.Join(*dir, caPubFile)
	signer, keyPEM, err := ca.NewCA()
	if err != nil {
		fmt.Fprintf(stderr, "allmyram ca init: %v\n", err)
		return 1
	}
	if err := os.MkdirAll(*dir, 0o700); err != nil {
		fmt.Fprintf(stderr, "allmyram ca init: %v\n", err)
		return 1
	}
	if err := createPair(pubPath, ssh.MarshalAuthorizedKey(signer.PublicKey()), keyPath, keyPEM); err != nil {
		fmt.Fprintf(stderr, "allmyram ca init: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "wrote %s and %s\n", keyPath, pubPath)
	return 0
}

func runCASign(args []string, stdout, stderr io.Writer, host bool) int {
	name, when := "ca sign-client", "to certify a client's public key for 24 hours. Writes <key minus .pub>-cert.pub next to the key; rerun it to renew."
	if host {
		name, when = "ca sign-host", "to certify a runner's SSH host public key for 30 days. Writes <key minus .pub>-cert.pub next to the key; rerun it to renew."
	}
	fs := newFlagSet(name, when, stderr)
	caDir := fs.String("ca", "", "CA directory made by `allmyram ca init`")
	keyFile := fs.String("key", "", "public key file to sign (must end in .pub)")
	var subject *string
	if host {
		subject = fs.String("name", "", "runner name; becomes the certificate's principal")
	} else {
		subject = fs.String("id", "", "certificate identity, e.g. your name; logged by runners")
	}
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	subjectFlag := "id"
	if host {
		subjectFlag = "name"
	}
	if !requireFlags(fs, stderr, requiredFlag{"ca", *caDir}, requiredFlag{"key", *keyFile}, requiredFlag{subjectFlag, *subject}) {
		return 2
	}
	if host && !runnerNameRE.MatchString(*subject) {
		fmt.Fprintf(stderr, "allmyram %s: --name %q must be a DNS label: lowercase letters, digits and hyphens, 1-63 characters, starting and ending with a letter or digit\n", name, *subject)
		return 2
	}
	if !strings.HasSuffix(*keyFile, ".pub") {
		fmt.Fprintf(stderr, "allmyram %s: --key %s must end in .pub\n", name, *keyFile)
		return 2
	}

	fail := func(err error) int {
		fmt.Fprintf(stderr, "allmyram %s: %v\n", name, err)
		return 1
	}
	signer, err := loadCA(*caDir)
	if err != nil {
		return fail(err)
	}
	pubBytes, err := os.ReadFile(*keyFile)
	if err != nil {
		return fail(err)
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey(pubBytes)
	if err != nil {
		return fail(fmt.Errorf("%s: %w", *keyFile, err))
	}
	var cert *ssh.Certificate
	if host {
		cert, err = ca.SignHost(signer, pub, *subject, time.Now())
	} else {
		cert, err = ca.SignClient(signer, pub, *subject, time.Now())
	}
	if err != nil {
		return fail(err)
	}
	certPath := strings.TrimSuffix(*keyFile, ".pub") + "-cert.pub"
	if err := writeFileAtomic(certPath, ssh.MarshalAuthorizedKey(cert), 0o644); err != nil {
		return fail(err)
	}
	fmt.Fprintf(stdout, "wrote %s\n", certPath)
	return 0
}

// loadCA reads the CA private key from dir, refusing one readable by others.
func loadCA(dir string) (ssh.Signer, error) {
	path := filepath.Join(dir, caKeyFile)
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open CA key (run `allmyram ca init`?): %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s has mode %04o; it holds secrets, so it must be 0600 (chmod 600 it)", path, info.Mode().Perm())
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	signer, err := ssh.ParsePrivateKey(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return signer, nil
}

func runKeygen(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("keygen", "to make an ed25519 SSH key pair for a client or a runner host. Writes FILE (0600) and FILE.pub; refuses to overwrite either.", stderr)
	out := fs.String("out", "", "path for the private key; the public key goes to <out>.pub")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if !requireFlags(fs, stderr, requiredFlag{"out", *out}) {
		return 2
	}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "allmyram keygen: %v\n", err)
		return 1
	}
	pubKey, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return fail(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "allmyram")
	if err != nil {
		return fail(err)
	}
	pub, err := ssh.NewPublicKey(pubKey)
	if err != nil {
		return fail(err)
	}
	if err := createPair(*out+".pub", ssh.MarshalAuthorizedKey(pub), *out, pem.EncodeToMemory(block)); err != nil {
		return fail(err)
	}
	fmt.Fprintf(stdout, "wrote %s and %s.pub\n", *out, *out)
	return 0
}

// createPair writes a public file (0644) and then a private file (0600), each
// to a new path. If either write fails, nothing this call created remains, so
// the command can be rerun. The private file goes last so a secret never exists
// without its public half.
func createPair(pubPath string, pub []byte, privPath string, priv []byte) error {
	if err := createExclusive(pubPath, pub, 0o644); err != nil {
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
		if errors.Is(err, fs.ErrExist) {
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

// writeFileAtomic writes data to path through a temp file and rename, so a
// reader never sees a partial file. It replaces an existing file.
func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op after a successful rename
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
