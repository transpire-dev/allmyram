// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package tartvm

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"time"
)

// Use a fresh directory on the guest disk, never a shared host mount.
const unpackScript = `
umask 077
/bin/mkdir "$1" "$1/work"
cd "$1/work"
/usr/bin/tar -xf -
`

// Tart also exits 1 when the guest disappears. Keep the job's exit code
// separate from the transport, including when the job exits 1 itself.
// Only positional parameters carry user input.
const runScript = `
export PATH="/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
dir=$1
shift
cd "$dir/work"
status=0
(exec -- "$@") </dev/null || status=$?
printf '%d' "$status" > "$dir/status"
`

func (b *Backend) execute(ctx context.Context, vm, workspace, logPath string, argv []string) (int, error) {
	if len(argv) == 0 || argv[0] == "" {
		return -1, errors.New("empty guest command")
	}
	dir := "/private/tmp/allmyram-" + rand.Text()
	unpack := b.command(ctx, "exec", "-i", vm, "/bin/bash", "-ec", unpackScript, "unpack", dir)
	if err := transfer(unpack, workspace); err != nil {
		return -1, fmt.Errorf("transfer workspace: %w", err)
	}
	args := []string{"exec", vm, "/bin/bash", "-ec", runScript, "run", dir}
	if err := runLogged(b.command(ctx, append(args, argv...)...), logPath); err != nil {
		return -1, fmt.Errorf("guest execution: %w", err)
	}
	return readStatus(b.command(ctx, "exec", vm, "/bin/cat", dir+"/status"))
}

// Wait for both sides before launching the command. A guest tar that sees
// a short archive at a file boundary can still report success.
func transfer(unpack *exec.Cmd, workspace string) error {
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return err
	}
	defer root.Close()
	stdin, err := unpack.StdinPipe()
	if err != nil {
		return err
	}
	if err := unpack.Start(); err != nil {
		return err
	}
	tw := tar.NewWriter(stdin)
	err = tw.AddFS(root.FS())
	if err == nil {
		err = tw.Close()
	}
	closeErr := stdin.Close()
	return errors.Join(err, closeErr, unpack.Wait())
}

func runLogged(cmd *exec.Cmd, path string) error {
	log, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	cmd.Stdout = logStream{log, "stdout"}
	cmd.Stderr = logStream{log, "stderr"}
	return errors.Join(cmd.Run(), log.Close())
}

type logStream struct {
	file *os.File
	name string
}

// A single file Write keeps concurrent stdout and stderr records intact.
// Leave room under crilog's 64 KiB limit for the timestamp and stream tag.
func (s logStream) Write(p []byte) (int, error) {
	written := 0
	for len(p) > 0 {
		n := min(len(p), 32<<10)
		data := p[:n]
		tag := "P"
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			data, n, tag = data[:i], i+1, "F"
		}
		if _, err := fmt.Fprintf(s.file, "%s %s %s %s\n", time.Now().UTC().Format(time.RFC3339Nano), s.name, tag, data); err != nil {
			return written, err
		}
		written += n
		p = p[n:]
	}
	return written, nil
}

// A guest can replace its status file. Bound the reply on the host.
type exitStatus []byte

func (s *exitStatus) Write(p []byte) (int, error) {
	if len(*s)+len(p) > 3 {
		return 0, errors.New("oversized guest exit status")
	}
	*s = append(*s, p...)
	return len(p), nil
}

func readStatus(cmd *exec.Cmd) (int, error) {
	var status exitStatus
	cmd.Stdout = &status
	if err := cmd.Run(); err != nil {
		return -1, fmt.Errorf("read guest status: %w", err)
	}
	code, err := strconv.ParseUint(string(status), 10, 8)
	if err != nil {
		return -1, fmt.Errorf("guest status: %w", err)
	}
	return int(code), nil
}
