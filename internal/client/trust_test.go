// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"tailscale.com/types/key"

	"allmyram.org/internal/laptopdir"
	"allmyram.org/internal/trust"
	"allmyram.org/internal/trust/trusttest"
)

func TestHybridTrustReplySizes(t *testing.T) {
	// ML-DSA-87 plus two P-384 mpints, including SSH signature framing.
	sig := &ssh.Signature{Format: "ssh-mldsa87-p384", Blob: make([]byte, 4627+2*(4+49))}
	rec := trust.SinkRecord{NodeKey: key.NewNode().Public(), Signed: time.Now(), Sig: sig}
	if n := len(rec.Marshal()); n > trust.MaxSinkRecordBytes {
		t.Errorf("sink record needs %d bytes, limit %d", n, trust.MaxSinkRecordBytes)
	}
	pub := trusttest.HybridSigner(t).PublicKey()
	if n := 4 + trust.MaxRevocations*(12+len(pub.Marshal())+len(ssh.Marshal(*sig))); n > trust.MaxRevocationBytes {
		t.Errorf("revocations need %d bytes, limit %d", n, trust.MaxRevocationBytes)
	}
}

func TestTrustExchangeBudget(t *testing.T) {
	if extra := revocationUploadTime(4); extra != 0 {
		t.Fatalf("empty set adds %v", extra)
	}
	// At 100 KiB/s the full upload and merged response take over 40 seconds.
	budget := trustExchangeTimeout + revocationUploadTime(trust.MaxRevocationBytes)
	transfer := 2 * trust.MaxRevocationBytes * time.Second / (100 << 10)
	if budget <= transfer || budget > time.Minute {
		t.Fatalf("full exchange budget %v for transfer %v", budget, transfer)
	}
}

func TestTrustReplyLimits(t *testing.T) {
	for _, tc := range []struct {
		command    string
		limit      int
		parseError string
	}{
		{"trust-sync", trust.MaxRevocationBytes, "parse revocations"},
		{"sink-record", trust.MaxSinkRecordBytes, "parse sink record"},
	} {
		for _, extra := range []int{0, 1} {
			t.Run(fmt.Sprintf("%s/%d", tc.command, tc.limit+extra), func(t *testing.T) {
				g := newRig(t)
				replies := map[string][]byte{"trust-sync": trust.NewRevocations(g.owner.PublicKey()).Marshal()}
				// A malformed reply at the limit should reach the parser. One
				// byte more should be rejected by the SSH receive path.
				replies[tc.command] = make([]byte, tc.limit+extra)
				g.addScriptedRunnerReplies("limit", replies)
				var warn lockedBuffer
				err := g.clientWith("limit", Options{Warn: &warn}).SyncTrust(t.Context())
				want := tc.parseError
				if extra != 0 {
					want = fmt.Sprintf("sent more than %d bytes", tc.limit)
				}
				if err == nil || !strings.Contains(err.Error(), want) || warn.String() != "" {
					t.Fatalf("got %v, warnings %q, want %q", err, warn.String(), want)
				}
			})
		}
	}
}

// laptop is the rig's laptop directory.
func (g *rig) laptop() laptopdir.Dir {
	g.t.Helper()
	d, err := laptopdir.Open(g.configPath)
	if err != nil {
		g.t.Fatal(err)
	}
	return d
}

// revoke has the rig's owner revoke key.
func (g *rig) revoke(key ssh.PublicKey) trust.Revocation {
	g.t.Helper()
	r, err := trust.SignRevocation(g.owner, key)
	if err != nil {
		g.t.Fatal(err)
	}
	return r
}

// laptopRevokes adds rs to the laptop's revocations.
func (g *rig) laptopRevokes(rs ...trust.Revocation) {
	g.t.Helper()
	err := g.laptop().UpdateRevocations(func(revs *trust.Revocations) error {
		_, err := revs.Merge(rs)
		return err
	})
	if err != nil {
		g.t.Fatal(err)
	}
}

func (g *rig) laptopRevocations() *trust.Revocations {
	g.t.Helper()
	revs, err := g.laptop().Revocations()
	if err != nil {
		g.t.Fatal(err)
	}
	return revs
}

// serveHostCertAged serves the runner with a host certificate for its pinned
// host key, signed age ago by a day key made then.
func (g *rig) serveHostCertAged(age time.Duration) *ssh.Certificate {
	g.t.Helper()
	then := time.Now().Add(-age)
	oldDay, _, err := trust.NewDayKey(g.owner, then)
	if err != nil {
		g.t.Fatal(err)
	}
	cert, err := oldDay.SignHost(g.hostKey.PublicKey(), runnerName, trust.RoleRunner, then)
	if err != nil {
		g.t.Fatal(err)
	}
	g.restartSSH(func() { g.hostCert = cert })
	return cert
}

// signHost is an Options.SignHost that signs with the rig's current day key.
func (g *rig) signHost(k ssh.PublicKey, name string, role trust.Role) (*ssh.Certificate, error) {
	return g.day.SignHost(k, name, role, time.Now())
}

// addScriptedRunner serves, under name, an SSH server with a valid host
// certificate that admits any client and answers trust-sync with reply (or,
// when reply is nil, never answers it) and every other command with nothing. It stands for a runner that sends what a
// real one would not, or that still admits a key whose revocation it holds.
func (g *rig) addScriptedRunner(name string, reply []byte) {
	g.t.Helper()
	g.addSSHServer(name, func(c net.Conn, cfg *ssh.ServerConfig) { serveScripted(c, cfg, reply) })
}

// addScriptedRunnerReplies is addScriptedRunner answering each command in
// replies with its reply (never, when it is nil) and every other command
// with nothing.
func (g *rig) addScriptedRunnerReplies(name string, replies map[string][]byte) {
	g.t.Helper()
	g.addSSHServer(name, func(c net.Conn, cfg *ssh.ServerConfig) { serveScriptedReplies(c, cfg, replies) })
}

// addDeafRunner serves, under name, an SSH server with a valid host
// certificate that admits any client and never answers a request to open a
// session.
func (g *rig) addDeafRunner(name string) {
	g.t.Helper()
	g.addSSHServer(name, func(c net.Conn, cfg *ssh.ServerConfig) {
		defer c.Close()
		sc, _, reqs, err := ssh.NewServerConn(c, cfg)
		if err != nil {
			return
		}
		go ssh.DiscardRequests(reqs)
		sc.Wait()
	})
}

// addSSHServer names, in client.json, a runner called name served by serve on
// loopback with a valid host certificate.
func (g *rig) addSSHServer(name string, serve func(net.Conn, *ssh.ServerConfig)) {
	g.t.Helper()
	g.addSSHServerCertified(name, func(k ssh.PublicKey) *ssh.Certificate {
		cert, err := g.day.SignHost(k, name, trust.RoleRunner, time.Now())
		if err != nil {
			g.t.Fatal(err)
		}
		return cert
	}, serve)
}

// addSSHServerCertified is addSSHServer presenting the host certificate
// certify makes for its new host key.
func (g *rig) addSSHServerCertified(name string, certify func(hostKey ssh.PublicKey) *ssh.Certificate, serve func(net.Conn, *ssh.ServerConfig)) {
	t := g.t
	t.Helper()
	hostKey := newSigner(t)
	cert := certify(hostKey.PublicKey())
	signer, err := ssh.NewCertSigner(cert, hostKey)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &ssh.ServerConfig{
		PublicKeyAuthAlgorithms: []string{ssh.KeyAlgoMLDSA87P384},
		PublicKeyCallback: func(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error) {
			return &ssh.Permissions{}, nil
		},
	}
	cfg.AddHostKey(signer)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go serve(c, cfg)
		}
	}()
	err = g.laptop().UpdateConfig(func(c *laptopdir.Config) error {
		c.Runners[name] = laptopdir.RunnerEntry{
			Address: ln.Addr().String(),
			HostKey: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(hostKey.PublicKey()))),
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func serveScripted(c net.Conn, cfg *ssh.ServerConfig, reply []byte) {
	serveScriptedReplies(c, cfg, map[string][]byte{"trust-sync": reply})
}

func serveScriptedReplies(c net.Conn, cfg *ssh.ServerConfig, replies map[string][]byte) {
	defer c.Close()
	sc, chans, reqs, err := ssh.NewServerConn(c, cfg)
	if err != nil {
		return
	}
	defer sc.Close()
	go ssh.DiscardRequests(reqs)
	for nc := range chans {
		ch, chReqs, err := nc.Accept()
		if err != nil {
			continue
		}
		go func() {
			defer ch.Close()
			for req := range chReqs {
				if req.Type != "exec" {
					req.Reply(false, nil)
					continue
				}
				var p struct{ Command string }
				if err := ssh.Unmarshal(req.Payload, &p); err != nil {
					req.Reply(false, nil)
					return
				}
				req.Reply(true, nil)
				if reply, ok := replies[p.Command]; ok {
					io.Copy(io.Discard, ch)
					if reply == nil {
						sc.Wait()
						return
					}
					ch.Write(reply)
				}
				ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
				return
			}
		}()
	}
}

func lines(s string) int { return strings.Count(s, "\n") }

func TestHybridTrustSync(t *testing.T) {
	g := newRig(t)
	g.owner = trusttest.HybridSigner(t)
	day, _, err := trust.NewDayKey(g.owner, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	g.day = day
	revs := make([]trust.Revocation, trust.MaxRevocations)
	for i := range revs {
		revs[i] = g.revoke(trusttest.HybridSigner(t).PublicKey())
	}
	g.restartSSH(func() {
		g.srvOwner = g.owner.PublicKey()
		g.srvRevocations = revs[:1]
		g.hostKey, g.hostCert = newHostCertFor(t, day, trusttest.HybridSigner(t), runnerName)
	})
	priv, err := ssh.GenerateCompositeKey(ssh.KeyAlgoMLDSA87P384)
	if err != nil {
		t.Fatal(err)
	}
	g.configPath = g.writeClientConfigWithKey(t.TempDir(), nil, priv)
	g.laptopRevokes(revs[1:]...)
	if err := g.client(runnerName).SyncTrust(t.Context()); err != nil {
		t.Fatal(err)
	}
	saved := g.store.savedRevocations()
	if saved == nil || saved.Len() != len(revs) || !bytes.Equal(saved.Marshal(), g.laptopRevocations().Marshal()) {
		t.Fatal("peers did not both save the full hybrid revocation set")
	}
}

func TestHybridHostHandshake(t *testing.T) {
	g := newRig(t)
	g.restartSSH(func() {
		g.hostKey, g.hostCert = newHostCertFor(t, g.day, trusttest.HybridSigner(t), runnerName)
	})
	g.configPath = g.writeClientConfig(t.TempDir(), nil)
	if err := g.client(runnerName).SyncTrust(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestHostKeyMismatchRefused(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	// A valid certificate from the owner's day key, but for a host key other
	// than the one client.json pins.
	g.restartSSH(func() { g.hostKey, g.hostCert = newHostCert(t, g.day, runnerName) })
	err := g.client(runnerName).SyncTrust(context.Background())
	if err == nil || !strings.Contains(err.Error(), `"smaug"`) || !strings.Contains(err.Error(), "pinned") {
		t.Errorf("SyncTrust = %v, want a refusal naming the runner and the pinned key", err)
	}
	if !isPermanent(err) {
		t.Errorf("error %v is not permanent", err)
	}
	if g.dials.Load() != 1 {
		t.Errorf("dialled %d times; a host key mismatch must not be retried", g.dials.Load())
	}
}

// A host certificate that states another role, or none, fails the host
// check: a sink's certificate never passes as a runner's.
func TestHostCertOfAnotherRoleRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		certify func(g *rig, hostKey ssh.PublicKey) *ssh.Certificate
	}{
		{"role sink", func(g *rig, k ssh.PublicKey) *ssh.Certificate {
			cert, err := g.day.SignHost(k, "other", "sink", time.Now())
			if err != nil {
				t.Fatal(err)
			}
			return cert
		}},
		{"no role", func(g *rig, k ssh.PublicKey) *ssh.Certificate {
			cert, err := g.day.SignHost(k, "other", trust.RoleRunner, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			delete(cert.Extensions, trust.ExtRole)
			if err := cert.SignCert(rand.Reader, g.day.Signer); err != nil {
				t.Fatal(err)
			}
			return cert
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t)
			g.addSSHServerCertified("other", func(k ssh.PublicKey) *ssh.Certificate { return tc.certify(g, k) },
				func(c net.Conn, cfg *ssh.ServerConfig) { serveScripted(c, cfg, nil) })
			err := g.client("other").SyncTrust(context.Background())
			if err == nil || !strings.Contains(err.Error(), "host check") || !strings.Contains(err.Error(), "role") {
				t.Errorf("SyncTrust = %v, want a failed host check about the role", err)
			}
			if !isPermanent(err) {
				t.Errorf("error %v is not permanent", err)
			}
			if g.dials.Load() != 1 {
				t.Errorf("dialled %d times; a host certificate of another role must not be retried", g.dials.Load())
			}
		})
	}
}

func TestHostCertFromOldDayKeyAccepted(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	// Its day key was made 6 days ago, so it expired 5 days ago.
	g.serveHostCertAged(6 * 24 * time.Hour)
	if err := g.client(runnerName).SyncTrust(context.Background()); err != nil {
		t.Errorf("SyncTrust = %v", err)
	}
}

func TestExplicitTrustPushAllowsTunnelStartup(t *testing.T) {
	g := newRig(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	want, _ := ctx.Deadline()
	c := g.clientWith(runnerName, Options{Dial: func(ctx context.Context, addr, keyFile string, log io.Writer) (net.Conn, error) {
		if got, _ := ctx.Deadline(); !got.Equal(want) {
			t.Errorf("explicit trust push shortened tunnel deadline by %v", want.Sub(got))
		}
		return g.dial(ctx, addr, keyFile, log)
	}})
	if err := c.SyncTrust(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestSyncTrustOnConnect(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	r1, r2, r3 := g.revoke(newSigner(t).PublicKey()), g.revoke(newSigner(t).PublicKey()), g.revoke(newSigner(t).PublicKey())
	g.restartSSH(func() { g.srvRevocations = []trust.Revocation{r1} })
	g.laptopRevokes(r2)

	if err := g.client(runnerName).SyncTrust(context.Background()); err != nil {
		t.Fatalf("SyncTrust = %v", err)
	}
	laptop, runner := g.laptopRevocations(), g.store.savedRevocations()
	for _, r := range []trust.Revocation{r1, r2} {
		if !laptop.Has(r.Key) {
			t.Errorf("the laptop lacks %s", ssh.FingerprintSHA256(r.Key))
		}
		if runner == nil || !runner.Has(r.Key) {
			t.Errorf("the runner lacks %s", ssh.FingerprintSHA256(r.Key))
		}
	}

	// Any command's connection syncs, not only SyncTrust.
	g.laptopRevokes(r3)
	g.client(runnerName).Status(context.Background(), "r-0123456789abcdef", io.Discard)
	if runner := g.store.savedRevocations(); runner == nil || !runner.Has(r3.Key) || runner.Len() != 3 {
		t.Errorf("after status the runner holds %v, want 3 revocations with r3", runner)
	}
}

func TestSyncFailureOnlyWarns(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	other, _ := newOwnerAndDayKey(t)
	forged, err := trust.SignRevocation(other, g.clientKey)
	if err != nil {
		t.Fatal(err)
	}
	set := trust.NewRevocations(other.PublicKey())
	if _, err := set.Merge([]trust.Revocation{forged}); err != nil {
		t.Fatal(err)
	}
	g.addScriptedRunner("forger", set.Marshal())
	g.laptopRevokes(g.revoke(newSigner(t).PublicKey()))
	revPath := g.laptop().File(laptopdir.RevocationsFile)
	before, err := os.ReadFile(revPath)
	if err != nil {
		t.Fatal(err)
	}

	var warn lockedBuffer
	var out bytes.Buffer
	if err := g.clientWith("forger", Options{Warn: &warn}).Status(context.Background(), "r-0123456789abcdef", &out); err != nil {
		t.Errorf("status = %v; a failed sync must not fail the call", err)
	}
	if lines(warn.String()) != 1 || !strings.Contains(warn.String(), `"forger"`) {
		t.Errorf("warnings %q, want one line naming the runner", warn.String())
	}
	after, err := os.ReadFile(revPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Error("a forged set changed the laptop's revocations")
	}
}

func TestSyncLearnsOwnKeyRevoked(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	set := trust.NewRevocations(g.owner.PublicKey())
	if _, err := set.Merge([]trust.Revocation{g.revoke(g.clientKey)}); err != nil {
		t.Fatal(err)
	}
	g.addScriptedRunner("lenient", set.Marshal())

	var warn lockedBuffer
	if err := g.clientWith("lenient", Options{Warn: &warn}).SyncTrust(context.Background()); err != nil {
		t.Errorf("SyncTrust = %v", err)
	}
	if lines(warn.String()) != 1 || !strings.Contains(warn.String(), "`allmyram rotate-client-key"+g.cfg()+"`") {
		t.Errorf("warnings %q, want one line pointing to rotate-client-key", warn.String())
	}
	if !g.laptopRevocations().Has(g.clientKey) {
		t.Error("the laptop did not keep the revocation of its own key")
	}
	// From now on the laptop refuses its own credential before dialling.
	dials := g.dials.Load()
	_, err := Load(g.configPath, runnerName, Options{Dial: g.dial})
	if err == nil || !strings.Contains(err.Error(), "`allmyram rotate-client-key"+g.cfg()+"`") {
		t.Errorf("Load with a revoked client key = %v, want a pointer to rotate-client-key", err)
	}
	if g.dials.Load() != dials {
		t.Error("Load dialled")
	}
}

func TestAutoRenewUnder10Days(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		left  time.Duration
		renew bool
	}{{9 * 24 * time.Hour, true}, {11 * 24 * time.Hour, false}} {
		t.Run(tc.left.String(), func(t *testing.T) {
			g := newRig(t)
			old := g.serveHostCertAged(trust.HostLifetime - tc.left)
			var warn lockedBuffer
			c := g.clientWith(runnerName, Options{SignHost: g.signHost, Warn: &warn})
			if err := c.SyncTrust(context.Background()); err != nil {
				t.Fatalf("SyncTrust = %v", err)
			}
			saved := g.store.savedHostCerts()
			if !tc.renew {
				if len(saved) != 0 {
					t.Errorf("renewed with %v left", tc.left)
				}
				return
			}
			if len(saved) != 1 || saved[0].ValidBefore <= old.ValidBefore {
				t.Fatalf("runner saved %d host certificates, want one ending later than the old", len(saved))
			}
			if warn.String() != "" {
				t.Errorf("warnings: %q", warn.String())
			}
			// The next connection sees the new certificate and renews nothing.
			if err := c.SyncTrust(context.Background()); err != nil {
				t.Fatalf("second SyncTrust = %v", err)
			}
			if n := len(g.store.savedHostCerts()); n != 1 {
				t.Errorf("runner saved %d host certificates after a second connection, want 1", n)
			}
			if got := readHostExpiry(t, g)[runnerName]; got != int64(saved[0].ValidBefore) {
				t.Errorf("host-expiry.json has %d, want the new certificate's %d", got, saved[0].ValidBefore)
			}
		})
	}
}

func TestRenewFailureOnlyWarns(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	g.serveHostCertAged(trust.HostLifetime - 9*24*time.Hour)
	var warn lockedBuffer
	c := g.clientWith(runnerName, Options{
		SignHost: func(ssh.PublicKey, string, trust.Role) (*ssh.Certificate, error) {
			return nil, errors.New("no day key")
		},
		Warn: &warn,
	})
	if err := c.SyncTrust(context.Background()); err != nil {
		t.Errorf("SyncTrust = %v; a failed renewal must not fail the call", err)
	}
	if lines(warn.String()) != 1 || !strings.Contains(warn.String(), "no day key") {
		t.Errorf("warnings %q, want one line with the reason", warn.String())
	}
	if n := len(g.store.savedHostCerts()); n != 0 {
		t.Errorf("runner saved %d host certificates", n)
	}
}

func readHostExpiry(t *testing.T, g *rig) map[string]int64 {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(filepath.Dir(g.configPath), laptopdir.HostExpiryFile))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]int64
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("host-expiry.json: %v", err)
	}
	return m
}

func TestExpiryCacheBesideConfig(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	before, err := os.ReadFile(g.configPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.client(runnerName).SyncTrust(context.Background()); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(filepath.Dir(g.configPath), laptopdir.HostExpiryFile)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("%s mode %04o, want 0600", path, info.Mode().Perm())
	}
	if got := readHostExpiry(t, g)[runnerName]; got != int64(g.hostCert.ValidBefore) {
		t.Errorf("host-expiry.json has %d for %s, want %d", got, runnerName, g.hostCert.ValidBefore)
	}
	after, err := os.ReadFile(g.configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Error("connecting rewrote client.json")
	}
}

func TestRefusedCertExplained(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	// The runner holds a revocation of the laptop's key; the laptop does not.
	g.restartSSH(func() { g.srvRevocations = []trust.Revocation{g.revoke(g.clientKey)} })
	err := g.client(runnerName).Status(context.Background(), "r-0123456789abcdef", io.Discard)
	if err == nil || !strings.Contains(err.Error(), "`allmyram info"+g.cfg()+"`") || !strings.Contains(err.Error(), "`allmyram rotate-client-key"+g.cfg()+"`") {
		t.Errorf("status with a revoked client key = %v, want pointers to info and rotate-client-key", err)
	}
	if g.dials.Load() != 1 {
		t.Errorf("dialled %d times; a refused certificate must not be retried", g.dials.Load())
	}
}

func TestRelaxHostExpiry(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	g.serveHostCertAged(trust.HostLifetime + 24*time.Hour) // expired a day ago
	err := g.client(runnerName).SyncTrust(context.Background())
	if err == nil || !strings.Contains(err.Error(), "expired") || !strings.Contains(err.Error(), "`allmyram renew"+g.cfg()+" "+runnerName+"`") {
		t.Errorf("SyncTrust against an expired host certificate = %v, want a refusal saying to renew", err)
	}
	if err := g.clientWith(runnerName, Options{RelaxHostExpiry: true}).SyncTrust(context.Background()); err != nil {
		t.Errorf("SyncTrust with RelaxHostExpiry = %v", err)
	}
}

func TestRenewHostCert(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	g.serveHostCertAged(trust.HostLifetime + 24*time.Hour) // expired a day ago
	if err := g.clientWith(runnerName, Options{RelaxHostExpiry: true}).RenewHostCert(context.Background()); err == nil {
		t.Error("RenewHostCert without SignHost succeeded")
	}
	c := g.clientWith(runnerName, Options{RelaxHostExpiry: true, SignHost: g.signHost})
	if err := c.RenewHostCert(context.Background()); err != nil {
		t.Fatalf("RenewHostCert = %v", err)
	}
	if n := len(g.store.savedHostCerts()); n != 1 {
		t.Errorf("runner saved %d host certificates, want exactly 1", n)
	}
	if err := g.client(runnerName).SyncTrust(context.Background()); err != nil {
		t.Errorf("after renewal, a normal connection = %v", err)
	}
}

func TestRenewHostCertWithTimeLeft(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	g.serveHostCertAged(10 * 24 * time.Hour) // 20 days left
	if err := g.clientWith(runnerName, Options{SignHost: g.signHost}).RenewHostCert(context.Background()); err != nil {
		t.Fatalf("RenewHostCert = %v", err)
	}
	if n := len(g.store.savedHostCerts()); n != 1 {
		t.Errorf("runner saved %d host certificates, want 1: asked to renew, it renews however long is left", n)
	}
}

func TestDialDefaultsToThePackageDialer(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	c, err := Load(g.configPath, runnerName, Options{})
	if err != nil {
		t.Fatal(err)
	}
	// TestMain points the default at loopback TCP, as git-ssh's child needs.
	if err := c.SyncTrust(context.Background()); err != nil {
		t.Errorf("SyncTrust through the default dialer = %v", err)
	}
	if g.dials.Load() != 0 {
		t.Error("a client without Options.Dial used the rig's dialer")
	}
}

func TestLoadRequiresPinnedHostKey(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	for name, hostKey := range map[string]string{
		"missing":     "",
		"unparseable": "ssh-ed25519 nope",
		"certificate": strings.TrimSpace(string(ssh.MarshalAuthorizedKey(g.hostCert))),
	} {
		err := g.laptop().UpdateConfig(func(c *laptopdir.Config) error {
			e := c.Runners[runnerName]
			e.HostKey = hostKey
			c.Runners[runnerName] = e
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Load(g.configPath, runnerName, Options{}); err == nil || !strings.Contains(err.Error(), "host_key") {
			t.Errorf("%s host_key: Load = %v, want an error naming host_key", name, err)
		}
	}
}

func TestCancelDuringSyncWarnsNothing(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	g.addScriptedRunner("mute", nil)
	var warn lockedBuffer
	c := g.clientWith("mute", Options{Warn: &warn})
	for name, call := range map[string]func(context.Context) error{
		"SyncTrust": c.SyncTrust,
		"Status":    func(ctx context.Context) error { return c.Status(ctx, "r-0123456789abcdef", io.Discard) },
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		err := call(ctx)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s cut short during the sync = %v, want the context's error", name, err)
		}
	}
	if warn.String() != "" {
		t.Errorf("warnings %q; a sync cut short by the caller is not the runner's fault", warn.String())
	}
}

func TestForcedRenewalReportsSkippedCertificate(t *testing.T) {
	for _, command := range []string{"trust-sync", "sink-record"} {
		t.Run(command, func(t *testing.T) {
			g := newRig(t)
			replies := map[string][]byte{"trust-sync": trust.NewRevocations(g.owner.PublicKey()).Marshal()}
			replies[command] = nil
			g.addScriptedRunnerReplies("slow", replies)
			var warn lockedBuffer
			c := g.clientWith("slow", Options{Warn: &warn, SignHost: g.signHost})
			c.trustTimeout = 200 * time.Millisecond
			err := c.RenewHostCert(t.Context())
			if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "host certificate") {
				t.Fatalf("RenewHostCert = %v, want skipped renewal error", err)
			}
			if lines(warn.String()) != 1 || !strings.Contains(warn.String(), "did not answer "+command) {
				t.Fatalf("unexpected warning %q", warn.String())
			}
		})
	}
}

func TestMuteRunnerExchangeTimesOut(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	g.addScriptedRunner("mute", nil)
	var warn lockedBuffer
	c := g.clientWith("mute", Options{Warn: &warn})
	c.trustTimeout = 100 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Status(ctx, "r-0123456789abcdef", io.Discard); err != nil {
		t.Errorf("status = %v; a runner that never answers the trust exchange must not stop the call", err)
	}
	if lines(warn.String()) != 1 || !strings.Contains(warn.String(), `"mute"`) || !strings.Contains(warn.String(), "did not answer") {
		t.Errorf("warnings %q, want one line saying the runner did not answer", warn.String())
	}

	// SyncTrust reports the timeout instead of warning.
	var warn2 lockedBuffer
	c2 := g.clientWith("mute", Options{Warn: &warn2})
	c2.trustTimeout = 100 * time.Millisecond
	if err := c2.SyncTrust(ctx); err == nil || !strings.Contains(err.Error(), "did not answer") {
		t.Errorf("SyncTrust = %v, want the exchange's timeout", err)
	}
	if warn2.String() != "" {
		t.Errorf("SyncTrust warned %q", warn2.String())
	}
}

func TestDeafRunnerExchangeTimesOut(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	g.addDeafRunner("deaf")
	c := g.clientWith("deaf", Options{})
	c.trustTimeout = 100 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := c.SyncTrust(ctx)
	if ctx.Err() != nil {
		t.Fatalf("SyncTrust waited for the caller's context: %v; opening the session must fall within the exchange's deadline", err)
	}
	if err == nil || !strings.Contains(err.Error(), "did not answer") {
		t.Errorf("SyncTrust = %v, want the exchange's timeout", err)
	}
}

// sinkRecord has the rig's owner sign a record naming a fresh node key at
// signed.
func (g *rig) sinkRecord(signed time.Time) trust.SinkRecord {
	g.t.Helper()
	rec, err := trust.SignSinkRecord(g.owner, signed, key.NewNode().Public())
	if err != nil {
		g.t.Fatal(err)
	}
	return rec
}

// laptopSinkRecord is the sink record the laptop holds, or nil.
func (g *rig) laptopSinkRecord() *trust.SinkRecord {
	g.t.Helper()
	rec, err := g.laptop().ReadSinkRecord(g.owner.PublicKey())
	if err != nil {
		g.t.Fatal(err)
	}
	return rec
}

func (g *rig) laptopHoldsSinkRecord(rec trust.SinkRecord) {
	g.t.Helper()
	if err := g.laptop().UpdateSinkRecord(g.owner.PublicKey(), func(*trust.SinkRecord) (*trust.SinkRecord, error) { return &rec, nil }); err != nil {
		g.t.Fatal(err)
	}
}

func sameRecord(a, b *trust.SinkRecord) bool {
	return a != nil && b != nil && bytes.Equal(a.Marshal(), b.Marshal())
}

func TestExchangeDeliversSinkRecord(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	rec := g.sinkRecord(time.Now())
	g.laptopHoldsSinkRecord(rec)
	var warn lockedBuffer
	if err := g.clientWith(runnerName, Options{Warn: &warn}).SyncTrust(context.Background()); err != nil {
		t.Fatalf("SyncTrust = %v", err)
	}
	saved := g.store.savedSinkRecords()
	if len(saved) != 1 || !sameRecord(&saved[0], &rec) {
		t.Errorf("the runner saved %d records, want the laptop's", len(saved))
	}
	if !sameRecord(g.laptopSinkRecord(), &rec) {
		t.Error("the laptop's record changed")
	}
	if warn.String() != "" {
		t.Errorf("warnings: %q", warn.String())
	}
}

func TestLaptopAdoptsNewerSinkRecord(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	at := time.Now()
	older, newer := g.sinkRecord(at.Add(-time.Hour)), g.sinkRecord(at)
	g.laptopHoldsSinkRecord(older)
	g.restartSSH(func() { g.srvSinkRecord = &newer })
	if err := g.client(runnerName).SyncTrust(context.Background()); err != nil {
		t.Fatalf("SyncTrust = %v", err)
	}
	if !sameRecord(g.laptopSinkRecord(), &newer) {
		t.Error("the laptop did not adopt the runner's newer record")
	}
	if saved := g.store.savedSinkRecords(); len(saved) != 0 {
		t.Errorf("the runner saved %d records; it should keep its own", len(saved))
	}
	fi, err := os.Stat(g.laptop().File(laptopdir.SinkRecordFile))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("the laptop's sink record is %v, want 0600", fi.Mode().Perm())
	}
}

func TestLaptopWithoutSinkRecordAdoptsRunners(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	rec := g.sinkRecord(time.Now())
	g.restartSSH(func() { g.srvSinkRecord = &rec })
	if err := g.client(runnerName).SyncTrust(context.Background()); err != nil {
		t.Fatalf("SyncTrust = %v", err)
	}
	if !sameRecord(g.laptopSinkRecord(), &rec) {
		t.Error("the laptop did not adopt the runner's record")
	}
}

func TestNoSinkRecordAnywhere(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	if err := g.client(runnerName).SyncTrust(context.Background()); err != nil {
		t.Fatalf("SyncTrust = %v", err)
	}
	if g.laptopSinkRecord() != nil {
		t.Error("the laptop holds a sink record")
	}
	if _, err := os.Stat(g.laptop().File(laptopdir.SinkRecordFile)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the laptop wrote a sink record file: %v", err)
	}
}

// A member without the sink-record command, such as a sink, is skipped
// without a warning.
func TestSinkRecordSkippedWhereUnknown(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	rec := g.sinkRecord(time.Now())
	g.laptopHoldsSinkRecord(rec)
	g.restartSSH(func() { g.srvNoSinkRecord = true })
	var warn lockedBuffer
	c := g.clientWith(runnerName, Options{Warn: &warn})
	if err := c.SyncTrust(context.Background()); err != nil {
		t.Errorf("SyncTrust = %v", err)
	}
	var out bytes.Buffer
	if err := c.Status(context.Background(), "r-0123456789abcdef", &out); err == nil || !strings.Contains(err.Error(), "no run r-0123456789abcdef") {
		t.Errorf("status of an unknown run: %v", err)
	}
	if warn.String() != "" {
		t.Errorf("warnings: %q", warn.String())
	}
	if !sameRecord(g.laptopSinkRecord(), &rec) {
		t.Error("the laptop's record changed")
	}
}

func TestForgedSinkRecordRefused(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	other, _ := newOwnerAndDayKey(t)
	forged, err := trust.SignSinkRecord(other, time.Now(), key.NewNode().Public())
	if err != nil {
		t.Fatal(err)
	}
	ours := g.sinkRecord(time.Now().Add(-time.Hour))
	g.laptopHoldsSinkRecord(ours)
	g.addScriptedRunnerReplies("forger", map[string][]byte{
		"trust-sync":  trust.NewRevocations(g.owner.PublicKey()).Marshal(),
		"sink-record": forged.Marshal(),
	})
	var warn lockedBuffer
	err = g.clientWith("forger", Options{Warn: &warn}).SyncTrust(context.Background())
	var sinkErr *SinkRecordError
	if !errors.As(err, &sinkErr) || !strings.Contains(err.Error(), "sink record") {
		t.Errorf("SyncTrust = %v, want a *SinkRecordError", err)
	}
	if !sameRecord(g.laptopSinkRecord(), &ours) {
		t.Error("a forged record replaced the laptop's")
	}
	if warn.String() != "" {
		t.Errorf("warnings: %q", warn.String())
	}

	// On any other command's connection it is one warning, not a failure.
	var out bytes.Buffer
	if err := g.clientWith("forger", Options{Warn: &warn}).Status(context.Background(), "r-0123456789abcdef", &out); err != nil {
		t.Errorf("status = %v; a failed sink record exchange must not fail the call", err)
	}
	if lines(warn.String()) != 1 || !strings.Contains(warn.String(), `"forger"`) || !strings.Contains(warn.String(), "sink record") {
		t.Errorf("warnings %q, want one line naming the runner and the sink record", warn.String())
	}
}

// A laptop sink record that cannot be read is warned about, not sent, and
// replaced by the runner's.
func TestUnreadableLaptopSinkRecordRepaired(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	rec := g.sinkRecord(time.Now())
	g.restartSSH(func() { g.srvSinkRecord = &rec })
	if err := os.WriteFile(g.laptop().File(laptopdir.SinkRecordFile), []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	var warn lockedBuffer
	if err := g.clientWith(runnerName, Options{Warn: &warn}).SyncTrust(context.Background()); err != nil {
		t.Fatalf("SyncTrust = %v", err)
	}
	if lines(warn.String()) != 1 || !strings.Contains(warn.String(), "could not read the laptop's sink record") {
		t.Errorf("warnings %q, want one about the unreadable record", warn.String())
	}
	if !sameRecord(g.laptopSinkRecord(), &rec) {
		t.Error("the laptop did not adopt the runner's record")
	}
	if saved := g.store.savedSinkRecords(); len(saved) != 0 {
		t.Errorf("the runner saved %d records; nothing was sent", len(saved))
	}
}

// A revocation swap that fails is returned as it is, with a failed sink
// record swap on the same connection only warned about.
func TestRevocationFailureOutranksSinkRecord(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	other, _ := newOwnerAndDayKey(t)
	forgedRec, err := trust.SignSinkRecord(other, time.Now(), key.NewNode().Public())
	if err != nil {
		t.Fatal(err)
	}
	g.addScriptedRunnerReplies("forger", map[string][]byte{
		"trust-sync":  []byte("garbage"),
		"sink-record": forgedRec.Marshal(),
	})
	var warn lockedBuffer
	err = g.clientWith("forger", Options{Warn: &warn}).SyncTrust(context.Background())
	var sinkErr *SinkRecordError
	if err == nil || errors.As(err, &sinkErr) || !strings.Contains(err.Error(), "revocations") {
		t.Errorf("SyncTrust = %v, want the failed revocation swap", err)
	}
	if lines(warn.String()) != 1 || !strings.Contains(warn.String(), "sink record") {
		t.Errorf("warnings %q, want one about the sink record", warn.String())
	}
}

// A sink's pinned host key and missing tailcat identity are reported in
// words that fit a sink as well as a runner.
func TestSharedErrorsDoNotCallASinkARunner(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	for name, line := range map[string]string{
		"missing":     "",
		"certificate": strings.TrimSpace(string(ssh.MarshalAuthorizedKey(g.hostCert))),
	} {
		_, err := parseHostKey(line)
		if err == nil || strings.Contains(err.Error(), "runner") {
			t.Errorf("parseHostKey(%s) = %v, want an error that does not say runner", name, err)
		}
	}
	msg := missingTailcatKey("/x/tailcat.json", "/x/client.json").Error()
	if !strings.Contains(msg, "runner and sink") || !strings.Contains(msg, "invite --config /x/client.json --sink") {
		t.Errorf("missingTailcatKey = %q, want it to cover sinks too", msg)
	}
}

// A warning keeps the spaces in a command it quotes, where a config path may
// have two in a row, and puts a multi-line error on one line.
func TestWarnIfKeepsSpacesInQuotedCommands(t *testing.T) {
	t.Parallel()
	var warn lockedBuffer
	c := &Client{name: runnerName, configPath: "/srv/my  laptop/client.json", warn: &warn}
	c.warnIf(fmt.Errorf("the key is revoked;\n  run `%s`\n", c.command("rotate-client-key")))
	want := "run `allmyram rotate-client-key --config '/srv/my  laptop/client.json'`\n"
	if lines(warn.String()) != 1 || !strings.HasSuffix(warn.String(), want) || strings.Contains(warn.String(), ";  ") {
		t.Errorf("warning %q, want one line ending %q", warn.String(), want)
	}
}
