// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package join

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"io"
	"regexp"
	"testing"

	"allmyram.org/internal/trust"
	"tailscale.com/types/key"
)

func TestHybridRevocationsFitJoinFinish(t *testing.T) {
	// Each Ed25519 revocation includes up to 4,733 signature bytes,
	// 24 bytes of SSH signature framing, the 51-byte key and 12 bytes
	// of length prefixes. JSON base64-encodes the entire set.
	frame, err := json.Marshal(finishMsg{Revocations: make([]byte, 4+trust.MaxRevocations*4820)})
	if err != nil {
		t.Fatal(err)
	}
	if err := writeFrame(io.Discard, frame); err != nil {
		t.Fatal(err)
	}
}

func TestFrameRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	for _, msg := range [][]byte{{}, []byte("hello"), bytes.Repeat([]byte{7}, MaxMessage)} {
		if err := writeFrame(&buf, msg); err != nil {
			t.Fatal(err)
		}
		got, err := readFrame(&buf)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, msg) {
			t.Fatalf("got %d bytes back, want %d", len(got), len(msg))
		}
	}
	if err := writeFrame(&buf, make([]byte, MaxMessage+1)); err == nil {
		t.Fatal("wrote an oversize frame")
	}
}

func TestOversizeFrame(t *testing.T) {
	frame := make([]byte, 4+MaxMessage+1)
	binary.BigEndian.PutUint32(frame, MaxMessage+1)
	r := bytes.NewReader(frame)
	if _, err := readFrame(r); err == nil {
		t.Fatal("read an oversized frame")
	}
	if r.Len() != MaxMessage+1 {
		t.Fatalf("read %d bytes past the length prefix, want 0", MaxMessage+1-r.Len())
	}
}

func TestFingerprintFormat(t *testing.T) {
	inv, _ := testInvite(t)
	node := key.NewNode().Public()
	var ln, rn [32]byte
	rand.Read(ln[:])
	rand.Read(rn[:])
	runnerMsg, laptopMsg := []byte(`{"name":"smaug"}`), []byte(`{"owner":"x"}`)

	fp := Fingerprint(inv, node, ln, rn, runnerMsg, laptopMsg)
	if !regexp.MustCompile(`^[A-Z2-7]{4}-[A-Z2-7]{4}$`).MatchString(fp) {
		t.Fatalf("fingerprint %q has the wrong form", fp)
	}
	if again := Fingerprint(inv, node, ln, rn, runnerMsg, laptopMsg); again != fp {
		t.Fatalf("fingerprint changed between calls: %q, %q", fp, again)
	}
	if swapped := Fingerprint(inv, node, ln, rn, laptopMsg, runnerMsg); swapped == fp {
		t.Fatal("swapping the two directions kept the fingerprint")
	}
	other, _ := testInvite(t)
	if Fingerprint(other, node, ln, rn, runnerMsg, laptopMsg) == fp {
		t.Fatal("another invite kept the fingerprint")
	}
}

func TestDecodeStrict(t *testing.T) {
	var d doneMsg
	if err := decodeStrict([]byte("{\"done\":true}\n"), &d); err != nil || !d.Done {
		t.Fatalf("got %v, %+v", err, d)
	}
	for _, in := range []string{`{"done":true}}`, `{"done":true} {}`, `{"done":true,"x":1}`, `{"done":true`, ``} {
		if err := decodeStrict([]byte(in), &d); err == nil {
			t.Errorf("accepted %q", in)
		}
	}
}
