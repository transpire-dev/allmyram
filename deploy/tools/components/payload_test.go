// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"strings"
	"testing"
)

func tgz(t *testing.T, members map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range members {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		tw.Write([]byte(body))
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

func TestExtractTgzPicksListedMembers(t *testing.T) {
	data := tgz(t, map[string]string{
		"bin/containerd":              "c",
		"bin/containerd-shim-runc-v2": "s",
		"bin/ctr":                     "unwanted",
		"bin/containerd-stress":       "unwanted",
	})
	got, err := extractTgz(data, map[string]string{
		"bin/containerd":              "containerd",
		"bin/containerd-shim-runc-v2": "containerd-shim-runc-v2",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || string(got["containerd"]) != "c" || string(got["containerd-shim-runc-v2"]) != "s" {
		t.Errorf("got %v", got)
	}
}

func TestExtractTgzNormalizesDotSlash(t *testing.T) {
	data := tgz(t, map[string]string{"./bridge": "b", "./flannel": "unwanted"})
	got, err := extractTgz(data, map[string]string{"bridge": "cni/bridge"})
	if err != nil {
		t.Fatal(err)
	}
	if string(got["cni/bridge"]) != "b" {
		t.Errorf("got %v", got)
	}
}

func TestExtractTgzMissingMember(t *testing.T) {
	data := tgz(t, map[string]string{"bin/ctr": "x"})
	_, err := extractTgz(data, map[string]string{"bin/containerd": "containerd"})
	if err == nil || !strings.Contains(err.Error(), "bin/containerd") {
		t.Errorf("err = %v, want one naming bin/containerd", err)
	}
}

func TestVerifyChecksum(t *testing.T) {
	data := []byte("some artifact")
	s256 := sha256.Sum256(data)
	s512 := sha512.Sum512(data)
	for _, ok := range []string{"sha256:" + hex.EncodeToString(s256[:]), "sha512:" + hex.EncodeToString(s512[:])} {
		if err := verifyChecksum(data, ok); err != nil {
			t.Errorf("%s: %v", ok[:6], err)
		}
	}
	for _, bad := range []string{"sha256:" + strings.Repeat("0", 64), "md5:00"} {
		if err := verifyChecksum(data, bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
