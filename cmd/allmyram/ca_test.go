package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func runCmd(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := run(args, &out, &errb)
	return code, out.String(), errb.String()
}

func mustRun(t *testing.T, args ...string) string {
	t.Helper()
	code, out, errs := runCmd(t, args...)
	if code != 0 {
		t.Fatalf("run %v = %d, stderr: %s", args, code, errs)
	}
	return out
}

func parsePub(t *testing.T, path string) ssh.PublicKey {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	k, _, _, _, err := ssh.ParseAuthorizedKey(b)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	return k
}

func TestCAFlow(t *testing.T) {
	dir := t.TempDir()
	caDir := filepath.Join(dir, "ca-dir")
	mustRun(t, "ca", "init", "--dir", caDir)

	for name, want := range map[string]os.FileMode{"ca": 0o600, "ca.pub": 0o644} {
		info, err := os.Stat(filepath.Join(caDir, name))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != want {
			t.Errorf("%s mode = %v, want %v", name, info.Mode().Perm(), want)
		}
	}
	caPub := parsePub(t, filepath.Join(caDir, "ca.pub"))

	keyFile := filepath.Join(dir, "id_allmyram")
	mustRun(t, "keygen", "--out", keyFile)
	info, err := os.Stat(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("private key mode = %v, want 0600", info.Mode().Perm())
	}
	privBytes, _ := os.ReadFile(keyFile)
	signer, err := ssh.ParsePrivateKey(privBytes)
	if err != nil {
		t.Fatalf("private key does not parse: %v", err)
	}
	pub := parsePub(t, keyFile+".pub")
	if string(pub.Marshal()) != string(signer.PublicKey().Marshal()) {
		t.Error(".pub does not match private key")
	}

	mustRun(t, "ca", "sign-client", "--ca", caDir, "--key", keyFile+".pub", "--id", "gavin")
	certPath := keyFile + "-cert.pub"
	cinfo, err := os.Stat(certPath)
	if err != nil {
		t.Fatal(err)
	}
	if cinfo.Mode().Perm() != 0o644 {
		t.Errorf("cert mode = %v, want 0644", cinfo.Mode().Perm())
	}
	cert, ok := parsePub(t, certPath).(*ssh.Certificate)
	if !ok {
		t.Fatal("not a certificate")
	}
	if cert.CertType != ssh.UserCert || cert.KeyId != "gavin" || len(cert.ValidPrincipals) != 1 || cert.ValidPrincipals[0] != "client" {
		t.Errorf("cert = %+v", cert)
	}
	checker := ssh.CertChecker{IsUserAuthority: func(k ssh.PublicKey) bool {
		return string(k.Marshal()) == string(caPub.Marshal())
	}}
	if err := checker.CheckCert("client", cert); err != nil {
		t.Errorf("cert does not validate against CA: %v", err)
	}
	if string(cert.Key.Marshal()) != string(pub.Marshal()) {
		t.Error("cert certifies a different key")
	}

	// Host cert.
	hostKey := filepath.Join(dir, "ssh_host_ed25519_key")
	mustRun(t, "keygen", "--out", hostKey)
	mustRun(t, "ca", "sign-host", "--ca", caDir, "--key", hostKey+".pub", "--name", "smaug")
	hc, ok := parsePub(t, hostKey+"-cert.pub").(*ssh.Certificate)
	if !ok || hc.CertType != ssh.HostCert || hc.ValidPrincipals[0] != "smaug" {
		t.Fatalf("host cert = %+v", hc)
	}
	hostChecker := ssh.CertChecker{IsHostAuthority: func(k ssh.PublicKey, _ string) bool {
		return string(k.Marshal()) == string(caPub.Marshal())
	}}
	if err := hostChecker.CheckHostKey("smaug:22", nil, hc); err != nil {
		t.Errorf("host cert does not validate: %v", err)
	}
	if hc.ValidBefore < uint64(time.Now().Add(29*24*time.Hour).Unix()) {
		t.Error("host cert too short")
	}
}

func TestCAInitRefusesOverwrite(t *testing.T) {
	for _, existing := range []string{"ca", "ca.pub"} {
		dir := privateTempDir(t)
		if err := os.WriteFile(filepath.Join(dir, existing), []byte("keep me"), 0o600); err != nil {
			t.Fatal(err)
		}
		code, _, errs := runCmd(t, "ca", "init", "--dir", dir)
		if code != 1 || !strings.Contains(errs, existing) {
			t.Errorf("existing %s: code=%d stderr=%q", existing, code, errs)
		}
		b, _ := os.ReadFile(filepath.Join(dir, existing))
		if string(b) != "keep me" {
			t.Errorf("%s was modified", existing)
		}
	}
}

func TestKeygenRefusesOverwrite(t *testing.T) {
	out := filepath.Join(t.TempDir(), "k")
	mustRun(t, "keygen", "--out", out)
	code, _, errs := runCmd(t, "keygen", "--out", out)
	if code != 1 || !strings.Contains(errs, out) {
		t.Errorf("code=%d stderr=%q", code, errs)
	}
}

func TestSignClientMissingCA(t *testing.T) {
	dir := t.TempDir()
	mustRun(t, "keygen", "--out", filepath.Join(dir, "k"))
	code, _, errs := runCmd(t, "ca", "sign-client", "--ca", filepath.Join(dir, "nope"), "--key", filepath.Join(dir, "k.pub"), "--id", "x")
	if code != 1 || !strings.Contains(errs, "nope") {
		t.Errorf("code=%d stderr=%q", code, errs)
	}
}

func TestSignRefusesWideCAKey(t *testing.T) {
	dir := t.TempDir()
	caDir := filepath.Join(dir, "c")
	mustRun(t, "ca", "init", "--dir", caDir)
	mustRun(t, "keygen", "--out", filepath.Join(dir, "k"))
	if err := os.Chmod(filepath.Join(caDir, "ca"), 0o640); err != nil {
		t.Fatal(err)
	}
	code, _, errs := runCmd(t, "ca", "sign-client", "--ca", caDir, "--key", filepath.Join(dir, "k.pub"), "--id", "x")
	if code != 1 || !strings.Contains(errs, "0600") {
		t.Errorf("code=%d stderr=%q", code, errs)
	}
	if _, err := os.Stat(filepath.Join(dir, "k-cert.pub")); err == nil {
		t.Error("cert written despite wide mode")
	}
}

func TestSignRequiresFlags(t *testing.T) {
	code, _, errs := runCmd(t, "ca", "sign-client", "--ca", "x")
	if code != 2 || errs == "" {
		t.Errorf("code=%d stderr=%q", code, errs)
	}
}

func TestUnknownSubcommand(t *testing.T) {
	for _, args := range [][]string{{"bogus"}, {}, {"ca", "bogus"}, {"ca"}} {
		code, _, errs := runCmd(t, args...)
		if code != 2 || !strings.Contains(errs, "usage") {
			t.Errorf("%v: code=%d stderr=%q", args, code, errs)
		}
	}
}

func TestHelp(t *testing.T) {
	for _, tc := range []struct {
		args  []string
		usage string
		flags []string
	}{
		{[]string{"ca", "init", "-h"}, "usage: allmyram ca init", []string{"-dir"}},
		{[]string{"keygen", "-h"}, "usage: allmyram keygen", []string{"-out"}},
		{[]string{"ca", "sign-client", "-h"}, "usage: allmyram ca sign-client", []string{"-ca", "-key", "-id"}},
		{[]string{"ca", "sign-host", "-h"}, "usage: allmyram ca sign-host", []string{"-ca", "-key", "-name"}},
	} {
		code, out, errs := runCmd(t, tc.args...)
		if code != 0 || out != "" {
			t.Errorf("%v: code=%d stdout=%q", tc.args, code, out)
		}
		for _, want := range append([]string{tc.usage, "Use ", "flags:"}, tc.flags...) {
			if !strings.Contains(errs, want) {
				t.Errorf("%v: stderr lacks %q: %q", tc.args, want, errs)
			}
		}
	}
}

func TestSignClientRejectsBadIDs(t *testing.T) {
	dir := t.TempDir()
	caDir := filepath.Join(dir, "c")
	mustRun(t, "ca", "init", "--dir", caDir)
	mustRun(t, "keygen", "--out", filepath.Join(dir, "k"))
	for _, id := range []string{" ", "\t", " gavin", "gavin ", "ga\nvin", "ga\x01vin"} {
		code, _, errs := runCmd(t, "ca", "sign-client", "--ca", caDir, "--key", filepath.Join(dir, "k.pub"), "--id", id)
		if code != 2 || !strings.Contains(errs, "--id") {
			t.Errorf("id %q: code=%d stderr=%q", id, code, errs)
		}
		if _, err := os.Stat(filepath.Join(dir, "k-cert.pub")); err == nil {
			t.Fatalf("id %q: cert written", id)
		}
	}
	mustRun(t, "ca", "sign-client", "--ca", caDir, "--key", filepath.Join(dir, "k.pub"), "--id", "Gavin Carothers")
}

func TestCAInitRefusesWideExistingDir(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	code, _, errs := runCmd(t, "ca", "init", "--dir", dir)
	if code != 1 || !strings.Contains(errs, "0700") {
		t.Errorf("code=%d stderr=%q", code, errs)
	}
	if _, err := os.Stat(filepath.Join(dir, "ca")); err == nil {
		t.Error("CA key written into wide directory")
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Errorf("directory mode changed to %v", info.Mode().Perm())
	}
}

func TestSignHostRejectsBadNames(t *testing.T) {
	dir := t.TempDir()
	caDir := filepath.Join(dir, "c")
	mustRun(t, "ca", "init", "--dir", caDir)
	mustRun(t, "keygen", "--out", filepath.Join(dir, "k"))
	for _, name := range []string{" ", "a b", "a\x01b", "Upper", "-a", "a-", strings.Repeat("a", 64)} {
		code, _, errs := runCmd(t, "ca", "sign-host", "--ca", caDir, "--key", filepath.Join(dir, "k.pub"), "--name", name)
		if code != 2 || !strings.Contains(errs, "--name") {
			t.Errorf("name %q: code=%d stderr=%q", name, code, errs)
		}
		if _, err := os.Stat(filepath.Join(dir, "k-cert.pub")); err == nil {
			t.Fatalf("name %q: cert written", name)
		}
	}
	mustRun(t, "ca", "sign-host", "--ca", caDir, "--key", filepath.Join(dir, "k.pub"), "--name", "smaug-1")
}

func TestCAInitLeavesNothingWhenSecondWriteFails(t *testing.T) {
	dir := privateTempDir(t)
	if err := os.Mkdir(filepath.Join(dir, "ca"), 0o755); err != nil { // obstacle for the private key
		t.Fatal(err)
	}
	code, _, _ := runCmd(t, "ca", "init", "--dir", dir)
	if code != 1 {
		t.Fatalf("code = %d", code)
	}
	if _, err := os.Stat(filepath.Join(dir, "ca.pub")); err == nil {
		t.Error("ca.pub left behind")
	}
	if err := os.Remove(filepath.Join(dir, "ca")); err != nil {
		t.Fatal(err)
	}
	mustRun(t, "ca", "init", "--dir", dir)
}

func TestPrepareCADirRemovesDirItCreatedWhenFillFails(t *testing.T) {
	parent := t.TempDir()
	created := filepath.Join(parent, "new-ca")
	if err := prepareCADir(created, func() error { return errors.New("boom") }); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(created); err == nil {
		t.Error("directory this call created was left behind")
	}

	existing := privateTempDir(t)
	if err := prepareCADir(existing, func() error { return errors.New("boom") }); err == nil {
		t.Fatal("expected error")
	}
	if _, err := os.Stat(existing); err != nil {
		t.Errorf("pre-existing directory was removed: %v", err)
	}
}

func TestKeygenLeavesNothingWhenSecondWriteFails(t *testing.T) {
	out := filepath.Join(t.TempDir(), "k")
	if err := os.Mkdir(out, 0o755); err != nil {
		t.Fatal(err)
	}
	code, _, _ := runCmd(t, "keygen", "--out", out)
	if code != 1 {
		t.Fatalf("code = %d", code)
	}
	if _, err := os.Stat(out + ".pub"); err == nil {
		t.Error("k.pub left behind")
	}
	if err := os.Remove(out); err != nil {
		t.Fatal(err)
	}
	mustRun(t, "keygen", "--out", out)
}

func TestExtraArgumentsAreUsageErrors(t *testing.T) {
	code, _, errs := runCmd(t, "keygen", "--out", filepath.Join(t.TempDir(), "k"), "stray")
	if code != 2 || !strings.Contains(errs, "stray") {
		t.Errorf("code=%d stderr=%q", code, errs)
	}
}

func TestMissingFlagsReportedInFixedOrder(t *testing.T) {
	for i := 0; i < 20; i++ {
		_, _, errs := runCmd(t, "ca", "sign-client")
		if !strings.Contains(errs, "--ca is required") {
			t.Fatalf("stderr = %q", errs)
		}
	}
}

// privateTempDir is a temp directory with the 0700 mode ca init requires of an
// existing directory (t.TempDir follows the umask).
func privateTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}
