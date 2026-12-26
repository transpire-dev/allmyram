// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/renameio/v2"
	"github.com/otiai10/copy"
	"golang.org/x/sys/unix"

	"allmyram.org/job"
)

// padStore keeps the versions of scratch pads under root, clones them out
// for runs, publishes runs' clones back as new versions, and deletes
// versions to keep the pads filesystem above a free-space floor. It knows
// nothing of runs.
//
// Each pad lives in <root>/repo/<repo>/<name>/ or <root>/global/<name>/:
//
//	versions/<id>/       a published version; ids sort by age
//	versions/<id>.over   present when that version was over its soft max
//	versions/<id>.bytes  that version's apparent size, in decimal
//	pointers/<key>       the version id a branch (or the global pad) uses
//	tmp/                 pointer writes and versions being deleted
//
// A version appears in versions/ only under mu, in the same step as the
// pointer naming it, so clean-up never sees a version still being
// published. A version is deleted by first removing every pointer naming
// it and moving it into tmp/, both under mu, and then removing it from
// tmp/ without the lock; a crash part way leaves only what sweepUnfinished
// removes.
//
// <root>/tmp/ holds only the startup check that runs' clones can be moved
// into the store (checkRenameFrom).
type padStore struct {
	root      string
	log       *slog.Logger
	floor     func() (uint64, error)                           // bytes that must stay free
	freeBytes func() (uint64, error)                           // bytes free on the pads filesystem
	clone     func(ctx context.Context, src, dst string) error // cloneTree; tests may block it
	// flush is syncfs, which publish calls before moving a clone in. It
	// waits for every write to the pads' filesystem, the host's other
	// processes' too; tests that time a run's teardown replace it.
	flush func(dir string) error

	// beforePublishLock, if set, is called by publish just before it takes
	// mu to move the new version in and switch the pointer. Tests use it to
	// observe the store at that point; it is nil in production.
	beforePublishLock func()

	// mu guards inUse and every pointer change: reading pointers to pick a
	// source together with holding it, switching a pointer, and removing
	// a version's pointers. It is never held across cloning, walking,
	// syncfs or deleting a tree.
	mu    sync.Mutex
	inUse map[string]int // version dir -> clones in flight from it
}

// padRef names one pad: a repo's pad on a branch (Branch "" is a detached
// HEAD), or a global pad (Repo "" and Branch ignored).
type padRef struct {
	Scope              job.PadScope
	Repo, Name, Branch string
}

// PadResult is what became of one pad when its run ended.
type PadResult struct {
	Name         string       `json:"name"`
	Scope        job.PadScope `json:"scope"`
	Published    bool         `json:"published"`
	Bytes        int64        `json:"bytes,omitempty"`
	OverSoftMax  bool         `json:"over_soft_max,omitempty"`
	SoftMaxBytes int64        `json:"soft_max_bytes,omitempty"` // the soft maximum that applied; 0 for none
	Copied       bool         `json:"copied,omitempty"`         // the filesystem can't clone
	Error        string       `json:"error,omitempty"`          // why it wasn't published; no host paths
}

// padFloorMax caps the default free-space floor.
const padFloorMax = 40 << 30

func newPadStore(root string, log *slog.Logger, floorOverride uint64) (*padStore, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	return &padStore{
		root:      root,
		log:       log,
		floor:     func() (uint64, error) { return floorFor(root, floorOverride) },
		freeBytes: func() (uint64, error) { return freeBytesOn(root) },
		clone:     cloneTree,
		flush:     syncfs,
		inUse:     map[string]int{},
	}, nil
}

// renameCheckName names the directory checkRenameFrom moves, in dir and in
// the store's tmp/; a fixed name lets each check clear what a crashed one
// left.
const renameCheckName = ".pads-rename-check"

// checkRenameFrom checks that a directory in dir can be renamed into the
// store, as publish renames a run's clone from the staging root. It fails
// when they are on different filesystems or in different mounts of one
// (EXDEV), and leaves nothing behind either way.
func (p *padStore) checkRenameFrom(dir string) error {
	src := filepath.Join(dir, renameCheckName)
	dst := filepath.Join(p.root, "tmp", renameCheckName)
	for _, d := range []string{src, dst} {
		if err := os.RemoveAll(d); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	if err := os.Mkdir(src, 0o700); err != nil {
		return err
	}
	if err := os.Rename(src, dst); err != nil {
		return errors.Join(err, os.Remove(src))
	}
	return os.Remove(dst)
}

// statfsTotal returns the size in bytes of the filesystem holding path. It
// is a variable so tests can stand in for a large disk.
var statfsTotal = func(path string) (uint64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return 0, &os.PathError{Op: "statfs", Path: path, Err: err}
	}
	return st.Blocks * uint64(st.Bsize), nil
}

func freeBytesOn(path string) (uint64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return 0, &os.PathError{Op: "statfs", Path: path, Err: err}
	}
	return st.Bavail * uint64(st.Bsize), nil
}

// floorFor returns the free space, in bytes, pads must leave on the
// filesystem holding path: override if it is set, else the smaller of 10%
// of the filesystem and 40 GiB.
func floorFor(path string, override uint64) (uint64, error) {
	if override > 0 {
		return override, nil
	}
	total, err := statfsTotal(path)
	if err != nil {
		return 0, err
	}
	return min(total/10, padFloorMax), nil
}

// cloneTree clones the tree at src to dst, which must not exist. On
// filesystems that clone blocks through copy_file_range (ZFS 2.2+, XFS,
// btrfs) the copy shares blocks with src; elsewhere it copies bytes.
// Modes and modification times are kept, and symlinks copied as links.
// Cancelling ctx stops the clone part way with ctx's error, leaving dst for
// the caller to remove.
func cloneTree(ctx context.Context, src, dst string) error {
	return copy.Copy(src, dst, copy.Options{
		NumOfWorkers:  16,
		PreserveTimes: true,
		// Skip is asked about every entry below src before it is copied;
		// its error ends the copy.
		Skip: func(os.FileInfo, string, string) (bool, error) { return false, ctx.Err() },
	})
}

// isPathComponent reports whether s names one directory entry.
func isPathComponent(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.ContainsRune(s, '/')
}

// padDir returns the directory holding ref's pad.
func (p *padStore) padDir(ref padRef) (string, error) {
	if !isPathComponent(ref.Name) {
		return "", fmt.Errorf("pad name %q is not a single path component", ref.Name)
	}
	switch ref.Scope {
	case job.PadGlobal:
		return filepath.Join(p.root, "global", ref.Name), nil
	case job.PadRepo:
		if !isPathComponent(ref.Repo) {
			return "", fmt.Errorf("pad repo %q is not a single path component", ref.Repo)
		}
		return filepath.Join(p.root, "repo", ref.Repo, ref.Name), nil
	}
	return "", fmt.Errorf("unknown pad scope %q", ref.Scope)
}

// maxHexBranch is the longest branch whose hex fits in a pointer's file
// name (255 bytes, less "branch-").
const maxHexBranch = 124

// pointerName returns the name of ref's pointer file: "global", "detached",
// or "branch-" and the branch in hex. A branch too long for that (file
// names stop at 255 bytes, and a branch may be 255) is named by the hex
// of its SHA-256 after "branch-sha256-", which can't collide with plain
// hex.
func pointerName(ref padRef) string {
	switch {
	case ref.Scope == job.PadGlobal:
		return "global"
	case ref.Branch == "":
		return "detached"
	case len(ref.Branch) > maxHexBranch:
		sum := sha256.Sum256([]byte(ref.Branch))
		return "branch-sha256-" + hex.EncodeToString(sum[:])
	}
	return "branch-" + hex.EncodeToString([]byte(ref.Branch))
}

// padPointer is one pointer file in a pad.
type padPointer struct {
	name    string // file name in pointers/
	version string // the version id it holds
	mtime   time.Time
}

// readPointers returns the pointers of the pad at dir. Files that aren't
// pointers, and pointers that don't hold a plain id, are skipped.
func readPointers(dir string) ([]padPointer, error) {
	entries, err := os.ReadDir(filepath.Join(dir, "pointers"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ptrs []padPointer
	for _, e := range entries {
		name := e.Name()
		if name != "global" && name != "detached" && !strings.HasPrefix(name, "branch-") {
			continue
		}
		body, err := os.ReadFile(filepath.Join(dir, "pointers", name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		info, err := e.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		id := strings.TrimSpace(string(body))
		if !isPathComponent(id) {
			continue
		}
		ptrs = append(ptrs, padPointer{name: name, version: id, mtime: info.ModTime()})
	}
	return ptrs, nil
}

// isVersionDir reports whether the version id in the pad at dir exists.
func isVersionDir(dir, id string) bool {
	fi, err := os.Lstat(filepath.Join(dir, "versions", id))
	return err == nil && fi.IsDir()
}

// pickSourceLocked returns the version dir a clone of ref starts from, or
// "" for an empty one. A global pad uses its pointer. A named branch uses
// its own pointer, else the version of the repo's most recently written
// named-branch pointer; the detached slot never seeds a named branch. A
// detached HEAD uses the most recently written of all the repo's
// pointers, its own slot included. Pointers naming missing versions are
// skipped. The caller holds mu.
func pickSourceLocked(dir string, ref padRef) (string, error) {
	ptrs, err := readPointers(dir)
	if err != nil {
		return "", err
	}
	own := pointerName(ref)
	detached := ref.Scope == job.PadRepo && ref.Branch == ""
	var best *padPointer
	for i, ptr := range ptrs {
		if !isVersionDir(dir, ptr.version) {
			continue
		}
		if ptr.name == own && !detached {
			return filepath.Join(dir, "versions", ptr.version), nil
		}
		if ref.Scope != job.PadRepo {
			continue
		}
		if !strings.HasPrefix(ptr.name, "branch-") && !(detached && ptr.name == "detached") {
			continue
		}
		// Ties on mtime go to the newer version id.
		if best == nil || ptr.mtime.After(best.mtime) ||
			(ptr.mtime.Equal(best.mtime) && ptr.version > best.version) {
			best = &ptrs[i]
		}
	}
	if best == nil {
		return "", nil
	}
	return filepath.Join(dir, "versions", best.version), nil
}

// cloneOut makes dst a clone of the version ref's run should start from,
// or an empty directory when fresh or there is none. dst must not exist.
// The source is held for the clone's length, so nothing deletes it, and
// its modification time is set to now, marking it used.
func (p *padStore) cloneOut(ctx context.Context, ref padRef, fresh bool, dst string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	dir, err := p.padDir(ref)
	if err != nil {
		return err
	}
	if fresh {
		return os.Mkdir(dst, 0o755)
	}
	p.mu.Lock()
	src, err := pickSourceLocked(dir, ref)
	if src != "" {
		p.inUse[src]++
	}
	p.mu.Unlock()
	if err != nil {
		return err
	}
	if src == "" {
		return os.Mkdir(dst, 0o755)
	}
	defer p.release(src)
	now := time.Now()
	if err := os.Chtimes(src, now, now); err != nil {
		return err
	}
	return p.clone(ctx, src, dst)
}

// release drops one clone's hold on version, deleting it if that was the
// last hold and no pointer names it any longer (a publish replaced it
// while it was being cloned).
func (p *padStore) release(version string) {
	p.mu.Lock()
	p.inUse[version]--
	var retired string
	if p.inUse[version] == 0 {
		delete(p.inUse, version)
		retired = p.retireIfUnpointedLocked(version)
	}
	p.mu.Unlock()
	p.removeRetired(retired)
}

// retireIfUnpointedLocked moves version into its pad's tmp/ if no pointer
// names it, returning where it went, or "" if it stays. Errors are
// logged: a version left behind is swept later. The caller holds mu.
func (p *padStore) retireIfUnpointedLocked(version string) string {
	dir, id := filepath.Dir(filepath.Dir(version)), filepath.Base(version)
	ptrs, err := readPointers(dir)
	if err != nil {
		p.log.Error("read pad pointers", "pad", dir, "err", err)
		return ""
	}
	for _, ptr := range ptrs {
		if ptr.version == id {
			return ""
		}
	}
	// Another caller may have retired it already; that is not a failure.
	if !isVersionDir(dir, id) {
		return ""
	}
	retired, err := retireLocked(version)
	if err != nil {
		p.log.Error("delete pad version", "version", version, "err", err)
		return ""
	}
	return retired
}

// retireLocked removes every pointer naming version and its over-soft-max
// marker, then moves it into its pad's tmp/ and returns that path. The
// caller holds mu, and removes the returned tree once it has let go.
func retireLocked(version string) (string, error) {
	dir, id := filepath.Dir(filepath.Dir(version)), filepath.Base(version)
	ptrs, err := readPointers(dir)
	if err != nil {
		return "", err
	}
	for _, ptr := range ptrs {
		if ptr.version != id {
			continue
		}
		if err := os.Remove(filepath.Join(dir, "pointers", ptr.name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
	}
	if err := removeMarkers(version); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Join(dir, "tmp"), 0o700); err != nil {
		return "", err
	}
	retired := filepath.Join(dir, "tmp", id)
	if err := os.Rename(version, retired); err != nil {
		return "", err
	}
	return retired, nil
}

// versionMarkers are the files beside a version dir that describe it.
var versionMarkers = []string{".over", ".bytes"}

// removeMarkers removes the marker files beside version.
func removeMarkers(version string) error {
	for _, m := range versionMarkers {
		if err := os.Remove(version + m); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// removeRetired deletes a tree retireLocked moved aside; "" is a no-op.
func (p *padStore) removeRetired(path string) {
	if path == "" {
		return
	}
	if err := removeTree(path); err != nil {
		p.log.Error("delete pad version", "path", path, "err", err)
	}
}

// removeTree deletes the tree at path, read-only directories and all.
func removeTree(path string) error {
	if err := makeRemovable(path); err != nil {
		return err
	}
	return os.RemoveAll(path)
}

// newVersionID returns an id that sorts by age: the time in unix
// nanoseconds, zero-padded, then 4 random hex digits.
func newVersionID() (string, error) {
	var b [2]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return fmt.Sprintf("%019d-%s", time.Now().UnixNano(), hex.EncodeToString(b[:])), nil
}

// publish makes the clone at a run's end the latest version of ref's pad.
// clone must be a directory on the pads filesystem; it is moved, not
// copied. It drops sockets, FIFOs and devices, gives the owner read access
// to every file and read and search access to every directory, flushes
// the filesystem, and switches ref's pointer to the new version. The
// version it replaced is deleted, now or, if clones are being made from
// it, when the last of them finishes. It returns the new version's
// directory and the clone's apparent size, each inode counted once; a
// version over softMax (when softMax > 0) is marked for clean-up first.
func (p *padStore) publish(ref padRef, clone string, softMax int64) (version string, bytes int64, err error) {
	dir, err := p.padDir(ref)
	if err != nil {
		return "", 0, err
	}
	fi, err := os.Lstat(clone)
	if err != nil {
		return "", 0, err
	}
	if !fi.IsDir() {
		return "", 0, fmt.Errorf("pad clone %s is not a directory", clone)
	}
	bytes, err = sanitizeClone(clone)
	if err != nil {
		return "", 0, err
	}
	for _, sub := range []string{"versions", "pointers", "tmp"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			return "", 0, err
		}
	}
	if err := p.flush(p.root); err != nil {
		return "", 0, err
	}
	id, err := newVersionID()
	if err != nil {
		return "", 0, err
	}
	version = filepath.Join(dir, "versions", id)
	// The markers go first: without their version dir, clean-up ignores
	// them (and sweepUnfinished removes them after a crash).
	err = os.WriteFile(version+".bytes", []byte(strconv.FormatInt(bytes, 10)+"\n"), 0o600)
	if err == nil && softMax > 0 && bytes > softMax {
		err = os.WriteFile(version+".over", nil, 0o600)
	}
	if err == nil {
		now := time.Now()
		err = os.Chtimes(clone, now, now)
	}
	if err != nil {
		removeMarkers(version)
		return "", 0, err
	}

	name := pointerName(ref)
	if p.beforePublishLock != nil {
		p.beforePublishLock()
	}
	p.mu.Lock()
	// The rename happens under mu with the pointer switch, so another
	// publish's enforceFloor can't see (and delete) the new version
	// before its pointer exists.
	if err := os.Rename(clone, version); err != nil {
		p.mu.Unlock()
		removeMarkers(version)
		return "", 0, err
	}
	var replaced string
	// If the pointers can't be read, the replaced version is left for
	// sweepUnfinished or enforceFloor.
	ptrs, err := readPointers(dir)
	if err != nil {
		p.log.Error("read pad pointers", "pad", dir, "err", err)
	}
	for _, ptr := range ptrs {
		if ptr.name == name {
			replaced = filepath.Join(dir, "versions", ptr.version)
		}
	}
	err = renameio.WriteFile(filepath.Join(dir, "pointers", name), []byte(id+"\n"), 0o600,
		renameio.WithTempDir(filepath.Join(dir, "tmp")))
	var retired string
	if err != nil {
		// Nothing names the new version; take it back out.
		if r, rerr := retireLocked(version); rerr == nil {
			retired = r
		} else {
			p.log.Error("delete pad version", "pad", dir, "version", version, "err", rerr)
		}
	} else if replaced != "" && p.inUse[replaced] == 0 {
		retired = p.retireIfUnpointedLocked(replaced)
	}
	p.mu.Unlock()
	p.removeRetired(retired)
	if err != nil {
		return "", 0, err
	}
	return version, bytes, nil
}

// sanitizeClone readies a clone for publishing and returns its apparent
// size, counting each inode once. The walk never follows symlinks, but the
// chmods here (and removeSpecial's) resolve paths afresh, so a symlink
// swapped in after the walk's lstat would be followed. That is safe only
// because publish runs after the run's sandbox is stopped, when no job
// process can change the tree.
func sanitizeClone(root string) (int64, error) {
	seen := map[[2]uint64]bool{}
	var total int64
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		mode := info.Mode()
		keep := mode & (fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky)
		switch {
		case mode&(fs.ModeSocket|fs.ModeNamedPipe|fs.ModeDevice|fs.ModeCharDevice) != 0:
			return removeSpecial(path)
		case mode.IsDir():
			// WalkDir calls this before reading the directory, so a 0000
			// directory is readable in time.
			if mode&0o500 != 0o500 {
				return os.Chmod(path, keep|0o500)
			}
		case mode.IsRegular():
			if mode&0o400 == 0 {
				if err := os.Chmod(path, keep|0o400); err != nil {
					return err
				}
			}
			st, ok := info.Sys().(*syscall.Stat_t)
			if !ok {
				return fmt.Errorf("no inode for %s", path)
			}
			key := [2]uint64{uint64(st.Dev), st.Ino}
			if !seen[key] {
				seen[key] = true
				total += info.Size()
			}
		}
		return nil
	})
	return total, err
}

// removeSpecial removes a socket, FIFO or device file, lending its
// directory owner write access for the removal if it lacks it.
func removeSpecial(path string) error {
	err := os.Remove(path)
	if !errors.Is(err, fs.ErrPermission) {
		return err
	}
	parent := filepath.Dir(path)
	fi, serr := os.Lstat(parent)
	if serr != nil {
		return err
	}
	mode := fi.Mode() & (fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky)
	if err := os.Chmod(parent, mode|0o200); err != nil {
		return err
	}
	err = os.Remove(path)
	if cerr := os.Chmod(parent, mode); err == nil {
		err = cerr
	}
	return err
}

// padDirs returns the directory of every pad in the store.
func (p *padStore) padDirs() ([]string, error) {
	var dirs []string
	list := func(dir string) ([]string, error) {
		entries, err := os.ReadDir(dir)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		var out []string
		for _, e := range entries {
			if e.IsDir() {
				out = append(out, filepath.Join(dir, e.Name()))
			}
		}
		return out, err
	}
	global, err := list(filepath.Join(p.root, "global"))
	if err != nil {
		return nil, err
	}
	dirs = append(dirs, global...)
	repos, err := list(filepath.Join(p.root, "repo"))
	if err != nil {
		return nil, err
	}
	for _, repo := range repos {
		pads, err := list(repo)
		if err != nil {
			return nil, err
		}
		dirs = append(dirs, pads...)
	}
	return dirs, nil
}

// padVersion is one published version, for choosing what to delete.
type padVersion struct {
	path  string
	mtime time.Time // when it was last cloned from or published
	over  bool      // over its pad's soft max
	bytes uint64    // apparent size recorded at publish; 0 if unknown
}

// listVersions returns every published version in the store.
func (p *padStore) listVersions() ([]padVersion, error) {
	dirs, err := p.padDirs()
	if err != nil {
		return nil, err
	}
	var versions []padVersion
	for _, dir := range dirs {
		entries, err := os.ReadDir(filepath.Join(dir, "versions"))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			info, err := e.Info()
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, err
			}
			path := filepath.Join(dir, "versions", e.Name())
			_, err = os.Lstat(path + ".over")
			v := padVersion{path: path, mtime: info.ModTime(), over: err == nil}
			body, err := os.ReadFile(path + ".bytes")
			if err == nil {
				v.bytes, err = strconv.ParseUint(strings.TrimSpace(string(body)), 10, 64)
			}
			if errors.Is(err, fs.ErrNotExist) && !isVersionDir(dir, e.Name()) {
				// Retired while we listed: its marker goes before its directory.
				continue
			}
			if err != nil {
				p.log.Warn("pad version size unknown, counting it as 0", "pad", dir, "version", e.Name(), "err", err)
			}
			versions = append(versions, v)
		}
	}
	return versions, nil
}

// enforceFloor deletes versions when the pads filesystem has less free
// space than the floor. It reads free space once and deletes versions,
// those over their soft max first, then the least recently used, until
// the sizes recorded at publish add up to the shortfall. It never re-reads
// free space: ZFS shows space freed by a deletion only seconds later, so
// re-reading would delete version after version. It never deletes keep
// (the version the caller just published) or a version being cloned from.
// If what it may delete can't cover the shortfall, it logs that pads are
// over their floor.
func (p *padStore) enforceFloor(keep string) {
	free, err := p.freeBytes()
	if err != nil {
		p.log.Error("pads free space", "err", err)
		return
	}
	floor, err := p.floor()
	if err != nil {
		p.log.Error("pads free-space floor", "err", err)
		return
	}
	if free >= floor {
		return
	}
	deficit := floor - free
	versions, err := p.listVersions()
	if err != nil {
		p.log.Error("list pad versions", "err", err)
		return
	}
	sort.Slice(versions, func(i, j int) bool {
		a, b := versions[i], versions[j]
		if a.over != b.over {
			return a.over
		}
		if !a.mtime.Equal(b.mtime) {
			return a.mtime.Before(b.mtime)
		}
		return a.path < b.path
	})

	var freed uint64
	var retired []string
	p.mu.Lock()
	for _, v := range versions {
		if freed >= deficit {
			break
		}
		if v.path == keep || p.inUse[v.path] > 0 {
			continue
		}
		// Another enforceFloor or a clone's release may have retired it
		// since listVersions; that is not a failure.
		if !isVersionDir(filepath.Dir(filepath.Dir(v.path)), filepath.Base(v.path)) {
			continue
		}
		r, err := retireLocked(v.path)
		if err != nil {
			// Stuck: log it and try the next.
			p.log.Error("delete pad version", "version", v.path, "err", err)
			continue
		}
		p.log.Info("deleting pad version for free space", "version", v.path, "bytes", v.bytes, "over_soft_max", v.over)
		retired = append(retired, r)
		freed += v.bytes
	}
	p.mu.Unlock()

	for _, r := range retired {
		p.removeRetired(r)
	}
	if freed < deficit {
		p.log.Warn("pads are over their free-space floor", "free_bytes", free, "floor_bytes", floor, "freed_bytes", freed)
	}
}

// sweepUnfinished removes what a runner that stopped part way left in the
// store: everything in each pad's tmp/, every version no pointer names
// (and not being cloned from), and markers whose version is gone. It is
// called only at startup (Reconcile), never while publishes run: a
// publish's markers exist briefly before its version does.
func (p *padStore) sweepUnfinished() error {
	dirs, err := p.padDirs()
	if err != nil {
		return err
	}
	var errs []error
	for _, dir := range dirs {
		tmp, err := os.ReadDir(filepath.Join(dir, "tmp"))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
		for _, e := range tmp {
			if err := removeTree(filepath.Join(dir, "tmp", e.Name())); err != nil {
				errs = append(errs, err)
			}
		}

		entries, err := os.ReadDir(filepath.Join(dir, "versions"))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
		for _, e := range entries {
			path := filepath.Join(dir, "versions", e.Name())
			if !e.IsDir() {
				if id, ok := markerOf(e.Name()); ok && !isVersionDir(dir, id) {
					if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
						errs = append(errs, err)
					}
				}
				continue
			}
			p.mu.Lock()
			var retired string
			if p.inUse[path] == 0 {
				retired = p.retireIfUnpointedLocked(path)
			}
			p.mu.Unlock()
			if retired != "" {
				if err := removeTree(retired); err != nil {
					errs = append(errs, err)
				}
			}
		}
	}
	return errors.Join(errs...)
}

// markerOf returns the version id a marker file's name belongs to.
func markerOf(name string) (string, bool) {
	for _, m := range versionMarkers {
		if id, ok := strings.CutSuffix(name, m); ok {
			return id, true
		}
	}
	return "", false
}
