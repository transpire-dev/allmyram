// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"allmyram.org/deploy"
	"allmyram.org/internal/laptopdir"
	"allmyram.org/internal/ledger"
	"allmyram.org/internal/sink"
	"golang.org/x/sys/unix"
)

func runArchive(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSetWithArgs("archive", "DIR", "to save all weeks of laptop run history as runs.json in a new private directory. With --sink-dir, save hourly logs and metrics with sink.sql for offline DuckDB queries. Give both flags to save both. Reads local files only. Keep the result private because commands and output can contain secrets.", stderr)
	config := configFlag(fs)
	data := fs.String("sink-dir", "", "local sink data directory")
	paths, code, ok := parseFlagsWithArgs(fs, args, 1)
	if !ok {
		return code
	}
	var empty string
	fs.Visit(func(f *flag.Flag) {
		if f.Value.String() == "" {
			empty = f.Name
		}
	})
	if empty != "" {
		fmt.Fprintf(stderr, "allmyram archive: --%s needs a path\n", empty)
		return 2
	}
	if err := archive(paths[0], *config, *data, stderr); err != nil {
		fmt.Fprintf(stderr, "allmyram archive: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "saved archive in %s\n", displayText(paths[0]))
	return 0
}

func archive(path, config, data string, stderr io.Writer) error {
	if err := os.Mkdir(path, 0o700); err != nil {
		return err
	}
	// Resolve .. through any symlinks exactly as Mkdir did. Joining a
	// filename to path would clean it and could select another directory.
	dest, err := os.OpenRoot(path)
	if err != nil {
		return err
	}
	defer dest.Close()
	// An interruption may leave a plausible subset of the hourly files.
	// Mark the copy incomplete until the last file closes.
	const marker = "INCOMPLETE"
	if err := dest.WriteFile(marker, nil, 0o600); err != nil {
		return err
	}
	if config != "" || data == "" {
		if err := archiveHistory(dest, config); err != nil {
			return err
		}
	}
	if data != "" {
		if err := archiveTelemetry(dest, data, stderr); err != nil {
			return err
		}
	}
	return dest.Remove(marker)
}

func archiveHistory(dest *os.Root, config string) error {
	if config == "" {
		path, err := laptopdir.DefaultConfigPath()
		if err != nil {
			return err
		}
		config = path
	}
	// Resolve the parent before laptopdir.Open cleans away a symlink
	// followed by "..". The config itself may be absent beside a ledger.
	parent, name := filepath.Split(config)
	if name == "" || name == "." || name == ".." {
		return errors.New("--config must name a file")
	}
	if info, err := os.Stat(config); err == nil {
		if info.IsDir() {
			return errors.New("--config must name a file")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	parent, err := filepath.EvalSymlinks(parent)
	if err != nil {
		return err
	}
	d, err := laptopdir.Open(filepath.Join(parent, name))
	if err != nil {
		return err
	}
	info, err := os.Lstat(d.File("ledger"))
	if errors.Is(err, os.ErrNotExist) {
		// The first submission creates the ledger. Distinguish a new
		// laptop from a mistyped source path without reading its secrets.
		info, err = os.Lstat(config)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular config file", config)
		}
	} else if err != nil {
		return err
	} else if !info.IsDir() {
		return fmt.Errorf("%s is not a ledger directory", d.File("ledger"))
	}
	lines, skipped, unread, err := ledger.Open(d).Read(time.Time{})
	if err != nil {
		return err
	}
	if len(unread) != 0 || skipped != 0 {
		return fmt.Errorf("unreadable ledger files %q, %d unreadable lines", unread, skipped)
	}
	runs := ledger.Runs(lines)
	if runs == nil {
		runs = []ledger.Run{}
	}
	data, err := json.Marshal(runs)
	if err != nil {
		return err
	}
	return dest.WriteFile("runs.json", append(data, '\n'), 0o600)
}

func archiveTelemetry(dest *os.Root, data string, stderr io.Writer) error {
	// A trailing slash would make O_NOFOLLOW follow the last symlink.
	if dir := strings.TrimRight(data, "/"); dir != "" {
		data = dir
	}
	source, err := os.OpenFile(data, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer source.Close()
	names, err := source.Readdirnames(-1)
	if err != nil {
		return err
	}
	found := map[string]bool{}
	for _, name := range names {
		kind := sink.TelemetryKind(name)
		if kind == "" {
			continue
		}
		partial, err := archiveHour(dest, source, name)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if partial {
			fmt.Fprintf(stderr, "allmyram archive: omitted unfinished final line in %s\n", name)
		}
		found[kind] = true
	}
	if len(found) == 0 {
		return errors.New("no logs or metrics files in the sink directory")
	}
	// DuckDB requires a match for each glob in sink.sql even when only
	// heartbeats remain. An empty file moves with the archive.
	for _, kind := range []string{"logs", "metrics"} {
		if !found[kind] {
			if err := dest.WriteFile(kind+"-empty.jsonl", nil, 0o600); err != nil {
				return err
			}
		}
	}
	return dest.WriteFile("sink.sql", []byte(deploy.SinkSQL), 0o600)
}

func archiveHour(dest *os.Root, source *os.File, name string) (bool, error) {
	fd, err := unix.Openat(int(source.Fd()), name, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return false, err
	}
	in := os.NewFile(uintptr(fd), name)
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, errors.New("not a regular file")
	}
	size, err := completeBatches(in, info.Size())
	if err != nil {
		return false, err
	}
	out, err := dest.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return false, err
	}
	_, err = io.CopyN(out, in, size)
	return size != info.Size(), errors.Join(err, out.Close())
}

// The sink appends a newline after each batch. Read back from the size at
// open so a busy sink can keep appending without extending the copy.
func completeBatches(in io.ReaderAt, end int64) (int64, error) {
	var buf [32 << 10]byte
	for end > 0 {
		start := max(0, end-int64(len(buf)))
		block := buf[:end-start]
		if _, err := in.ReadAt(block, start); err != nil {
			return 0, err
		}
		if pos := bytes.LastIndexByte(block, '\n'); pos >= 0 {
			return start + int64(pos) + 1, nil
		}
		end = start
	}
	return 0, nil
}
