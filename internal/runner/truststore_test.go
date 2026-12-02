// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"tailscale.com/types/key"

	"allmyram.org/internal/trust"
	"allmyram.org/internal/trust/trusttest"
)

func nodeKeyText(t *testing.T) string {
	t.Helper()
	b, err := key.NewNode().Public().MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// validTrustFile is a trust file that passes Validate.
func validTrustFile(t *testing.T) TrustFile {
	t.Helper()
	owner := trusttest.Ed25519Signer(t).PublicKey()
	return TrustFile{
		OwnerPublicKey:         string(ssh.MarshalAuthorizedKey(owner)),
		Allowed:                []string{nodeKeyText(t)},
		EgressCheckTailnetPeer: "100.80.88.77",
	}
}

func writeTrustFile(t *testing.T, dir string, tf TrustFile) string {
	t.Helper()
	b, err := json.Marshal(tf)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "trust.json")
	if err := os.WriteFile(p, b, 0o640); err != nil {
		t.Fatal(err)
	}
	return p
}

// writeRunnerJSON writes a runner.json for the trust file at trustPath, with
// extra JSON members appended.
func writeRunnerJSON(t *testing.T, dir, trustPath, extra string) string {
	t.Helper()
	body := `{"name":"smaug","state_dir":"/s","repo_dir":"/r","staging_root":"/st","workspace_root":"/ws","warden_socket":"/h.sock",
		"trust_file":"` + trustPath + `","host_key":"/hk"` + extra + `}`
	p := filepath.Join(dir, "runner.json")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadConfigReadsTrustFile(t *testing.T) {
	dir := t.TempDir()
	tf := validTrustFile(t)
	cfg, err := LoadConfig(writeRunnerJSON(t, dir, writeTrustFile(t, dir, tf), ""))
	if err != nil {
		t.Fatal(err)
	}
	want, _, _, _, _ := ssh.ParseAuthorizedKey([]byte(tf.OwnerPublicKey))
	if cfg.Owner == nil || string(cfg.Owner.Marshal()) != string(want.Marshal()) {
		t.Errorf("Owner = %v, want %v", cfg.Owner, want)
	}
	if len(cfg.Allowed) != 1 || cfg.Allowed[0] != tf.Allowed[0] || cfg.EgressCheckTailnetPeer != "100.80.88.77" {
		t.Errorf("Allowed %v, peer %q", cfg.Allowed, cfg.EgressCheckTailnetPeer)
	}
}

func TestLoadConfigRejectsBadTrust(t *testing.T) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	rsaSigner, err := ssh.NewSignerFromKey(rsaKey)
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		edit func(*TrustFile)
		raw  string // used instead of the marshalled file when set
		want string
	}{
		"rsa owner":      {edit: func(tf *TrustFile) { tf.OwnerPublicKey = string(ssh.MarshalAuthorizedKey(rsaSigner.PublicKey())) }, want: "owner_public_key"},
		"no owner":       {edit: func(tf *TrustFile) { tf.OwnerPublicKey = "" }, want: "owner_public_key"},
		"garbage owner":  {edit: func(tf *TrustFile) { tf.OwnerPublicKey = "ssh-ed25519 nope" }, want: "owner_public_key"},
		"empty allowed":  {edit: func(tf *TrustFile) { tf.Allowed = nil }, want: "allowed"},
		"bad node key":   {edit: func(tf *TrustFile) { tf.Allowed = []string{"nodekey:abc"} }, want: "allowed"},
		"empty node key": {edit: func(tf *TrustFile) { tf.Allowed = []string{""} }, want: "allowed"},
		"bad peer":       {edit: func(tf *TrustFile) { tf.EgressCheckTailnetPeer = "laptop" }, want: "egress_check_tailnet_peer"},
		"no peer":        {edit: func(tf *TrustFile) { tf.EgressCheckTailnetPeer = "" }, want: "egress_check_tailnet_peer"},
		"unknown field":  {raw: `{"owner_public_key":"x","allowed":[],"egress_check_tailnet_peer":"1.2.3.4","extra":1}`, want: "extra"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			tf := validTrustFile(t)
			trustPath := ""
			if tc.raw != "" {
				trustPath = filepath.Join(dir, "trust.json")
				if err := os.WriteFile(trustPath, []byte(tc.raw), 0o640); err != nil {
					t.Fatal(err)
				}
			} else {
				tc.edit(&tf)
				trustPath = writeTrustFile(t, dir, tf)
			}
			_, err := LoadConfig(writeRunnerJSON(t, dir, trustPath, ""))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want one mentioning %q", err, tc.want)
			}
		})
	}
}

// A sink's trust file has no tailnet peer, and every other field is checked
// as a runner's is.
func TestValidateSink(t *testing.T) {
	tf := validTrustFile(t)
	tf.EgressCheckTailnetPeer = ""
	if err := tf.ValidateSink(); err != nil {
		t.Fatalf("a sink trust file without a tailnet peer: %v", err)
	}
	b, err := json.Marshal(tf)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "egress_check_tailnet_peer") {
		t.Errorf("a sink trust file is written with an empty tailnet peer: %s", b)
	}
	for name, tc := range map[string]struct {
		edit func(*TrustFile)
		want string
	}{
		"a peer":        {func(tf *TrustFile) { tf.EgressCheckTailnetPeer = "100.80.88.77" }, "egress_check_tailnet_peer"},
		"no owner":      {func(tf *TrustFile) { tf.OwnerPublicKey = "" }, "owner_public_key"},
		"empty allowed": {func(tf *TrustFile) { tf.Allowed = nil }, "allowed"},
		"bad node key":  {func(tf *TrustFile) { tf.Allowed = []string{"nodekey:abc"} }, "allowed"},
	} {
		t.Run(name, func(t *testing.T) {
			bad := tf
			tc.edit(&bad)
			if err := bad.ValidateSink(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want one mentioning %q", err, tc.want)
			}
		})
	}
}

func TestOldRunnerJSONExplained(t *testing.T) {
	dir := t.TempDir()
	trustPath := writeTrustFile(t, dir, validTrustFile(t))
	for _, extra := range []string{
		`,"ca_public_key":"/ca.pub"`, `,"host_cert":"/hk-cert.pub"`,
		`,"allowed":["nodekey:abc"]`, `,"egress_check_tailnet_peer":"100.80.88.77"`,
	} {
		_, err := LoadConfig(writeRunnerJSON(t, dir, trustPath, extra))
		if err == nil || !strings.Contains(err.Error(), "allmyram-warden install --join") {
			t.Errorf("runner.json with %s: err = %v", extra, err)
		}
	}
	// An unrelated unknown field is a plain error.
	_, err := LoadConfig(writeRunnerJSON(t, dir, trustPath, `,"log_root":"/l"`))
	if err == nil || strings.Contains(err.Error(), "allmyram-warden install") {
		t.Errorf("unrelated unknown field: err = %v", err)
	}
}

// stateRig is a state directory and the owner state a joined runner holds.
type stateRig struct {
	cfg      Config
	owner    ssh.Signer
	hostCert *ssh.Certificate
}

func newStateRig(t *testing.T) stateRig {
	t.Helper()
	owner := trusttest.Ed25519Signer(t)
	day, _, err := trust.NewDayKey(owner, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	host := trusttest.Ed25519Signer(t)
	cert, err := day.SignHost(host.PublicKey(), "smaug", trust.RoleRunner, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return stateRig{
		cfg:      Config{Name: "smaug", StateDir: t.TempDir(), Owner: owner.PublicKey()},
		owner:    owner,
		hostCert: cert,
	}
}

func TestFileStoreRoundTrip(t *testing.T) {
	g := newStateRig(t)
	store := FileStore{Config: g.cfg}
	rev, err := trust.SignRevocation(g.owner, trusttest.Ed25519Signer(t).PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	revs := trust.NewRevocations(g.cfg.Owner)
	if _, err := revs.Merge([]trust.Revocation{rev}); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveHostCert(g.hostCert); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveRevocations(revs); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{g.cfg.HostCertFile(), g.cfg.RevocationsFile()} {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("%s is %v, want 0600", p, fi.Mode().Perm())
		}
	}
	gotCert, gotRevs, err := LoadTrustState(g.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotCert.Marshal()) != string(g.hostCert.Marshal()) {
		t.Error("host certificate changed in the round trip")
	}
	if string(gotRevs.Marshal()) != string(revs.Marshal()) || gotRevs.Len() != 1 {
		t.Error("revocations changed in the round trip")
	}
	// A second save replaces the first.
	if err := store.SaveRevocations(trust.NewRevocations(g.cfg.Owner)); err != nil {
		t.Fatal(err)
	}
	if _, gotRevs, err = LoadTrustState(g.cfg); err != nil || gotRevs.Len() != 0 {
		t.Errorf("after replacing: %v, %d revocations", err, gotRevs.Len())
	}
}

func TestLoadTrustStateMissingRevocationsIsEmpty(t *testing.T) {
	g := newStateRig(t)
	if err := (FileStore{Config: g.cfg}).SaveHostCert(g.hostCert); err != nil {
		t.Fatal(err)
	}
	_, revs, err := LoadTrustState(g.cfg)
	if err != nil || revs.Len() != 0 {
		t.Fatalf("revs %v, err %v", revs, err)
	}
	if string(revs.Owner().Marshal()) != string(g.cfg.Owner.Marshal()) {
		t.Error("the empty set belongs to another owner")
	}
}

func TestLoadTrustStateRefusesBadFiles(t *testing.T) {
	g := newStateRig(t)
	store := FileStore{Config: g.cfg}
	if err := store.SaveHostCert(g.hostCert); err != nil {
		t.Fatal(err)
	}
	// A revocation file another owner signed.
	other := trusttest.Ed25519Signer(t)
	rev, err := trust.SignRevocation(other, trusttest.Ed25519Signer(t).PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	foreign := trust.NewRevocations(other.PublicKey())
	if _, err := foreign.Merge([]trust.Revocation{rev}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(g.cfg.RevocationsFile(), foreign.Marshal(), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadTrustState(g.cfg); err == nil {
		t.Error("revocations from another owner were accepted")
	}
	// A plain key where the host certificate belongs.
	if err := os.WriteFile(g.cfg.HostCertFile(), ssh.MarshalAuthorizedKey(trusttest.Ed25519Signer(t).PublicKey()), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadTrustState(g.cfg); err == nil || !strings.Contains(err.Error(), "host certificate") {
		t.Errorf("plain key as host certificate: %v", err)
	}
}

func TestNotJoinedExplained(t *testing.T) {
	g := newStateRig(t)
	_, _, err := LoadTrustState(g.cfg)
	if err == nil || !strings.Contains(err.Error(), "allmyram-warden install --join") {
		t.Errorf("err = %v", err)
	}
}

func TestLoadSinkRecordMissing(t *testing.T) {
	g := newStateRig(t)
	logs := &logBuffer{}
	if rec := LoadSinkRecord(g.cfg, slog.New(slog.NewTextHandler(logs, nil))); rec != nil {
		t.Errorf("LoadSinkRecord = %v, want nil", rec)
	}
	if logs.String() != "" {
		t.Errorf("a missing record logged %q", logs.String())
	}
}

func TestSinkRecordRoundTrip(t *testing.T) {
	g := newStateRig(t)
	rec, err := trust.SignSinkRecord(g.owner, time.Now(), key.NewNode().Public())
	if err != nil {
		t.Fatal(err)
	}
	if err := (FileStore{Config: g.cfg}).SaveSinkRecord(rec); err != nil {
		t.Fatal(err)
	}
	if g.cfg.SinkRecordFile() != filepath.Join(g.cfg.StateDir, "sink-record") {
		t.Errorf("SinkRecordFile = %s", g.cfg.SinkRecordFile())
	}
	fi, err := os.Stat(g.cfg.SinkRecordFile())
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("%s is %v, want 0600", g.cfg.SinkRecordFile(), fi.Mode().Perm())
	}
	logs := &logBuffer{}
	got := LoadSinkRecord(g.cfg, slog.New(slog.NewTextHandler(logs, nil)))
	if logs.String() != "" {
		t.Errorf("a good record logged %q", logs.String())
	}
	if got == nil || string(got.Marshal()) != string(rec.Marshal()) {
		t.Error("the sink record changed in the round trip")
	}
}

// A record the runner can't use is set aside with a warning naming the
// file: the runner starts without a sink rather than not at all.
func TestLoadSinkRecordSetsAsideBadFiles(t *testing.T) {
	g := newStateRig(t)
	foreign, err := trust.SignSinkRecord(trusttest.Ed25519Signer(t), time.Now(), key.NewNode().Public())
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string][]byte{"another owner's record": foreign.Marshal(), "garbage": []byte("garbage")} {
		if err := os.WriteFile(g.cfg.SinkRecordFile(), content, 0o600); err != nil {
			t.Fatal(err)
		}
		logs := &logBuffer{}
		if rec := LoadSinkRecord(g.cfg, slog.New(slog.NewTextHandler(logs, nil))); rec != nil {
			t.Errorf("%s: LoadSinkRecord = %v, want nil", name, rec)
		}
		if out := logs.String(); !strings.Contains(out, "level=WARN") || !strings.Contains(out, g.cfg.SinkRecordFile()) || strings.Count(out, "\n") != 1 {
			t.Errorf("%s: logged %q, want one warning naming the file", name, out)
		}
	}
	// A record that can't be read: here a directory in its place.
	if err := os.Remove(g.cfg.SinkRecordFile()); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(g.cfg.SinkRecordFile(), 0o700); err != nil {
		t.Fatal(err)
	}
	logs := &logBuffer{}
	if rec := LoadSinkRecord(g.cfg, slog.New(slog.NewTextHandler(logs, nil))); rec != nil {
		t.Errorf("unreadable: LoadSinkRecord = %v, want nil", rec)
	}
	if out := logs.String(); !strings.Contains(out, "level=WARN") || !strings.Contains(out, g.cfg.SinkRecordFile()) {
		t.Errorf("unreadable: logged %q, want a warning naming the file", out)
	}
}
