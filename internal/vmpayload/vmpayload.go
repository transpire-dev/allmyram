// Package vmpayload assembles the directory a Mac runner's Lima VM is
// provisioned from (limavm.Config.BinDir) out of what the running binary
// carries: deploy/linux's files and the linux/arm64 allmyram and
// allmyram-warden, embedded by `just build-darwin`. gVisor's release tarball
// is too big to carry, so the binary pins it by URL and sha512 and downloads
// it once into a cache.
package vmpayload

import (
	"compress/gzip"
	"context"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"allmyram/deploy"
)

// gVisor's aarch64 release, the one deploy/linux/install.sh pins for the VM.
const (
	GVisorRelease = "20261116.0"
	GVisorURL     = "https://storage.googleapis.com/gvisor/releases/release/" + GVisorRelease + "/aarch64/gvisor.tar.zstd"
	GVisorSHA512  = "4f95f25e09e856dd868e05a1ea5ee394bbe0ad0843ece141d161ac592385ee61eb654575c3b71fc6eab974eaa51028ed1a736f4821b4d462c3470b1e6616d5f3"
)

// The embedded payload and gVisor's expected hash, variables so tests can
// use small stand-ins.
var (
	linuxFiles   = mustSub(deploy.Linux, "linux")
	payloadFiles = mustSub(deploy.Payload, "payload/linux-arm64")
	gvisorSHA512 = GVisorSHA512
	// maxGVisorBytes bounds the download, and so the disk it can fill. The
	// sha512 pins the exact bytes, 60,514,565 of them; anything bigger can't
	// match, so 64 MiB stops a runaway download not long after that.
	maxGVisorBytes int64 = 64 << 20
)

func mustSub(fsys fs.FS, dir string) fs.FS {
	sub, err := fs.Sub(fsys, dir)
	if err != nil {
		panic(err)
	}
	return sub
}

// binaries are the linux/arm64 builds the payload carries, each as <name>.gz.
var binaries = []string{"allmyram", "allmyram-warden"}

const gvisorFile = "gvisor.tar.zstd"

var errNoPayload = errors.New("this allmyram was built without the Mac runner's VM payload; build it with just build-darwin")

// Fetch opens url's contents.
type Fetch func(ctx context.Context, url string) (io.ReadCloser, error)

// Assemble makes dir hold exactly what the VM is provisioned from: the
// embedded deploy/linux files, the two linux/arm64 binaries (mode 0755),
// gvisor.tar.zstd and, when registries is not nil, a registries file with
// those contents (install.sh --vm reads it as the owner's allowlist). It
// builds the new contents in a temporary sibling of dir and renames it into
// place, so dir never holds a mix of old and new.
//
// gvisor.tar.zstd comes from cacheDir. A cached copy that is missing or fails
// GVisorSHA512 is downloaded with fetch, and kept only once it matches.
func Assemble(ctx context.Context, dir, cacheDir string, registries []byte, fetch Fetch) error {
	for _, name := range binaries {
		if _, err := fs.Stat(payloadFiles, name+".gz"); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return errNoPayload
			}
			return fmt.Errorf("vmpayload: %w", err)
		}
	}
	parent, base := filepath.Split(filepath.Clean(dir))
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return fmt.Errorf("vmpayload: %w", err)
	}
	// Remove what an Assemble interrupted between its renames left behind:
	// .<base>.tmp-X and .<base>.tmp-X.old. They are matched by name, as a
	// glob would read any *, ? or [ in parent as a pattern.
	tmpPrefix := "." + base + ".tmp-"
	entries, err := os.ReadDir(parent)
	if err != nil {
		return fmt.Errorf("vmpayload: %w", err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), tmpPrefix) {
			if err := os.RemoveAll(filepath.Join(parent, e.Name())); err != nil {
				return fmt.Errorf("vmpayload: %w", err)
			}
		}
	}
	tmp, err := os.MkdirTemp(parent, tmpPrefix+"*")
	if err != nil {
		return fmt.Errorf("vmpayload: %w", err)
	}
	defer os.RemoveAll(tmp)

	if err := writeTree(tmp, registries); err != nil {
		return fmt.Errorf("vmpayload: assemble %s: %w", dir, err)
	}
	if err := placeGVisor(ctx, filepath.Join(tmp, gvisorFile), cacheDir, fetch); err != nil {
		return err
	}
	// A directory can't be renamed over another, so the old one steps aside.
	old := tmp + ".old"
	if err := os.Rename(dir, old); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("vmpayload: %w", err)
	}
	if err := os.Rename(tmp, dir); err != nil {
		return fmt.Errorf("vmpayload: %w", err)
	}
	if err := os.RemoveAll(old); err != nil {
		return fmt.Errorf("vmpayload: %w", err)
	}
	return nil
}

// writeTree writes vm-bin's contents, but for gVisor, into the empty
// directory dir.
func writeTree(dir string, registries []byte) error {
	err := fs.WalkDir(linuxFiles, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		target := filepath.Join(dir, filepath.FromSlash(path))
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		in, err := linuxFiles.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		// install.sh runs as `bash install.sh`, so nothing here needs to be
		// executable.
		return writeFile(target, in, 0o644)
	})
	if err != nil {
		return err
	}
	for _, name := range binaries {
		if err := gunzip(name+".gz", filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	if registries != nil {
		if err := os.WriteFile(filepath.Join(dir, "registries"), registries, 0o644); err != nil {
			return err
		}
	}
	return nil
}

func gunzip(name, target string) error {
	f, err := payloadFiles.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if err := writeFile(target, zr, 0o755); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return zr.Close()
}

// writeFile creates path with mode (exactly, whatever the umask) and r's contents.
func writeFile(path string, r io.Reader, mode fs.FileMode) error {
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, r); err != nil {
		out.Close()
		return err
	}
	if err := out.Chmod(mode); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// placeGVisor writes gVisor's tarball to dst from the cache in cacheDir,
// first downloading it into the cache if the cache has no copy that matches
// gvisorSHA512. The bytes are hashed as they are copied, so what lands in
// dst is what was checked.
func placeGVisor(ctx context.Context, dst, cacheDir string, fetch Fetch) error {
	cached := filepath.Join(cacheDir, gvisorFile)
	ok, err := copyIfMatches(cached, dst)
	if err != nil || ok {
		return err
	}
	if err := downloadGVisor(ctx, cacheDir, fetch); err != nil {
		return err
	}
	ok, err = copyIfMatches(cached, dst)
	if err == nil && !ok {
		err = fmt.Errorf("vmpayload: %s no longer matches the sha512 it was downloaded with", cached)
	}
	return err
}

// copyIfMatches copies src to dst (mode 0644) and reports whether its sha512
// is gvisorSHA512. A src that is missing or does not match leaves no dst.
func copyIfMatches(src, dst string) (bool, error) {
	in, err := os.Open(src)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("vmpayload: %w", err)
	}
	defer in.Close()
	h := sha512.New()
	if err := writeFile(dst, io.TeeReader(in, h), 0o644); err != nil {
		os.Remove(dst)
		return false, fmt.Errorf("vmpayload: copy %s: %w", src, err)
	}
	if hex.EncodeToString(h.Sum(nil)) != gvisorSHA512 {
		if err := os.Remove(dst); err != nil {
			return false, fmt.Errorf("vmpayload: %w", err)
		}
		return false, nil
	}
	return true, nil
}

// downloadGVisor downloads GVisorURL into cacheDir's gvisor.tar.zstd. The
// download goes to a temporary file first and replaces the cached copy only
// once its sha512 is gvisorSHA512.
func downloadGVisor(ctx context.Context, cacheDir string, fetch Fetch) error {
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		return fmt.Errorf("vmpayload: %w", err)
	}
	tmp, err := os.CreateTemp(cacheDir, "."+gvisorFile+".tmp-*")
	if err != nil {
		return fmt.Errorf("vmpayload: %w", err)
	}
	defer os.Remove(tmp.Name())
	got, err := download(ctx, fetch, tmp)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("vmpayload: download gVisor from %s: %w", GVisorURL, err)
	}
	if got != gvisorSHA512 {
		return fmt.Errorf("vmpayload: gVisor from %s has sha512 %s, want %s", GVisorURL, got, gvisorSHA512)
	}
	if err := os.Rename(tmp.Name(), filepath.Join(cacheDir, gvisorFile)); err != nil {
		return fmt.Errorf("vmpayload: %w", err)
	}
	return nil
}

// download copies GVisorURL's contents, at most maxGVisorBytes of them, into
// w and returns their sha512.
func download(ctx context.Context, fetch Fetch, w io.Writer) (string, error) {
	body, err := fetch(ctx, GVisorURL)
	if err != nil {
		return "", err
	}
	defer body.Close()
	h := sha512.New()
	// One byte past the limit tells a body of exactly the limit from a longer one.
	n, err := io.Copy(io.MultiWriter(w, h), io.LimitReader(body, maxGVisorBytes+1))
	if err != nil {
		return "", err
	}
	if n > maxGVisorBytes {
		return "", fmt.Errorf("over %d bytes, more than gVisor's release can be", maxGVisorBytes)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
