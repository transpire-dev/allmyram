// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package sshsrv

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"tailscale.com/types/key"

	"allmyram.org/internal/trust"
	"allmyram.org/internal/trust/trusttest"
)

// pastDayKey is a moment after the rig's day key, and so every client
// certificate it signed, has expired.
func (r *rig) pastDayKey() time.Time {
	return time.Unix(int64(r.day.Cert.ValidBefore), 0).Add(time.Second)
}

// revocationsHeld returns the server's revocation set, marshalled.
func (r *rig) revocationsHeld() []byte {
	r.srv.mu.Lock()
	defer r.srv.mu.Unlock()
	return r.srv.revoked.Marshal()
}

func TestRevocationClosesOpenConnection(t *testing.T) {
	r := newRig(t)
	auth, key := r.client()
	c := r.mustConnect(auth)
	r.startBlock(c)

	added, err := r.srv.AddRevocations([]trust.Revocation{r.revocation(key)})
	if err != nil || added != 1 {
		t.Fatalf("AddRevocations = %d, %v", added, err)
	}
	r.waitCancelled(time.Second, "the key was revoked")

	if c, err := r.connect(trust.ClientPrincipal, auth); err == nil {
		c.Close()
		t.Error("a new connection with the revoked key was accepted")
	}
	revs, _ := r.store.saved()
	if len(revs) != 1 || !bytes.Equal(revs[0], r.revocationsHeld()) {
		t.Errorf("store saw %d sets, want the one holding the revocation", len(revs))
	}

	// Adding it again changes nothing and saves nothing.
	if added, err := r.srv.AddRevocations([]trust.Revocation{r.revocation(key)}); err != nil || added != 0 {
		t.Errorf("re-adding: %d, %v", added, err)
	}
	if revs, _ := r.store.saved(); len(revs) != 1 {
		t.Errorf("store saved %d times, want 1", len(revs))
	}
	if !strings.Contains(r.log.String(), "revoked") {
		t.Errorf("closing was not logged:\n%s", r.log)
	}
}

func TestOnRevokedGetsAddedKeys(t *testing.T) {
	var mu sync.Mutex
	var calls [][]ssh.PublicKey
	r := newRigConfig(t, func(_ *rig, cfg *Config) {
		cfg.OnRevoked = func(keys []ssh.PublicKey) {
			mu.Lock()
			defer mu.Unlock()
			calls = append(calls, keys)
		}
	}, nil)
	_, first := r.client()
	_, second := r.client()
	if _, err := r.srv.AddRevocations([]trust.Revocation{r.revocation(first)}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	calls = nil
	mu.Unlock()

	added, err := r.srv.AddRevocations([]trust.Revocation{r.revocation(first), r.revocation(second)})
	if err != nil || added != 1 {
		t.Fatalf("AddRevocations = %d, %v", added, err)
	}
	mu.Lock()
	if len(calls) != 1 || len(calls[0]) != 1 || !bytes.Equal(calls[0][0].Marshal(), second.Marshal()) {
		t.Errorf("OnRevoked calls = %v, want one call with only the new key", calls)
	}
	calls = nil
	mu.Unlock()

	if added, err := r.srv.AddRevocations([]trust.Revocation{r.revocation(second)}); err != nil || added != 0 {
		t.Fatalf("re-adding: %d, %v", added, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 0 {
		t.Errorf("OnRevoked called %d times for nothing added", len(calls))
	}
}

func TestRevocationLeavesOtherConnections(t *testing.T) {
	r := newRig(t)
	auth, _ := r.client()
	c := r.mustConnect(auth)
	_, other := r.client()
	if _, err := r.srv.AddRevocations([]trust.Revocation{r.revocation(other)}); err != nil {
		t.Fatal(err)
	}
	if out, _, status := run(t, c, "echo-args still here"); out != "still here" || status != 0 {
		t.Errorf("after revoking another key: out=%q status=%d", out, status)
	}
}

func TestExpiryClosesOpenConnection(t *testing.T) {
	r := newRigWith(t, func(s *Server) { s.expiryCheckEvery = 10 * time.Millisecond })
	auth, _ := r.client()
	c := r.mustConnect(auth)
	r.startBlock(c)

	r.clock.Set(r.pastDayKey())
	r.waitCancelled(5*time.Second, "the certificate expired")
	closed := make(chan error, 1)
	go func() { closed <- c.Wait() }()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("the connection stayed open")
	}
	if !strings.Contains(r.log.String(), "expired") {
		t.Errorf("closing was not logged:\n%s", r.log)
	}
}

func TestNewChannelAfterExpiryRefused(t *testing.T) {
	r := newRig(t) // the ticker, every 30 s, does not fire during the test
	auth, _ := r.client()
	c := r.mustConnect(auth)
	if _, _, status := run(t, c, "echo-args ok"); status != 0 {
		t.Fatalf("status %d before expiry", status)
	}
	r.clock.Set(r.pastDayKey())
	if sess, err := c.NewSession(); err == nil {
		sess.Close()
		t.Error("a new session was opened after the certificate expired")
	}
}

func TestExecAfterExpiryRefused(t *testing.T) {
	r := newRig(t) // the ticker, every 30 s, does not fire during the test
	auth, _ := r.client()
	c := r.mustConnect(auth)
	sess, err := c.NewSession() // opened while the certificate is valid
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	var out bytes.Buffer
	sess.Stdout = &out
	r.clock.Set(r.pastDayKey())
	if err := sess.Run("echo-args ran"); err == nil {
		t.Error("a command ran on a channel opened before the certificate expired")
	}
	if out.Len() != 0 {
		t.Errorf("the command produced output %q", out.String())
	}
}

func TestNewServerRefusesOtherOwnersRevocations(t *testing.T) {
	owner := newOwner(t)
	day := newDayKey(t, owner, time.Now())
	hostKey := trusttest.Ed25519Signer(t)
	hostCert, err := day.SignHost(hostKey.PublicKey(), runnerName, trust.RoleRunner, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	_, err = NewServer(Config{
		Role: trust.RoleRunner, Name: runnerName, Owner: owner.PublicKey(), HostKey: hostKey, HostCert: hostCert,
		Revocations: trust.NewRevocations(newOwner(t).PublicKey()), Store: &memStore{},
	})
	if err == nil || !strings.Contains(err.Error(), "owner") {
		t.Errorf("NewServer with another owner's revocations: %v", err)
	}
}

func TestRegisterRechecksRevocation(t *testing.T) {
	r := newRig(t)
	_, key := r.client()
	expires := time.Now().Add(time.Hour)
	_, cancel := context.WithCancel(context.Background())
	defer cancel()

	// The key passed authentication, then was revoked before registering.
	if _, err := r.srv.AddRevocations([]trust.Revocation{r.revocation(key)}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.srv.register(key, expires, cancel); err == nil {
		t.Error("register accepted a revoked key")
	}

	_, fresh := r.client()
	if _, err := r.srv.register(fresh, time.Now().Add(-time.Second), cancel); err == nil {
		t.Error("register accepted an expired certificate")
	}
	lc, err := r.srv.register(fresh, expires, cancel)
	if err != nil {
		t.Fatalf("register refused a good key: %v", err)
	}
	r.srv.deregister(lc)
	r.srv.mu.Lock()
	n, ticking := len(r.srv.conns), r.srv.stopExpiryCheck != nil
	r.srv.mu.Unlock()
	if n != 0 || ticking {
		t.Errorf("after deregister: %d connections, expiry check running %v", n, ticking)
	}
}

func TestTrustSyncUnion(t *testing.T) {
	r := newRig(t)
	_, a := r.client()
	_, b := r.client()
	if _, err := r.srv.AddRevocations([]trust.Revocation{r.revocation(a)}); err != nil {
		t.Fatal(err)
	}
	mine := trust.NewRevocations(r.owner.PublicKey())
	if _, err := mine.Merge([]trust.Revocation{r.revocation(b)}); err != nil {
		t.Fatal(err)
	}

	auth, _ := r.client()
	c := r.mustConnect(auth)
	out, stderr, status := runIn(t, c, "trust-sync", mine.Marshal())
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	got, err := trust.ParseRevocations(r.owner.PublicKey(), []byte(out))
	if err != nil {
		t.Fatal(err)
	}
	if got.Len() != 2 || !got.Has(a) || !got.Has(b) {
		t.Errorf("reply holds %d revocations, want {A, B}", got.Len())
	}
	revs, _ := r.store.saved()
	if len(revs) != 2 || !bytes.Equal(revs[1], got.Marshal()) {
		t.Errorf("store did not last save {A, B} (%d saves)", len(revs))
	}
}

func TestTrustSyncRejectsForged(t *testing.T) {
	r := newRig(t)
	_, a := r.client()
	impostor := trusttest.Ed25519Signer(t)
	forged := trust.NewRevocations(impostor.PublicKey())
	rev, err := trust.SignRevocation(impostor, a)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := forged.Merge([]trust.Revocation{rev}); err != nil {
		t.Fatal(err)
	}
	before := r.revocationsHeld()

	auth, _ := r.client()
	c := r.mustConnect(auth)
	if _, _, status := runIn(t, c, "trust-sync", forged.Marshal()); status != 1 {
		t.Errorf("status %d, want 1", status)
	}
	if revs, _ := r.store.saved(); len(revs) != 0 {
		t.Errorf("store saved %d times", len(revs))
	}
	if !bytes.Equal(r.revocationsHeld(), before) {
		t.Error("the revocation set changed")
	}
}

func TestTrustRequestLimits(t *testing.T) {
	r := newSinkRig(t, nil)
	auth, _ := r.client()
	c := r.mustConnect(auth)
	for _, tc := range []struct {
		cmd        string
		limit      int
		parseError string
	}{
		{"trust-sync", trust.MaxRevocationBytes, "parse revocations"},
		{"renew-host-cert", maxHostCertBytes, "parse the host certificate"},
		{"sink-record", trust.MaxSinkRecordBytes, "parse sink record"},
	} {
		_, stderr, status := runIn(t, c, tc.cmd, make([]byte, tc.limit))
		if status != 1 || !strings.Contains(stderr, tc.parseError) {
			t.Errorf("%s at limit: status=%d stderr=%q", tc.cmd, status, stderr)
		}
		_, stderr, status = runIn(t, c, tc.cmd, make([]byte, tc.limit+1))
		if status != 1 || !strings.Contains(stderr, fmt.Sprintf("message is larger than %d bytes", tc.limit)) {
			t.Errorf("%s above limit: status=%d stderr=%q", tc.cmd, status, stderr)
		}
	}
}

// currentHostCert returns the certificate the server presents.
func (r *rig) currentHostCert() *ssh.Certificate {
	r.srv.mu.Lock()
	defer r.srv.mu.Unlock()
	return r.srv.hostCert
}

func TestRenewHostCert(t *testing.T) {
	r := newRig(t)
	now := time.Now()
	original := r.currentHostCert()

	refused := map[string]*ssh.Certificate{}
	sign := func(day trust.DayKey, key ssh.PublicKey, at time.Time) *ssh.Certificate {
		cert, err := day.SignHost(key, runnerName, trust.RoleRunner, at)
		if err != nil {
			t.Fatal(err)
		}
		return cert
	}
	refused["earlier end"] = sign(r.day, r.hostKey.PublicKey(), now.Add(-3*time.Hour))
	// Valid by every host-certificate rule, ending later than the current
	// one, but its day key has expired.
	oldDay := newDayKey(t, r.owner, now.Add(-25*time.Hour))
	refused["expired day key"] = sign(oldDay, r.hostKey.PublicKey(), now.Add(-61*time.Minute))
	refused["another host key"] = sign(r.day, trusttest.Ed25519Signer(t).PublicKey(), now)
	for name, cert := range refused {
		if err := r.srv.RenewHostCert(cert); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, saved := r.store.saved(); len(saved) != 0 {
		t.Errorf("store saved %d refused certificates", len(saved))
	}
	if !bytes.Equal(r.currentHostCert().Marshal(), original.Marshal()) {
		t.Error("a refused certificate replaced the current one")
	}

	// The renew-host-cert command refuses the same way.
	auth, _ := r.client()
	c := r.mustConnect(auth)
	if _, _, status := runIn(t, c, "renew-host-cert", ssh.MarshalAuthorizedKey(refused["earlier end"])); status != 1 {
		t.Errorf("renew-host-cert with an earlier end: status %d, want 1", status)
	}
	if _, _, status := runIn(t, c, "renew-host-cert", []byte("not a key\n")); status != 1 {
		t.Errorf("renew-host-cert with garbage: status %d, want 1", status)
	}

	later := sign(r.day, r.hostKey.PublicKey(), now)
	if _, stderr, status := runIn(t, c, "renew-host-cert", ssh.MarshalAuthorizedKey(later)); status != 0 {
		t.Fatalf("renew-host-cert: status %d: %s", status, stderr)
	}
	if _, saved := r.store.saved(); len(saved) != 1 || !bytes.Equal(saved[0].Marshal(), later.Marshal()) {
		t.Errorf("store did not save the new certificate")
	}
	var seen *ssh.Certificate
	c2, err := r.dial(runnerName, trust.ClientPrincipal, auth, &seen)
	if err != nil {
		t.Fatal(err)
	}
	c2.Close()
	if seen == nil || !bytes.Equal(seen.Marshal(), later.Marshal()) {
		t.Error("the next connection did not present the new certificate")
	}
}

func TestBuiltinCommandNamesReserved(t *testing.T) {
	owner := newOwner(t)
	day := newDayKey(t, owner, time.Now())
	hostKey := trusttest.Ed25519Signer(t)
	hostCert, err := day.SignHost(hostKey.PublicKey(), runnerName, trust.RoleRunner, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"trust-sync", "renew-host-cert", "sink-record"} {
		_, err := NewServer(Config{
			Role: trust.RoleRunner, Name: runnerName, Owner: owner.PublicKey(), HostKey: hostKey, HostCert: hostCert,
			Revocations: trust.NewRevocations(owner.PublicKey()), Store: &memStore{},
			OnSinkRecord: func(trust.SinkRecord) {},
			Commands:     map[string]Handler{name: func(context.Context, Session) error { return nil }},
		})
		if err == nil {
			t.Errorf("a command named %q was accepted", name)
		}
	}
}

func TestNewServerHostCert(t *testing.T) {
	owner := newOwner(t)
	hostKey := trusttest.Ed25519Signer(t)
	config := func(cert *ssh.Certificate, log *syncBuffer) Config {
		return Config{
			Role: trust.RoleRunner, Name: runnerName, Owner: owner.PublicKey(), HostKey: hostKey, HostCert: cert,
			Revocations: trust.NewRevocations(owner.PublicKey()), Store: &memStore{},
			Log: slog.New(slog.NewTextHandler(log, nil)),
		}
	}

	// An expired certificate is kept, so `renew` can reach the runner, with
	// a warning.
	long := time.Now().Add(-40 * 24 * time.Hour)
	oldDay := newDayKey(t, owner, long)
	expired, err := oldDay.SignHost(hostKey.PublicKey(), runnerName, trust.RoleRunner, long)
	if err != nil {
		t.Fatal(err)
	}
	var log syncBuffer
	if _, err := NewServer(config(expired, &log)); err != nil {
		t.Errorf("expired certificate refused: %v", err)
	}
	if !strings.Contains(log.String(), "level=WARN") || !strings.Contains(log.String(), "expired") {
		t.Errorf("no warning about the expired certificate:\n%s", log.String())
	}

	day := newDayKey(t, owner, time.Now())
	otherKey, err := day.SignHost(trusttest.Ed25519Signer(t).PublicKey(), runnerName, trust.RoleRunner, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	otherName, err := day.SignHost(hostKey.PublicKey(), "runner-2", trust.RoleRunner, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for name, cert := range map[string]*ssh.Certificate{"another host key": otherKey, "another name": otherName} {
		if _, err := NewServer(config(cert, &syncBuffer{})); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// The server checks its host certificate, and every renewal, against the
// role it is given, which is required.
func TestNewServerHostCertRole(t *testing.T) {
	owner := newOwner(t)
	day := newDayKey(t, owner, time.Now())
	hostKey := trusttest.Ed25519Signer(t)
	sign := func(role trust.Role, at time.Time) *ssh.Certificate {
		t.Helper()
		cert, err := day.SignHost(hostKey.PublicKey(), "collector", role, at)
		if err != nil {
			t.Fatal(err)
		}
		return cert
	}
	config := func(role trust.Role, cert *ssh.Certificate) Config {
		return Config{
			Role: role, Name: "collector", Owner: owner.PublicKey(), HostKey: hostKey, HostCert: cert,
			Revocations: trust.NewRevocations(owner.PublicKey()), Store: &memStore{},
		}
	}
	sinkCert := sign(trust.RoleSink, time.Now())
	if _, err := NewServer(config("", sinkCert)); err == nil || !strings.Contains(err.Error(), "Role") {
		t.Errorf("NewServer without a role: %v, want an error naming Role", err)
	}
	if _, err := NewServer(config(trust.RoleRunner, sinkCert)); err == nil {
		t.Error("a runner server accepted a sink's host certificate")
	}
	srv, err := NewServer(config(trust.RoleSink, sinkCert))
	if err != nil {
		t.Fatalf("a sink server with a sink's host certificate: %v", err)
	}
	if err := srv.RenewHostCert(sign(trust.RoleRunner, time.Now().Add(time.Minute))); err == nil {
		t.Error("a sink server took a runner's host certificate as a renewal")
	}
	if err := srv.RenewHostCert(sign(trust.RoleSink, time.Now().Add(time.Minute))); err != nil {
		t.Errorf("a sink server refused a sink's renewal: %v", err)
	}
}

// sinkRig is a rig whose server takes sink records, starting with the one
// held makes from the rig's owner (nil: none), and records each one it passes
// to OnSinkRecord.
type sinkRig struct {
	*rig
	mu       sync.Mutex
	accepted []trust.SinkRecord
}

func newSinkRig(t *testing.T, held func(owner ssh.Signer) *trust.SinkRecord) *sinkRig {
	t.Helper()
	g := &sinkRig{}
	g.rig = newRigConfig(t, func(r *rig, c *Config) {
		if held != nil {
			c.SinkRecord = held(r.owner)
		}
		c.OnSinkRecord = func(rec trust.SinkRecord) {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.accepted = append(g.accepted, rec)
		}
	}, nil)
	return g
}

func (g *sinkRig) passed() []trust.SinkRecord {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]trust.SinkRecord(nil), g.accepted...)
}

// sinkRecord has signer sign a record naming a fresh node key at signed.
func sinkRecord(t *testing.T, signer ssh.Signer, signed time.Time) trust.SinkRecord {
	t.Helper()
	rec, err := trust.SignSinkRecord(signer, signed, key.NewNode().Public())
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

// sameRecords reports whether got and want hold the same records in order.
func sameRecords(got, want []trust.SinkRecord) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if !bytes.Equal(got[i].Marshal(), want[i].Marshal()) {
			return false
		}
	}
	return true
}

func TestSinkRecordKeepsNewer(t *testing.T) {
	g := newSinkRig(t, nil)
	auth, _ := g.client()
	c := g.mustConnect(auth)
	at := time.Now().Truncate(time.Second)
	first := sinkRecord(t, g.owner, at)
	later := sinkRecord(t, g.owner, at.Add(time.Hour))
	sameTime := sinkRecord(t, g.owner, at.Add(time.Hour))

	steps := []struct {
		name  string
		send  []byte
		reply []byte // the held record, marshalled
		saved []trust.SinkRecord
	}{
		{"nothing held, nothing sent", nil, nil, nil},
		{"the first record", first.Marshal(), first.Marshal(), []trust.SinkRecord{first}},
		{"a newer record", later.Marshal(), later.Marshal(), []trust.SinkRecord{first, later}},
		{"an older record", first.Marshal(), later.Marshal(), []trust.SinkRecord{first, later}},
		{"one signed at the same time", sameTime.Marshal(), later.Marshal(), []trust.SinkRecord{first, later}},
		{"nothing sent", nil, later.Marshal(), []trust.SinkRecord{first, later}},
	}
	for _, step := range steps {
		out, stderr, status := runIn(t, c, "sink-record", step.send)
		if status != 0 {
			t.Fatalf("%s: status %d: %s", step.name, status, stderr)
		}
		if out != string(step.reply) {
			t.Errorf("%s: the reply is not the held record", step.name)
		}
		if !sameRecords(g.store.savedSinkRecords(), step.saved) {
			t.Errorf("%s: saved %d records, want %d", step.name, len(g.store.savedSinkRecords()), len(step.saved))
		}
		if !sameRecords(g.passed(), step.saved) {
			t.Errorf("%s: passed %d records to OnSinkRecord, want %d", step.name, len(g.passed()), len(step.saved))
		}
	}
}

func TestSinkRecordHeldAtStart(t *testing.T) {
	at := time.Now().Truncate(time.Second)
	var held trust.SinkRecord
	g := newSinkRig(t, func(owner ssh.Signer) *trust.SinkRecord {
		held = sinkRecord(t, owner, at)
		return &held
	})
	auth, _ := g.client()
	c := g.mustConnect(auth)
	if out, stderr, status := run(t, c, "sink-record"); status != 0 || out != string(held.Marshal()) {
		t.Errorf("status %d (%s); the reply is not the record held at start", status, stderr)
	}
	older := sinkRecord(t, g.owner, at.Add(-time.Hour))
	if out, _, status := runIn(t, c, "sink-record", older.Marshal()); status != 0 || out != string(held.Marshal()) {
		t.Errorf("after an older record: status %d, the reply is not the record held at start", status)
	}
	if n := len(g.store.savedSinkRecords()); n != 0 {
		t.Errorf("saved %d records", n)
	}
}

func TestSinkRecordOtherOwnerRefused(t *testing.T) {
	g := newSinkRig(t, nil)
	auth, _ := g.client()
	c := g.mustConnect(auth)
	forged := sinkRecord(t, newOwner(t), time.Now())
	for name, send := range map[string][]byte{"another owner's record": forged.Marshal(), "garbage": []byte("not a record")} {
		if _, _, status := runIn(t, c, "sink-record", send); status != 1 {
			t.Errorf("%s: status %d, want 1", name, status)
		}
	}
	if n := len(g.store.savedSinkRecords()); n != 0 {
		t.Errorf("saved %d records", n)
	}
	if n := len(g.passed()); n != 0 {
		t.Errorf("passed %d records to OnSinkRecord", n)
	}
	if out, _, _ := run(t, c, "sink-record"); out != "" {
		t.Error("a refused record is held")
	}
}

func TestSinkRecordNotOfferedWithoutCallback(t *testing.T) {
	r := newRig(t)
	auth, _ := r.client()
	c := r.mustConnect(auth)
	rec := sinkRecord(t, r.owner, time.Now())
	if _, _, status := runIn(t, c, "sink-record", rec.Marshal()); status != 127 {
		t.Errorf("status %d, want 127", status)
	}
	if n := len(r.store.savedSinkRecords()); n != 0 {
		t.Errorf("saved %d records", n)
	}
}
