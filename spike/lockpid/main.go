// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Command lockpid checks that fcntl(F_GETLK) names the pid of the process
// holding an fcntl(F_SETLK) write lock, on this OS. `lockpid hold FILE` takes
// the lock and prints its own pid; `lockpid query FILE` prints the holder's
// pid, or "free". `lockpid check` runs both in a temp dir and compares them.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: lockpid hold FILE | query FILE | check")
		os.Exit(2)
	}
	switch os.Args[1] {
	case "hold":
		f, err := os.OpenFile(os.Args[2], os.O_RDWR|os.O_CREATE, 0o600)
		must(err)
		lk := unix.Flock_t{Type: unix.F_WRLCK, Whence: 0, Start: 0, Len: 0}
		must(unix.FcntlFlock(f.Fd(), unix.F_SETLK, &lk))
		fmt.Println(os.Getpid())
		time.Sleep(time.Hour)
	case "query":
		fmt.Println(query(os.Args[2]))
	case "check":
		dir, err := os.MkdirTemp("", "lockpid")
		must(err)
		defer os.RemoveAll(dir)
		lock := filepath.Join(dir, "lock")
		os.WriteFile(lock, nil, 0o600)
		fmt.Println("before any holder:", query(lock))
		cmd := exec.Command(os.Args[0], "hold", lock)
		out, err := cmd.StdoutPipe()
		must(err)
		must(cmd.Start())
		buf := make([]byte, 32)
		n, _ := out.Read(buf)
		want := strings.TrimSpace(string(buf[:n]))
		got := query(lock)
		fmt.Printf("holder pid %s (%s), query says %s\n", want, runtime.GOOS, got)
		cmd.Process.Kill()
		cmd.Wait()
		after := query(lock)
		fmt.Println("after kill -9:", after)
		if want == "" || got != want || after != "free" {
			fmt.Println("MISMATCH")
			os.Exit(1)
		}
	}
}

// query asks which process holds the lock; a second descriptor of our own is
// fine, since F_GETLK never reports our own locks.
func query(path string) string {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	must(err)
	defer f.Close()
	lk := unix.Flock_t{Type: unix.F_WRLCK, Whence: 0, Start: 0, Len: 0}
	must(unix.FcntlFlock(f.Fd(), unix.F_GETLK, &lk))
	if lk.Type == unix.F_UNLCK {
		return "free"
	}
	return strconv.Itoa(int(lk.Pid))
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "lockpid:", err)
		os.Exit(1)
	}
}
