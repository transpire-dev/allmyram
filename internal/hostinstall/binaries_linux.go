// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package hostinstall

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"

	"github.com/google/renameio/v2"

	"allmyram.org/deploy"
	"allmyram.org/internal/components"
	"allmyram.org/internal/hostpayload"
)

const (
	installedAllmyram = "/usr/local/bin/allmyram"
	fetchDir          = libDir + "/fetch"
	// maxGVisorDownload is the most fetch accepts for gVisor's tarball.
	maxGVisorDownload = 512 << 20
)

// installBinaries puts this build's binaries in place: containerd, runc and
// the CNI plugins from the embedded payload and gVisor from the network, all
// in BinDir(), and allmyram and allmyram-warden from beside this executable
// in /usr/local/bin. The old versions' directories stay until pruneBinDirs,
// which install calls once the units have restarted on the new one.
//
// allmyram is copied first, so fetch runs from /usr/local/bin, a path the
// fetch user can execute, and not from wherever the owner unpacked the release.
func installBinaries() error {
	if err := installCoreBinaries(); err != nil {
		return err
	}
	dir := BinDir()
	if err := hostpayload.Unpack(deploy.HostPayload, runtime.GOARCH, dir); err != nil {
		return err
	}
	// BinDir is named for the components file, which pins gVisor too, so
	// gVisor already in it is the right one.
	if haveGVisor(dir) {
		return nil
	}
	return fetchGVisor(runtime.GOARCH)
}

// installCoreBinaries copies allmyram and allmyram-warden from beside this
// executable into /usr/local/bin: all a sink needs.
func installCoreBinaries() error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	for _, name := range []string{"allmyram", "allmyram-warden"} {
		if err := copyExecutable(filepath.Join(filepath.Dir(self), name), "/usr/local/bin/"+name); err != nil {
			return err
		}
	}
	return nil
}

// copyExecutable replaces dst with a copy of src, 0755 and root's, in one
// rename (WithStaticPermissions: the umask must not trim the mode, or
// allmyram-fetch could not run the file) so a process running the old file never sees half a file.
func copyExecutable(src, dst string) error {
	if a, b := filepath.Clean(src), filepath.Clean(dst); a == b {
		// Install run from /usr/local/bin (as update runs it): the file is
		// already there, but its mode must still let allmyram-fetch run it.
		return os.Chmod(dst, 0o755)
	}
	if keep, err := alreadyInstalled(src, dst); err != nil || keep {
		if err != nil {
			return err
		}
		return os.Chmod(dst, 0o755)
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := renameio.NewPendingFile(dst, renameio.WithStaticPermissions(0o755))
	if err != nil {
		return err
	}
	defer out.Cleanup()
	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return out.CloseAtomicallyReplace()
}

// alreadyInstalled reports whether dst is a regular file holding src's bytes.
// Such a file is left in place, mtime and all: install restarts a unit when
// a file it runs is newer than its start. A symlink is not installed: it is
// replaced by a file of its own.
func alreadyInstalled(src, dst string) (bool, error) {
	st, err := os.Lstat(dst)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !st.Mode().IsRegular() {
		return false, nil
	}
	return sameContent(src, dst)
}

// sameContent reports whether the files a and b hold the same bytes; a
// missing b is not the same.
func sameContent(a, b string) (bool, error) {
	fa, err := os.Open(a)
	if err != nil {
		return false, err
	}
	defer fa.Close()
	fb, err := os.Open(b)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer fb.Close()
	sa, err := fa.Stat()
	if err != nil {
		return false, err
	}
	sb, err := fb.Stat()
	if err != nil {
		return false, err
	}
	if sa.Size() != sb.Size() {
		return false, nil
	}
	ba, bb := make([]byte, 1<<20), make([]byte, 1<<20)
	for {
		na, ea := io.ReadFull(fa, ba)
		nb, eb := io.ReadFull(fb, bb)
		if na != nb || !bytes.Equal(ba[:na], bb[:nb]) {
			return false, nil
		}
		if ea == io.EOF || ea == io.ErrUnexpectedEOF {
			return eb == ea, nil
		}
		if ea != nil {
			return false, ea
		}
		if eb != nil {
			return false, eb
		}
	}
}

// fetchGVisor downloads gVisor's tarball for arch as allmyram-fetch, so no
// network-facing code runs as root, copies it into a directory only root can
// enter, checks the components file's checksum on the copy (the fetch user can
// change the original at any time) and unpacks it into BinDir().
func fetchGVisor(arch string) error {
	cf, err := components.Load()
	if err != nil {
		return err
	}
	art, ok := cf.Components["gvisor"].Artifacts[arch]
	if !ok {
		return fmt.Errorf("the components file has no gvisor for %s", arch)
	}
	exe := installedAllmyram
	if _, err := os.Stat(exe); err != nil {
		self, err := os.Executable()
		if err != nil {
			return err
		}
		exe = filepath.Join(filepath.Dir(self), "allmyram")
	}

	downloaded := filepath.Join(fetchDir, "gvisor.tar.zst")
	if err := os.Remove(downloaded); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var out bytes.Buffer
	if err := runAs(fetchUser, nil, &out, &out, exe, "fetch",
		"--url", art.URL, "--out", downloaded, "--max-bytes", strconv.Itoa(maxGVisorDownload)); err != nil {
		return fmt.Errorf("fetching gVisor: %w: %s", err, bytes.TrimSpace(out.Bytes()))
	}
	defer os.Remove(downloaded)

	// MkdirTemp makes the directory 0700 and root's.
	private, err := os.MkdirTemp(binRoot, ".gvisor-fetch-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(private)
	copied := filepath.Join(private, "gvisor.tar.zst")
	if err := copyDownload(downloaded, copied); err != nil {
		return err
	}
	return unpackGVisor(copied, art.Checksum, BinDir())
}

// copyDownload copies a file the fetch user owns to dst. It refuses a symlink
// or anything that is not a regular file, which the fetch user could have
// swapped in to make root read something else; O_NONBLOCK keeps a FIFO from
// hanging the open.
func copyDownload(src, dst string) error {
	in, err := os.OpenFile(src, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer in.Close()
	if st, err := in.Stat(); err != nil || !st.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", src)
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	n, err := io.Copy(out, io.LimitReader(in, maxGVisorDownload+1))
	if err == nil && n > maxGVisorDownload {
		err = errors.New("the download is over the size limit")
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return err
}
