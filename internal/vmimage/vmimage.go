// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package vmimage keeps the Mac runner's VM disk image, the Garden Linux
// image deploy/vmimage builds, in the runner's cache. The runner pins the
// image's compressed release asset by URL and sha512, downloads it only when
// the cache has no matching copy, and unpacks it once into a sparse raw disk
// that Lima boots.
package vmimage

import (
	"bytes"
	"context"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/klauspost/compress/zstd"

	"allmyram.org/internal/vmpayload"
)

// The image: Garden Linux 2150.15.0, revision 5 of deploy/vmimage (image
// mac's revision in deploy/components.toml), as `just vm-image` writes it.
//
// URL is the release asset's download link on GitHub Releases:
// /{owner}/{repo}/releases/download/{tag}/{file}.
const (
	File   = "allmyram-vm-2150.15.0-5.raw.zst"
	URL    = "https://github.com/transpire-dev/allmyram/releases/download/vmimage-2150.15.0-5/" + File
	SHA512 = "47b3c36421ff2ccc77a76f73938da1971033b39d29d6f847a4838faf70c546d1675770a193904055e07ee97e9dcfc015370835e713be11d0954c27ccf05c0e3e"
)

// stagedSources is the sha256 of each file deploy/vmimage/build.sh built
// the pinned image from (the components file, the templates it renders and
// the feature), as they were when it was built, keyed by path in the repo,
// and of the parts of build.sh and the components tool that stage them,
// keyed by path and part. A test fails when one of them changes, since the
// image no longer matches its sources until it is rebuilt and repinned.
var stagedSources = map[string]string{
	"deploy/components.toml":                             "c57f54275f996628f5842f3c1e15f3ea49f49780017191022268d79683598ac3",
	"deploy/linux/containerd.toml":                       "47f89f45b37a70e8334e95429fe1c708cfb5f3502485c72607ca4ff5d62298c4",
	"deploy/linux/allmyram-runsc.toml":                   "3f973286875eb3ba7309a1cf9105749a1464060947f79b76247cebc729903767",
	"deploy/linux/05-allmyram-egress.conflist":           "d3a569bf13708214c4e8dc504cfb07756ea62b085058b8604dc94ae20492978c",
	"deploy/linux/egress.nft":                            "b6440fb761c68a9611addf92e3ed6ce71a14099759979c64d17057c023d9dadc",
	"deploy/linux/allmyram.slice":                        "d36aaa8d30e8f7d98ea3799c212c8db3e9ee09a025961ec0caa06e3671c45470",
	"deploy/linux/allmyram-jobs.slice":                   "17ec90a6e32996d2c3705dcf4177d2f1662503b6b9e174e2685b784f272b4724",
	"deploy/linux/50-allmyram.rules":                     "5efaae4569366744fee87b8478108c13c6d66ff01e9f8204b397c71413d5a610",
	"deploy/linux/allmyram-containerd.service":           "05cd8c5cc31212a339d39f342f4e32a800140328dc9456de1753e674be0b8666",
	"deploy/linux/allmyram-containerd-egress-proxy.conf": "7f781a593cd487effb9f4a9351ac821f53232a2da9fa964c93108ed0fd6b8c9c",
	"deploy/linux/allmyram-egress.service":               "419c3cfb03b720df1592f082d0f9f308e3f7a933eff04ac32c8a015cf11f96ae",
	"deploy/linux/allmyram-warden.service":               "b0f5afba4971093b8b5bb0fb27063e4542b9fd5d74c66f26fc21caa098a2f725",
	"deploy/linux/allmyram-proxy.service":                "384e499c27b66fbe83e1ea2e7531c188d35bcb0d008af36269df7ae454629ec0",
	"deploy/vmimage/feature/allmyram/exec.config":        "89103949b2cec8f81d360e9f01a048709b406b5d50f61c83531dbde017e86ec6",
	"deploy/vmimage/feature/allmyram/file.include/etc/kernel/cmdline.d/50-allmyram-init-on-free.cfg":               "5b28a9d8ed66ae82258879014023b26c617e5e3fb6d51f5914185b154d022c11",
	"deploy/vmimage/feature/allmyram/file.include/usr/lib/systemd/system/allmyram-binaries.service":                "2c548db762d155f660f1578c6c91002c97443828fd949e6d091335b75bc8dc70",
	"deploy/vmimage/feature/allmyram/file.include/usr/lib/systemd/system/allmyram-data-makefs.service":             "ee3a5b8ec58a4b7abbfbd5e3ad862d9c70123246fb9bd7f1a27fe23de827dc4c",
	"deploy/vmimage/feature/allmyram/file.include/usr/lib/systemd/system/allmyram-proxy.service.d/binaries.conf":   "13c82ca7955efdba9d8c3f6008c9fbf0c8b4f99e5430154915b0543e90f0ca01",
	"deploy/vmimage/feature/allmyram/file.include/usr/lib/systemd/system/allmyram-warden.service.d/binaries.conf":  "283b54b0959f0c615d1d5ce4961990808b7d219462c5fa02df6c596d6ccda800",
	"deploy/vmimage/feature/allmyram/file.include/usr/lib/systemd/system/allmyram-warden.service.d/data-disk.conf": "0fd833e8b47a5ccaeca4c15767f0519fa51c76dab4dc99b98bb2b93c768383e7",
	"deploy/vmimage/feature/allmyram/file.include/usr/lib/systemd/system/allmyram-warden.service.d/vm.conf":        "454035e7aaae099cf9d7fde6ae8e0108320cb8408fda0a7b3fd8880cd73035c3",
	"deploy/vmimage/feature/allmyram/file.include/usr/lib/systemd/system/var-lib-allmyram-warden.mount":            "31f7b834ea97ff832a62c50416056ca988c72856d3b62ce612e405ade44d6287",
	"deploy/vmimage/feature/allmyram/file.include/usr/lib/sysusers.d/allmyram.conf":                                "f4a21ad12a894b2a0baf616a2d03045b71e613e8a8f2489a1706f05525d83eb0",
	"deploy/vmimage/feature/allmyram/file.include/usr/lib/tmpfiles.d/allmyram.conf":                                "c428fbcb98d2813acf61d29e907c393bf9dbb7473a3db8103bc37b12b0582c7f",
	"deploy/vmimage/feature/allmyram/file.include/usr/libexec/allmyram/copy-binaries":                              "d06c76868cf5a93bd4d99f36207e6b18177e873f427bd93158895aec232c3075",
	"deploy/vmimage/feature/allmyram/fstab.mod":                                                                    "76fb5ca69251446190a5311635a2c8eab7d8dd3b882d77dee6b11ad45aa6d086",
	"deploy/vmimage/feature/allmyram/info.yaml":                                                                    "8d93bf8b3b369221b32d81367269dee9af30220b8d24fb7c82a6badc56445304",
	"deploy/vmimage/feature/allmyram/pkg.exclude":                                                                  "341a62af5ad980f7d26af3e5064fbf9f97c659299948214f945d12f1610ef9dc",
	"deploy/vmimage/feature/allmyram/pkg.include":                                                                  "24b79a96544707a73ff3226f1b5327dead88abab3a855f3d3c576dabe9cd0d01",
	"deploy/tools/components/payload.go (payloadParts)":                                                            "d2faecab322de8cd389347c4f0d4232b3017d2e8360e0cac899d35e820c61293",
	"deploy/vmimage/build.sh (feature staging)":                                                                    "5cd4918eba0bf2aa747812fbd25db4fb03c90d3647f6fd94e406b54a1a3f2992",
}

// What the pinned image was built from, as deploy/vmimage/build.sh prints it:
// the sha256 of deploy/components.toml, and hostrender.Digest of the files
// hostrender.MacImage renders for it.
const (
	ComponentsDigest = "c57f54275f996628f5842f3c1e15f3ea49f49780017191022268d79683598ac3"
	RenderedDigest   = "fb8b13b3d9fc8901211e203adb38eb0f1d76eda085c52a849066d26c232a1d42"
)

// The pin, variables so tests can use small stand-ins.
var (
	url        = URL
	sha512Want = SHA512
	// maxBytes bounds the download, and so the disk it can fill. The sha512
	// pins the exact bytes, some 255 MiB of them; anything bigger can't
	// match, so 288 MiB stops a runaway download not long after that.
	maxBytes int64 = 288 << 20
)

// ErrWebPage is what a Fetch returns when the server answered with a web
// page (Content-Type text/html). Forgejo does that, with a 200 and its login
// page, for an attachment of a release that is not published.
var ErrWebPage = errors.New("the server returned a web page")

// rawFile is the unpacked image's name.
var rawFile = strings.TrimSuffix(File, ".zst")

// Raw is where Ensure puts the raw disk image in cacheDir. It is known before
// Ensure runs, so a VM config naming it can be checked first.
func Raw(cacheDir string) string {
	return filepath.Join(cacheDir, rawFile)
}

// holeBlock is the unit in which writeSparse seeks over zeros: APFS's and
// ext4's block size.
const holeBlock = 4096

// Ensure returns the path of the raw disk image in cacheDir, unpacking it
// from File there first if needed.
//
// File is used only if its sha512 is SHA512. One that is missing or doesn't
// match is downloaded from URL with fetch and kept only once it matches. A
// raw beside a matching File is reused; otherwise File is decompressed into
// a temporary sibling, sparse, and renamed into place, so the raw's name only
// ever holds a whole image.
//
// Once the pinned image is in place it removes the cache's older allmyram
// images (see pruneOld).
func Ensure(ctx context.Context, cacheDir string, fetch vmpayload.Fetch) (string, error) {
	raw, err := ensurePinned(ctx, cacheDir, fetch)
	if err != nil {
		return "", err
	}
	pruneOld(cacheDir)
	return raw, nil
}

// ensurePinned is Ensure without the pruning.
func ensurePinned(ctx context.Context, cacheDir string, fetch vmpayload.Fetch) (string, error) {
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		return "", fmt.Errorf("vmimage: %w", err)
	}
	if err := removeLeftovers(cacheDir); err != nil {
		return "", err
	}
	zst, raw := filepath.Join(cacheDir, File), Raw(cacheDir)
	ok, err := matches(zst)
	if err != nil {
		return "", err
	}
	if !ok {
		// Whatever raw is there was not unpacked from the pinned image.
		for _, p := range []string{zst, raw} {
			if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return "", fmt.Errorf("vmimage: %w", err)
			}
		}
		if err := download(ctx, cacheDir, fetch); err != nil {
			return "", err
		}
	}
	if _, err := os.Stat(raw); err == nil {
		return raw, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("vmimage: %w", err)
	}
	if err := unpack(zst, raw); err != nil {
		return "", err
	}
	return raw, nil
}

// imageName matches the names of the files an allmyram runner puts in the
// cache for a VM image: allmyram-vm-<tag>-<rev>.raw.zst, its unpacked
// allmyram-vm-<tag>-<rev>.raw, and the dot-named temporary file of an
// interrupted download or unpack of either, whose suffix is the digits os.CreateTemp
// makes, or the one `just vm-image-cache` uses. The match is on the whole name, so a file someone else
// put in the directory stays. Groups: dot, the four numbers of
// <tag>-<rev> (2150.15.0-5), .zst, tmp suffix.
var imageName = regexp.MustCompile(`^(\.?)allmyram-vm-([0-9]+)\.([0-9]+)\.([0-9]+)-([0-9]+)\.raw(\.zst)?(\.tmp-(?:[0-9]+|vm-image-cache))?$`)

// obsoleteGvisor is the file runners from before the VM image carried gVisor
// kept in the cache. Nothing reads it now.
const obsoleteGvisor = "gvisor.tar.zstd"

// olderImage reports whether name is a file of an image older than the
// pinned one (by tag, then revision), or the obsolete gvisor.tar.zstd. A
// newer image is not older: `just vm-image-cache` puts the next image in
// the cache before the runner that pins it is installed, and a restart of
// the old runner must not delete it.
func olderImage(name string) bool {
	if name == obsoleteGvisor {
		return true
	}
	m := imageName.FindStringSubmatch(name)
	pinned := imageName.FindStringSubmatch(File)
	if m == nil || pinned == nil {
		return false
	}
	// A temporary file has the dot and the tmp suffix, or neither.
	if (m[1] != "") != (m[7] != "") {
		return false
	}
	// The recipe stages only the compressed image.
	if m[7] == ".tmp-vm-image-cache" && m[6] == "" {
		return false
	}
	for i := 2; i <= 5; i++ {
		got, _ := strconv.Atoi(m[i])
		want, _ := strconv.Atoi(pinned[i])
		if got != want {
			return got < want
		}
	}
	return false
}

// pruneOld removes from cacheDir the regular files olderImage names, except
// the pinned image's two, which it skips by name first.
//
// Ensure calls it once the pinned image is in place, so a runner that can't
// get the new image keeps what it had. The runner calls Ensure while no VM
// is running (it stops one left from before first), and a VM does not read
// the cache after it is created: Lima clones the raw into the instance, and
// a recreate takes the pinned name from Raw. So no image it deletes is one
// a VM needs.
//
// It stays inside cacheDir, takes no directories or symlinks, and only
// warns when it fails: a leftover file costs disk, not correctness.
func pruneOld(cacheDir string) {
	entries, err := os.ReadDir(cacheDir)
	if err != nil {
		slog.Warn("vmimage: list the cache to prune old images", "dir", cacheDir, "err", err)
		return
	}
	for _, e := range entries {
		n := e.Name()
		if n == File || n == rawFile || !e.Type().IsRegular() || !olderImage(n) {
			continue
		}
		if err := os.Remove(filepath.Join(cacheDir, n)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("vmimage: remove an old image from the cache", "file", n, "err", err)
			continue
		}
		slog.Info("vmimage: removed an old image from the cache", "file", n)
	}
}

// removeLeftovers removes the temporary files an interrupted Ensure left in
// cacheDir. They are matched by name, as a glob would read any *, ? or [ in
// cacheDir as a pattern.
func removeLeftovers(cacheDir string) error {
	entries, err := os.ReadDir(cacheDir)
	if err != nil {
		return fmt.Errorf("vmimage: %w", err)
	}
	for _, e := range entries {
		n := e.Name()
		if strings.HasPrefix(n, "."+File+".tmp-") || strings.HasPrefix(n, "."+rawFile+".tmp-") {
			if err := os.Remove(filepath.Join(cacheDir, n)); err != nil {
				return fmt.Errorf("vmimage: %w", err)
			}
		}
	}
	return nil
}

// matches reports whether path exists and its sha512 is the pinned one.
func matches(path string) (bool, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("vmimage: %w", err)
	}
	defer f.Close()
	h := sha512.New()
	if _, err := io.Copy(h, f); err != nil {
		return false, fmt.Errorf("vmimage: read %s: %w", path, err)
	}
	return hex.EncodeToString(h.Sum(nil)) == sha512Want, nil
}

// download fetches url into cacheDir's File. The download goes to a
// temporary file first, which becomes File only once its sha512 matches.
func download(ctx context.Context, cacheDir string, fetch vmpayload.Fetch) error {
	tmp, err := os.CreateTemp(cacheDir, "."+File+".tmp-*")
	if err != nil {
		return fmt.Errorf("vmimage: %w", err)
	}
	defer os.Remove(tmp.Name())
	got, err := copyBounded(ctx, fetch, tmp)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if errors.Is(err, ErrWebPage) {
		return fmt.Errorf("vmimage: download the VM image from %s: %w; is the release published? Until it is, put the image at %s with `just vm-image-cache`",
			url, err, filepath.Join(cacheDir, File))
	}
	if err != nil {
		return fmt.Errorf("vmimage: download the VM image from %s: %w", url, err)
	}
	if got != sha512Want {
		return fmt.Errorf("vmimage: the VM image from %s has sha512 %s, want %s", url, got, sha512Want)
	}
	if err := os.Rename(tmp.Name(), filepath.Join(cacheDir, File)); err != nil {
		return fmt.Errorf("vmimage: %w", err)
	}
	return nil
}

// zstdMagic starts every zstd frame, and so the image.
var zstdMagic = []byte{0x28, 0xb5, 0x2f, 0xfd}

// copyBounded copies url's contents, at most maxBytes of them, into w and
// returns their sha512. Contents that don't start with zstdMagic are refused
// with ErrWebPage.
func copyBounded(ctx context.Context, fetch vmpayload.Fetch, w io.Writer) (string, error) {
	body, err := fetch(ctx, url)
	if err != nil {
		return "", err
	}
	defer body.Close()
	head := make([]byte, len(zstdMagic))
	m, err := io.ReadFull(body, head)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return "", err
	}
	if !bytes.Equal(head[:m], zstdMagic) {
		return "", fmt.Errorf("%w (it does not start with zstd's magic number)", ErrWebPage)
	}
	h := sha512.New()
	// One byte past the limit tells a body of exactly the limit from a longer one.
	n, err := io.Copy(io.MultiWriter(w, h), io.LimitReader(io.MultiReader(bytes.NewReader(head), body), maxBytes+1))
	if err != nil {
		return "", err
	}
	if n > maxBytes {
		return "", fmt.Errorf("over %d bytes, more than the VM image can be", maxBytes)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// unpack decompresses zst into raw by way of a temporary sibling.
func unpack(zst, raw string) error {
	in, err := os.Open(zst)
	if err != nil {
		return fmt.Errorf("vmimage: %w", err)
	}
	defer in.Close()
	dec, err := zstd.NewReader(in)
	if err != nil {
		return fmt.Errorf("vmimage: %w", err)
	}
	defer dec.Close()
	tmp, err := os.CreateTemp(filepath.Dir(raw), "."+rawFile+".tmp-*")
	if err != nil {
		return fmt.Errorf("vmimage: %w", err)
	}
	defer os.Remove(tmp.Name())
	err = writeSparse(tmp, dec)
	if err == nil {
		err = tmp.Chmod(0o644)
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("vmimage: unpack %s: %w", zst, err)
	}
	if err := os.Rename(tmp.Name(), raw); err != nil {
		return fmt.Errorf("vmimage: %w", err)
	}
	return nil
}

// writeSparse copies r into the empty file f and seeks over each holeBlock of
// zeros, so the file takes disk only for its data.
func writeSparse(f *os.File, r io.Reader) error {
	buf := make([]byte, 1<<20)
	zero := make([]byte, holeBlock)
	var size int64
	for {
		n, rerr := fill(r, buf)
		chunk := buf[:n]
		for off := 0; off < len(chunk); {
			end := min(off+holeBlock, len(chunk))
			if bytes.Equal(chunk[off:end], zero[:end-off]) {
				if _, err := f.Seek(int64(end-off), io.SeekCurrent); err != nil {
					return err
				}
				off = end
				continue
			}
			// Write the run of blocks that hold data in one call.
			for end < len(chunk) {
				next := min(end+holeBlock, len(chunk))
				if bytes.Equal(chunk[end:next], zero[:next-end]) {
					break
				}
				end = next
			}
			if _, err := f.Write(chunk[off:end]); err != nil {
				return err
			}
			off = end
		}
		size += int64(n)
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return rerr
		}
	}
	// A trailing run of zeros was only seeked over; this gives the file its
	// full length.
	return f.Truncate(size)
}

// fill reads from r until buf is full or r returns an error, and returns how
// much it read with that error. writeSparse ends cleanly on io.EOF alone:
// zstd's decoder reports a truncated stream as io.ErrUnexpectedEOF, which
// io.ReadFull also returns for a short last read, so with io.ReadFull the
// two could not be told apart.
func fill(r io.Reader, buf []byte) (int, error) {
	n := 0
	for n < len(buf) {
		m, err := r.Read(buf[n:])
		n += m
		if err != nil {
			return n, err
		}
	}
	return n, nil
}
