// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package laptopdir

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"tailscale.com/types/key"

	"allmyram.org/internal/filelock"
	"allmyram.org/internal/trust"
	"allmyram.org/internal/trust/trusttest"
)

// newDir makes a 0700 laptop directory with a config and an owner.pub for a
// fresh owner key, returning the owner's signer.
func newDir(t *testing.T) (Dir, ssh.Signer) {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "allmyram")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := ssh.NewSignerFromKey(k)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, OwnerPubFile), ssh.MarshalAuthorizedKey(owner.PublicKey()), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(dir, "client.json")
	if err := os.WriteFile(cfg, []byte(`{"runners":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return d, owner
}

func TestOpenRefusesLooseDirectory(t *testing.T) {
	d, _ := newDir(t)
	if err := os.Chmod(d.Path, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(d.ConfigPath); err == nil {
		t.Fatal("Open accepted a 0755 directory")
	}
}

func TestUpdateConfigSerialized(t *testing.T) {
	d, _ := newDir(t)
	var wg sync.WaitGroup
	const n = 8
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := d.UpdateConfig(func(c *Config) error {
				if c.Runners == nil {
					c.Runners = map[string]RunnerEntry{}
				}
				c.Runners[fmt.Sprintf("r%d", i)] = RunnerEntry{Address: "a"}
				return nil
			})
			if err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	cfg, err := d.ReadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Runners) != n {
		t.Fatalf("%d runners saved, want %d", len(cfg.Runners), n)
	}
	info, err := os.Stat(d.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("client.json mode %v, want 0600", info.Mode().Perm())
	}
}

// A name is a runner's or a sink's, never both: adding one under the other
// kind's name is refused and changes nothing, and a member of the same kind
// is replaced.
func TestNameIsRunnerOrSink(t *testing.T) {
	d, _ := newDir(t)
	sinkKey := key.NewNode().Public().String()
	err := d.UpdateConfig(func(c *Config) error {
		if err := c.AddRunner("smaug", RunnerEntry{Address: "a1", HostKey: "h1"}); err != nil {
			return err
		}
		return c.AddSink("collector", SinkEntry{Address: "a2", HostKey: "h2", ClientNodeKey: sinkKey})
	})
	if err != nil {
		t.Fatal(err)
	}
	err = d.UpdateConfig(func(c *Config) error {
		return c.AddSink("smaug", SinkEntry{Address: "a3", HostKey: "h3", ClientNodeKey: sinkKey})
	})
	if err == nil || !strings.Contains(err.Error(), `"smaug" is a runner`) {
		t.Fatalf("a sink named like a runner: %v, want a refusal", err)
	}
	err = d.UpdateConfig(func(c *Config) error {
		return c.AddRunner("collector", RunnerEntry{Address: "a4", HostKey: "h4"})
	})
	if err == nil || !strings.Contains(err.Error(), `"collector" is a sink`) {
		t.Fatalf("a runner named like a sink: %v, want a refusal", err)
	}
	if err := d.UpdateConfig(func(c *Config) error {
		return c.AddSink("collector", SinkEntry{Address: "a5", HostKey: "h5", ClientNodeKey: sinkKey})
	}); err != nil {
		t.Fatalf("replacing a sink: %v", err)
	}

	cfg, err := d.ReadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Runners) != 1 || cfg.Runners["smaug"] != (RunnerEntry{Address: "a1", HostKey: "h1"}) {
		t.Errorf("runners %+v", cfg.Runners)
	}
	if len(cfg.Sinks) != 1 || cfg.Sinks["collector"] != (SinkEntry{Address: "a5", HostKey: "h5", ClientNodeKey: sinkKey}) {
		t.Errorf("sinks %+v", cfg.Sinks)
	}
	b, err := os.ReadFile(d.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"sinks"`, `"client_node_key"`} {
		if !strings.Contains(string(b), field) {
			t.Errorf("client.json lacks %s:\n%s", field, b)
		}
	}
}

func TestUpdateConfigCreatesMissingFile(t *testing.T) {
	d, _ := newDir(t)
	os.Remove(d.ConfigPath)
	err := d.UpdateConfig(func(c *Config) error { c.OwnerAgentSocket = "/s"; return nil })
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := d.ReadConfig()
	if err != nil || cfg.OwnerAgentSocket != "/s" {
		t.Fatalf("got %+v, %v", cfg, err)
	}
}

func TestUpdateRevocationsSerialized(t *testing.T) {
	d, owner := newDir(t)
	revs := make([]trust.Revocation, 2)
	for i := range revs {
		r, err := trust.SignRevocation(owner, trusttest.Ed25519Signer(t).PublicKey())
		if err != nil {
			t.Fatal(err)
		}
		revs[i] = r
	}
	var wg sync.WaitGroup
	for _, r := range revs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := d.UpdateRevocations(func(s *trust.Revocations) error {
				_, err := s.Merge([]trust.Revocation{r})
				return err
			})
			if err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	got, err := d.Revocations()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range revs {
		if !got.Has(r.Key) {
			t.Errorf("revocation of %s missing", ssh.FingerprintSHA256(r.Key))
		}
	}
	info, err := os.Stat(d.File(RevocationsFile))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("revocations mode %v, want 0600", info.Mode().Perm())
	}
}

func TestRevocationsMissingFileIsEmpty(t *testing.T) {
	d, _ := newDir(t)
	got, err := d.Revocations()
	if err != nil || got.Len() != 0 {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestOwnerPubAcceptsEd25519AndRefusesGarbage(t *testing.T) {
	d, _ := newDir(t)
	ed := trusttest.Ed25519Signer(t)
	if err := os.WriteFile(d.File(OwnerPubFile), ssh.MarshalAuthorizedKey(ed.PublicKey()), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := d.OwnerPub(); err != nil {
		t.Fatalf("ed25519 owner key refused: %v", err)
	}
	if err := os.WriteFile(d.File(OwnerPubFile), []byte("not a key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := d.OwnerPub(); err == nil {
		t.Fatal("garbage owner.pub accepted")
	}
}

// Exercise an independent implementation when the installed OpenSSH supports
// composite keys. Keep even the disposable CA private key inside t.TempDir.
func TestOpenSSHHybridDayCertificate(t *testing.T) {
	for _, algo := range []string{"ed25519", "mldsa87-p384"} {
		t.Run(algo, func(t *testing.T) {
			checkOpenSSHDayCertificate(t, algo)
		})
	}
}

func checkOpenSSHDayCertificate(t *testing.T, algo string) {
	t.Helper()
	d, _ := newDir(t)
	keygen := func(args ...string) {
		t.Helper()
		if out, err := exec.CommandContext(t.Context(), "ssh-keygen", args...).CombinedOutput(); err != nil {
			t.Fatalf("ssh-keygen: %v: %s", err, out)
		}
	}
	trusttest.GenerateHybridOwner(t, d.File("owner"))
	keygen("-q", "-t", algo, "-N", "", "-f", d.File(DayKeyFile))
	keygen("-q", "-s", d.File("owner"), "-I", "allmyram day key", "-n", "allmyram-day-key",
		"-V", "-5m:+24h", "-O", "clear", d.File(DayKeyFile+".pub"))
	owner, err := d.OwnerPub()
	if err != nil {
		t.Fatal(err)
	}
	read := func(name string) []byte {
		t.Helper()
		b, err := os.ReadFile(d.File(name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	day, err := trust.LoadDayKey(read(DayKeyFile), read(DayCertFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := trust.CheckDayCert(owner, day.Cert, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, i := range []int{0, len(day.Cert.Signature.Blob) - 1} {
		day.Cert.Signature.Blob[i] ^= 1
		if trust.CheckDayCert(owner, day.Cert, time.Now()) == nil {
			t.Fatalf("accepted modified signature byte %d", i)
		}
		day.Cert.Signature.Blob[i] ^= 1
	}
}

// TestOwnerPubRefusesUnsupportedKeyTypes writes well-formed owner keys of types
// the trust package does not allow, so only the type check can refuse them.
func TestOwnerPubRefusesUnsupportedKeyTypes(t *testing.T) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p521, err := ecdsa.GenerateKey(elliptic.P521(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	for name, priv := range map[string]any{"rsa": rsaKey.Public(), "ecdsa-p521": p521.Public()} {
		t.Run(name, func(t *testing.T) {
			d, _ := newDir(t)
			pub, err := ssh.NewPublicKey(priv)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(d.File(OwnerPubFile), ssh.MarshalAuthorizedKey(pub), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err = d.OwnerPub()
			if err == nil || !strings.Contains(err.Error(), "is not supported") {
				t.Fatalf("OwnerPub = %v, want an unsupported key type error", err)
			}
		})
	}
}

// client.json is there, so the laptop has an owner and plain init would
// refuse: the way out is the file back, or --new-owner, which works for a key
// in Hoard and, named, for one in another agent.
func TestOwnerPubMissingSaysToInit(t *testing.T) {
	d, _ := newDir(t)
	if err := os.Remove(d.File(OwnerPubFile)); err != nil {
		t.Fatal(err)
	}
	_, err := d.OwnerPub()
	want := "this laptop's owner key file " + d.File(OwnerPubFile) + " is missing (" + err.(interface{ Unwrap() error }).Unwrap().Error() + "); put it back, or replace the owner key with `allmyram init --config " + ShellWord(d.ConfigPath) + " --new-owner` (adding --owner-key SHA256:... and --agent-socket SOCKET for a key in another ssh-agent), which drops every runner and sink"
	if !errors.Is(err, fs.ErrNotExist) || err.Error() != want {
		t.Errorf("OwnerPub with no owner.pub = %v, want a not-exist error saying %q", err, want)
	}
}

func TestAgentSocket(t *testing.T) {
	d, _ := newDir(t)
	t.Setenv("SSH_AUTH_SOCK", "")
	if _, err := d.AgentSocket(); err == nil {
		t.Fatal("no socket anywhere should be an error")
	}
	t.Setenv("SSH_AUTH_SOCK", "/env")
	if got, err := d.AgentSocket(); err != nil || got != "/env" {
		t.Fatalf("got %q, %v", got, err)
	}
	if err := d.UpdateConfig(func(c *Config) error { c.OwnerAgentSocket = "/cfg"; return nil }); err != nil {
		t.Fatal(err)
	}
	if got, err := d.AgentSocket(); err != nil || got != "/cfg" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestRecordHostExpiry(t *testing.T) {
	d, _ := newDir(t)
	read := func() map[string]int64 {
		t.Helper()
		b, err := os.ReadFile(d.File(HostExpiryFile))
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]int64
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	a, b := time.Unix(1000, 0), time.Unix(2000, 0)
	if err := d.RecordHostExpiry("a", a); err != nil {
		t.Fatal(err)
	}
	if err := d.RecordHostExpiry("b", b); err != nil {
		t.Fatal(err)
	}
	if m := read(); len(m) != 2 || m["a"] != 1000 || m["b"] != 2000 {
		t.Errorf("cache = %v, want both runners", m)
	}
	if info, err := os.Stat(d.File(HostExpiryFile)); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("cache file: %v %v, want mode 0600", info, err)
	}
	// A cache that cannot be read is started afresh.
	if err := os.WriteFile(d.File(HostExpiryFile), []byte("{nope"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := d.RecordHostExpiry("a", b); err != nil {
		t.Fatal(err)
	}
	if m := read(); len(m) != 1 || m["a"] != 2000 {
		t.Errorf("cache after a corrupt one = %v", m)
	}
}

func TestLockRevocationsHoldsTheLock(t *testing.T) {
	d, owner := newDir(t)
	r, err := trust.SignRevocation(owner, trusttest.Ed25519Signer(t).PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	h, err := d.LockRevocations()
	if err != nil {
		t.Fatal(err)
	}
	updated := make(chan error, 1)
	go func() {
		updated <- d.UpdateRevocations(func(*trust.Revocations) error { return nil })
	}()
	revs, err := h.Read()
	if err != nil || revs.Len() != 0 {
		t.Fatalf("Read = %v, %v; want an empty set", revs, err)
	}
	if _, err := revs.Merge([]trust.Revocation{r}); err != nil {
		t.Fatal(err)
	}
	if err := h.Write(revs); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-updated:
		t.Fatalf("UpdateRevocations finished (%v) while the handle held the lock", err)
	case <-time.After(100 * time.Millisecond):
	}
	h.Unlock()
	if err := <-updated; err != nil {
		t.Fatal(err)
	}
	got, err := d.Revocations()
	if err != nil || !got.Has(r.Key) {
		t.Fatalf("saved set %v, %v; want the written revocation", got, err)
	}
	if info, err := os.Stat(d.File(RevocationsFile)); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("revocations file: %v %v, want mode 0600", info, err)
	}
}

func TestLockRevocationsRefusesAnotherOwnersSet(t *testing.T) {
	d, _ := newDir(t)
	h, err := d.LockRevocations()
	if err != nil {
		t.Fatal(err)
	}
	defer h.Unlock()
	other := trust.NewRevocations(trusttest.Ed25519Signer(t).PublicKey())
	if err := h.Write(other); err == nil {
		t.Fatal("Write saved a set under another owner, which owner.pub cannot verify")
	}
	if _, err := os.Stat(d.File(RevocationsFile)); !os.IsNotExist(err) {
		t.Errorf("revocations file: %v; want none written", err)
	}
}

func TestHostExpiries(t *testing.T) {
	d, _ := newDir(t)
	got, err := d.HostExpiries()
	if err != nil || len(got) != 0 {
		t.Fatalf("no cache: HostExpiries = %v, %v; want an empty map", got, err)
	}
	if err := d.RecordHostExpiry("a", time.Unix(1000, 0)); err != nil {
		t.Fatal(err)
	}
	got, err = d.HostExpiries()
	if err != nil || len(got) != 1 || !got["a"].Equal(time.Unix(1000, 0)) {
		t.Fatalf("HostExpiries = %v, %v; want a at 1000", got, err)
	}
	// The cache is started afresh when unreadable, so reading one is no error.
	if err := os.WriteFile(d.File(HostExpiryFile), []byte("{nope"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = d.HostExpiries()
	if err != nil || len(got) != 0 {
		t.Fatalf("corrupt cache: HostExpiries = %v, %v; want an empty map", got, err)
	}
}

func TestResetRevocations(t *testing.T) {
	d, owner := newDir(t)
	reset, err := d.LockRevocationsForReset()
	if err != nil {
		t.Fatal(err)
	}
	if err := reset.Remove(); err != nil {
		t.Fatalf("with no file: %v", err)
	}
	reset.Unlock()
	r, err := trust.SignRevocation(owner, trusttest.Ed25519Signer(t).PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	if err := d.UpdateRevocations(func(s *trust.Revocations) error {
		_, err := s.Merge([]trust.Revocation{r})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	h, err := d.LockRevocations()
	if err != nil {
		t.Fatal(err)
	}
	locked := make(chan *RevocationsReset, 1)
	go func() {
		reset, err := d.LockRevocationsForReset()
		if err != nil {
			t.Error(err)
		}
		locked <- reset
	}()
	select {
	case <-locked:
		t.Fatal("LockRevocationsForReset returned while the lock was held")
	case <-time.After(100 * time.Millisecond):
	}
	h.Unlock()
	reset = <-locked
	if err := reset.Remove(); err != nil {
		t.Fatal(err)
	}
	reset.Unlock()
	if _, err := os.Stat(d.File(RevocationsFile)); !os.IsNotExist(err) {
		t.Errorf("revocations file: %v; want it gone", err)
	}
}

// Init takes the reset lock before owner.pub exists.
func TestResetRevocationsWithoutOwner(t *testing.T) {
	d, _ := newDir(t)
	if err := os.Remove(d.File(OwnerPubFile)); err != nil {
		t.Fatal(err)
	}
	reset, err := d.LockRevocationsForReset()
	if err != nil {
		t.Fatal(err)
	}
	defer reset.Unlock()
	if err := reset.Remove(); err != nil {
		t.Fatal(err)
	}
}

func TestWriteSecretTightensMode(t *testing.T) {
	d, _ := newDir(t)
	path := d.File("secret")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteSecret(path, []byte("new")); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode %04o, want 0600", info.Mode().Perm())
	}
	if got, _ := os.ReadFile(path); string(got) != "new" {
		t.Errorf("content %q, want %q", got, "new")
	}
}

// client.json, revocations and host expiry are written 0600, the last two
// even over a looser file.
func TestRevocationsAndHostExpiryWritesArePrivate(t *testing.T) {
	d, owner := newDir(t)
	revoke := func() {
		r, err := trust.SignRevocation(owner, trusttest.Ed25519Signer(t).PublicKey())
		if err != nil {
			t.Fatal(err)
		}
		if err := d.UpdateRevocations(func(s *trust.Revocations) error {
			_, err := s.Merge([]trust.Revocation{r})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	revoke()
	if err := d.RecordHostExpiry("smaug", time.Now()); err != nil {
		t.Fatal(err)
	}
	// client.json is never loose here: reading it refuses that.
	for _, name := range []string{RevocationsFile, HostExpiryFile} {
		if err := os.Chmod(d.File(name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.UpdateConfig(func(*Config) error { return nil }); err != nil {
		t.Fatal(err)
	}
	revoke()
	if err := d.RecordHostExpiry("smaug", time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"client.json", RevocationsFile, HostExpiryFile} {
		info, err := os.Stat(d.File(name))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("%s mode %04o, want 0600", name, info.Mode().Perm())
		}
	}
}

func TestSinkRecord(t *testing.T) {
	d, owner := newDir(t)
	if rec, err := d.ReadSinkRecord(owner.PublicKey()); rec != nil || err != nil {
		t.Fatalf("with no file: %v, %v; want nil, nil", rec, err)
	}
	rec, err := trust.SignSinkRecord(owner, time.Now(), key.NewNode().Public())
	if err != nil {
		t.Fatal(err)
	}
	if err := d.UpdateSinkRecord(owner.PublicKey(), func(*trust.SinkRecord) (*trust.SinkRecord, error) { return &rec, nil }); err != nil {
		t.Fatal(err)
	}
	got, err := d.ReadSinkRecord(owner.PublicKey())
	if err != nil || got == nil || string(got.Marshal()) != string(rec.Marshal()) {
		t.Errorf("read back %v, %v; want the record written", got, err)
	}
	info, err := os.Stat(d.File(SinkRecordFile))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode %04o, want 0600", info.Mode().Perm())
	}
	other := trusttest.Ed25519Signer(t)
	if _, err := d.ReadSinkRecord(other.PublicKey()); err == nil || !strings.Contains(err.Error(), SinkRecordFile) {
		t.Errorf("read under another owner: %v, want an error naming the file", err)
	}
}

func TestUpdateSinkRecord(t *testing.T) {
	d, owner := newDir(t)
	sign := func(at time.Time) trust.SinkRecord {
		rec, err := trust.SignSinkRecord(owner, at, key.NewNode().Public())
		if err != nil {
			t.Fatal(err)
		}
		return rec
	}
	held := func() *trust.SinkRecord {
		rec, err := d.ReadSinkRecord(owner.PublicKey())
		if err != nil {
			t.Fatal(err)
		}
		return rec
	}
	first := sign(time.Now())

	// A damaged file reads as none, so the update replaces it.
	if err := os.WriteFile(d.File(SinkRecordFile), []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := d.UpdateSinkRecord(owner.PublicKey(), func(h *trust.SinkRecord) (*trust.SinkRecord, error) {
		if h != nil {
			t.Errorf("a damaged file read as %v", h)
		}
		return &first, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := held(); got == nil || string(got.Marshal()) != string(first.Marshal()) {
		t.Error("the damaged file was not replaced")
	}

	// f sees the held record; returning nil keeps it.
	err = d.UpdateSinkRecord(owner.PublicKey(), func(h *trust.SinkRecord) (*trust.SinkRecord, error) {
		if h == nil || string(h.Marshal()) != string(first.Marshal()) {
			t.Error("f did not see the held record")
		}
		return nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := held(); got == nil || string(got.Marshal()) != string(first.Marshal()) {
		t.Error("returning nil changed the record")
	}

	// An error from f is returned and changes nothing.
	boom := errors.New("boom")
	later := sign(time.Now().Add(time.Hour))
	if err := d.UpdateSinkRecord(owner.PublicKey(), func(*trust.SinkRecord) (*trust.SinkRecord, error) { return &later, boom }); !errors.Is(err, boom) {
		t.Errorf("UpdateSinkRecord = %v, want f's error", err)
	}
	if got := held(); got == nil || string(got.Marshal()) != string(first.Marshal()) {
		t.Error("a failed update changed the record")
	}
}

func TestUpdateSinkRecordHoldsTheLock(t *testing.T) {
	d, owner := newDir(t)
	entered, release := make(chan struct{}), make(chan struct{})
	first := make(chan error, 1)
	go func() {
		first <- d.UpdateSinkRecord(owner.PublicKey(), func(*trust.SinkRecord) (*trust.SinkRecord, error) {
			close(entered)
			<-release
			return nil, nil
		})
	}()
	<-entered
	second := make(chan error, 1)
	go func() {
		second <- d.UpdateSinkRecord(owner.PublicKey(), func(*trust.SinkRecord) (*trust.SinkRecord, error) { return nil, nil })
	}()
	select {
	case err := <-second:
		t.Fatalf("a second update finished (%v) while the first held the lock", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if err := <-second; err != nil {
		t.Fatal(err)
	}
}

// RemoveSinkRecord deletes the record under its lock; with none, it is no
// error.
func TestRemoveSinkRecord(t *testing.T) {
	d, owner := newDir(t)
	if err := d.RemoveSinkRecord(); err != nil {
		t.Fatalf("with no file: %v", err)
	}
	rec, err := trust.SignSinkRecord(owner, time.Now(), key.NewNode().Public())
	if err != nil {
		t.Fatal(err)
	}
	if err := d.UpdateSinkRecord(owner.PublicKey(), func(*trust.SinkRecord) (*trust.SinkRecord, error) { return &rec, nil }); err != nil {
		t.Fatal(err)
	}
	unlock, err := filelock.Lock(d.File(SinkRecordLock))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- d.RemoveSinkRecord() }()
	select {
	case err := <-done:
		t.Fatalf("RemoveSinkRecord finished (%v) while another held the lock", err)
	case <-time.After(100 * time.Millisecond):
	}
	unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(d.File(SinkRecordFile)); !os.IsNotExist(err) {
		t.Errorf("the record remains: %v", err)
	}
}

func TestCommand(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	def := filepath.Join(home, ".config", "allmyram", "client.json")
	other := filepath.Join(t.TempDir(), "my config", "client.json")
	withDotDot := home + "/.config/allmyram/../allmyram/client.json" // Join would clean it
	t.Chdir(filepath.Dir(home))
	rel, err := filepath.Rel(filepath.Dir(home), def)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name       string
		configPath string
		sub        string
		args       []string
		want       string
	}{
		{"no config named", "", "renew", []string{"smaug"}, "allmyram renew smaug"},
		{"the default config", def, "renew", []string{"smaug"}, "allmyram renew smaug"},
		{"the default config, with a . element", filepath.Join(home, ".config", "allmyram", ".", "client.json"), "invite", nil, "allmyram invite"},
		// A .. after a symlink leaves the directory the cleaned path names,
		// so such a path is never taken for the default config.
		{"a .. element is kept", withDotDot, "invite", nil, "allmyram invite --config " + withDotDot},
		{"the default config, relative", rel, "info", nil, "allmyram info"},
		{"another config goes before the operands", other, "renew", []string{"smaug"}, "allmyram renew --config '" + other + "' smaug"},
		{"another config, no operands", "/etc/x/client.json", "renew-day-key", nil, "allmyram renew-day-key --config /etc/x/client.json"},
		{"flags after the config", "/etc/x/client.json", "invite", []string{"--sink"}, "allmyram invite --config /etc/x/client.json --sink"},
		{"operands are quoted", "", "revoke", []string{"ssh-ed25519 AAAA it's"}, `allmyram revoke 'ssh-ed25519 AAAA it'\''s'`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Command(tc.configPath, tc.sub, tc.args...); got != tc.want {
				t.Errorf("Command(%q, %q, %q) = %s, want %s", tc.configPath, tc.sub, tc.args, got, tc.want)
			}
		})
	}
	// A relative config is named absolutely: the hint may be pasted elsewhere.
	if got, want := Command("rel/../rel/client.json", "info"), "allmyram info --config "+filepath.Dir(home)+"/rel/../rel/client.json"; got != want {
		t.Errorf("Command(relative) = %s, want %s", got, want)
	}
}

func TestShellWord(t *testing.T) {
	for in, want := range map[string]string{
		"/home/g/.config/allmyram/client.json": "/home/g/.config/allmyram/client.json",
		"a=b":                                  "a=b",
		// zsh expands a leading = to a command's path.
		"=ls":        "'=ls'",
		"with space": "'with space'",
		"it's":       `'it'\''s'`,
		"":           "''",
	} {
		if got := ShellWord(in); got != want {
			t.Errorf("ShellWord(%q) = %s, want %s", in, got, want)
		}
	}
}

// While another process holds the day key lock, LockDayKey waits only until
// ctx ends, and says why; once the lock is free it takes it.
func TestLockDayKeyGivesUpAtTheDeadline(t *testing.T) {
	d, _ := newDir(t)
	held, err := filelock.Lock(d.File(DayKeyLock))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = d.LockDayKey(ctx)
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("LockDayKey took %v", elapsed)
	}
	if err == nil || !errors.Is(err, ErrDayKeyBusy) || !errors.Is(err, context.DeadlineExceeded) || err.Error() != ErrDayKeyBusy.Error() {
		t.Fatalf("LockDayKey = %v, want ErrDayKeyBusy in its own words, wrapping context.DeadlineExceeded", err)
	}

	held()
	ctx2, cancel2 := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel2()
	unlock, err := d.LockDayKey(ctx2)
	if err != nil {
		t.Fatalf("LockDayKey after release = %v", err)
	}
	// It excludes the blocking lock the other paths take.
	got := make(chan struct{})
	go func() {
		u, err := filelock.Lock(d.File(DayKeyLock))
		if err == nil {
			u()
		}
		close(got)
	}()
	select {
	case <-got:
		t.Fatal("filelock.Lock returned while LockDayKey held the lock")
	case <-time.After(100 * time.Millisecond):
	}
	unlock()
	select {
	case <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("filelock.Lock did not return after unlock")
	}
}

// A LockDayKey already waiting takes the lock when it is released before ctx
// ends.
func TestLockDayKeyTakesTheLockWhenReleased(t *testing.T) {
	d, _ := newDir(t)
	held, err := filelock.Lock(d.File(DayKeyLock))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		unlock, err := d.LockDayKey(ctx)
		if err == nil {
			unlock()
		}
		result <- err
	}()
	select {
	case err := <-result:
		t.Fatalf("LockDayKey = %v while the lock was held", err)
	case <-time.After(200 * time.Millisecond):
	}
	held()
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("LockDayKey after release = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("LockDayKey did not take the lock within 2s of its release")
	}
}

// Hoard's OwnerKeyHost.directory(home:) puts the socket at the same path;
// app/macos's SetupCommandTests checks the two agree through the real CLI.
func TestHoardAgentSocket(t *testing.T) {
	for _, home := range []string{"/Users/gavin", "/Users/gavin/", "/Users//gavin"} {
		if got, want := HoardAgentSocket(home), "/Users/gavin/Library/Application Support/Hoard/agent.sock"; got != want {
			t.Errorf("HoardAgentSocket(%q) = %q, want %q", home, got, want)
		}
	}
}

// A day key's error says its own words, for a terminal, and names its
// problem, so serve can say so without reading them.
func TestDayKeyErrorKeepsItsWords(t *testing.T) {
	for _, problem := range []DayKeyProblem{DayKeyEnded, NoDayKey, DayKeyBroken} {
		err := DayKeyError(problem, "the day key has expired; renew it")
		if err.Error() != "the day key has expired; renew it" {
			t.Errorf("Error() = %q, want the words given", err.Error())
		}
		if got := DayKeyProblemOf(fmt.Errorf("%w (or run that)", err)); got != problem {
			t.Errorf("DayKeyProblemOf(wrapped %s) = %q", problem, got)
		}
	}
	if got := DayKeyProblemOf(errors.New("the day key has expired; renew it")); got != "" {
		t.Errorf("an error with the same words but not made by DayKeyError has problem %q", got)
	}
	if got := DayKeyProblemOf(nil); got != "" {
		t.Errorf("DayKeyProblemOf(nil) = %q", got)
	}
}
