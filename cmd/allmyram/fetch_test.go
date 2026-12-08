// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// fetchServer is a real TLS server serving body, and makes fetch trust its
// certificate for the rest of the test.
func fetchServer(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	fetchRootCAs = pool
	t.Cleanup(func() { fetchRootCAs = nil })
	return srv
}

func assertNoFiles(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("%s holds %v, want nothing", dir, entries)
	}
}

func TestFetchWritesBody(t *testing.T) {
	srv := fetchServer(t, 200, "payload bytes")
	dir := t.TempDir()
	out := filepath.Join(dir, "payload")
	code, _, errs := runCmd(t, "fetch", "--url", srv.URL, "--out", out, "--max-bytes", "1000")
	if code != 0 {
		t.Fatalf("fetch: code=%d stderr=%q", code, errs)
	}
	got, err := os.ReadFile(out)
	if err != nil || string(got) != "payload bytes" {
		t.Errorf("file = %q, %v", got, err)
	}
	assertMode(t, out, 0o644)
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("%s holds %v, want only the file", dir, entries)
	}
}

func TestFetchAcceptsExactlyMaxBytes(t *testing.T) {
	srv := fetchServer(t, 200, "12345")
	out := filepath.Join(t.TempDir(), "f")
	if code, _, errs := runCmd(t, "fetch", "--url", srv.URL, "--out", out, "--max-bytes", "5"); code != 0 {
		t.Fatalf("fetch of exactly --max-bytes: code=%d stderr=%q", code, errs)
	}
	if got, err := os.ReadFile(out); err != nil || string(got) != "12345" {
		t.Errorf("fetch of exactly --max-bytes wrote %q (%v), want the whole body", got, err)
	}
}

func TestFetchRefusesHTTP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("fetch contacted a plain HTTP server")
	}))
	defer srv.Close()
	dir := t.TempDir()
	code, _, errs := runCmd(t, "fetch", "--url", srv.URL, "--out", filepath.Join(dir, "f"), "--max-bytes", "10")
	if code != 2 || !strings.Contains(errs, "https") {
		t.Errorf("fetch http://: code=%d stderr=%q, want 2 naming https", code, errs)
	}
	assertNoFiles(t, dir)
}

func TestFetchRefusesOversize(t *testing.T) {
	srv := fetchServer(t, 200, strings.Repeat("x", 100))
	dir := t.TempDir()
	code, _, errs := runCmd(t, "fetch", "--url", srv.URL, "--out", filepath.Join(dir, "f"), "--max-bytes", "99")
	if code != 1 || !strings.Contains(errs, "99") {
		t.Errorf("fetch oversize: code=%d stderr=%q, want 1 naming the limit", code, errs)
	}
	assertNoFiles(t, dir)
}

func TestFetchRefuses404(t *testing.T) {
	srv := fetchServer(t, 404, "nope")
	dir := t.TempDir()
	code, _, errs := runCmd(t, "fetch", "--url", srv.URL, "--out", filepath.Join(dir, "f"), "--max-bytes", "100")
	if code != 1 || !strings.Contains(errs, strconv.Itoa(404)) {
		t.Errorf("fetch 404: code=%d stderr=%q, want 1 naming 404", code, errs)
	}
	assertNoFiles(t, dir)
}

// Each usage error exits 2, names its own problem and writes nothing. The
// URL is a closed local port, so a check that lets a row through fails fast
// without the network.
func TestFetchUsage(t *testing.T) {
	const url = "https://127.0.0.1:1/f"
	for _, tc := range []struct {
		args []string // OUT stands for the file to write
		want string
	}{
		{[]string{"--out", "OUT", "--max-bytes", "5"}, "--url is required"},
		{[]string{"--url", url, "--max-bytes", "5"}, "--out is required"},
		{[]string{"--url", url, "--out", "OUT", "--max-bytes", "0"}, "--max-bytes is required and must be positive"},
		{[]string{"--url", url, "--out", "OUT", "--max-bytes", "-1"}, "--max-bytes is required and must be positive"},
		{[]string{"--url", url, "--out", "OUT"}, "--max-bytes is required and must be positive"},
		{[]string{"--url", url, "--out", "OUT", "--max-bytes", "5", "extra"}, "unexpected arguments"},
	} {
		dir := t.TempDir()
		args := []string{"fetch"}
		for _, a := range tc.args {
			if a == "OUT" {
				a = filepath.Join(dir, "f")
			}
			args = append(args, a)
		}
		code, out, errs := runCmd(t, args...)
		if code != 2 || out != "" || !strings.Contains(errs, tc.want) {
			t.Errorf("%v: code=%d stdout=%q stderr=%q, want 2 saying %q", tc.args, code, out, errs, tc.want)
		}
		assertNoFiles(t, dir)
	}
}

// A redirect from https to http is refused before the http server is asked,
// and nothing is written.
func TestFetchRefusesRedirectToHTTP(t *testing.T) {
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("fetch followed a redirect to plain HTTP")
		w.Write([]byte("downgraded"))
	}))
	defer plain.Close()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL+"/payload", http.StatusFound)
	}))
	defer srv.Close()
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	fetchRootCAs = pool
	t.Cleanup(func() { fetchRootCAs = nil })

	dir := t.TempDir()
	code, _, errs := runCmd(t, "fetch", "--url", srv.URL, "--out", filepath.Join(dir, "f"), "--max-bytes", "100")
	if code != 1 || !strings.Contains(errs, "not https") {
		t.Errorf("fetch redirected to http: code=%d stderr=%q, want 1 saying not https", code, errs)
	}
	assertNoFiles(t, dir)
}
