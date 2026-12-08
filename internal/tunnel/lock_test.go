// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package tunnel

import (
	"path/filepath"
	"testing"
)

func TestLockNamesItsHolderAndDiesWithIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	if pid, err := lockOwner(path); err != nil || pid != 0 {
		t.Fatalf("no lock file: owner %d, %v", pid, err)
	}
	l, err := openLock(path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.close()
	if pid, err := lockOwner(path); err != nil || pid != 0 {
		t.Fatalf("unheld lock: owner %d, %v", pid, err)
	}

	holder := holdLock(t, path)
	if pid, err := lockOwner(path); err != nil || pid != holder.Process.Pid {
		t.Errorf("owner = %d, %v; want the holder's pid %d", pid, err, holder.Process.Pid)
	}
	if ok, err := l.tryLock(); err != nil || ok {
		t.Errorf("tryLock while held = %v, %v; want false", ok, err)
	}

	// kill -9: the kernel drops the lock with the process.
	holder.Process.Kill()
	holder.Wait()
	if pid, err := lockOwner(path); err != nil || pid != 0 {
		t.Errorf("owner after kill = %d, %v; want 0", pid, err)
	}
	if ok, err := l.tryLock(); err != nil || !ok {
		t.Errorf("tryLock after kill = %v, %v; want true", ok, err)
	}
}
