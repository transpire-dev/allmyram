// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"bytes"
	"os"
	"sync"
	"testing"
	"time"

	"filippo.io/age"

	"allmyram.org/internal/laptopdir"
)

func TestArtifactKeyLifetime(t *testing.T) {
	dir := laptopdir.Dir{Path: t.TempDir()}
	start := time.Date(2026, 1, 1, 17, 23, 0, 0, time.UTC)
	now := start
	c := Client{dir: dir, now: func() time.Time { return now }}
	keys := func(submit bool, count int) []age.Identity {
		t.Helper()
		ids, expires, err := c.artifactKeys(submit)
		if count == 1 && now.Before(start.Add(artifactWeek)) && !expires.Equal(start.Add(3*artifactWeek)) {
			t.Fatalf("wrong initial expiry: %v", expires)
		}
		if err != nil || len(ids) != count {
			t.Fatalf("at %v got %d identities, want %d: %v", now, len(ids), count, err)
		}
		return ids
	}
	first := keys(true, 1)[0].(*age.HybridIdentity).Recipient()
	var buf bytes.Buffer
	w, err := age.Encrypt(&buf, first)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	now = start.Add(7*24*time.Hour - 4*time.Minute)
	if keys(true, 1)[0].(*age.HybridIdentity).Recipient().String() != first.String() {
		t.Fatal("rotated early")
	}
	now = now.Add(4 * time.Minute)
	keys(true, 2)
	now = now.Add(7 * 24 * time.Hour)
	keys(true, 3)
	now = start.Add(21*24*time.Hour - time.Second)
	if _, err := age.Decrypt(bytes.NewReader(buf.Bytes()), keys(false, 3)...); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	if _, err := age.Decrypt(bytes.NewReader(buf.Bytes()), keys(false, 2)...); err == nil {
		t.Fatal("expired key still usable")
	}
	keys(true, 3)
	now = now.Add(90 * 24 * time.Hour)
	keys(false, 0)
	keys(true, 1)
}

func TestConcurrentArtifactKeys(t *testing.T) {
	c := Client{dir: laptopdir.Dir{Path: t.TempDir()}, now: time.Now}
	var wg sync.WaitGroup
	recipients := make(chan string, 8)
	for range cap(recipients) {
		wg.Go(func() {
			ids, _, err := c.artifactKeys(true)
			if err != nil {
				t.Error(err)
				return
			}
			recipients <- ids[0].(*age.HybridIdentity).Recipient().String()
		})
	}
	wg.Wait()
	close(recipients)
	first := <-recipients
	for r := range recipients {
		if r != first {
			t.Error("concurrent clients generated distinct recipients")
		}
	}
	path := c.dir.File("artifact-keys.json")
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("secret file: %v %v", info, err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.artifactKeys(true); err == nil {
		t.Fatal("accepted exposed keyring")
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.artifactKeys(true); err == nil {
		t.Fatal("accepted corrupt keyring")
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "invalid" {
		t.Fatal("overwrote corrupt keyring")
	}
}
