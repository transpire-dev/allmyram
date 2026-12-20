// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package egress

import (
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func prefixes(ss ...string) []netip.Prefix {
	var out []netip.Prefix
	for _, s := range ss {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}

func TestNetworksFileRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "host-networks")
	want := prefixes("192.168.1.0/24", "2601:645:500:a660::/64", "2601:645:500:a660::1978/128", "100.101.102.103/32")
	if err := WriteNetworksFile(path, want); err != nil {
		t.Fatal(err)
	}
	got, err := ReadNetworksFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Errorf("read back %v, want %v", got, want)
	}

	// A host with no networks at all writes a file that says so.
	if err := WriteNetworksFile(path, nil); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadNetworksFile(path); err != nil || len(got) != 0 {
		t.Errorf("empty list read back as %v, %v", got, err)
	}
}

// A file that is missing, unreadable or holds anything but prefixes is an
// error: the proxy can't tell the host's neighbours from the internet with it.
func TestReadNetworksFileRefusesWhatItCannotRead(t *testing.T) {
	dir := t.TempDir()
	if _, err := ReadNetworksFile(filepath.Join(dir, "missing")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing file: %v, want fs.ErrNotExist", err)
	}
	for name, content := range map[string]string{
		"not a prefix":       "192.168.1.0/24\nrouter.lan\n",
		"an address alone":   "2601:645:500:a660::1\n",
		"a prefix with junk": "192.168.1.0/24 en0\n",
		"oversize":           "# " + strings.Repeat("x", maxNetworksFileBytes) + "\n",
	} {
		p := filepath.Join(dir, strings.ReplaceAll(name, " ", "-"))
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := ReadNetworksFile(p); err == nil {
			t.Errorf("%s: read %v, want an error", name, got)
		}
	}
	// Comments and blank lines are not networks.
	p := filepath.Join(dir, "commented")
	if err := os.WriteFile(p, []byte("# the Mac's networks\n\n10.0.0.0/8\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadNetworksFile(p); err != nil || !slices.Equal(got, prefixes("10.0.0.0/8")) {
		t.Errorf("commented file read as %v, %v", got, err)
	}
}

// SyncNetworksFile writes only when the file does not already hold the list,
// and puts back a file that was removed or changed.
func TestSyncNetworksFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "host-networks")
	nets := prefixes("192.168.1.0/24", "2601:645:500:a660::/64")
	for _, step := range []struct {
		name    string
		before  func()
		nets    []netip.Prefix
		changed bool
	}{
		{"absent", func() {}, nets, true},
		{"unchanged", func() {}, nets, false},
		{"new list", func() {}, prefixes("192.168.1.0/24"), true},
		{"removed", func() { os.Remove(path) }, nets, true},
		{"edited", func() { os.WriteFile(path, []byte("10.0.0.0/8\n"), 0o600) }, nets, true},
		{"garbled", func() { os.WriteFile(path, []byte("garbage"), 0o600) }, nets, true},
	} {
		step.before()
		changed, err := SyncNetworksFile(path, step.nets)
		if err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if changed != step.changed {
			t.Errorf("%s: changed %v, want %v", step.name, changed, step.changed)
		}
		if got, err := ReadNetworksFile(path); err != nil || !slices.Equal(got, step.nets) {
			t.Errorf("%s: file holds %v, %v; want %v", step.name, got, err, step.nets)
		}
	}
}

// A proxy given a networks file refuses an address in one of the networks it
// lists as it would one of its own, reads the file for every request, and
// refuses everything while the file can't be read.
func TestProxyRefusesNetworksInFile(t *testing.T) {
	up := upstreamServer(t, func(w http.ResponseWriter, r *http.Request) {})
	path := filepath.Join(t.TempDir(), "host-networks")
	own := func() ([]netip.Prefix, error) { return prefixes("2a01:4f8:1:2::/64"), nil }
	h := startProxy(t, &Proxy{Resolver: resolverOf(), LocalNetworks: WithNetworksFile(own, path)}, up)
	const neighbour = "[2601:645:500:a660::99]:22"

	status := func() (int, string) {
		_, resp := connect(t, h.addr, neighbour)
		if resp.StatusCode == 200 {
			// The body is the tunnel, which stays open.
			return 200, ""
		}
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}
	if code, _ := status(); code != 502 {
		t.Errorf("no file yet: status %d, want 502", code)
	}
	if err := WriteNetworksFile(path, prefixes("2601:645:500:a660::/64")); err != nil {
		t.Fatal(err)
	}
	if code, body := status(); code != 403 || !strings.Contains(body, "local-network:2601:645:500:a660::99") {
		t.Errorf("listed network: status %d body %q, want 403 naming the rule", code, body)
	}
	// The proxy's own networks still count.
	if _, resp := connect(t, h.addr, "[2a01:4f8:1:2::99]:22"); resp.StatusCode != 403 {
		t.Errorf("own network: status %d, want 403", resp.StatusCode)
	} else if body, _ := io.ReadAll(resp.Body); !strings.Contains(string(body), "local-network:2a01:4f8:1:2::99") {
		t.Errorf("own network: body %q names no local-network rule", body)
	}
	if err := WriteNetworksFile(path, prefixes("192.168.1.0/24")); err != nil {
		t.Fatal(err)
	}
	if code, _ := status(); code != 200 {
		t.Errorf("after the network left the file: status %d, want 200", code)
	}
	if err := os.WriteFile(path, []byte("garbage\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _ := status(); code != 502 {
		t.Errorf("garbled file: status %d, want 502", code)
	}
	if !strings.Contains(h.log.String(), `"rule":"local-networks-unknown"`) {
		t.Errorf("log %q names no local-networks-unknown", h.log.String())
	}
	broken := func() ([]netip.Prefix, error) { return nil, errors.New("no interfaces") }
	if err := WriteNetworksFile(path, nil); err != nil {
		t.Fatal(err)
	}
	h2 := startProxy(t, &Proxy{Resolver: resolverOf(), LocalNetworks: WithNetworksFile(broken, path)}, up)
	if _, resp := connect(t, h2.addr, neighbour); resp.StatusCode != 502 {
		t.Errorf("own networks unreadable: status %d, want 502", resp.StatusCode)
	}
}
