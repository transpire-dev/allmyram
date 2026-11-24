package vmpayload

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
)

// testGVisor stands in for gVisor's 65 MB release tarball.
var testGVisor = []byte("a gvisor tarball for tests\n")

func gz(t *testing.T, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func sha512Hex(b []byte) string {
	sum := sha512.Sum512(b)
	return hex.EncodeToString(sum[:])
}

// useTestPayload swaps the embedded payload and gVisor's pinned hash for
// small test ones until the test ends.
func useTestPayload(t *testing.T, payload fs.FS) {
	t.Helper()
	oldLinux, oldPayload, oldHash := linuxFiles, payloadFiles, gvisorSHA512
	t.Cleanup(func() { linuxFiles, payloadFiles, gvisorSHA512 = oldLinux, oldPayload, oldHash })
	linuxFiles = fstest.MapFS{
		"install.sh": {Data: []byte("#!/usr/bin/env bash\necho install\n"), Mode: 0o644},
		"egress.nft": {Data: []byte("table inet allmyram {}\n"), Mode: 0o644},
	}
	payloadFiles = payload
	gvisorSHA512 = sha512Hex(testGVisor)
}

func fullTestPayload(t *testing.T) fstest.MapFS {
	return fstest.MapFS{
		"allmyram.gz":        {Data: gz(t, []byte("allmyram linux/arm64\n"))},
		"allmyram-warden.gz": {Data: gz(t, []byte("allmyram-warden linux/arm64\n"))},
	}
}

// fetcher serves body for GVisorURL and counts its calls.
type fetcher struct {
	body  []byte
	calls int
}

func (f *fetcher) fetch(ctx context.Context, url string) (io.ReadCloser, error) {
	f.calls++
	if url != GVisorURL {
		return nil, errors.New("unexpected url " + url)
	}
	return io.NopCloser(bytes.NewReader(f.body)), nil
}

type fileState struct {
	data string
	mode fs.FileMode
}

// readTree maps each file under dir to its contents and mode.
func readTree(t *testing.T, dir string) map[string]fileState {
	t.Helper()
	got := map[string]fileState{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		got[rel] = fileState{string(b), info.Mode().Perm()}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestAssembleWritesPayload(t *testing.T) {
	useTestPayload(t, fullTestPayload(t))
	state := t.TempDir()
	dir, cache := filepath.Join(state, "vm-bin"), filepath.Join(state, "cache")
	// What an older binary left behind goes.
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stale"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	f := &fetcher{body: testGVisor}
	registries := []byte("ghcr.io\n")
	if err := Assemble(context.Background(), dir, cache, registries, f.fetch); err != nil {
		t.Fatal(err)
	}
	want := map[string]fileState{
		"install.sh":      {"#!/usr/bin/env bash\necho install\n", 0o644},
		"egress.nft":      {"table inet allmyram {}\n", 0o644},
		"allmyram":        {"allmyram linux/arm64\n", 0o755},
		"allmyram-warden": {"allmyram-warden linux/arm64\n", 0o755},
		"gvisor.tar.zstd": {string(testGVisor), 0o644},
		"registries":      {"ghcr.io\n", 0o644},
	}
	first := readTree(t, dir)
	if len(first) != len(want) {
		t.Errorf("files %v, want %v", first, want)
	}
	for name, w := range want {
		if first[name] != w {
			t.Errorf("%s: got %q mode %v, want %q mode %v", name, first[name].data, first[name].mode, w.data, w.mode)
		}
	}

	if err := Assemble(context.Background(), dir, cache, registries, f.fetch); err != nil {
		t.Fatal(err)
	}
	second := readTree(t, dir)
	if len(second) != len(first) {
		t.Errorf("rerun: files %v, want %v", second, first)
	}
	for name, s := range first {
		if second[name] != s {
			t.Errorf("rerun changed %s", name)
		}
	}
	// Nothing but vm-bin and the cache is left beside it.
	entries, err := os.ReadDir(state)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Errorf("state dir holds %v, want vm-bin and cache only", entries)
	}

	// Without registries there is no registries file.
	if err := Assemble(context.Background(), dir, cache, nil, f.fetch); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "registries")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("registries without registries: %v", err)
	}
}

func TestAssembleDownloadsAndVerifiesGVisor(t *testing.T) {
	useTestPayload(t, fullTestPayload(t))
	state := t.TempDir()
	dir, cache := filepath.Join(state, "vm-bin"), filepath.Join(state, "cache")
	ctx := context.Background()

	// An empty cache: one download, kept in the cache.
	f := &fetcher{body: testGVisor}
	if err := Assemble(ctx, dir, cache, nil, f.fetch); err != nil {
		t.Fatal(err)
	}
	if f.calls != 1 {
		t.Errorf("empty cache: %d fetches, want 1", f.calls)
	}
	if b, err := os.ReadFile(filepath.Join(cache, "gvisor.tar.zstd")); err != nil || !bytes.Equal(b, testGVisor) {
		t.Errorf("cache holds %q, %v", b, err)
	}

	// A cache hit: none.
	f = &fetcher{body: testGVisor}
	if err := Assemble(ctx, dir, cache, nil, f.fetch); err != nil {
		t.Fatal(err)
	}
	if f.calls != 0 {
		t.Errorf("cache hit: %d fetches, want 0", f.calls)
	}

	// A corrupt cached copy is downloaded again.
	if err := os.WriteFile(filepath.Join(cache, "gvisor.tar.zstd"), []byte("corrupt"), 0o644); err != nil {
		t.Fatal(err)
	}
	f = &fetcher{body: testGVisor}
	if err := Assemble(ctx, dir, cache, nil, f.fetch); err != nil {
		t.Fatal(err)
	}
	if f.calls != 1 {
		t.Errorf("corrupt cache: %d fetches, want 1", f.calls)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "gvisor.tar.zstd")); err != nil || !bytes.Equal(b, testGVisor) {
		t.Errorf("vm-bin's gvisor.tar.zstd is %q, %v", b, err)
	}

	// A download that fails the sha512: an error naming it, nothing cached,
	// and vm-bin as it was.
	emptyCache := filepath.Join(state, "cache2")
	f = &fetcher{body: []byte("tampered")}
	err := Assemble(ctx, dir, emptyCache, nil, f.fetch)
	if err == nil || !strings.Contains(err.Error(), "sha512") {
		t.Errorf("tampered download: err %v, want one naming the sha512", err)
	}
	if entries, err := os.ReadDir(emptyCache); err != nil || len(entries) != 0 {
		t.Errorf("tampered download: cache holds %v, %v; want it empty", entries, err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "gvisor.tar.zstd")); err != nil || !bytes.Equal(b, testGVisor) {
		t.Errorf("tampered download changed vm-bin: %q, %v", b, err)
	}

	// A fetch that fails is reported.
	failing := func(ctx context.Context, url string) (io.ReadCloser, error) {
		return nil, errors.New("404 Not Found")
	}
	if err := Assemble(ctx, dir, filepath.Join(state, "cache3"), nil, failing); err == nil || !strings.Contains(err.Error(), "404 Not Found") {
		t.Errorf("failed fetch: err %v, want the fetch's error", err)
	}
}

func TestAssembleRefusesMissingPayload(t *testing.T) {
	for name, payload := range map[string]fstest.MapFS{
		"none":      {},
		"no warden": {"allmyram.gz": fullTestPayload(t)["allmyram.gz"]},
		"no runner": {"allmyram-warden.gz": fullTestPayload(t)["allmyram-warden.gz"]},
	} {
		t.Run(name, func(t *testing.T) {
			useTestPayload(t, payload)
			state := t.TempDir()
			f := &fetcher{body: testGVisor}
			err := Assemble(context.Background(), filepath.Join(state, "vm-bin"), filepath.Join(state, "cache"), nil, f.fetch)
			want := "this allmyram was built without the Mac runner's VM payload; build it with just build-darwin"
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("err %v, want %q", err, want)
			}
			if f.calls != 0 {
				t.Errorf("%d fetches before refusing, want 0", f.calls)
			}
		})
	}
}

// The runner's VM installs gVisor with deploy/linux/install.sh, which checks
// the tarball against its own pin; the two must agree.
func TestGVisorPinMatchesLinuxInstall(t *testing.T) {
	b, err := fs.ReadFile(linuxFiles, "install.sh")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^\s*aarch64\) gvisor_sha512=([0-9a-f]+) ;;$`).FindSubmatch(b)
	if m == nil {
		t.Fatal("install.sh pins no aarch64 gvisor_sha512")
	}
	if string(m[1]) != GVisorSHA512 {
		t.Errorf("GVisorSHA512 %s, install.sh pins %s", GVisorSHA512, m[1])
	}
	if !bytes.Contains(b, []byte(GVisorURL)) {
		t.Errorf("install.sh does not name %s", GVisorURL)
	}
	if !strings.Contains(GVisorURL, "/"+GVisorRelease+"/aarch64/") {
		t.Errorf("GVisorURL %s is not release %s's aarch64 build", GVisorURL, GVisorRelease)
	}
}
