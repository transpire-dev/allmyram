// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"allmyram.org/job"
)

// newTestPadStore makes a store in a temporary directory, logging into the
// returned buffer. A cleanup makes the tree removable, since pads hold
// read-only directories that t.TempDir's own cleanup can't empty.
func newTestPadStore(t *testing.T) (*padStore, *bytes.Buffer) {
	t.Helper()
	dir := t.TempDir()
	t.Cleanup(func() { makeRemovable(dir) })
	logs := &bytes.Buffer{}
	p, err := newPadStore(filepath.Join(dir, "pads"), slog.New(slog.NewTextHandler(logs, nil)), 0)
	if err != nil {
		t.Fatal(err)
	}
	return p, logs
}

// stageClone makes a directory beside the store's root, on its filesystem
// as a run's staged clone is, holding files (name -> contents).
func stageClone(t *testing.T, p *padStore, files map[string]string) string {
	t.Helper()
	dir, err := os.MkdirTemp(filepath.Dir(p.root), "clone")
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// publishFiles publishes a clone holding files and returns its version.
func publishFiles(t *testing.T, p *padStore, ref padRef, files map[string]string) string {
	t.Helper()
	version, _, err := p.publish(ref, stageClone(t, p, files), 0)
	if err != nil {
		t.Fatalf("publish %+v: %v", ref, err)
	}
	return version
}

// cloneWho clones ref out and returns its "who" file, or "" if the clone is
// empty.
func cloneWho(t *testing.T, p *padStore, ref padRef, fresh bool) string {
	t.Helper()
	dst := filepath.Join(t.TempDir(), "clone")
	if err := p.cloneOut(context.Background(), ref, fresh, dst); err != nil {
		t.Fatalf("cloneOut %+v: %v", ref, err)
	}
	entries, err := os.ReadDir(dst)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) == 0 {
		return ""
	}
	body, err := os.ReadFile(filepath.Join(dst, "who"))
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func pointerPath(t *testing.T, p *padStore, ref padRef) string {
	t.Helper()
	dir, err := p.padDir(ref)
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "pointers", pointerName(ref))
}

func setMtime(t *testing.T, path string, when time.Time) {
	t.Helper()
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatal(err)
	}
}

func exists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Lstat(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

const testRepo = "0123456789abcdef0123456789abcdef01234567"

func repoPad(branch string) padRef {
	return padRef{Scope: job.PadRepo, Repo: testRepo, Name: "target", Branch: branch}
}

func TestCloneOutPicksTheSource(t *testing.T) {
	t.Parallel()
	p, _ := newTestPadStore(t)
	base := time.Now().Add(-time.Hour)

	if got := cloneWho(t, p, repoPad("main"), false); got != "" {
		t.Errorf("a pad with no versions cloned %q, want empty", got)
	}

	publishFiles(t, p, repoPad("main"), map[string]string{"who": "main"})
	setMtime(t, pointerPath(t, p, repoPad("main")), base)
	publishFiles(t, p, repoPad("feat"), map[string]string{"who": "feat"})
	setMtime(t, pointerPath(t, p, repoPad("feat")), base.Add(time.Minute))
	publishFiles(t, p, repoPad(""), map[string]string{"who": "detached"})
	setMtime(t, pointerPath(t, p, repoPad("")), base.Add(2*time.Minute))
	// A pointer naming a version that is gone, and the newest of all.
	gone := pointerPath(t, p, repoPad("gone"))
	if err := os.WriteFile(gone, []byte("0000000000000000001-abcd\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	setMtime(t, gone, base.Add(3*time.Minute))

	for _, c := range []struct {
		name  string
		ref   padRef
		fresh bool
		want  string
	}{
		{"the branch's own version", repoPad("main"), false, "main"},
		{"another branch's newest version", repoPad("new"), false, "feat"},
		{"a missing version falls through", repoPad("gone"), false, "feat"},
		{"a detached HEAD, its slot newest", repoPad(""), false, "detached"},
		{"fresh", repoPad("main"), true, ""},
		{"another repo", padRef{Scope: job.PadRepo, Repo: strings.Repeat("f", 40), Name: "target", Branch: "main"}, false, ""},
		{"a global pad with no versions", padRef{Scope: job.PadGlobal, Name: "target"}, false, ""},
	} {
		if got := cloneWho(t, p, c.ref, c.fresh); got != c.want {
			t.Errorf("%s: cloned %q, want %q", c.name, got, c.want)
		}
	}

	// A detached HEAD starts from the repo's newest version on any
	// pointer, not its own slot first.
	setMtime(t, pointerPath(t, p, repoPad("feat")), base.Add(4*time.Minute))
	if got := cloneWho(t, p, repoPad(""), false); got != "feat" {
		t.Errorf("a detached HEAD, a branch newest: cloned %q, want feat", got)
	}

	publishFiles(t, p, padRef{Scope: job.PadGlobal, Name: "target", Branch: "ignored"}, map[string]string{"who": "global"})
	if got := cloneWho(t, p, padRef{Scope: job.PadGlobal, Name: "target", Branch: "other"}, false); got != "global" {
		t.Errorf("global pad cloned %q, want global", got)
	}

	long := strings.Repeat("b", 255)
	publishFiles(t, p, repoPad(long), map[string]string{"who": "long"})
	if got := cloneWho(t, p, repoPad(long), false); got != "long" {
		t.Errorf("a 255-byte branch cloned %q, want long", got)
	}
}

func TestCloneOutKeepsTimesAndMarksUse(t *testing.T) {
	t.Parallel()
	p, _ := newTestPadStore(t)
	clone := stageClone(t, p, map[string]string{"who": "main"})
	old := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	setMtime(t, filepath.Join(clone, "who"), old)
	version, _, err := p.publish(repoPad("main"), clone, 0)
	if err != nil {
		t.Fatal(err)
	}
	setMtime(t, version, old)

	before := time.Now().Add(-time.Second)
	dst := filepath.Join(t.TempDir(), "clone")
	if err := p.cloneOut(context.Background(), repoPad("main"), false, dst); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(dst, "who"))
	if err != nil {
		t.Fatal(err)
	}
	if !fi.ModTime().Equal(old) {
		t.Errorf("cloned file's mtime %v, want %v", fi.ModTime(), old)
	}
	vi, err := os.Stat(version)
	if err != nil {
		t.Fatal(err)
	}
	if vi.ModTime().Before(before) {
		t.Errorf("source version's mtime %v was not set to now", vi.ModTime())
	}
}

func TestCloneOutRefusesACancelledContext(t *testing.T) {
	t.Parallel()
	p, _ := newTestPadStore(t)
	publishFiles(t, p, repoPad("main"), map[string]string{"who": "main"})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	dst := filepath.Join(t.TempDir(), "clone")
	if err := p.cloneOut(ctx, repoPad("main"), false, dst); !errors.Is(err, context.Canceled) {
		t.Errorf("cloneOut with a cancelled context: %v", err)
	}
	if exists(t, dst) {
		t.Error("cloneOut with a cancelled context made its destination")
	}
}

// A clone with an already cancelled context copies nothing and returns the context's error.
func TestCloneTreeRefusesACancelledContext(t *testing.T) {
	t.Parallel()
	src := filepath.Join(t.TempDir(), "src")
	for i := range 50 {
		f := filepath.Join(src, fmt.Sprintf("d%d", i%5), fmt.Sprintf("f%d", i))
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	dst := filepath.Join(t.TempDir(), "dst")
	if err := cloneTree(ctx, src, dst); !errors.Is(err, context.Canceled) {
		t.Fatalf("cloneTree with a cancelled context: %v, want context.Canceled", err)
	}
	var copied int
	err := filepath.WalkDir(dst, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			copied++
		}
		return err
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	if copied != 0 {
		t.Errorf("a cancelled clone copied %d files", copied)
	}
}

func TestPadRefMustNameOneDirectory(t *testing.T) {
	t.Parallel()
	p, _ := newTestPadStore(t)
	for _, ref := range []padRef{
		{Scope: job.PadRepo, Repo: "../x", Name: "target"},
		{Scope: job.PadRepo, Repo: "", Name: "target"},
		{Scope: job.PadGlobal, Name: ".."},
		{Scope: job.PadGlobal, Name: "a/b"},
		{Scope: "other", Name: "target"},
	} {
		if err := p.cloneOut(context.Background(), ref, false, filepath.Join(t.TempDir(), "c")); err == nil {
			t.Errorf("cloneOut %+v: no error", ref)
		}
		if _, _, err := p.publish(ref, stageClone(t, p, nil), 0); err == nil {
			t.Errorf("publish %+v: no error", ref)
		}
	}
}

func TestPublishBecomesLatest(t *testing.T) {
	t.Parallel()
	p, _ := newTestPadStore(t)
	v1 := publishFiles(t, p, repoPad("main"), map[string]string{"who": "one"})
	v2 := publishFiles(t, p, repoPad("main"), map[string]string{"who": "two"})
	ptr, err := os.ReadFile(pointerPath(t, p, repoPad("main")))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(ptr)); got != filepath.Base(v2) {
		t.Errorf("pointer names %q, want %q", got, filepath.Base(v2))
	}
	if exists(t, v1) {
		t.Error("the replaced version is still there")
	}
	if got := cloneWho(t, p, repoPad("main"), false); got != "two" {
		t.Errorf("cloned %q, want two", got)
	}
	if filepath.Base(v1) >= filepath.Base(v2) {
		t.Errorf("version ids %q, %q don't sort by age", filepath.Base(v1), filepath.Base(v2))
	}
}

func TestPublishWaitsForClonesInFlight(t *testing.T) {
	t.Parallel()
	p, _ := newTestPadStore(t)
	v1 := publishFiles(t, p, repoPad("main"), map[string]string{"who": "one"})

	started, release := make(chan struct{}), make(chan struct{})
	p.clone = func(ctx context.Context, src, dst string) error {
		close(started)
		<-release
		return cloneTree(ctx, src, dst)
	}
	dst := filepath.Join(t.TempDir(), "clone")
	done := make(chan error)
	go func() { done <- p.cloneOut(context.Background(), repoPad("main"), false, dst) }()
	<-started

	publishFiles(t, p, repoPad("main"), map[string]string{"who": "two"})
	if !exists(t, v1) {
		t.Fatal("the version being cloned was deleted")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if exists(t, v1) {
		t.Error("the replaced version outlived its last clone")
	}
	body, err := os.ReadFile(filepath.Join(dst, "who"))
	if err != nil || string(body) != "one" {
		t.Errorf("the clone holds %q, %v; want one", body, err)
	}
}

func TestPublishSanitizes(t *testing.T) {
	t.Parallel()
	p, _ := newTestPadStore(t)
	clone := stageClone(t, p, map[string]string{"locked/f": "secret", "ro/f": "read only"})

	// A socket's path must be short (about 104 bytes on macOS), so it is
	// made in a short directory and moved into the clone.
	short, err := os.MkdirTemp("", "pad")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(short)
	for _, name := range []string{"sock", "ro/sock"} {
		ln, err := net.Listen("unix", filepath.Join(short, "s"))
		if err != nil {
			t.Fatal(err)
		}
		ln.(*net.UnixListener).SetUnlinkOnClose(false)
		ln.Close()
		if err := os.Rename(filepath.Join(short, "s"), filepath.Join(clone, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := syscall.Mkfifo(filepath.Join(clone, "fifo"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		mode os.FileMode
	}{{"locked/f", 0}, {"locked", 0}, {"ro/f", 0o444}, {"ro", 0o555}} {
		if err := os.Chmod(filepath.Join(clone, c.name), c.mode); err != nil {
			t.Fatal(err)
		}
	}

	version, _, err := p.publish(repoPad("main"), clone, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"sock", "ro/sock", "fifo"} {
		if exists(t, filepath.Join(version, name)) {
			t.Errorf("%s was published", name)
		}
	}
	for name, want := range map[string]os.FileMode{
		"locked": 0o500 | fs.ModeDir, "locked/f": 0o400,
		"ro": 0o555 | fs.ModeDir, "ro/f": 0o444,
	} {
		fi, err := os.Lstat(filepath.Join(version, name))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode() != want {
			t.Errorf("%s has mode %v, want %v", name, fi.Mode(), want)
		}
	}

	dst := filepath.Join(t.TempDir(), "clone")
	t.Cleanup(func() { makeRemovable(dst) })
	if err := p.cloneOut(context.Background(), repoPad("main"), false, dst); err != nil {
		t.Fatalf("cloning the sanitized version: %v", err)
	}
	if body, err := os.ReadFile(filepath.Join(dst, "locked/f")); err != nil || string(body) != "secret" {
		t.Errorf("cloned locked/f holds %q, %v", body, err)
	}

	publishFiles(t, p, repoPad("main"), map[string]string{"who": "next"})
	if exists(t, version) {
		t.Error("the sanitized version could not be deleted")
	}
}

// TestPublishHidesVersionsUntilPointed checks that clean-up can never see a
// version a publish is still making. At the point just before publish takes
// the store's lock, where another job's enforceFloor could run, the new
// version must not yet be where listVersions finds it.
func TestPublishHidesVersionsUntilPointed(t *testing.T) {
	t.Parallel()
	p, _ := newTestPadStore(t)
	publishFiles(t, p, repoPad("main"), map[string]string{"who": "one"})
	clone := stageClone(t, p, map[string]string{"who": "two"})

	seen := -1
	p.beforePublishLock = func() { seen = countVersions(t, p) }
	version, _, err := p.publish(repoPad("main"), clone, 1)
	if err != nil {
		t.Fatal(err)
	}
	if seen != 1 {
		t.Fatalf("clean-up could see %d versions before the new one's pointer existed, want 1", seen)
	}
	if !exists(t, version) {
		t.Fatal("the published version is missing")
	}
	if got := cloneWho(t, p, repoPad("main"), false); got != "two" {
		t.Errorf("cloned %q, want two", got)
	}
}

// TestPublishPointerWriteFailure checks that a publish that can't write its
// pointer returns the error, leaves the previous version and pointer as
// they were, and leaves no version of its own behind.
func TestPublishPointerWriteFailure(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	p, _ := newTestPadStore(t)
	ref := repoPad("main")
	old := publishFiles(t, p, ref, map[string]string{"who": "one"})
	ptr := pointerPath(t, p, ref)
	before, err := os.ReadFile(ptr)
	if err != nil {
		t.Fatal(err)
	}

	ptrDir := filepath.Dir(ptr)
	if err := os.Chmod(ptrDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(ptrDir, 0o700) })
	_, _, err = p.publish(ref, stageClone(t, p, map[string]string{"who": "two"}), 0)
	if err == nil {
		t.Fatal("publish succeeded though its pointer couldn't be written")
	}
	if n := countVersions(t, p); n != 1 {
		t.Errorf("%d versions right after the failed publish, want 1: publish must retire its new version itself", n)
	}
	if err := os.Chmod(ptrDir, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := p.sweepUnfinished(); err != nil {
		t.Fatal(err)
	}
	if n := countVersions(t, p); n != 1 {
		t.Errorf("%d versions after the failed publish and a sweep, want 1", n)
	}
	if !exists(t, old) {
		t.Error("the previous version is gone")
	}
	if after, err := os.ReadFile(ptr); err != nil || string(after) != string(before) {
		t.Errorf("pointer holds %q, %v; want %q", after, err, before)
	}
	if got := cloneWho(t, p, ref, false); got != "one" {
		t.Errorf("cloned %q, want one", got)
	}
}

func TestPublishCountsHardLinksOnce(t *testing.T) {
	t.Parallel()
	p, _ := newTestPadStore(t)
	clone := stageClone(t, p, map[string]string{"a": strings.Repeat("x", 1000), "dir/c": "0123456789"})
	if err := os.Link(filepath.Join(clone, "a"), filepath.Join(clone, "dir/b")); err != nil {
		t.Fatal(err)
	}
	_, n, err := p.publish(repoPad("main"), clone, 0)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1010 {
		t.Errorf("bytes = %d, want 1010", n)
	}
}

func TestPublishMarksVersionsOverSoftMax(t *testing.T) {
	t.Parallel()
	p, _ := newTestPadStore(t)
	over, _, err := p.publish(repoPad("main"), stageClone(t, p, map[string]string{"a": "12345"}), 4)
	if err != nil {
		t.Fatal(err)
	}
	under, _, err := p.publish(repoPad("feat"), stageClone(t, p, map[string]string{"a": "12345"}), 5)
	if err != nil {
		t.Fatal(err)
	}
	if !exists(t, over+".over") {
		t.Error("a version over its soft max has no marker")
	}
	if exists(t, under+".over") {
		t.Error("a version at its soft max has a marker")
	}
	for _, v := range []string{over, under} {
		if body, err := os.ReadFile(v + ".bytes"); err != nil || string(body) != "5\n" {
			t.Errorf("%s.bytes holds %q, %v; want the size, 5", filepath.Base(v), body, err)
		}
	}
}

// countVersions counts the published versions in a store.
func countVersions(t *testing.T, p *padStore) int {
	t.Helper()
	versions, err := p.listVersions()
	if err != nil {
		t.Fatal(err)
	}
	return len(versions)
}

func TestEnforceFloor(t *testing.T) {
	t.Parallel()
	p, logs := newTestPadStore(t)
	// Free space is read once per call and not again: on ZFS, space freed
	// by a deletion shows up seconds later, so re-reading it would delete
	// version after version.
	const floor = 1 << 30
	var deficit uint64
	reads := 0
	p.floor = func() (uint64, error) { return floor, nil }
	p.freeBytes = func() (uint64, error) {
		reads++
		return floor - deficit, nil
	}
	base := time.Now().Add(-time.Hour)
	hundred := func(who string) map[string]string {
		return map[string]string{"who": who, "pad": strings.Repeat("x", 100-len(who))}
	}

	inUseRef := repoPad("busy")
	inUse := publishFiles(t, p, inUseRef, hundred("busy"))
	oldest := publishFiles(t, p, repoPad("old"), hundred("old"))
	globalRef := padRef{Scope: job.PadGlobal, Name: "uv"}
	middle := publishFiles(t, p, globalRef, hundred("global"))
	over, _, err := p.publish(repoPad("big"), stageClone(t, p, hundred("big")), 1)
	if err != nil {
		t.Fatal(err)
	}
	keep := publishFiles(t, p, repoPad("main"), hundred("keep"))

	started, release := make(chan struct{}), make(chan struct{})
	p.clone = func(ctx context.Context, src, dst string) error {
		close(started)
		<-release
		return cloneTree(ctx, src, dst)
	}
	done := make(chan error)
	go func() {
		done <- p.cloneOut(context.Background(), inUseRef, false, filepath.Join(t.TempDir(), "c"))
	}()
	<-started
	defer func() {
		close(release)
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()

	setMtime(t, keep, base)
	setMtime(t, inUse, base)
	setMtime(t, oldest, base.Add(time.Minute))
	setMtime(t, middle, base.Add(2*time.Minute))
	setMtime(t, over, base.Add(3*time.Minute))

	deficit = 50
	p.enforceFloor(keep)
	if exists(t, over) || exists(t, over+".over") || exists(t, over+".bytes") || !exists(t, oldest) || !exists(t, middle) {
		t.Fatalf("deficit 50: over %v, oldest %v, middle %v; want only the version over its soft max gone",
			exists(t, over), exists(t, oldest), exists(t, middle))
	}
	if exists(t, pointerPath(t, p, repoPad("big"))) {
		t.Error("the deleted version's pointer is still there")
	}

	deficit = 100
	p.enforceFloor(keep)
	if exists(t, oldest) || !exists(t, middle) {
		t.Fatalf("deficit 100: oldest %v, middle %v; want only the least recently used gone", exists(t, oldest), exists(t, middle))
	}
	if exists(t, pointerPath(t, p, repoPad("old"))) {
		t.Error("the deleted version's pointer is still there")
	}
	if strings.Contains(logs.String(), "over their free-space floor") {
		t.Errorf("logged being over the floor while the deletions covered the deficit:\n%s", logs)
	}

	deficit = 1 << 20
	p.enforceFloor(keep)
	if exists(t, middle) || exists(t, pointerPath(t, p, globalRef)) {
		t.Error("the global version or its pointer survived")
	}
	if !exists(t, keep) || !exists(t, pointerPath(t, p, repoPad("main"))) {
		t.Error("the version just published was deleted")
	}
	if !exists(t, inUse) || !exists(t, pointerPath(t, p, inUseRef)) {
		t.Error("a version being cloned was deleted")
	}
	if n := strings.Count(logs.String(), "pads are over their free-space floor"); n != 1 {
		t.Errorf("logged being over the floor %d times, want 1:\n%s", n, logs)
	}

	deficit = 0
	p.enforceFloor(keep)
	if reads != 4 {
		t.Errorf("read free space %d times in 4 calls, want 4", reads)
	}
}

func TestSweepUnfinished(t *testing.T) {
	t.Parallel()
	p, _ := newTestPadStore(t)
	pointed := publishFiles(t, p, repoPad("main"), map[string]string{"who": "main"})
	dir, err := p.padDir(repoPad("main"))
	if err != nil {
		t.Fatal(err)
	}
	leftover := filepath.Join(dir, "tmp", "x")
	if err := os.MkdirAll(filepath.Join(leftover, "ro"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(leftover, "ro"), 0o555); err != nil {
		t.Fatal(err)
	}
	unpointed := filepath.Join(dir, "versions", "0000000000000000001-abcd")
	if err := os.MkdirAll(unpointed, 0o755); err != nil {
		t.Fatal(err)
	}
	orphan := filepath.Join(dir, "versions", "0000000000000000002-abcd")
	for _, marker := range []string{unpointed + ".over", unpointed + ".bytes", orphan + ".bytes"} {
		if err := os.WriteFile(marker, []byte("5\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if err := p.sweepUnfinished(); err != nil {
		t.Fatal(err)
	}
	if exists(t, leftover) {
		t.Error("tmp/x survived")
	}
	if exists(t, unpointed) || exists(t, unpointed+".over") || exists(t, unpointed+".bytes") {
		t.Error("an unpointed version survived")
	}
	if exists(t, orphan+".bytes") {
		t.Error("a marker whose version is gone survived")
	}
	if !exists(t, pointed) || !exists(t, pointed+".bytes") {
		t.Error("a pointed version was swept")
	}
}

func TestFloorFor(t *testing.T) {
	orig := statfsTotal
	defer func() { statfsTotal = orig }()
	const gib = 1 << 30
	for _, c := range []struct {
		total, override, want uint64
	}{
		{100 * gib, 0, 10 * gib},
		{1000 * gib, 0, 40 * gib},
		{1000 * gib, 5, 5},
	} {
		statfsTotal = func(path string) (uint64, error) {
			if path != "/pads" {
				t.Errorf("statfs of %q", path)
			}
			return c.total, nil
		}
		got, err := floorFor("/pads", c.override)
		if err != nil || got != c.want {
			t.Errorf("floorFor on %d bytes, override %d = %d, %v; want %d", c.total, c.override, got, err, c.want)
		}
	}
}

func TestCanReflinkLeavesNothing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	canReflink(dir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("canReflink left %v", entries)
	}
}

func TestListVersionsWarnsOfUnreadableSize(t *testing.T) {
	t.Parallel()
	p, logs := newTestPadStore(t)
	good := publishFiles(t, p, repoPad("main"), map[string]string{"a": "x"})
	bad := publishFiles(t, p, repoPad("feat"), map[string]string{"a": "x"})
	missing := publishFiles(t, p, repoPad("other"), map[string]string{"a": "x"})
	if err := os.WriteFile(bad+".bytes", []byte("not a number\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(missing + ".bytes"); err != nil {
		t.Fatal(err)
	}
	logs.Reset()
	versions, err := p.listVersions()
	if err != nil {
		t.Fatal(err)
	}
	if len(versions) != 3 {
		t.Fatalf("listed %d versions, want 3", len(versions))
	}
	for _, v := range versions {
		if want := map[string]uint64{good: 1, bad: 0, missing: 0}[v.path]; v.bytes != want {
			t.Errorf("%s bytes = %d, want %d", filepath.Base(v.path), v.bytes, want)
		}
	}
	out := logs.String()
	if strings.Count(out, "level=WARN") != 2 || !strings.Contains(out, filepath.Base(bad)) || !strings.Contains(out, filepath.Base(missing)) {
		t.Errorf("want two warnings naming %s and %s, got logs:\n%s", filepath.Base(bad), filepath.Base(missing), out)
	}
}

// publish flushes the pads' filesystem before it moves the clone in, so a
// version is never named by a pointer before its files are on disk, and a
// flush that fails publishes nothing.
func TestPublishFlushesBeforeMovingTheCloneIn(t *testing.T) {
	t.Parallel()
	p, _ := newTestPadStore(t)
	ref := repoPad("main")
	clone := stageClone(t, p, map[string]string{"who": "a"})
	var flushed []string
	p.flush = func(dir string) error {
		if _, err := os.Stat(clone); err != nil {
			t.Errorf("the clone was moved before the flush: %v", err)
		}
		if n := countVersions(t, p); n != 0 {
			t.Errorf("%d versions before the flush, want none", n)
		}
		flushed = append(flushed, dir)
		return nil
	}
	if _, _, err := p.publish(ref, clone, 0); err != nil {
		t.Fatal(err)
	}
	if len(flushed) != 1 || flushed[0] != p.root {
		t.Errorf("flushed %q, want the pads root %s once", flushed, p.root)
	}

	failing := stageClone(t, p, map[string]string{"who": "b"})
	p.flush = func(string) error { return errors.New("disk gone") }
	if _, _, err := p.publish(ref, failing, 0); err == nil || !strings.Contains(err.Error(), "disk gone") {
		t.Errorf("publish with a failing flush = %v, want its error", err)
	}
	if got := cloneWho(t, p, ref, false); got != "a" {
		t.Errorf("pad holds %q after the failed publish, want the first version's %q", got, "a")
	}
	if _, err := os.Stat(failing); err != nil {
		t.Errorf("the clone of the failed publish was moved: %v", err)
	}
}
