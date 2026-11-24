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
	gvisor, err := cachedGVisor(ctx, cacheDir, fetch)
	if err != nil {
		return err
	}

	parent, base := filepath.Split(filepath.Clean(dir))
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return fmt.Errorf("vmpayload: %w", err)
	}
	// Remove what an Assemble interrupted between its renames left behind.
	leftovers, err := filepath.Glob(filepath.Join(parent, "."+base+".tmp-*"))
	if err != nil {
		return fmt.Errorf("vmpayload: %w", err)
	}
	for _, l := range leftovers {
		if err := os.RemoveAll(l); err != nil {
			return fmt.Errorf("vmpayload: %w", err)
		}
	}
	tmp, err := os.MkdirTemp(parent, "."+base+".tmp-*")
	if err != nil {
		return fmt.Errorf("vmpayload: %w", err)
	}
	defer os.RemoveAll(tmp)

	if err := writeTree(tmp, gvisor, registries); err != nil {
		return fmt.Errorf("vmpayload: assemble %s: %w", dir, err)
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

// writeTree writes vm-bin's contents into the empty directory dir.
func writeTree(dir, gvisor string, registries []byte) error {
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
	in, err := os.Open(gvisor)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := writeFile(filepath.Join(dir, gvisorFile), in, 0o644); err != nil {
		return err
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

// cachedGVisor returns the path of a copy of gVisor's tarball in cacheDir
// that matches gvisorSHA512, downloading it first if the cache has none.
func cachedGVisor(ctx context.Context, cacheDir string, fetch Fetch) (string, error) {
	path := filepath.Join(cacheDir, gvisorFile)
	sum, err := fileSHA512(path)
	if err == nil && sum == gvisorSHA512 {
		return path, nil
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("vmpayload: %w", err)
	}
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		return "", fmt.Errorf("vmpayload: %w", err)
	}
	tmp, err := os.CreateTemp(cacheDir, "."+gvisorFile+".tmp-*")
	if err != nil {
		return "", fmt.Errorf("vmpayload: %w", err)
	}
	defer os.Remove(tmp.Name())
	got, err := download(ctx, fetch, tmp)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", fmt.Errorf("vmpayload: download gVisor from %s: %w", GVisorURL, err)
	}
	if got != gvisorSHA512 {
		return "", fmt.Errorf("vmpayload: gVisor from %s has sha512 %s, want %s", GVisorURL, got, gvisorSHA512)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return "", fmt.Errorf("vmpayload: %w", err)
	}
	return path, nil
}

// download copies GVisorURL's contents into w and returns their sha512.
func download(ctx context.Context, fetch Fetch, w io.Writer) (string, error) {
	body, err := fetch(ctx, GVisorURL)
	if err != nil {
		return "", err
	}
	defer body.Close()
	h := sha512.New()
	if _, err := io.Copy(io.MultiWriter(w, h), body); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func fileSHA512(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha512.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
