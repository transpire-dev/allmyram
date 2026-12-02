// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package vmpayload

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"

	"allmyram.org/internal/hostrender"
	"allmyram.org/internal/warden"
)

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

// useTestPayload swaps the embedded payload for a small test one until the
// test ends.
func useTestPayload(t *testing.T, payload fs.FS) {
	t.Helper()
	old := payloadFiles
	t.Cleanup(func() { payloadFiles = old })
	payloadFiles = payload
}

func fullTestPayload(t *testing.T) fstest.MapFS {
	return fstest.MapFS{
		"allmyram.gz":        {Data: gz(t, []byte("allmyram linux/arm64\n"))},
		"allmyram-warden.gz": {Data: gz(t, []byte("allmyram-warden linux/arm64\n"))},
	}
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

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// checkSums checks that SHA256SUMS lists exactly the three files the image's
// copy-binaries checks, each with its sum, in sha256sum's format.
func checkSums(t *testing.T, tree map[string]fileState) {
	t.Helper()
	var want strings.Builder
	for _, name := range []string{"allmyram", "allmyram-warden", "warden.json"} {
		want.WriteString(sha256Hex(tree[name].data) + "  " + name + "\n")
	}
	if got := tree["SHA256SUMS"].data; got != want.String() {
		t.Errorf("SHA256SUMS is\n%s\nwant\n%s", got, want.String())
	}
}

func TestAssembleWritesPayload(t *testing.T) {
	useTestPayload(t, fullTestPayload(t))
	state := t.TempDir()
	dir := filepath.Join(state, "vm-bin")
	// What an older binary left behind goes.
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "install.sh"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	w := WardenConfig([]string{"ghcr.io", "registry.example:5000"})
	if err := Assemble(context.Background(), dir, w); err != nil {
		t.Fatal(err)
	}
	first := readTree(t, dir)
	wantFiles := map[string]fileState{
		"allmyram":        {"allmyram linux/arm64\n", 0o755},
		"allmyram-warden": {"allmyram-warden linux/arm64\n", 0o755},
	}
	for name, want := range wantFiles {
		if first[name] != want {
			t.Errorf("%s: got %q mode %v, want %q mode %v", name, first[name].data, first[name].mode, want.data, want.mode)
		}
	}
	if len(first) != 4 {
		t.Errorf("vm-bin holds %d files, want allmyram, allmyram-warden, warden.json and SHA256SUMS: %v", len(first), first)
	}
	for _, name := range []string{"warden.json", "SHA256SUMS"} {
		if m := first[name].mode; m != 0o644 {
			t.Errorf("%s mode %v, want 0644", name, m)
		}
	}
	got, err := warden.ParseConfig([]byte(first["warden.json"].data))
	if err != nil {
		t.Fatalf("warden.json: %v\n%s", err, first["warden.json"].data)
	}
	if !reflect.DeepEqual(got, w) {
		t.Errorf("warden.json parses to %+v, want %+v", got, w)
	}
	checkSums(t, first)

	if err := Assemble(context.Background(), dir, w); err != nil {
		t.Fatal(err)
	}
	if second := readTree(t, dir); !reflect.DeepEqual(second, first) {
		t.Errorf("a rerun changed vm-bin: %v, then %v", first, second)
	}
	// Nothing but vm-bin is left beside it.
	entries, err := os.ReadDir(state)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Errorf("state dir holds %v, want vm-bin only", entries)
	}
}

// The owner's registries reach the warden exactly: no list means the
// warden's defaults, and an empty one allows no registry, which a JSON field
// that is left out when empty would turn into the defaults.
func TestAssembleKeepsRegistries(t *testing.T) {
	useTestPayload(t, fullTestPayload(t))
	for name, registries := range map[string][]string{
		"defaults": nil,
		"none":     {},
		"some":     {"ghcr.io"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "vm-bin")
			if err := Assemble(context.Background(), dir, WardenConfig(registries)); err != nil {
				t.Fatal(err)
			}
			b, err := os.ReadFile(filepath.Join(dir, "warden.json"))
			if err != nil {
				t.Fatal(err)
			}
			got, err := warden.ParseConfig(b)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got.Registries, registries) {
				t.Errorf("registries %#v in\n%s\nwant %#v", got.Registries, b, registries)
			}
			checkSums(t, readTree(t, dir))
		})
	}
}

// The VM's warden reaches allmyram's own containerd, which the image runs
// from the same rendered config as a Linux runner.
func TestWardenConfigNamesOwnContainerd(t *testing.T) {
	if got := WardenConfig(nil).CRISocket; got != hostrender.ContainerdSocket {
		t.Errorf("CRISocket = %q, want %q", got, hostrender.ContainerdSocket)
	}
}

// The runner's warden.json is the one check.sh boots the image with.
func TestWardenConfigMatchesImageCheck(t *testing.T) {
	b, err := os.ReadFile("../../deploy/vmimage/check.sh")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?s)warden\.json" <<'EOF'\n(.*?\n)EOF\n`).FindSubmatch(b)
	if m == nil {
		t.Fatal("check.sh writes no warden.json from a heredoc")
	}
	want, err := warden.ParseConfig(m[1])
	if err != nil {
		t.Fatalf("check.sh's warden.json: %v", err)
	}
	if got := WardenConfig(nil); !reflect.DeepEqual(got, want) {
		t.Errorf("WardenConfig(nil) = %+v\ncheck.sh's = %+v", got, want)
	}
}

// Leftovers are matched by name. With a glob, a state dir whose name holds
// glob characters would reach a sibling the pattern matches.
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
	if err := Assemble(context.Background(), filepath.Join(state, "vm-bin"), WardenConfig(nil)); err != nil {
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
		if err := os.WriteFile(filepath.Join(state, d, "allmyram"), []byte("partial"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := Assemble(context.Background(), filepath.Join(state, "vm-bin"), WardenConfig(nil)); err != nil {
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
	if strings.Join(names, " ") != "vm-bin" {
		t.Errorf("state dir holds %v, want vm-bin", names)
	}
	if got := readTree(t, filepath.Join(state, "vm-bin"))["allmyram"].data; got != "allmyram linux/arm64\n" {
		t.Errorf("vm-bin's allmyram is %q", got)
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
			err := Assemble(context.Background(), filepath.Join(state, "vm-bin"), WardenConfig(nil))
			want := "this allmyram was built without the Mac runner's VM payload; build it with just build-darwin"
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("err %v, want %q", err, want)
			}
			if entries, err := os.ReadDir(state); err != nil || len(entries) != 0 {
				t.Errorf("state dir holds %v, %v; want nothing", entries, err)
			}
		})
	}
}

// AddWardenConfig is how a directory of freshly built binaries (the darwin
// integration tests') gets the same warden.json and SHA256SUMS.
func TestAddWardenConfig(t *testing.T) {
	dir := t.TempDir()
	for name, data := range map[string]string{"allmyram": "a\n", "allmyram-warden": "w\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := AddWardenConfig(dir, WardenConfig(nil)); err != nil {
		t.Fatal(err)
	}
	tree := readTree(t, dir)
	if len(tree) != 4 {
		t.Errorf("dir holds %v, want the two binaries, warden.json and SHA256SUMS", tree)
	}
	checkSums(t, tree)
	// The binaries must be there to be summed.
	if err := AddWardenConfig(t.TempDir(), WardenConfig(nil)); err == nil {
		t.Error("AddWardenConfig summed binaries that are not there")
	}
}
