// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package owner

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"tailscale.com/types/key"

	"allmyram.org/internal/filelock"
	"allmyram.org/internal/laptopdir"
	"allmyram.org/internal/trust"
	"allmyram.org/internal/trust/trusttest"
)

// initFixture is an agent holding a P-256 owner key and a config path in a
// fresh laptop directory.
func initFixture(t *testing.T) (opts InitOptions, agent *trusttest.Agent, ownerPub ssh.PublicKey) {
	t.Helper()
	agent = trusttest.StartAgent(t)
	ownerPub = agent.AddP256Owner(t)
	dir := filepath.Join(t.TempDir(), "allmyram")
	opts = InitOptions{
		ConfigPath:       filepath.Join(dir, "client.json"),
		AgentSocket:      agent.Socket,
		OwnerFingerprint: ssh.FingerprintSHA256(ownerPub),
	}
	return opts, agent, ownerPub
}

func mode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("missing %s: %v", path, err)
	}
	return info.Mode().Perm()
}

func TestInitFromAgent(t *testing.T) {
	opts, agent, ownerPub := initFixture(t)
	checkAgentInit(t, opts, agent, ownerPub)
}

func TestHybridOwnerFromAgent(t *testing.T) {
	line, err := os.ReadFile("testdata/hybrid-owner.pub")
	must(t, err)
	fields := strings.Fields(string(line))
	blob, err := base64.StdEncoding.DecodeString(fields[1])
	must(t, err)
	pub := &agent.Key{Format: fields[0], Blob: blob}
	must(t, trust.CheckOwnerKeyType(pub))
	pub.Blob = blob[:len(blob)-1]
	ag := trusttest.StartAgent(t, pub)
	dir := filepath.Join(t.TempDir(), "allmyram")
	_, err = Init(ctx, InitOptions{
		ConfigPath:       filepath.Join(dir, "client.json"),
		AgentSocket:      ag.Socket,
		OwnerFingerprint: ssh.FingerprintSHA256(pub),
	})
	if err == nil || !strings.Contains(err.Error(), "cannot read ssh-mldsa87-p384 owner key") {
		t.Fatalf("expected malformed hybrid key, got %v", err)
	}
	wantSigns(t, ag, 0)
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expected no configuration directory, stat returned %v", err)
	}
}

func TestInitSelectsHybridOwner(t *testing.T) {
	opts, agent, _ := initFixture(t)
	priv, err := ssh.GenerateCompositeKey(ssh.KeyAlgoMLDSA87P384)
	must(t, err)
	pub := agent.AddKey(t, priv)
	opts.OwnerFingerprint = ssh.FingerprintSHA256(pub)
	checkAgentInit(t, opts, agent, pub)
	l, err := Open(opts.ConfigPath)
	must(t, err)
	first, err := l.CurrentDayKey()
	must(t, err)
	must(t, l.RenewDayKey(ctx))
	wantSigns(t, agent, 3)
	day, err := l.CurrentDayKey()
	must(t, err)
	if ssh.FingerprintSHA256(first.Cert.Key) == ssh.FingerprintSHA256(day.Cert.Key) {
		t.Fatal("renewal reused the day key")
	}
	cc := clientCert(t, l)
	if day.Cert.Type() != ssh.CertAlgoMLDSA87P384 || cc.Signature.Format != ssh.KeyAlgoMLDSA87P384 ||
		ssh.FingerprintSHA256(cc.SignatureKey) != ssh.FingerprintSHA256(day.Cert.Key) {
		t.Fatal("client certificate did not follow the renewed hybrid day key")
	}
	_, err = trust.CheckClientCert(pub, cc, time.Now(), nil)
	must(t, err)
}

func TestInitSelectsP384Owner(t *testing.T) {
	opts, agent, _ := initFixture(t)
	priv, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	must(t, err)
	pub := agent.AddKey(t, priv)
	opts.OwnerFingerprint = ssh.FingerprintSHA256(pub)
	checkAgentInit(t, opts, agent, pub)
}

func checkAgentInit(t *testing.T, opts InitOptions, agent *trusttest.Agent, ownerPub ssh.PublicKey) {
	t.Helper()
	res, err := Init(ctx, opts)
	must(t, err)
	wantSigns(t, agent, 2)

	dir := filepath.Dir(opts.ConfigPath)
	if got := mode(t, dir); got != 0o700 {
		t.Errorf("directory mode %04o, want 0700", got)
	}
	for _, name := range []string{
		laptopdir.OwnerPubFile, laptopdir.ClientKeyFile, laptopdir.ClientCertFile, laptopdir.ApprovalFile,
		laptopdir.DayKeyFile, laptopdir.DayCertFile, laptopdir.TailcatKeyFile, "client.json",
	} {
		if got := mode(t, filepath.Join(dir, name)); got != 0o600 {
			t.Errorf("%s mode %04o, want 0600", name, got)
		}
	}
	if res.OwnerFingerprint != ssh.FingerprintSHA256(ownerPub) {
		t.Errorf("OwnerFingerprint = %q", res.OwnerFingerprint)
	}

	l, err := Open(opts.ConfigPath)
	must(t, err)
	cfg, err := l.Dir.ReadConfig()
	must(t, err)
	if cfg.Runners == nil || len(cfg.Runners) != 0 || cfg.OwnerAgentSocket != agent.Socket {
		t.Errorf("config = %+v", cfg)
	}
	got, err := l.Dir.OwnerPub()
	must(t, err)
	if string(got.Marshal()) != string(ownerPub.Marshal()) {
		t.Error("owner.pub is not the owner key")
	}
	cert := clientCert(t, l)
	if res.ClientKeyFingerprint != ssh.FingerprintSHA256(cert.Key) {
		t.Errorf("ClientKeyFingerprint = %q, want %q", res.ClientKeyFingerprint, ssh.FingerprintSHA256(cert.Key))
	}
	if _, err := trust.CheckClientCert(ownerPub, cert, time.Now(), nil); err != nil {
		t.Errorf("client certificate: %v", err)
	}
	day, err := l.CurrentDayKey()
	must(t, err)
	wantDay := ssh.KeyAlgoED25519
	if ownerPub.Type() == ssh.KeyAlgoMLDSA87P384 {
		wantDay = ssh.KeyAlgoMLDSA87P384
	}
	if day.Signer.PublicKey().Type() != wantDay || cert.Signature.Format != wantDay {
		t.Errorf("day key %s, client cert signature %s, want %s", day.Signer.PublicKey().Type(), cert.Signature.Format, wantDay)
	}
	// Day to day use signs nothing more.
	must(t, l.EnsureClientCert(ctx, true))
	wantSigns(t, agent, 2)
}

func TestInitRefusesExistingOwner(t *testing.T) {
	opts, agent, _ := initFixture(t)
	_, err := Init(ctx, opts)
	must(t, err)
	_, err = Init(ctx, opts)
	if err == nil || !strings.Contains(err.Error(), "owner.pub") {
		t.Fatalf("err = %v, want a refusal naming owner.pub", err)
	}
	wantSigns(t, agent, 2)
}

func TestInitNewOwnerResets(t *testing.T) {
	opts, _, _ := initFixture(t)
	first, err := Init(ctx, opts)
	must(t, err)
	l, err := Open(opts.ConfigPath)
	must(t, err)
	must(t, l.Dir.UpdateConfig(func(c *laptopdir.Config) error {
		c.Runners = map[string]laptopdir.RunnerEntry{"b": {Address: "x"}, "a": {Address: "y"}}
		c.Sinks = map[string]laptopdir.SinkEntry{"collector": {Address: "z"}}
		return nil
	}))
	revPath := l.Dir.File(laptopdir.RevocationsFile)
	must(t, os.WriteFile(revPath, nil, 0o600))
	// A sink record signed by the old owner, which no runner of the new
	// one would take.
	_, err = l.SetSink(ctx, key.NewNode().Public())
	must(t, err)
	recordPath := l.Dir.File(laptopdir.SinkRecordFile)

	agent2 := trusttest.StartAgent(t)
	newPub := agent2.AddEd25519Owner(t)
	opts.AgentSocket = agent2.Socket
	opts.OwnerFingerprint = ssh.FingerprintSHA256(newPub)
	opts.NewOwner = true
	second, err := Init(ctx, opts)
	must(t, err)
	wantSigns(t, agent2, 2)

	if !slices.Equal(second.DroppedRunners, []string{"a", "b"}) {
		t.Errorf("DroppedRunners = %v", second.DroppedRunners)
	}
	if !slices.Equal(second.DroppedSinks, []string{"collector"}) {
		t.Errorf("DroppedSinks = %v", second.DroppedSinks)
	}
	if _, err := os.Stat(recordPath); !os.IsNotExist(err) {
		t.Errorf("the old owner's sink record remains: %v", err)
	}
	if second.ClientKeyFingerprint == first.ClientKeyFingerprint {
		t.Error("client key was kept")
	}
	if _, err := os.Stat(revPath); !os.IsNotExist(err) {
		t.Errorf("revocations file remains: %v", err)
	}
	cfg, err := l.Dir.ReadConfig()
	must(t, err)
	if len(cfg.Runners) != 0 || len(cfg.Sinks) != 0 || cfg.OwnerAgentSocket != agent2.Socket {
		t.Errorf("config = %+v", cfg)
	}
	if _, err := trust.CheckClientCert(newPub, clientCert(t, l), time.Now(), nil); err != nil {
		t.Errorf("client certificate under the new owner: %v", err)
	}
}

// A laptop's NTP choice, including turning it off, outlasts a new owner.
func TestInitNewOwnerKeepsNTPServer(t *testing.T) {
	for _, ntp := range []string{"ntp.example.org", "off"} {
		t.Run(ntp, func(t *testing.T) {
			opts, _, _ := initFixture(t)
			_, err := Init(ctx, opts)
			must(t, err)
			l, err := Open(opts.ConfigPath)
			must(t, err)
			must(t, l.Dir.UpdateConfig(func(c *laptopdir.Config) error {
				c.NTPServer = ntp
				return nil
			}))
			agent2 := trusttest.StartAgent(t)
			newPub := agent2.AddEd25519Owner(t)
			opts.AgentSocket = agent2.Socket
			opts.OwnerFingerprint = ssh.FingerprintSHA256(newPub)
			opts.NewOwner = true
			_, err = Init(ctx, opts)
			must(t, err)
			cfg, err := l.Dir.ReadConfig()
			must(t, err)
			if cfg.NTPServer != ntp {
				t.Errorf("NTPServer = %q, want %q", cfg.NTPServer, ntp)
			}
		})
	}
}

func TestInitUnknownFingerprint(t *testing.T) {
	opts, agent, ownerPub := initFixture(t)
	opts.OwnerFingerprint = "SHA256:nope"
	_, err := Init(ctx, opts)
	if err == nil || !strings.Contains(err.Error(), ssh.FingerprintSHA256(ownerPub)) {
		t.Fatalf("err = %v, want it to list %s", err, ssh.FingerprintSHA256(ownerPub))
	}
	if !strings.Contains(err.Error(), "--agent-socket") {
		t.Errorf("err = %v, want a hint that --agent-socket picks another agent", err)
	}
	// One line: Hoard shows only an error's last line.
	if strings.Contains(err.Error(), "\n") {
		t.Errorf("err = %q, want one line", err)
	}
	wantSigns(t, agent, 0)
	if _, err := os.Stat(filepath.Join(filepath.Dir(opts.ConfigPath), laptopdir.OwnerPubFile)); !os.IsNotExist(err) {
		t.Errorf("owner.pub written after a refusal: %v", err)
	}
}

func TestInitRejectsRSAOwner(t *testing.T) {
	opts, agent, _ := initFixture(t)
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	must(t, err)
	rsaPub := agent.AddKey(t, rsaKey)
	opts.OwnerFingerprint = ssh.FingerprintSHA256(rsaPub)
	_, err = Init(ctx, opts)
	if err == nil {
		t.Fatal("RSA owner key accepted")
	}
	if !strings.Contains(err.Error(), "owner key type ssh-rsa is not supported") {
		t.Errorf("Init error %q does not name the unsupported key type", err)
	}
	wantSigns(t, agent, 0)
	// The refusal comes before Init makes anything.
	if _, err := os.Stat(filepath.Dir(opts.ConfigPath)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the config directory exists after an RSA owner was refused (stat: %v)", err)
	}
}

func TestInitKeepsTailcatIdentity(t *testing.T) {
	opts, _, _ := initFixture(t)
	dir := filepath.Dir(opts.ConfigPath)
	must(t, os.Mkdir(dir, 0o700))
	// Make an identity the way an earlier install would have.
	first, _, _ := initFixture(t)
	_, err := Init(ctx, first)
	must(t, err)
	want, err := os.ReadFile(filepath.Join(filepath.Dir(first.ConfigPath), laptopdir.TailcatKeyFile))
	must(t, err)
	must(t, os.WriteFile(filepath.Join(dir, laptopdir.TailcatKeyFile), want, 0o600))

	_, err = Init(ctx, opts)
	must(t, err)
	got, err := os.ReadFile(filepath.Join(dir, laptopdir.TailcatKeyFile))
	must(t, err)
	if string(got) != string(want) {
		t.Error("tailcat.json was replaced")
	}
}

func TestInitUsesEnvAgentWithoutStoringIt(t *testing.T) {
	opts, agent, _ := initFixture(t)
	t.Setenv("SSH_AUTH_SOCK", agent.Socket)
	opts.AgentSocket = ""
	_, err := Init(ctx, opts)
	must(t, err)
	wantSigns(t, agent, 2)
	l, err := Open(opts.ConfigPath)
	must(t, err)
	cfg, err := l.Dir.ReadConfig()
	must(t, err)
	if cfg.OwnerAgentSocket != "" {
		t.Errorf("owner_agent_socket = %q, want it unset", cfg.OwnerAgentSocket)
	}
}

func TestInitDropsRunnersOfAnOldSetup(t *testing.T) {
	opts, _, _ := initFixture(t)
	dir := filepath.Dir(opts.ConfigPath)
	must(t, os.Mkdir(dir, 0o700))
	must(t, os.WriteFile(opts.ConfigPath, []byte(`{"runners": {"old": {"address": "x"}}}`), 0o600))
	res, err := Init(ctx, opts)
	must(t, err)
	if !slices.Equal(res.DroppedRunners, []string{"old"}) {
		t.Errorf("DroppedRunners = %v", res.DroppedRunners)
	}
	l, err := Open(opts.ConfigPath)
	must(t, err)
	cfg, err := l.Dir.ReadConfig()
	must(t, err)
	if len(cfg.Runners) != 0 {
		t.Errorf("runners = %v", cfg.Runners)
	}
}

// laptopFiles reads every file in dir.
func laptopFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	must(t, err)
	files := map[string]string{}
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		must(t, err)
		files[e.Name()] = string(data)
	}
	return files
}

// A refused approval or day key leaves the laptop as it was: no owner on a
// new laptop, and an old setup untouched by --new-owner.
func TestInitRefusedLeavesLaptopUnchanged(t *testing.T) {
	for _, tc := range []struct {
		name   string
		served int // signatures the agent makes before refusing
	}{
		{"approval refused", 0},
		{"day key refused", 1},
	} {
		t.Run(tc.name+"/new laptop", func(t *testing.T) {
			opts, agent, _ := initFixture(t)
			agent.RefuseAfter(tc.served)
			wantRefusalLogged := captureAgentLog(t)
			if _, err := Init(ctx, opts); err == nil {
				t.Fatal("Init succeeded with the agent refusing")
			}
			wantRefusalLogged()
			dir := filepath.Dir(opts.ConfigPath)
			for _, name := range []string{laptopdir.OwnerPubFile, laptopdir.ClientKeyFile, laptopdir.ApprovalFile, laptopdir.DayKeyFile, laptopdir.ClientCertFile, "client.json"} {
				if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
					t.Errorf("%s exists after a refused Init: %v", name, err)
				}
			}
		})
		t.Run(tc.name+"/new owner", func(t *testing.T) {
			opts, _, _ := initFixture(t)
			_, err := Init(ctx, opts)
			must(t, err)
			l, err := Open(opts.ConfigPath)
			must(t, err)
			must(t, l.Dir.UpdateConfig(func(c *laptopdir.Config) error {
				c.Runners = map[string]laptopdir.RunnerEntry{"smaug": {Address: "x"}}
				return nil
			}))
			must(t, os.WriteFile(l.Dir.File(laptopdir.RevocationsFile), nil, 0o600))
			dir := filepath.Dir(opts.ConfigPath)
			before := laptopFiles(t, dir)

			agent2 := trusttest.StartAgent(t)
			newPub := agent2.AddEd25519Owner(t)
			agent2.RefuseAfter(tc.served)
			opts.AgentSocket, opts.OwnerFingerprint, opts.NewOwner = agent2.Socket, ssh.FingerprintSHA256(newPub), true
			wantRefusalLogged := captureAgentLog(t)
			if _, err := Init(ctx, opts); err == nil {
				t.Fatal("Init succeeded with the agent refusing")
			}
			wantRefusalLogged()
			wantSigns(t, agent2, tc.served+1)
			if after := laptopFiles(t, dir); !maps.Equal(after, before) {
				t.Errorf("a refused Init changed the laptop:\nbefore %v\nafter  %v", slices.Sorted(maps.Keys(before)), slices.Sorted(maps.Keys(after)))
			}
		})
	}
}

// Init takes the revocations lock before the day-key lock, the order a join
// takes them in, so the two never wait on each other.
func TestInitTakesTheRevocationsLockFirst(t *testing.T) {
	opts, _, _ := initFixture(t)
	_, err := Init(ctx, opts)
	must(t, err)
	l, err := Open(opts.ConfigPath)
	must(t, err)
	h, err := l.Dir.LockRevocations()
	must(t, err)
	held := true
	defer func() {
		if held {
			h.Unlock()
		}
	}()

	agent2 := trusttest.StartAgent(t)
	newPub := agent2.AddEd25519Owner(t)
	opts.AgentSocket, opts.OwnerFingerprint, opts.NewOwner = agent2.Socket, ssh.FingerprintSHA256(newPub), true
	inited := make(chan error, 1)
	go func() {
		_, err := Init(ctx, opts)
		inited <- err
	}()
	// While Init waits for the revocations lock, it must not hold the day
	// key's.
	time.Sleep(200 * time.Millisecond)
	dayLocked := make(chan func(), 1)
	go func() {
		unlock, err := filelock.Lock(l.Dir.File(laptopdir.DayKeyLock))
		if err != nil {
			t.Error(err)
			unlock = func() {}
		}
		dayLocked <- unlock
	}()
	select {
	case unlock := <-dayLocked:
		unlock()
	case <-time.After(2 * time.Second):
		t.Error("Init holds the day-key lock while waiting for the revocations lock")
		h.Unlock()
		held = false
		(<-dayLocked)()
	}
	if held {
		h.Unlock()
		held = false
	}
	must(t, <-inited)
}

// hoardFixture is a laptop directory and an agent standing in for Hoard's,
// holding one P-256 key. No key is named and no agent socket is given.
func hoardFixture(t *testing.T) (opts InitOptions, hoard *trusttest.Agent, ownerPub ssh.PublicKey) {
	t.Helper()
	hoard = trusttest.StartAgent(t)
	ownerPub = hoard.AddP256Owner(t)
	opts = InitOptions{
		ConfigPath:  filepath.Join(t.TempDir(), "allmyram", "client.json"),
		HoardSocket: hoard.Socket,
		// Nothing launches Hoard in a test.
		StartHoard: func(context.Context) error { return nil },
		HoardWait:  200 * time.Millisecond,
	}
	return opts, hoard, ownerPub
}

// Init starts Hoard when nothing answers at its socket, then uses its key.
func TestInitStartsHoard(t *testing.T) {
	opts, hoard, ownerPub := hoardFixture(t)
	start, calls := stoppedHoard(t, hoard)
	opts.StartHoard, opts.HoardWait = start, 5*time.Second
	res, err := Init(ctx, opts)
	must(t, err)
	if calls.Load() != 1 {
		t.Errorf("the starter ran %d times, want 1", calls.Load())
	}
	if res.OwnerFingerprint != ssh.FingerprintSHA256(ownerPub) {
		t.Errorf("OwnerFingerprint = %q", res.OwnerFingerprint)
	}
}

// With --owner-key, nothing of Hoard's is touched.
func TestInitNamedKeyNeverStartsHoard(t *testing.T) {
	opts, hoard, ownerPub := hoardFixture(t)
	opts.OwnerFingerprint, opts.AgentSocket = ssh.FingerprintSHA256(ownerPub), hoard.Socket
	opts.HoardSocket = ""
	opts.StartHoard = func(context.Context) error { t.Error("started Hoard"); return nil }
	_, err := Init(ctx, opts)
	must(t, err)
}

func TestInitUsesHoardKey(t *testing.T) {
	opts, hoard, ownerPub := hoardFixture(t)
	res, err := Init(ctx, opts)
	must(t, err)
	wantSigns(t, hoard, 2)
	if res.OwnerFingerprint != ssh.FingerprintSHA256(ownerPub) {
		t.Errorf("OwnerFingerprint = %q, want %q", res.OwnerFingerprint, ssh.FingerprintSHA256(ownerPub))
	}
	l, err := Open(opts.ConfigPath)
	must(t, err)
	cfg, err := l.Dir.ReadConfig()
	must(t, err)
	if cfg.OwnerAgentSocket != hoard.Socket {
		t.Errorf("owner_agent_socket = %q, want Hoard's %q", cfg.OwnerAgentSocket, hoard.Socket)
	}
}

func TestInitHoardNoKey(t *testing.T) {
	opts, _, _ := hoardFixture(t)
	empty := trusttest.StartAgent(t)
	opts.HoardSocket = empty.Socket
	_, err := Init(ctx, opts)
	if err == nil || !strings.Contains(err.Error(), "open Hoard and choose Set Up, or pass --owner-key") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Dir(opts.ConfigPath)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the config directory exists after a refusal (stat: %v)", err)
	}
}

func TestInitHoardTwoKeys(t *testing.T) {
	opts, hoard, _ := hoardFixture(t)
	hoard.AddP256Owner(t)
	_, err := Init(ctx, opts)
	if err == nil || !strings.Contains(err.Error(), "Hoard is replacing its owner key; finish that in Hoard's Settings first") {
		t.Fatalf("err = %v", err)
	}
	wantSigns(t, hoard, 0)
}

func TestInitHoardNobodyAnswers(t *testing.T) {
	opts, _, _ := hoardFixture(t)
	// Beside the fixture agent's socket, whose path is short enough to dial.
	opts.HoardSocket = filepath.Join(filepath.Dir(opts.HoardSocket), "unused")
	_, err := Init(ctx, opts)
	// Hoard was opened and its agent never answered: no way forward through
	// Set Up, which needs that agent.
	if !errors.Is(err, ErrHoardAgentSilent) || errors.Is(err, ErrHoardNotRunning) {
		t.Fatalf("err = %v, want ErrHoardAgentSilent", err)
	}
	if _, err := os.Stat(filepath.Dir(opts.ConfigPath)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the config directory exists after a refusal (stat: %v)", err)
	}
}

func TestInitHoardStartFails(t *testing.T) {
	opts, _, _ := hoardFixture(t)
	opts.HoardSocket = filepath.Join(filepath.Dir(opts.HoardSocket), "unused")
	boom := errors.New("open: no such app")
	opts.StartHoard = func(context.Context) error { return boom }
	_, err := Init(ctx, opts)
	wantHoardWontStart(t, opts, err)
	if !errors.Is(err, boom) {
		t.Errorf("err = %v, want the starter's error wrapped", err)
	}
}

// wantHoardWontStart checks Init's refusal when Hoard could not be started:
// ErrHoardNotRunning, the two ways forward, and nothing written.
func wantHoardWontStart(t *testing.T, opts InitOptions, err error) {
	t.Helper()
	if !errors.Is(err, ErrHoardNotRunning) || errors.Is(err, ErrNoHoardKey) {
		t.Fatalf("err = %v, want ErrHoardNotRunning", err)
	}
	if !strings.HasSuffix(err.Error(), "open Hoard and choose Set Up, or pass --owner-key") {
		t.Errorf("err = %v, want it to end with the way forward", err)
	}
	if _, err := os.Stat(filepath.Dir(opts.ConfigPath)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the config directory exists after a refusal (stat: %v)", err)
	}
}

func TestInitWithoutHoardNeedsOwnerKey(t *testing.T) {
	opts, _, _ := hoardFixture(t)
	opts.HoardSocket = ""
	_, err := Init(ctx, opts)
	if err == nil || !strings.Contains(err.Error(), "--owner-key") {
		t.Fatalf("err = %v, want it to ask for --owner-key", err)
	}
}

func TestInitAgentSocketNeedsOwnerKey(t *testing.T) {
	opts, _, _ := hoardFixture(t)
	other := trusttest.StartAgent(t)
	other.AddP256Owner(t)
	opts.AgentSocket = other.Socket
	// Hoard's socket is never dialed: nobody listens there.
	opts.HoardSocket = filepath.Join(t.TempDir(), "nobody")
	_, err := Init(ctx, opts)
	if err == nil || !strings.Contains(err.Error(), "--owner-key") || strings.Contains(err.Error(), "nobody") {
		t.Fatalf("err = %v, want a demand for --owner-key without a dial of Hoard", err)
	}
}

func TestInitNewOwnerRefusesHoardCurrentKey(t *testing.T) {
	opts, hoard, _ := hoardFixture(t)
	_, err := Init(ctx, opts)
	must(t, err)
	before, err := os.ReadFile(opts.ConfigPath)
	must(t, err)

	opts.NewOwner = true
	_, err = Init(ctx, opts)
	if err == nil || !strings.Contains(err.Error(), "already this laptop's owner key") {
		t.Fatalf("err = %v", err)
	}
	after, err := os.ReadFile(opts.ConfigPath)
	must(t, err)
	if string(after) != string(before) {
		t.Error("client.json changed after a refusal")
	}
	wantSigns(t, hoard, 2)
}

func TestInitNewOwnerSameKeyExplicit(t *testing.T) {
	opts, hoard, ownerPub := hoardFixture(t)
	_, err := Init(ctx, opts)
	must(t, err)

	opts.NewOwner = true
	opts.AgentSocket = hoard.Socket
	opts.OwnerFingerprint = ssh.FingerprintSHA256(ownerPub)
	_, err = Init(ctx, opts)
	must(t, err)
	wantSigns(t, hoard, 4)
}

func TestInitFinishesStoppedFirstSetup(t *testing.T) {
	opts, hoard, ownerPub := hoardFixture(t)
	dir := filepath.Dir(opts.ConfigPath)
	must(t, os.Mkdir(dir, 0o700))
	must(t, laptopdir.WriteSecret(filepath.Join(dir, laptopdir.OwnerPubFile), ssh.MarshalAuthorizedKey(ownerPub)))
	_, err := Init(ctx, opts)
	must(t, err)
	wantSigns(t, hoard, 2)
	if _, err := os.Stat(opts.ConfigPath); err != nil {
		t.Errorf("client.json: %v", err)
	}
}

func TestInitExistingOwnerStillRefused(t *testing.T) {
	opts, hoard, _ := hoardFixture(t)
	_, err := Init(ctx, opts)
	must(t, err)
	_, err = Init(ctx, opts)
	if err == nil || !strings.Contains(err.Error(), "already has an owner") {
		t.Fatalf("err = %v", err)
	}
	wantSigns(t, hoard, 2)
}

// An owner.pub left by a stopped setup is finished only with the key it
// holds; another key, or a file that is no key, is another owner's. The
// refusal names the init that sets the laptop up with this key instead, and
// that init works.
func TestInitRefusesOwnerPubOfAnotherKey(t *testing.T) {
	for name, content := range map[string]func(t *testing.T) []byte{
		"another key": func(t *testing.T) []byte {
			return ssh.MarshalAuthorizedKey(trusttest.StartAgent(t).AddP256Owner(t))
		},
		"not a key": func(t *testing.T) []byte { return []byte("garbage\n") },
	} {
		t.Run(name, func(t *testing.T) {
			opts, hoard, _ := hoardFixture(t)
			dir := filepath.Dir(opts.ConfigPath)
			must(t, os.Mkdir(dir, 0o700))
			pubPath := filepath.Join(dir, laptopdir.OwnerPubFile)
			held := content(t)
			must(t, laptopdir.WriteSecret(pubPath, held))
			_, err := Init(ctx, opts)
			// The way out, which Hoard's setup screen shows as it is.
			want := "run `" + laptopdir.Command(opts.ConfigPath, "init", "--new-owner") + "`"
			if err == nil || !strings.Contains(err.Error(), "first setup that did not finish") || !strings.HasSuffix(err.Error(), want) {
				t.Fatalf("err = %v, want it to end with %q", err, want)
			}
			got, err := os.ReadFile(pubPath)
			must(t, err)
			if string(got) != string(held) {
				t.Error("owner.pub was overwritten")
			}
			wantSigns(t, hoard, 0)
			opts.NewOwner = true
			_, err = Init(ctx, opts)
			must(t, err)
		})
	}
}

// Naming the key in another agent, the way out names it too.
func TestInitRefusesOwnerPubOfAnotherKeyNamingTheKey(t *testing.T) {
	opts, _, ownerPub := initFixture(t)
	dir := filepath.Dir(opts.ConfigPath)
	must(t, os.Mkdir(dir, 0o700))
	must(t, laptopdir.WriteSecret(filepath.Join(dir, laptopdir.OwnerPubFile), []byte("garbage\n")))
	_, err := Init(ctx, opts)
	want := "run `" + laptopdir.Command(opts.ConfigPath, "init", "--new-owner", "--owner-key", ssh.FingerprintSHA256(ownerPub), "--agent-socket", opts.AgentSocket) + "`"
	if err == nil || !strings.HasSuffix(err.Error(), want) {
		t.Fatalf("err = %v, want it to end with %q", err, want)
	}
}

// The laptop's owner key is the one client.json names, wherever it lives.
func TestInitNewOwnerRefusesHoardKeyInRelocatedOwnerPub(t *testing.T) {
	opts, _, _ := hoardFixture(t)
	_, err := Init(ctx, opts)
	must(t, err)
	l, err := Open(opts.ConfigPath)
	must(t, err)
	dir := filepath.Dir(opts.ConfigPath)
	moved := filepath.Join(dir, "elsewhere.pub")
	must(t, os.Rename(filepath.Join(dir, laptopdir.OwnerPubFile), moved))
	must(t, l.Dir.UpdateConfig(func(c *laptopdir.Config) error {
		c.OwnerPublicKey = moved
		return nil
	}))
	before, err := os.ReadFile(opts.ConfigPath)
	must(t, err)

	opts.NewOwner = true
	_, err = Init(ctx, opts)
	if err == nil || !strings.Contains(err.Error(), "already this laptop's owner key") {
		t.Fatalf("err = %v", err)
	}
	after, err := os.ReadFile(opts.ConfigPath)
	must(t, err)
	if string(after) != string(before) {
		t.Error("client.json changed after a refusal")
	}
}

// The wording of the way forward depends on whether the laptop is set up:
// Hoard shows Set Up only before then.
const (
	wayForwardFirstSetup = "open Hoard and choose Set Up, or pass --owner-key"
	wayForwardSetUp      = "open Hoard and make a new owner key in its Settings, or pass --owner-key"
)

func TestInitHoardWayForwardOnASetUpLaptop(t *testing.T) {
	l, _ := newLaptop(t, time.Hour)
	for name, tc := range map[string]func(*testing.T, *InitOptions){
		"Hoard will not start": func(t *testing.T, o *InitOptions) {
			o.HoardSocket = filepath.Join(filepath.Dir(o.HoardSocket), "unused")
			o.StartHoard = func(context.Context) error { return errors.New("open: no such app") }
		},
		"Hoard has no key": func(t *testing.T, o *InitOptions) {
			o.HoardSocket = trusttest.StartAgent(t).Socket
		},
	} {
		t.Run(name, func(t *testing.T) {
			opts, _, _ := hoardFixture(t)
			opts.ConfigPath, opts.NewOwner = l.Dir.ConfigPath, true
			tc(t, &opts)
			_, err := Init(ctx, opts)
			if err == nil || !strings.HasSuffix(err.Error(), wayForwardSetUp) || strings.Contains(err.Error(), "Set Up,") {
				t.Fatalf("err = %v, want it to end with %q", err, wayForwardSetUp)
			}
		})
	}
}

func TestInitHoardWayForwardBeforeSetUp(t *testing.T) {
	opts, _, _ := hoardFixture(t)
	opts.HoardSocket = trusttest.StartAgent(t).Socket
	_, err := Init(ctx, opts)
	if err == nil || !strings.HasSuffix(err.Error(), wayForwardFirstSetup) {
		t.Fatalf("err = %v, want it to end with %q", err, wayForwardFirstSetup)
	}
	opts.HoardSocket = filepath.Join(filepath.Dir(opts.HoardSocket), "unused")
	opts.StartHoard = func(context.Context) error { return errors.New("open: no such app") }
	_, err = Init(ctx, opts)
	if err == nil || !strings.HasSuffix(err.Error(), wayForwardFirstSetup) {
		t.Fatalf("err = %v, want it to end with %q", err, wayForwardFirstSetup)
	}
}

// A key named with Hoard's own socket starts Hoard like an unnamed key does.
func TestInitNamedKeyInHoardStartsHoard(t *testing.T) {
	opts, hoard, ownerPub := hoardFixture(t)
	start, calls := stoppedHoard(t, hoard)
	opts.StartHoard, opts.HoardWait = start, 5*time.Second
	opts.OwnerFingerprint, opts.AgentSocket = ssh.FingerprintSHA256(ownerPub), hoard.Socket
	_, err := Init(ctx, opts)
	must(t, err)
	if calls.Load() != 1 {
		t.Errorf("the starter ran %d times, want 1", calls.Load())
	}
}

// An external agent's init never touches Hoard, even with Hoard's socket
// known and dead.
func TestInitExternalAgentNeverStartsHoard(t *testing.T) {
	opts, _, _ := hoardFixture(t)
	external := trusttest.StartAgent(t)
	pub := external.AddP256Owner(t)
	opts.HoardSocket = filepath.Join(filepath.Dir(external.Socket), "unused")
	opts.StartHoard = func(context.Context) error { t.Error("started Hoard for another agent"); return nil }
	opts.OwnerFingerprint, opts.AgentSocket = ssh.FingerprintSHA256(pub), external.Socket
	_, err := Init(ctx, opts)
	must(t, err)
}

// A set-up laptop whose owner_public_key file has gone is still set up: init
// without --new-owner must not reset it.
func TestInitRefusesWhenTheNamedOwnerKeyFileIsMissing(t *testing.T) {
	l, agent := newLaptop(t, time.Hour)
	setRunner(t, l, "smaug", laptopdir.RunnerEntry{Address: "a", HostKey: "k"})
	must(t, l.Dir.UpdateConfig(func(c *laptopdir.Config) error { c.OwnerPublicKey = "moved/owner.pub"; return nil }))
	keys, err := agent.List()
	must(t, err)
	_, err = Init(ctx, InitOptions{ConfigPath: l.Dir.ConfigPath, AgentSocket: agent.Socket, OwnerFingerprint: ssh.FingerprintSHA256(keys[0])})
	if err == nil || !strings.Contains(err.Error(), "--new-owner") {
		t.Fatalf("Init = %v, want a refusal naming --new-owner", err)
	}
	cfg, err := l.Dir.ReadConfig()
	must(t, err)
	if _, ok := cfg.Runners["smaug"]; !ok || cfg.OwnerPublicKey != "moved/owner.pub" {
		t.Errorf("the config was changed: %+v", cfg)
	}
	wantSigns(t, agent, 0)
}

// A config with no owner key file and nothing an init leaves behind has no
// owner to lose: plain init sets it up.
func TestInitOwnerlessConfig(t *testing.T) {
	l, agent := newLaptop(t, time.Hour)
	must(t, os.Remove(l.Dir.File(laptopdir.OwnerPubFile)))
	must(t, os.Remove(l.Dir.File(laptopdir.ApprovalFile)))
	keys, err := agent.List()
	must(t, err)
	_, err = Init(ctx, InitOptions{ConfigPath: l.Dir.ConfigPath, AgentSocket: agent.Socket, OwnerFingerprint: ssh.FingerprintSHA256(keys[0])})
	must(t, err)
}

// An init always leaves the owner's approval of the client key. A laptop
// that has it was set up, so losing owner.pub does not make it ownerless.
func TestInitRefusesAfterOwnerPubIsDeleted(t *testing.T) {
	l, agent := newLaptop(t, time.Hour)
	setRunner(t, l, "smaug", laptopdir.RunnerEntry{Address: "a", HostKey: "k"})
	must(t, os.Remove(l.Dir.File(laptopdir.OwnerPubFile)))
	keys, err := agent.List()
	must(t, err)
	_, err = Init(ctx, InitOptions{ConfigPath: l.Dir.ConfigPath, AgentSocket: agent.Socket, OwnerFingerprint: ssh.FingerprintSHA256(keys[0])})
	if err == nil || !strings.Contains(err.Error(), "--new-owner") {
		t.Fatalf("Init = %v, want a refusal naming --new-owner", err)
	}
	cfg, err := l.Dir.ReadConfig()
	must(t, err)
	if _, ok := cfg.Runners["smaug"]; !ok {
		t.Errorf("the runner was dropped: %+v", cfg)
	}
	wantSigns(t, agent, 0)
}

// Only an approval file that is absent says the laptop was never set up; one
// that can't be looked at says nothing, so init stops.
func TestInitStopsWhenTheApprovalCanNotBeLookedAt(t *testing.T) {
	l, agent := newLaptop(t, time.Hour)
	setRunner(t, l, "smaug", laptopdir.RunnerEntry{Address: "a", HostKey: "k"})
	must(t, os.Remove(l.Dir.File(laptopdir.OwnerPubFile)))
	approval := l.Dir.File(laptopdir.ApprovalFile)
	must(t, os.Remove(approval))
	// A link to itself: stat fails with ELOOP, not ENOENT.
	must(t, os.Symlink(approval, approval))
	keys, err := agent.List()
	must(t, err)
	_, err = Init(ctx, InitOptions{ConfigPath: l.Dir.ConfigPath, AgentSocket: agent.Socket, OwnerFingerprint: ssh.FingerprintSHA256(keys[0])})
	if err == nil || errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), laptopdir.ApprovalFile) {
		t.Fatalf("Init = %v, want the approval's stat error", err)
	}
	cfg, err := l.Dir.ReadConfig()
	must(t, err)
	if _, ok := cfg.Runners["smaug"]; !ok {
		t.Errorf("the runner was dropped: %+v", cfg)
	}
	wantSigns(t, agent, 0)
}

// A first setup that stopped before client.json is finished by plain init.
func TestInitFinishesAStoppedFirstSetup(t *testing.T) {
	opts, hoard, _ := hoardFixture(t)
	_, err := Init(ctx, opts)
	must(t, err)
	must(t, os.Remove(opts.ConfigPath))
	_, err = Init(ctx, opts)
	must(t, err)
	_ = hoard
}

// A lookup in Hoard's agent carries the listing deadline; one in another
// agent keeps the caller's context.
func TestInitNamedKeyHoardThatNeverAnswers(t *testing.T) {
	opts, _, ownerPub := hoardFixture(t)
	socket := silentHoard(t)
	opts.HoardSocket, opts.HoardListWait = socket, 200*time.Millisecond
	opts.StartHoard = func(context.Context) error { t.Error("started a Hoard that accepts connections"); return nil }
	opts.OwnerFingerprint, opts.AgentSocket = ssh.FingerprintSHA256(ownerPub), socket
	err := within(t, 10*time.Second, func() error { _, err := Init(ctx, opts); return err })
	if err == nil || !strings.Contains(err.Error(), "Hoard did not answer") {
		t.Fatalf("Init = %v, want it to say Hoard did not answer", err)
	}
}

// Replacing the owner with a named key does not read the old owner key.
func TestInitNewOwnerNamedKeyIgnoresUnreadableOldOwnerKey(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads anything")
	}
	l, agent := newLaptop(t, time.Hour)
	// The absolute path, so the old key is looked for where it is, in a
	// directory that cannot be searched.
	sub := filepath.Join(filepath.Dir(l.Dir.ConfigPath), "elsewhere")
	must(t, os.Mkdir(sub, 0o700))
	old, err := os.ReadFile(l.Dir.File(laptopdir.OwnerPubFile))
	must(t, err)
	must(t, os.WriteFile(filepath.Join(sub, "owner.pub"), old, 0o600))
	must(t, l.Dir.UpdateConfig(func(c *laptopdir.Config) error { c.OwnerPublicKey = filepath.Join(sub, "owner.pub"); return nil }))
	must(t, os.Chmod(sub, 0))
	t.Cleanup(func() { os.Chmod(sub, 0o700) })
	other := agent.AddEd25519Owner(t)
	_, err = Init(ctx, InitOptions{
		ConfigPath: l.Dir.ConfigPath, AgentSocket: agent.Socket, OwnerFingerprint: ssh.FingerprintSHA256(other), NewOwner: true,
	})
	must(t, err)
}
