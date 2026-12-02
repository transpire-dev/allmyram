// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"
)

const (
	fetchConnectTimeout = 60 * time.Second
	fetchTotalTimeout   = 10 * time.Minute
)

// fetchRootCAs is the pool fetch trusts instead of the system's when not nil,
// so tests can serve from their own TLS server.
var fetchRootCAs *x509.CertPool

func runFetch(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("fetch", "from the installer, as an unprivileged user, to download a file over HTTPS: it writes FILE (0644) only if the whole body arrived within --max-bytes. It does not check a checksum: whoever copies the file into place does.", stderr)
	rawURL := fs.String("url", "", "the https:// URL to download")
	out := fs.String("out", "", "the file to write")
	maxBytes := fs.Int64("max-bytes", 0, "the most bytes to accept")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if !requireFlags(fs, stderr, requiredFlag{"url", *rawURL}, requiredFlag{"out", *out}) {
		return 2
	}
	if *maxBytes <= 0 {
		fmt.Fprintf(stderr, "allmyram fetch: --max-bytes is required and must be positive\n")
		return 2
	}
	u, err := url.Parse(*rawURL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		fmt.Fprintf(stderr, "allmyram fetch: --url must be an https:// URL, got %q\n", *rawURL)
		return 2
	}
	if err := fetchFile(*rawURL, *out, *maxBytes); err != nil {
		fmt.Fprintf(stderr, "allmyram fetch: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "wrote %s\n", *out)
	return 0
}

// fetchFile downloads rawURL to out through a temp file in out's directory,
// renamed into place only after a 200 response whose body fits in maxBytes.
func fetchFile(rawURL, out string, maxBytes int64) error {
	client := &http.Client{
		Timeout: fetchTotalTimeout,
		Transport: &http.Transport{
			DialContext:     (&net.Dialer{Timeout: fetchConnectTimeout}).DialContext,
			TLSClientConfig: &tls.Config{RootCAs: fetchRootCAs},
			Proxy:           http.ProxyFromEnvironment,
		},
		// A redirect must not lead off HTTPS.
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if req.URL.Scheme != "https" {
				return fmt.Errorf("redirected to %s, which is not https", req.URL.Redacted())
			}
			if len(via) >= 10 {
				return errors.New("too many redirects")
			}
			return nil
		},
	}
	resp, err := client.Get(rawURL)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", rawURL, resp.Status)
	}
	f, err := os.CreateTemp(filepath.Dir(out), "."+filepath.Base(out)+".fetch-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // a no-op once renamed
	// One byte past the limit shows the body is over it.
	n, err := io.Copy(f, io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		f.Close()
		return err
	}
	if n > maxBytes {
		f.Close()
		return fmt.Errorf("%s: the body is over --max-bytes (%d)", rawURL, maxBytes)
	}
	if err := f.Chmod(0o644); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), out)
}
