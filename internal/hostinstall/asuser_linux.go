// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package hostinstall

import (
	"fmt"
	"io"
	"os/exec"
	"os/user"
	"strconv"
	"syscall"
)

// runAs runs name with args as username, with that user's groups and a fixed
// environment, so what it does (a download, a join) never has root's rights.
// It needs root to switch users.
func runAs(username string, stdin io.Reader, stdout, stderr io.Writer, name string, args ...string) error {
	u, err := user.Lookup(username)
	if err != nil {
		return err
	}
	uid, err := strconv.ParseUint(u.Uid, 10, 32)
	if err != nil {
		return fmt.Errorf("user %s: uid %q: %w", username, u.Uid, err)
	}
	gid, err := strconv.ParseUint(u.Gid, 10, 32)
	if err != nil {
		return fmt.Errorf("user %s: gid %q: %w", username, u.Gid, err)
	}
	gids, err := u.GroupIds()
	if err != nil {
		return err
	}
	groups := make([]uint32, 0, len(gids))
	for _, g := range gids {
		n, err := strconv.ParseUint(g, 10, 32)
		if err != nil {
			return fmt.Errorf("user %s: group id %q: %w", username, g, err)
		}
		groups = append(groups, uint32(n))
	}
	cmd := exec.Command(name, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	cmd.Dir = "/"
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "HOME=" + u.HomeDir}
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{
		Uid: uint32(uid), Gid: uint32(gid), Groups: groups,
	}}
	return cmd.Run()
}
