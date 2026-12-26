// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package vmimage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/klauspost/compress/zstd"

	"allmyram.org/deploy"
	"allmyram.org/internal/components"
	"allmyram.org/internal/hostrender"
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

// testRaw stands in for the 2 GiB disk image: some data, a hole, more data
// and a tail of zeros, which writeSparse only seeks over and a sparse raw
// must still be as long as. The tail ends partway through a block.
var testRaw = slices.Concat([]byte("a disk image for tests\n"), make([]byte, 3*4096), []byte("more data\n"), make([]byte, 2*4096+100))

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

// filesystemKeepsHoles reports whether a file in dir that is seeked over a
// hole of size bytes shows less than half of it in its block count. A gVisor
// sandbox's /tmp reports the file's rounded size instead, so the count can't
// tell whether a hole is there.
func filesystemKeepsHoles(t *testing.T, dir string, size int64) bool {
	t.Helper()
	f, err := os.CreateTemp(dir, "probe-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if _, err := f.WriteAt([]byte{1}, size); err != nil {
		t.Fatal(err)
	}
	info, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatalf("no Stat_t for %s", f.Name())
	}
	return st.Blocks*512 < size/2
}

func TestEnsureWritesSparse(t *testing.T) {
	const hole = 64 << 20
	cache := t.TempDir()
	if !filesystemKeepsHoles(t, cache, hole) {
		t.Skip("the filesystem under t.TempDir() reports no hole in a seeked-over file's block count, as a gVisor sandbox's does")
	}
	image := append(append([]byte("boot sector\n"), make([]byte, hole)...), []byte("root fs\n")...)
	zst := zstdBytes(t, image)
	useTestImage(t, zst)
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
	for _, name := range []string{"." + File + ".tmp-1", "." + filepath.Base(rawName(cache)) + ".tmp-2", "notes.txt"} {
		if err := os.WriteFile(filepath.Join(cache, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f := &fetcher{body: zst}
	if _, err := Ensure(context.Background(), cache, f.fetch); err != nil {
		t.Fatal(err)
	}
	want := filepath.Base(rawName(cache)) + " " + File + " notes.txt"
	if got := strings.Join(cacheNames(t, cache), " "); got != want {
		t.Errorf("cache holds %s, want %s", got, want)
	}
}

// writeCacheFiles puts a small file of each name in cacheDir.
func writeCacheFiles(t *testing.T, cacheDir string, names ...string) {
	t.Helper()
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(cacheDir, n), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// Ensure removes the images of other revisions, the temporary files
// interrupted unpacks of them left, and the gvisor.tar.zstd earlier runners
// kept. It keeps the pinned image and every other file, including
// look-alikes, a directory, and a symlink named like an old image.
func TestEnsurePrunesOldImages(t *testing.T) {
	zst := zstdBytes(t, testRaw)
	useTestImage(t, zst)
	cache := t.TempDir()
	old := []string{
		"allmyram-vm-2150.15.0-3.raw.zst", "allmyram-vm-2150.15.0-3.raw",
		"allmyram-vm-2150.14.2-1.raw.zst", "allmyram-vm-2150.14.2-1.raw", "allmyram-vm-2149.9.9-12.raw",
		".allmyram-vm-2150.15.0-3.raw.zst.tmp-123", ".allmyram-vm-2150.15.0-3.raw.tmp-456",
		".allmyram-vm-2150.14.2-1.raw.zst.tmp-vm-image-cache",
		"gvisor.tar.zstd",
	}
	keep := []string{
		"notes.txt", "allmyram-vm-2150.15.0-3.raw.bak", "allmyram-vm-latest.raw",
		"xallmyram-vm-2150.15.0-3.raw", "allmyram-vm-2150.15.0-3.raw.zst.sig",
		"gvisor.tar.zst", "gvisor.tar.zstd.sha512",
		".allmyram-vm-2150.14.2-1.raw.tmp-vm-image-cache",
		// A newer image, staged by `just vm-image-cache` before the runner that pins it is installed, and its
		// temporary copy; a temporary name with anything but digits after tmp-.
		// Revisions well past the pin's, so a repin doesn't make them the pinned image.
		"allmyram-vm-2150.15.0-50.raw.zst", "allmyram-vm-2150.15.0-100.raw", "allmyram-vm-2151.0.0-1.raw.zst",
		".allmyram-vm-2150.15.0-50.raw.zst.tmp-vm-image-cache", ".allmyram-vm-2150.15.0-3.raw.tmp-456.bak",
	}
	writeCacheFiles(t, cache, old...)
	writeCacheFiles(t, cache, keep...)
	if err := os.Mkdir(filepath.Join(cache, "allmyram-vm-2150.15.0-2.raw"), 0o755); err != nil {
		t.Fatal(err)
	}
	keep = append(keep, "allmyram-vm-2150.15.0-2.raw")
	outside := t.TempDir()
	writeCacheFiles(t, outside, "target")
	if err := os.Symlink(filepath.Join(outside, "target"), filepath.Join(cache, "allmyram-vm-2150.15.0-1.raw")); err != nil {
		t.Fatal(err)
	}
	keep = append(keep, "allmyram-vm-2150.15.0-1.raw")
	f := &fetcher{body: zst}
	raw, err := Ensure(context.Background(), cache, f.fetch)
	if err != nil {
		t.Fatal(err)
	}
	assertRaw(t, raw, cache, testRaw)
	want := append([]string{File, filepath.Base(rawName(cache))}, keep...)
	slices.Sort(want)
	if got := cacheNames(t, cache); !slices.Equal(got, want) {
		t.Errorf("cache holds %v, want %v", got, want)
	}
	if _, err := os.Stat(filepath.Join(outside, "target")); err != nil {
		t.Errorf("the symlink's target is gone: %v", err)
	}
}

// An Ensure that fails leaves the old images, so a runner that can't get the
// pinned one has not lost what it had.
func TestEnsureKeepsOldImagesWhenDownloadFails(t *testing.T) {
	zst := zstdBytes(t, testRaw)
	useTestImage(t, zst)
	cache := t.TempDir()
	writeCacheFiles(t, cache, "allmyram-vm-2150.15.0-3.raw.zst", "allmyram-vm-2150.15.0-3.raw", "gvisor.tar.zstd")
	f := &fetcher{body: []byte("not the image")}
	if _, err := Ensure(context.Background(), cache, f.fetch); err == nil {
		t.Fatal("Ensure succeeded with a wrong download")
	}
	want := "allmyram-vm-2150.15.0-3.raw allmyram-vm-2150.15.0-3.raw.zst gvisor.tar.zstd"
	if got := strings.Join(cacheNames(t, cache), " "); got != want {
		t.Errorf("cache holds %s, want %s", got, want)
	}
}

// With the pinned image already cached, an old one goes and nothing is
// fetched.
func TestEnsurePrunesWithPinnedImageCached(t *testing.T) {
	zst := zstdBytes(t, testRaw)
	useTestImage(t, zst)
	cache := t.TempDir()
	if err := os.WriteFile(filepath.Join(cache, File), zst, 0o644); err != nil {
		t.Fatal(err)
	}
	writeCacheFiles(t, cache, "allmyram-vm-2150.15.0-3.raw.zst")
	if _, err := Ensure(context.Background(), cache, noFetch(t)); err != nil {
		t.Fatal(err)
	}
	want := filepath.Base(rawName(cache)) + " " + File
	if got := strings.Join(cacheNames(t, cache), " "); got != want {
		t.Errorf("cache holds %s, want %s", got, want)
	}
}

// A restart with the pinned raw already unpacked prunes too, for a runner
// whose earlier prune failed.
func TestEnsurePrunesWithPinnedRawUnpacked(t *testing.T) {
	zst := zstdBytes(t, testRaw)
	useTestImage(t, zst)
	cache := t.TempDir()
	if err := os.WriteFile(filepath.Join(cache, File), zst, 0o644); err != nil {
		t.Fatal(err)
	}
	f := &fetcher{body: zst}
	if _, err := Ensure(context.Background(), cache, f.fetch); err != nil {
		t.Fatal(err)
	}
	writeCacheFiles(t, cache, "allmyram-vm-2150.15.0-3.raw")
	if _, err := Ensure(context.Background(), cache, noFetch(t)); err != nil {
		t.Fatal(err)
	}
	want := filepath.Base(rawName(cache)) + " " + File
	if got := strings.Join(cacheNames(t, cache), " "); got != want {
		t.Errorf("cache holds %s, want %s", got, want)
	}
}

// The pin names one release asset of this repo on GitHub Releases.
func TestPinIsConsistent(t *testing.T) {
	if !strings.HasSuffix(File, ".raw.zst") {
		t.Errorf("File %s is not a .raw.zst", File)
	}
	want := "https://github.com/transpire-dev/allmyram/releases/download/vmimage-" +
		strings.TrimSuffix(strings.TrimPrefix(File, "allmyram-vm-"), ".raw.zst") + "/" + File
	if URL != want {
		t.Errorf("URL %s, want %s", URL, want)
	}
	if len(SHA512) != 128 {
		t.Errorf("SHA512 has %d hex digits, want 128", len(SHA512))
	}
}

// The pinned image is the one the components file names: a build names its
// file for image mac's Garden Linux tag and revision, so a revision bumped
// for a rebuild fails here until that build is published and pinned.
func TestPinIsTheComponentsFilesImage(t *testing.T) {
	f, err := components.Load()
	if err != nil {
		t.Fatal(err)
	}
	img := f.Images["mac"]
	if want := fmt.Sprintf("allmyram-vm-%s-%d.raw.zst", img.GardenLinuxTag, img.Revision); File != want {
		t.Errorf("File is %s, but the components file names %s; publish that build (just vm-image-publish) and pin its File, URL and SHA512", File, want)
	}
}

// stagedFiles lists, relative to the repo, every source of a file
// deploy/vmimage/build.sh puts into the image: the components file, the
// templates hostrender.MacImage renders, and the whole of the allmyram
// feature.
func stagedFiles(t *testing.T, repo string) []string {
	t.Helper()
	files := []string{
		"deploy/components.toml",
		"deploy/linux/containerd.toml",
		"deploy/linux/allmyram-runsc.toml",
		"deploy/linux/05-allmyram-egress.conflist",
		"deploy/linux/egress.nft",
		"deploy/linux/allmyram.slice",
		"deploy/linux/allmyram-jobs.slice",
		"deploy/linux/50-allmyram.rules",
		"deploy/linux/allmyram-containerd.service",
		"deploy/linux/allmyram-containerd-egress-proxy.conf",
		"deploy/linux/allmyram-egress.service",
		"deploy/linux/allmyram-warden.service",
		"deploy/linux/allmyram-proxy.service",
	}
	feature := filepath.Join(repo, "deploy", "vmimage", "feature")
	err := filepath.WalkDir(feature, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(repo, path)
		files = append(files, filepath.ToSlash(rel))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// The image was built from the components file and the rendered files the
// repo has now. A change to either needs a new build and pin, so no pin, no
// component and no rendered file reaches the hosts while the Mac VM stays
// behind.
func TestImageBuiltFromCurrentInputs(t *testing.T) {
	const fix = "rebuild the image (just vm-image) and repin internal/vmimage with the digests the build prints"
	sum := sha256.Sum256(deploy.Components)
	if got := hex.EncodeToString(sum[:]); ComponentsDigest != got {
		t.Errorf("ComponentsDigest is %q, but the components file's is %s; %s", ComponentsDigest, got, fix)
	}
	files, err := hostrender.MacImage(hostrender.Images["mac"])
	if err != nil {
		t.Fatal(err)
	}
	if got := hostrender.Digest(files); RenderedDigest != got {
		t.Errorf("RenderedDigest is %q, but the rendered files' is %s; %s", RenderedDigest, got, fix)
	}
}

// Parts of files that decide what build.sh stages, pinned by the part alone
// so the rest of the file (help text, other subcommands) can change freely.
// Each key is the file and the part, as stagedSources holds it.
var stagedSections = map[string]func(t *testing.T, repo string) []byte{
	// The host payload's files, which build.sh unpacks into the image.
	"deploy/tools/components/payload.go (payloadParts)": func(t *testing.T, repo string) []byte {
		return goVarSource(t, filepath.Join(repo, "deploy", "tools", "components", "payload.go"), "payloadParts")
	},
	// build.sh's staging of the feature, the rendered files and the components.
	"deploy/vmimage/build.sh (feature staging)": func(t *testing.T, repo string) []byte {
		return linesBetween(t, filepath.Join(repo, "deploy", "vmimage", "build.sh"), `step "feature"`, `step "build VM"`)
	},
}

// goVarSource returns the source text of the package-level var name in the Go
// file path.
func goVarSource(t *testing.T, path, name string) []byte {
	t.Helper()
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range f.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.VAR {
			continue
		}
		for _, spec := range gen.Specs {
			vs := spec.(*ast.ValueSpec)
			if len(vs.Names) == 1 && vs.Names[0].Name == name {
				return src[fset.Position(vs.Pos()).Offset:fset.Position(vs.End()).Offset]
			}
		}
	}
	t.Fatalf("%s has no var %s", path, name)
	return nil
}

// linesBetween returns the lines of path from the one that is from up to,
// not including, the one that is to.
func linesBetween(t *testing.T, path, from, to string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.SplitAfter(string(b), "\n")
	start := slices.IndexFunc(lines, func(l string) bool { return strings.TrimSpace(l) == from })
	if start < 0 {
		t.Fatalf("%s has no line %s", path, from)
	}
	end := slices.IndexFunc(lines[start:], func(l string) bool { return strings.TrimSpace(l) == to })
	if end < 0 {
		t.Fatalf("%s has no line %s after %s", path, to, from)
	}
	return []byte(strings.Join(lines[start:start+end], ""))
}

// The image holds these files' contents as they were when it was built, and
// was staged by these parts of build.sh and the components tool. Any change
// to one is a change to the image, which needs a new build and pin.
func TestStagedSourcesArePinned(t *testing.T) {
	repo, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	const fix = "rebuild the image (just vm-image) and repin internal/vmimage"
	sources := map[string][]byte{}
	for _, f := range stagedFiles(t, repo) {
		b, err := os.ReadFile(filepath.Join(repo, f))
		if err != nil {
			t.Errorf("%v; %s", err, fix)
			continue
		}
		sources[f] = b
	}
	for key, read := range stagedSections {
		sources[key] = read(t, repo)
	}
	for f, b := range sources {
		sum := sha256.Sum256(b)
		got := hex.EncodeToString(sum[:])
		want, ok := stagedSources[f]
		switch {
		case !ok:
			t.Errorf("%s is staged into the image but not pinned in stagedSources (sha256 %s); %s", f, got, fix)
		case got != want:
			t.Errorf("%s has sha256 %s, but the image was built from %s; %s", f, got, want, fix)
		}
	}
	for f := range stagedSources {
		if _, ok := sources[f]; !ok {
			t.Errorf("stagedSources pins %s, which build.sh no longer stages; %s", f, fix)
		}
	}
}

// truncatedReader yields data, then fails with err.
type truncatedReader struct {
	data []byte
	err  error
}

func (r *truncatedReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, r.err
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

// Only io.EOF ends the image. zstd's decoder can report a truncated stream
// as io.ErrUnexpectedEOF, which must fail the unpack.
func TestWriteSparseFailsOnUnexpectedEOF(t *testing.T) {
	for _, n := range []int{0, 100, 4096, 1 << 20, 1<<20 + 7} {
		f, err := os.CreateTemp(t.TempDir(), "raw")
		if err != nil {
			t.Fatal(err)
		}
		r := &truncatedReader{data: bytes.Repeat([]byte{1}, n), err: io.ErrUnexpectedEOF}
		if err := writeSparse(f, r); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("after %d bytes: writeSparse = %v, want io.ErrUnexpectedEOF", n, err)
		}
		f.Close()
	}
}

// An unpack of a truncated image fails, and leaves no raw behind.
func TestUnpackFailsOnTruncatedImage(t *testing.T) {
	zst := zstdBytes(t, slices.Concat(bytes.Repeat([]byte("data"), 1<<18), testRaw))
	dir := t.TempDir()
	short := filepath.Join(dir, File)
	if err := os.WriteFile(short, zst[:len(zst)-8], 0o644); err != nil {
		t.Fatal(err)
	}
	raw := rawName(dir)
	if err := unpack(short, raw); err == nil {
		t.Error("unpack of a truncated image succeeded")
	}
	if got := strings.Join(cacheNames(t, dir), " "); got != File {
		t.Errorf("dir holds %s after a failed unpack, want %s only", got, File)
	}
}

// assertWebPageError checks that err tells the owner the server sent a web
// page, asks whether the release is published and says how to seed the
// cache, and that the cache is left empty.
func assertWebPageError(t *testing.T, err error, cache string) {
	t.Helper()
	if err == nil {
		t.Fatal("Ensure succeeded on a web page")
	}
	for _, want := range []string{"web page", "published", filepath.Join(cache, File), "just vm-image-cache"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err %q does not mention %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "sha512") {
		t.Errorf("err %q reports a sha512 mismatch for a web page", err)
	}
	if names := cacheNames(t, cache); len(names) != 0 {
		t.Errorf("cache holds %v after a web page, want nothing", names)
	}
}

// Forgejo answers an unpublished release's download link with its login
// page and a 200.
func TestEnsureReportsWebPage(t *testing.T) {
	useTestImage(t, zstdBytes(t, testRaw))
	cache := t.TempDir()
	f := &fetcher{body: []byte("<!DOCTYPE html>\n<html><head><title>Sign in - Forgejo</title></head></html>\n")}
	_, err := Ensure(context.Background(), cache, f.fetch)
	assertWebPageError(t, err, cache)
}

// A fetch that saw the server's Content-Type say text/html returns
// ErrWebPage, and Ensure explains it the same way.
func TestEnsureReportsWebPageFromFetch(t *testing.T) {
	useTestImage(t, zstdBytes(t, testRaw))
	cache := t.TempDir()
	html := func(context.Context, string) (io.ReadCloser, error) {
		return nil, fmt.Errorf("%w (Content-Type text/html; charset=utf-8)", ErrWebPage)
	}
	_, err := Ensure(context.Background(), cache, html)
	assertWebPageError(t, err, cache)
}

// build-vm.yaml names the Debian image the components file pins, which
// build.sh downloads and checks.
func TestBuildVMMatchesComponentsFile(t *testing.T) {
	f, err := components.Load()
	if err != nil {
		t.Fatal(err)
	}
	img := f.Images["mac"]
	b, err := os.ReadFile("../../deploy/vmimage/build-vm.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if want := `digest: "sha512:` + img.BuildVMSHA512 + `"`; !strings.Contains(string(b), want) {
		t.Errorf("build-vm.yaml lacks %s, the components file's build_vm_sha512", want)
	}
	if want := "/" + path.Base(img.BuildVMURL) + "\n"; !strings.Contains(string(b), want) {
		t.Errorf("build-vm.yaml's image location does not end in %s, the components file's build_vm_url", want)
	}
}

// The containerd config's socket group is allmyram-warden's gid, which the
// image's sysusers.d fixes.
func TestWardenGIDMatchesSysusers(t *testing.T) {
	b, err := os.ReadFile("../../deploy/vmimage/feature/allmyram/file.include/usr/lib/sysusers.d/allmyram.conf")
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("\nu allmyram-warden %d ", hostrender.Images["mac"].WardenGID)
	if !strings.Contains(string(b), want) {
		t.Errorf("sysusers.d/allmyram.conf lacks %q, the gid the containerd config is rendered with", strings.TrimSpace(want))
	}
}
