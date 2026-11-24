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
	"slices"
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
	oldLinux, oldPayload, oldHash, oldMax := linuxFiles, payloadFiles, gvisorSHA512, maxGVisorBytes
	t.Cleanup(func() { linuxFiles, payloadFiles, gvisorSHA512, maxGVisorBytes = oldLinux, oldPayload, oldHash, oldMax })
	maxGVisorBytes = int64(len(testGVisor))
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

	// A download bigger than the tarball can be is cut off and refused.
	bigCache := filepath.Join(state, "cache4")
	f = &fetcher{body: append(bytes.Clone(testGVisor), 'x')}
	err = Assemble(ctx, dir, bigCache, nil, f.fetch)
	if err == nil || !strings.Contains(err.Error(), "bytes") {
		t.Errorf("oversized download: err %v, want one naming the size limit", err)
	}
	if entries, err := os.ReadDir(bigCache); err != nil || len(entries) != 0 {
		t.Errorf("oversized download: cache holds %v, %v; want it empty", entries, err)
	}
}

// Leftovers are found by name, not by pattern: a state dir whose name holds
// glob characters must not reach a sibling the pattern would match.
func TestAssembleCleansOnlyItsOwnLeftovers(t *testing.T) {
	useTestPayload(t, fullTestPayload(t))
	root := t.TempDir()
	// As a glob, root/a[b]/.vm-bin.tmp-* matches root/ab/.vm-bin.tmp-*.
	state := filepath.Join(root, "a[b]")
	other := filepath.Join(root, "ab", ".vm-bin.tmp-other")
	for _, d := range []string{state, other} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	f := &fetcher{body: testGVisor}
	if err := Assemble(context.Background(), filepath.Join(state, "vm-bin"), filepath.Join(state, "cache"), nil, f.fetch); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Errorf("a directory outside the state dir was removed: %v", err)
	}
}

// An Assemble interrupted between its two renames leaves vm-bin missing, the
// new contents in .vm-bin.tmp-X and the old in .vm-bin.tmp-X.old. The next
// one builds vm-bin afresh and removes both.
func TestAssembleRecoversFromAnInterruptedSwap(t *testing.T) {
	useTestPayload(t, fullTestPayload(t))
	state := t.TempDir()
	for _, d := range []string{".vm-bin.tmp-123", ".vm-bin.tmp-123.old"} {
		if err := os.MkdirAll(filepath.Join(state, d), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(state, d, "install.sh"), []byte("partial"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f := &fetcher{body: testGVisor}
	if err := Assemble(context.Background(), filepath.Join(state, "vm-bin"), filepath.Join(state, "cache"), nil, f.fetch); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(state)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if strings.Join(names, " ") != "cache vm-bin" {
		t.Errorf("state dir holds %v, want cache and vm-bin", names)
	}
	if got := readTree(t, filepath.Join(state, "vm-bin"))["install.sh"].data; got != "#!/usr/bin/env bash\necho install\n" {
		t.Errorf("vm-bin's install.sh is %q", got)
	}
}

// The embedded deploy/linux is exactly what install.sh --vm reads from beside
// itself: nothing it needs is missing, and nothing else (a README, the
// runner's unit) is there to change the VM's build hash.
func TestEmbeddedLinuxFilesAreWhatInstallVMReads(t *testing.T) {
	b, err := fs.ReadFile(linuxFiles, "install.sh")
	if err != nil {
		t.Fatal(err)
	}
	script := string(b)
	// The two unit_files arrays: --vm's first, the Linux runner's second.
	arrays := regexp.MustCompile(`unit_files=\(([^)]*)\)`).FindAllStringSubmatch(script, -1)
	if len(arrays) != 2 {
		t.Fatalf("install.sh has %d unit_files lists, want 2 (--vm's, then the runner's)", len(arrays))
	}
	vmUnits, runnerUnits := strings.Fields(arrays[0][1]), strings.Fields(arrays[1][1])
	checked := regexp.MustCompile(`for f in "\$\{unit_files\[@\]\}" ([^;]*); do`).FindStringSubmatch(script)
	if checked == nil {
		t.Fatal("install.sh no longer checks its sibling files in one loop")
	}
	want := map[string]bool{"install.sh": true}
	for _, name := range append(vmUnits, strings.Fields(checked[1])...) {
		want[name] = true
	}
	// Every $here/NAME it reads must be in want, or be one --vm never reads:
	// the runner's own units, or registries, which Assemble writes itself.
	notVM := map[string]bool{"registries": true}
	for _, u := range runnerUnits {
		if !slices.Contains(vmUnits, u) {
			notVM[u] = true
		}
	}
	for _, m := range regexp.MustCompile(`\$here/([A-Za-z0-9._-]+)`).FindAllStringSubmatch(script, -1) {
		if !want[m[1]] && !notVM[m[1]] {
			t.Errorf("install.sh reads %s, which is neither embedded nor runner-only", m[1])
		}
	}

	got := map[string]bool{}
	err = fs.WalkDir(linuxFiles, ".", func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			got[path] = true
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for name := range want {
		if !got[name] {
			t.Errorf("install.sh --vm needs %s, which is not embedded", name)
		}
	}
	for name := range got {
		if !want[name] {
			t.Errorf("%s is embedded, but install.sh --vm does not read it", name)
		}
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
