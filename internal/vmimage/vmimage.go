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
	"os"
	"path/filepath"
	"strings"

	"github.com/klauspost/compress/zstd"

	"allmyram/internal/vmpayload"
)

// The image: Garden Linux 2150.15.0, revision 2 of deploy/vmimage
// (IMAGE_REVISION in build.sh), as `just vm-image` writes it.
//
// URL is the release asset's download link on the forge. Forgejo serves a
// release's attachment at /{owner}/{repo}/releases/download/{tag}/{file}
// (routers/web/web.go, handled by repo.RedirectDownload).
const (
	File   = "allmyram-vm-2150.15.0-2.raw.zst"
	URL    = "https://git.beagle-stork.ts.net/gavin/allmyram/releases/download/vmimage-2150.15.0-2/" + File
	SHA512 = "b76cd8027a57591a5f539a0493e1926f1e685edfedd60038ff037e9331e4bf8ee180b5d0c5b9eba553b5a881314df8879a362593d7472ff75fb724b43af84708"
)

// The pin, variables so tests can use small stand-ins.
var (
	url        = URL
	sha512Want = SHA512
	// maxBytes bounds the download, and so the disk it can fill. The sha512
	// pins the exact bytes, 286,864,194 of them; anything bigger can't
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

// holeBlock is the unit in which zeros are skipped rather than written:
// APFS's and ext4's block size.
const holeBlock = 4096

// Ensure returns the path of the raw disk image in cacheDir, unpacking it
// from File there first if needed.
//
// File is used only if its sha512 is SHA512. One that is missing or doesn't
// match is downloaded from URL with fetch and kept only once it matches. A
// raw beside a matching File is reused; otherwise File is decompressed into
// a temporary sibling, sparse, and renamed into place, so the raw's name only
// ever holds a whole image.
func Ensure(ctx context.Context, cacheDir string, fetch vmpayload.Fetch) (string, error) {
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

// writeSparse copies r into the empty file f, seeking over each holeBlock of
// zeros instead of writing it, so the file takes disk only for its data.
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
