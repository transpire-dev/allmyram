// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package owner

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"allmyram.org/internal/laptopdir"
	"allmyram.org/internal/trust"
	"allmyram.org/internal/trust/trusttest"
)

var (
	ctx = context.Background()
	now = time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
)

// newLaptop sets up a laptop the way init will: owner.pub, an approval of the
// client key, a client key, and a day key that has dayLeft remaining at now
// (negative: already expired), with a client certificate from it. The owner
// key is in the returned agent; setup signs with a local copy of it, so
// agent.Signs() counts only what the code under test asks of the agent.
func newLaptop(t *testing.T, dayLeft time.Duration) (*Laptop, *trusttest.Agent) {
	t.Helper()
	return newLaptopAt(t, now, dayLeft)
}

// newLaptopAt is newLaptop with its clock fixed at now.
func newLaptopAt(t *testing.T, now time.Time, dayLeft time.Duration) (*Laptop, *trusttest.Agent) {
	t.Helper()
	agent := trusttest.StartAgent(t)
	ownerPriv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	agent.AddKey(t, ownerPriv)
	ownerSigner, err := ssh.NewSignerFromKey(ownerPriv)
	if err != nil {
		t.Fatal(err)
	}

	dir := filepath.Join(t.TempDir(), "allmyram")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(name string, data []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(laptopdir.OwnerPubFile, ssh.MarshalAuthorizedKey(ownerSigner.PublicKey()))

	clientPriv, err := ssh.GenerateCompositeKey(ssh.KeyAlgoMLDSA87P384)
	if err != nil {
		t.Fatal(err)
	}
	clientSigner, err := ssh.NewSignerFromKey(clientPriv)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(clientPriv, "client")
	if err != nil {
		t.Fatal(err)
	}
	write(laptopdir.ClientKeyFile, pem.EncodeToMemory(block))
	approval, err := trust.SignApproval(ownerSigner, clientSigner.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	write(laptopdir.ApprovalFile, approval.Marshal())

	// A day key made (24h - dayLeft) ago has dayLeft remaining.
	made := now.Add(-trust.DayKeyLifetime + dayLeft)
	day, dayPEM, err := trust.NewDayKey(ownerSigner, made)
	if err != nil {
		t.Fatal(err)
	}
	write(laptopdir.DayKeyFile, dayPEM)
	write(laptopdir.DayCertFile, ssh.MarshalAuthorizedKey(day.Cert))
	cc, err := day.SignClient(clientSigner.PublicKey(), approval, made)
	if err != nil {
		t.Fatal(err)
	}
	write(laptopdir.ClientCertFile, ssh.MarshalAuthorizedKey(cc))

	cfg, _ := json.Marshal(laptopdir.Config{OwnerAgentSocket: agent.Socket})
	write("client.json", cfg)

	l, err := Open(filepath.Join(dir, "client.json"))
	if err != nil {
		t.Fatal(err)
	}
	l.Now = func() time.Time { return now }
	return l, agent
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func wantSigns(t *testing.T, a *trusttest.Agent, want int) {
	t.Helper()
	if got := a.Signs(); got != want {
		t.Fatalf("agent signed %d times, want %d", got, want)
	}
}

func clientCert(t *testing.T, l *Laptop) *ssh.Certificate {
	t.Helper()
	text, err := os.ReadFile(l.Dir.File(laptopdir.ClientCertFile))
	if err != nil {
		t.Fatal(err)
	}
	k, _, _, _, err := ssh.ParseAuthorizedKey(text)
	if err != nil {
		t.Fatal(err)
	}
	return k.(*ssh.Certificate)
}

func TestConcurrentEnsureSignsOnce(t *testing.T) {
	l, agent := newLaptop(t, -time.Hour)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := l.EnsureClientCert(ctx, false); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	wantSigns(t, agent, 1)
}

func TestEarlyRenewalOnlyAtTerminal(t *testing.T) {
	l, agent := newLaptop(t, 7*time.Hour)
	must(t, l.EnsureClientCert(ctx, false))
	wantSigns(t, agent, 0)
	must(t, l.EnsureClientCert(ctx, true))
	wantSigns(t, agent, 1)
}

func TestNoRenewalWithPlentyLeft(t *testing.T) {
	l, agent := newLaptop(t, 9*time.Hour)
	must(t, l.EnsureClientCert(ctx, true))
	wantSigns(t, agent, 0)
}

func TestClientCertFollowsDayKey(t *testing.T) {
	l, _ := newLaptop(t, -time.Hour)
	must(t, l.EnsureClientCert(ctx, false))
	day, err := l.CurrentDayKey()
	must(t, err)
	cc := clientCert(t, l)
	if cc.ValidBefore != day.Cert.ValidBefore {
		t.Fatalf("client cert ends %d, day key ends %d", cc.ValidBefore, day.Cert.ValidBefore)
	}
	if want := uint64(now.Add(trust.DayKeyLifetime).Unix()); day.Cert.ValidBefore != want {
		t.Fatalf("day key ends %d, want %d", day.Cert.ValidBefore, want)
	}
	owner, err := l.Dir.OwnerPub()
	must(t, err)
	if _, err := trust.CheckClientCert(owner, cc, now, nil); err != nil {
		t.Fatalf("client cert does not verify: %v", err)
	}
}

func TestMissingClientCertIsSignedWithoutAgent(t *testing.T) {
	l, agent := newLaptop(t, 20*time.Hour)
	must(t, os.Remove(l.Dir.File(laptopdir.ClientCertFile)))
	must(t, l.EnsureClientCert(ctx, true))
	wantSigns(t, agent, 0)
	if cc := clientCert(t, l); cc.ValidBefore == 0 {
		t.Fatal("no client cert written")
	}
}

// RefreshClientCert re-signs a missing client certificate from the current
// day key without the agent.
func TestRefreshClientCertNeverAsksTheAgent(t *testing.T) {
	l, agent := newLaptop(t, 20*time.Hour)
	must(t, os.Remove(l.Dir.File(laptopdir.ClientCertFile)))
	must(t, l.RefreshClientCert(ctx))
	wantSigns(t, agent, 0)
	owner, err := l.Dir.OwnerPub()
	must(t, err)
	if _, err := trust.CheckClientCert(owner, clientCert(t, l), now, nil); err != nil {
		t.Fatalf("client cert does not verify: %v", err)
	}
}

// With the day key expired, RefreshClientCert fails naming renew-day-key
// instead of asking the agent for a new day key.
func TestRefreshClientCertWithAnExpiredDayKey(t *testing.T) {
	l, agent := newLaptop(t, 20*time.Hour)
	later := now.Add(21 * time.Hour)
	l.Now = func() time.Time { return later }
	err := l.RefreshClientCert(ctx)
	if want := laptopdir.Command(l.Dir.ConfigPath, "renew-day-key"); err == nil || !contains(err.Error(), want) {
		t.Fatalf("RefreshClientCert = %v, want an error naming %q", err, want)
	}
	// serve tells Hoard so by this, never by the words.
	if got := laptopdir.DayKeyProblemOf(err); got != laptopdir.DayKeyEnded {
		t.Errorf("RefreshClientCert = %v, day key problem %q, want ended", err, got)
	}
	if want := "the day key has expired; run an allmyram command at a terminal to renew it"; !strings.HasPrefix(err.Error(), want) {
		t.Errorf("RefreshClientCert = %q, want it to start %q, for a terminal", err, want)
	}
	if _, err := l.CurrentDayKey(); laptopdir.DayKeyProblemOf(err) != laptopdir.DayKeyEnded {
		t.Errorf("CurrentDayKey = %v, want the day key problem ended", err)
	}
	wantSigns(t, agent, 0)
}

func TestRejectOldClientBeforeRenewal(t *testing.T) {
	for _, tc := range []struct {
		name  string
		left  time.Duration
		force bool
	}{{"forced", 12 * time.Hour, true}, {"expired", -time.Hour, false}} {
		t.Run(tc.name, func(t *testing.T) {
			l, agent := newLaptop(t, tc.left)
			writeEd25519Client(t, l)
			read := func(name string) string {
				b, err := os.ReadFile(l.Dir.File(name))
				must(t, err)
				return string(b)
			}
			before := make(map[string]string)
			for _, name := range []string{laptopdir.DayKeyFile, laptopdir.DayCertFile, laptopdir.ClientCertFile} {
				before[name] = read(name)
			}
			var err error
			if tc.force {
				err = l.RenewDayKey(t.Context())
			} else {
				err = l.EnsureClientCert(t.Context(), false)
			}
			if err == nil || !strings.Contains(err.Error(), "expected an ssh-mldsa87-p384 client key") {
				t.Fatalf("client refusal: %v", err)
			}
			for name, data := range before {
				if read(name) != data {
					t.Errorf("renewal changed %s", name)
				}
			}
			wantSigns(t, agent, 0)
		})
	}
}

func TestRenewDayKeyForces(t *testing.T) {
	l, agent := newLaptop(t, 20*time.Hour)
	must(t, l.RenewDayKey(ctx))
	wantSigns(t, agent, 1)
	day, err := l.CurrentDayKey()
	must(t, err)
	if want := uint64(now.Add(trust.DayKeyLifetime).Unix()); day.Cert.ValidBefore != want {
		t.Fatalf("day key ends %d, want %d", day.Cert.ValidBefore, want)
	}
	if cc := clientCert(t, l); cc.ValidBefore != day.Cert.ValidBefore {
		t.Fatal("client cert did not follow the renewed day key")
	}
}

// A renewal writes its files 0600 even over ones left looser.
func TestRenewDayKeyWritesPrivateFiles(t *testing.T) {
	l, _ := newLaptop(t, 20*time.Hour)
	for _, name := range []string{laptopdir.DayCertFile, laptopdir.ClientCertFile} {
		must(t, os.Chmod(l.Dir.File(name), 0o644))
	}
	must(t, l.RenewDayKey(ctx))
	for _, name := range []string{laptopdir.DayCertFile, laptopdir.DayKeyFile, laptopdir.ClientCertFile} {
		if got := mode(t, l.Dir.File(name)); got != 0o600 {
			t.Errorf("%s mode %04o after renewal, want 0600", name, got)
		}
	}
}

func TestCurrentDayKeyNeverPrompts(t *testing.T) {
	l, agent := newLaptop(t, -time.Hour)
	if _, err := l.CurrentDayKey(); err == nil {
		t.Fatal("expired day key accepted")
	}
	wantSigns(t, agent, 0)
}

func TestLoosePermissionsRefused(t *testing.T) {
	l, _ := newLaptop(t, time.Hour)
	must(t, os.Chmod(l.Dir.File(laptopdir.DayKeyFile), 0o644))
	err := l.EnsureClientCert(ctx, false)
	if err == nil || !contains(err.Error(), laptopdir.DayKeyFile) {
		t.Fatalf("got %v, want an error naming the day-key file", err)
	}

	l, _ = newLaptop(t, time.Hour)
	must(t, os.Chmod(l.Dir.Path, 0o755))
	if _, err := Open(l.Dir.ConfigPath); err == nil {
		t.Fatal("Open accepted a 0755 directory")
	}
}

func TestMissingOwnerKeyExplained(t *testing.T) {
	l, _ := newLaptop(t, -time.Hour)
	empty := trusttest.StartAgent(t)
	must(t, l.Dir.UpdateConfig(func(c *laptopdir.Config) error { c.OwnerAgentSocket = empty.Socket; return nil }))
	err := l.EnsureClientCert(ctx, false)
	if !errors.Is(err, trust.ErrOwnerKeyMissing) {
		t.Fatalf("got %v, want ErrOwnerKeyMissing", err)
	}
	// A key in another agent is named: with no --owner-key, init takes Hoard's.
	if want := "`" + cmdFor(l, "init", "--new-owner", "--owner-key", "SHA256:...") + "`"; !strings.Contains(err.Error(), want) {
		t.Errorf("got %v, want it to say to run %s", err, want)
	}
	for _, want := range []string{"--agent-socket", "$SSH_AUTH_SOCK", "rejoin each runner"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("got %v, want it to mention %s", err, want)
		}
	}
	if strings.Contains(err.Error(), "Hoard") || strings.Contains(err.Error(), "Secretive") {
		t.Errorf("got %v, which names an app the key is not in", err)
	}
}

// A lost key in Hoard is replaced in Hoard's Settings, not by `init`, which
// would take whatever key Hoard holds.
func TestMissingOwnerKeyInHoardExplained(t *testing.T) {
	l, _ := newLaptop(t, -time.Hour)
	empty := trusttest.StartAgent(t)
	must(t, l.Dir.UpdateConfig(func(c *laptopdir.Config) error { c.OwnerAgentSocket = empty.Socket; return nil }))
	l.HoardSocket = empty.Socket
	err := l.EnsureClientCert(ctx, false)
	if !errors.Is(err, trust.ErrOwnerKeyMissing) {
		t.Fatalf("got %v, want ErrOwnerKeyMissing", err)
	}
	if want := "make a new owner key in Hoard's Settings, then rejoin each runner"; !strings.Contains(err.Error(), want) {
		t.Errorf("got %v, want it to say %q", err, want)
	}
	if strings.Contains(err.Error(), "init") {
		t.Errorf("got %v, which sends a Hoard user to init", err)
	}
}

// An expired day key with the agent's socket gone fails, saying the agent
// could not be reached at that socket.
func TestUnreachableAgentFails(t *testing.T) {
	l, _ := newLaptop(t, -time.Hour)
	socket := filepath.Join(t.TempDir(), "nope")
	must(t, l.Dir.UpdateConfig(func(c *laptopdir.Config) error {
		c.OwnerAgentSocket = socket
		return nil
	}))
	err := l.EnsureClientCert(ctx, false)
	if err == nil {
		t.Fatal("want an error")
	}
	if !contains(err.Error(), "reach the ssh-agent") || !contains(err.Error(), socket) {
		t.Errorf("error %q does not say the ssh-agent at %s could not be reached", err, socket)
	}
}

func contains(s, sub string) bool { return strings.Contains(s, sub) }

func TestRenewDayKeyReplacesBrokenPair(t *testing.T) {
	for name, damage := range map[string]func(*Laptop){
		"certificate of another key": func(l *Laptop) {
			other, _ := newLaptop(t, time.Hour)
			text, err := os.ReadFile(other.Dir.File(laptopdir.DayCertFile))
			must(t, err)
			must(t, os.WriteFile(l.Dir.File(laptopdir.DayCertFile), text, 0o600))
		},
		"corrupt certificate": func(l *Laptop) {
			must(t, os.WriteFile(l.Dir.File(laptopdir.DayCertFile), []byte("junk\n"), 0o600))
		},
		"missing certificate": func(l *Laptop) { must(t, os.Remove(l.Dir.File(laptopdir.DayCertFile))) },
	} {
		t.Run(name, func(t *testing.T) {
			l, agent := newLaptop(t, 20*time.Hour)
			damage(l)
			err := l.EnsureClientCert(ctx, false)
			if err == nil || !strings.Contains(err.Error(), "`"+cmdFor(l, "renew-day-key")+"`") {
				t.Fatalf("EnsureClientCert error %v, want one naming renew-day-key with the config", err)
			}
			// serve tells Hoard so by this, as day_key_problem.
			if got := laptopdir.DayKeyProblemOf(l.RefreshClientCert(ctx)); got != laptopdir.DayKeyBroken {
				t.Errorf("RefreshClientCert's day key problem is %q, want broken", got)
			}
			wantSigns(t, agent, 0)
			must(t, l.RenewDayKey(ctx))
			wantSigns(t, agent, 1)
			if _, err := l.CurrentDayKey(); err != nil {
				t.Fatalf("day key after repair: %v", err)
			}
		})
	}
}

func TestRenewDayKeyStillRefusesLoosePermissions(t *testing.T) {
	l, agent := newLaptop(t, 20*time.Hour)
	must(t, os.Chmod(l.Dir.File(laptopdir.DayKeyFile), 0o644))
	if err := l.RenewDayKey(ctx); err == nil || !strings.Contains(err.Error(), laptopdir.DayKeyFile) {
		t.Fatalf("got %v, want a refusal naming the day-key file", err)
	}
	// A renewal does not mend it, so serve names no day key problem.
	if got := laptopdir.DayKeyProblemOf(l.RefreshClientCert(ctx)); got != "" {
		t.Errorf("RefreshClientCert's day key problem is %q, want none", got)
	}
	wantSigns(t, agent, 0)
}

// With no day key, RefreshClientCert fails in a terminal's words, and names
// the problem for serve, so Hoard offers the renewal that makes one.
func TestRefreshClientCertWithNoDayKey(t *testing.T) {
	l, agent := newLaptop(t, 20*time.Hour)
	must(t, os.Remove(l.Dir.File(laptopdir.DayKeyFile)))
	err := l.RefreshClientCert(ctx)
	if want := "the laptop has no day key yet; run an allmyram command at a terminal to make one"; err == nil || !strings.HasPrefix(err.Error(), want) {
		t.Fatalf("RefreshClientCert = %v, want it to start %q", err, want)
	}
	if got := laptopdir.DayKeyProblemOf(err); got != laptopdir.NoDayKey {
		t.Errorf("RefreshClientCert's day key problem is %q, want missing", got)
	}
	wantSigns(t, agent, 0)
}

func TestCurrentDayKeyNeverSeesHalfWrittenPair(t *testing.T) {
	l, _ := newLaptop(t, 20*time.Hour)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 30 {
			if err := l.RenewDayKey(ctx); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	for {
		select {
		case <-done:
			return
		default:
		}
		if _, err := l.CurrentDayKey(); err != nil {
			t.Fatalf("CurrentDayKey during renewal: %v", err)
		}
	}
}
