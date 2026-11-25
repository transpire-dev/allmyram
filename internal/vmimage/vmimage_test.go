package vmimage

import (
	"bytes"
	"context"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func zstdBytes(t *testing.T, b []byte) []byte {
	t.Helper()
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	return enc.EncodeAll(b, nil)
}

func sha512Hex(b []byte) string {
	sum := sha512.Sum512(b)
	return hex.EncodeToString(sum[:])
}

// testRaw stands in for the 2 GiB disk image: some data, a hole and a tail
// of zeros, which a sparse raw must still be as long as.
var testRaw = append(append([]byte("a disk image for tests\n"), make([]byte, 3*4096)...), []byte("more data\n")...)

// useTestImage pins the package to zst until the test ends.
func useTestImage(t *testing.T, zst []byte) {
	t.Helper()
	oldURL, oldSHA, oldMax := url, sha512Want, maxBytes
	t.Cleanup(func() { url, sha512Want, maxBytes = oldURL, oldSHA, oldMax })
	url = "https://forge.example/vmimage/" + File
	sha512Want = sha512Hex(zst)
	maxBytes = int64(len(zst))
}

// fetcher serves body for url and counts its calls.
type fetcher struct {
	body  []byte
	calls int
}

func (f *fetcher) fetch(ctx context.Context, u string) (io.ReadCloser, error) {
	f.calls++
	if u != url {
		return nil, errors.New("unexpected url " + u)
	}
	return io.NopCloser(bytes.NewReader(f.body)), nil
}

func noFetch(t *testing.T) func(context.Context, string) (io.ReadCloser, error) {
	return func(context.Context, string) (io.ReadCloser, error) {
		t.Error("fetch called with the right image cached")
		return nil, errors.New("no fetch in this test")
	}
}

func rawName(cacheDir string) string {
	return filepath.Join(cacheDir, strings.TrimSuffix(File, ".zst"))
}

func assertRaw(t *testing.T, path, cacheDir string, want []byte) {
	t.Helper()
	if path != rawName(cacheDir) {
		t.Errorf("raw at %s, want %s", path, rawName(cacheDir))
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("raw holds %d bytes that differ from the %d decompressed", len(got), len(want))
	}
}

// cacheNames lists cacheDir.
func cacheNames(t *testing.T, cacheDir string) []string {
	t.Helper()
	entries, err := os.ReadDir(cacheDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestEnsureUsesCache(t *testing.T) {
	zst := zstdBytes(t, testRaw)
	useTestImage(t, zst)
	cache := t.TempDir()
	if err := os.WriteFile(filepath.Join(cache, File), zst, 0o644); err != nil {
		t.Fatal(err)
	}
	raw, err := Ensure(context.Background(), cache, noFetch(t))
	if err != nil {
		t.Fatal(err)
	}
	assertRaw(t, raw, cache, testRaw)
	if Raw(cache) != raw {
		t.Errorf("Raw is %s, Ensure unpacked to %s", Raw(cache), raw)
	}
	if got := strings.Join(cacheNames(t, cache), " "); got != filepath.Base(rawName(cache))+" "+File {
		t.Errorf("cache holds %s, want the .zst and the raw only", got)
	}

	// A raw beside a matching .zst is reused as it is.
	if err := os.WriteFile(raw, []byte("already unpacked"), 0o644); err != nil {
		t.Fatal(err)
	}
	raw, err = Ensure(context.Background(), cache, noFetch(t))
	if err != nil {
		t.Fatal(err)
	}
	assertRaw(t, raw, cache, []byte("already unpacked"))
}

func TestEnsureDownloadsWhenMissing(t *testing.T) {
	zst := zstdBytes(t, testRaw)
	useTestImage(t, zst)
	cache := filepath.Join(t.TempDir(), "cache")
	f := &fetcher{body: zst}
	raw, err := Ensure(context.Background(), cache, f.fetch)
	if err != nil {
		t.Fatal(err)
	}
	if f.calls != 1 {
		t.Errorf("%d fetches, want 1", f.calls)
	}
	assertRaw(t, raw, cache, testRaw)
	if b, err := os.ReadFile(filepath.Join(cache, File)); err != nil || !bytes.Equal(b, zst) {
		t.Errorf("cache's %s: %d bytes, %v; want the download", File, len(b), err)
	}
}

func TestEnsureDownloadsOnMismatch(t *testing.T) {
	zst := zstdBytes(t, testRaw)
	useTestImage(t, zst)
	cache := t.TempDir()
	// A corrupt .zst, and a raw unpacked from some other image beside it.
	if err := os.WriteFile(filepath.Join(cache, File), []byte("corrupt"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rawName(cache), []byte("stale raw"), 0o644); err != nil {
		t.Fatal(err)
	}
	f := &fetcher{body: zst}
	raw, err := Ensure(context.Background(), cache, f.fetch)
	if err != nil {
		t.Fatal(err)
	}
	if f.calls != 1 {
		t.Errorf("%d fetches, want 1", f.calls)
	}
	if b, err := os.ReadFile(filepath.Join(cache, File)); err != nil || !bytes.Equal(b, zst) {
		t.Errorf("cache's %s: %d bytes, %v; want the download", File, len(b), err)
	}
	assertRaw(t, raw, cache, testRaw)
}

func TestEnsureRefusesWrongDownload(t *testing.T) {
	zst := zstdBytes(t, testRaw)
	useTestImage(t, zst)
	cache := t.TempDir()
	tampered := zstdBytes(t, []byte("not the image"))
	f := &fetcher{body: tampered}
	_, err := Ensure(context.Background(), cache, f.fetch)
	if err == nil || !strings.Contains(err.Error(), sha512Hex(tampered)) || !strings.Contains(err.Error(), sha512Want) {
		t.Errorf("err %v, want one naming the download's sha512 and the pinned one", err)
	}
	if names := cacheNames(t, cache); len(names) != 0 {
		t.Errorf("cache holds %v after a wrong download, want nothing", names)
	}
}

func TestEnsureReportsFailedFetch(t *testing.T) {
	useTestImage(t, zstdBytes(t, testRaw))
	failing := func(context.Context, string) (io.ReadCloser, error) {
		return nil, errors.New("404 Not Found")
	}
	_, err := Ensure(context.Background(), t.TempDir(), failing)
	if err == nil || !strings.Contains(err.Error(), "404 Not Found") || !strings.Contains(err.Error(), url) {
		t.Errorf("err %v, want the fetch's error and the URL", err)
	}
}

func TestEnsureRefusesOversize(t *testing.T) {
	zst := zstdBytes(t, testRaw)
	useTestImage(t, zst)
	cache := t.TempDir()
	f := &fetcher{body: append(bytes.Clone(zst), 'x')}
	_, err := Ensure(context.Background(), cache, f.fetch)
	if err == nil || !strings.Contains(err.Error(), "bytes") {
		t.Errorf("err %v, want one naming the size limit", err)
	}
	if names := cacheNames(t, cache); len(names) != 0 {
		t.Errorf("cache holds %v after an oversized download, want nothing", names)
	}
}

func TestEnsureWritesSparse(t *testing.T) {
	const hole = 64 << 20
	image := append(append([]byte("boot sector\n"), make([]byte, hole)...), []byte("root fs\n")...)
	zst := zstdBytes(t, image)
	useTestImage(t, zst)
	cache := t.TempDir()
	if err := os.WriteFile(filepath.Join(cache, File), zst, 0o644); err != nil {
		t.Fatal(err)
	}
	raw, err := Ensure(context.Background(), cache, noFetch(t))
	if err != nil {
		t.Fatal(err)
	}
	assertRaw(t, raw, cache, image)
	info, err := os.Stat(raw)
	if err != nil {
		t.Fatal(err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatalf("no Stat_t for %s", raw)
	}
	// Blocks counts 512-byte units on both macOS and Linux.
	if used := st.Blocks * 512; used >= info.Size()-hole/2 {
		t.Errorf("raw of %d bytes takes %d on disk; the %d-byte zero run was written out", info.Size(), used, hole)
	}
}

// What an Ensure interrupted while it downloaded or unpacked left behind
// goes, and nothing else does.
func TestEnsureRemovesItsLeftovers(t *testing.T) {
	zst := zstdBytes(t, testRaw)
	useTestImage(t, zst)
	cache := t.TempDir()
	for _, name := range []string{"." + File + ".tmp-1", "." + filepath.Base(rawName(cache)) + ".tmp-2", "gvisor.tar.zstd"} {
		if err := os.WriteFile(filepath.Join(cache, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f := &fetcher{body: zst}
	if _, err := Ensure(context.Background(), cache, f.fetch); err != nil {
		t.Fatal(err)
	}
	want := filepath.Base(rawName(cache)) + " " + File + " gvisor.tar.zstd"
	if got := strings.Join(cacheNames(t, cache), " "); got != want {
		t.Errorf("cache holds %s, want %s", got, want)
	}
}

// The pin names one release asset of this repo on the forge, by the form
// Forgejo serves release attachments at.
func TestPinIsConsistent(t *testing.T) {
	if !strings.HasSuffix(File, ".raw.zst") {
		t.Errorf("File %s is not a .raw.zst", File)
	}
	want := "https://git.beagle-stork.ts.net/gavin/allmyram/releases/download/vmimage-" +
		strings.TrimSuffix(strings.TrimPrefix(File, "allmyram-vm-"), ".raw.zst") + "/" + File
	if URL != want {
		t.Errorf("URL %s, want %s", URL, want)
	}
	if len(SHA512) != 128 {
		t.Errorf("SHA512 has %d hex digits, want 128", len(SHA512))
	}
}
