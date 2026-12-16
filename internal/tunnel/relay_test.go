// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package tunnel

import (
	"errors"
	"io"
	"log"
	"net"
	"os"
	"syscall"
	"testing"
	"time"
)

// These tests relay between pairs of connected Unix sockets: each pair's
// first end is the holder's (the local connection it accepted, or the stream
// it dialled), the second the far side's (the SSH client, or the server).

func socketPair(t *testing.T) (holderEnd, farEnd *net.UnixConn) {
	t.Helper()
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	conn := func(fd int) *net.UnixConn {
		f := os.NewFile(uintptr(fd), "socketpair")
		defer f.Close()
		c, err := net.FileConn(f)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c.(*net.UnixConn)
	}
	return conn(fds[0]), conn(fds[1])
}

func setLocalEndDrain(t *testing.T, d time.Duration) {
	t.Helper()
	old := localEndDrain
	localEndDrain = d
	t.Cleanup(func() { localEndDrain = old })
}

// testHolder is a holder with no sockets: enough for its destinations'
// Clients, which are made but never used, so nothing touches the network.
func testHolder() *holder {
	return &holder{s: &Setup{}, log: log.New(io.Discard, "", 0), dests: map[string]*dest{}}
}

// carryInBackground runs d.carry for a stream acquired on d, and returns a
// channel closed when it has returned.
func carryInBackground(t *testing.T, d *dest, h *holder, local, up net.Conn) <-chan struct{} {
	t.Helper()
	c, _, err := d.acquire(h)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.carry(c, local, up)
	}()
	return done
}

func waitDone(t *testing.T, done <-chan struct{}, within time.Duration, what string) time.Duration {
	t.Helper()
	start := time.Now()
	select {
	case <-done:
		return time.Since(start)
	case <-time.After(within):
		t.Fatalf("%s: the relay had not returned after %v", what, within)
		return 0
	}
}

func streams(d *dest) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.streams
}

func assertClosed(t *testing.T, name string, c net.Conn) {
	t.Helper()
	if _, err := c.Write([]byte("x")); !errors.Is(err, net.ErrClosed) {
		t.Errorf("the holder's %s connection is not closed: a write gave %v", name, err)
	}
}

// The far side of a stream went away without a word (its server restarted):
// once the local side closes, the stream must end within localEndDrain even
// though upstream never answers or closes.
func TestRelayEndsWhenLocalClosesAndUpstreamIsSilent(t *testing.T) {
	setLocalEndDrain(t, 200*time.Millisecond)
	h := testHolder()
	d := h.dest("tcpbogus")
	local, client := socketPair(t)
	up, _ := socketPair(t) // the server never reads, writes or closes
	done := carryInBackground(t, d, h, local, up)
	client.Close()
	waitDone(t, done, 5*time.Second, "local closed, upstream silent")
	assertClosed(t, "local", local)
	assertClosed(t, "upstream", up)
	if n := streams(d); n != 0 {
		t.Errorf("the destination counts %d streams after the relay ended, want 0", n)
	}
}

// When the server closes first, the relay passes that on and still waits for
// the local side, however long it takes: the bound is only for after the local
// side has stopped.
func TestRelayWaitsForLocalAfterUpstreamCloses(t *testing.T) {
	setLocalEndDrain(t, 100*time.Millisecond)
	h := testHolder()
	d := h.dest("tcpbogus")
	local, client := socketPair(t)
	up, server := socketPair(t)
	done := carryInBackground(t, d, h, local, up)
	server.Write([]byte("goodbye"))
	server.Close()
	got, err := io.ReadAll(client)
	if err != nil || string(got) != "goodbye" {
		t.Fatalf("the client read %q, %v; want the server's bytes then EOF", got, err)
	}
	select {
	case <-done:
		t.Fatal("the relay ended while the local side was still open")
	case <-time.After(5 * localEndDrain):
	}
	client.Close()
	waitDone(t, done, 5*time.Second, "upstream closed, then local")
	if n := streams(d); n != 0 {
		t.Errorf("the destination counts %d streams after the relay ended, want 0", n)
	}
}

// When the local side closes and the server answers by closing too, the relay
// ends at once, well inside the bound, and no byte either way is lost.
func TestRelayEndsPromptlyWhenUpstreamAnswersTheClose(t *testing.T) {
	setLocalEndDrain(t, 10*time.Second)
	h := testHolder()
	d := h.dest("tcpbogus")
	local, client := socketPair(t)
	up, server := socketPair(t)
	done := carryInBackground(t, d, h, local, up)
	serverGot := make(chan string, 1)
	go func() {
		buf := make([]byte, 3)
		io.ReadFull(server, buf)
		server.Write([]byte("reply"))
		rest, _ := io.ReadAll(server) // until the client's close reaches it
		serverGot <- string(buf) + string(rest)
		server.Close()
	}()
	client.Write([]byte("req"))
	buf := make([]byte, 5)
	if _, err := io.ReadFull(client, buf); err != nil || string(buf) != "reply" {
		t.Fatalf("the client read %q, %v; want the server's reply", buf, err)
	}
	client.Write([]byte("bye"))
	client.Close()
	took := waitDone(t, done, 5*time.Second, "local closed, upstream answered")
	if took > time.Second {
		t.Errorf("the relay took %v to end after the server answered the close", took)
	}
	if got := <-serverGot; got != "reqbye" {
		t.Errorf("the server read %q, want %q", got, "reqbye")
	}
	if n := streams(d); n != 0 {
		t.Errorf("the destination counts %d streams after the relay ended, want 0", n)
	}
}

// A client that half-closes (the tunnel's own connection allows it, and the
// echo tests use it) still gets a reply that takes longer than the bound, as
// long as the server keeps sending: the bound is on silence after the local
// side ends.
func TestRelayKeepsAHalfClosedStreamWhileUpstreamSends(t *testing.T) {
	const drain, every = 200 * time.Millisecond, 100 * time.Millisecond
	setLocalEndDrain(t, drain)
	h := testHolder()
	d := h.dest("tcpbogus")
	local, client := socketPair(t)
	up, server := socketPair(t)
	done := carryInBackground(t, d, h, local, up)
	sent := make(chan struct{})
	t.Cleanup(func() { server.Close(); <-sent })
	go func() {
		defer close(sent)
		io.ReadAll(server) // until the client's half-close reaches it
		for i := 0; i < 10; i++ {
			if _, err := server.Write([]byte("0123456789")); err != nil {
				return
			}
			time.Sleep(every)
		}
		server.Close()
	}()
	client.CloseWrite()
	got, err := io.ReadAll(client)
	if err != nil || len(got) != 100 {
		t.Fatalf("the half-closed client read %d bytes, %v; want all 100 of the server's reply", len(got), err)
	}
	client.Close()
	waitDone(t, done, 5*time.Second, "half-closed client, server done")
}

func setWriteStall(t *testing.T, d time.Duration) {
	t.Helper()
	old := writeStall
	writeStall = d
	t.Cleanup(func() { writeStall = old })
}

// The server went away while the client was uploading: the holder's write
// upstream blocks with nothing ever read, so it never reads the client's
// close. The stalled write must end the stream within writeStall.
func TestRelayEndsWhenAWriteUpstreamStalls(t *testing.T) {
	setWriteStall(t, 200*time.Millisecond)
	h := testHolder()
	d := h.dest("tcpbogus")
	local, client := socketPair(t)
	up, _ := socketPair(t) // the server never reads, writes or closes
	done := carryInBackground(t, d, h, local, up)
	// Write until the buffers are full and the write blocks, or until the
	// holder has already cut the stream.
	chunk := make([]byte, 32<<10)
	client.SetWriteDeadline(time.Now().Add(100 * time.Millisecond))
	for {
		if _, err := client.Write(chunk); err != nil {
			if !errors.Is(err, os.ErrDeadlineExceeded) && !errors.Is(err, syscall.EPIPE) && !errors.Is(err, syscall.ECONNRESET) {
				t.Fatalf("the client's write gave %v", err)
			}
			break
		}
	}
	client.Close()
	waitDone(t, done, 5*time.Second, "upload stalled, client closed")
	assertClosed(t, "local", local)
	assertClosed(t, "upstream", up)
	if n := streams(d); n != 0 {
		t.Errorf("the destination counts %d streams after the relay ended, want 0", n)
	}
}

// Both copies blocked: the server takes no more of the upload, and the
// client, still connected, has stopped reading what the server sent. The
// stalled write must end the stream both ways.
func TestRelayEndsWhenBothDirectionsStall(t *testing.T) {
	setWriteStall(t, 200*time.Millisecond)
	h := testHolder()
	d := h.dest("tcpbogus")
	local, client := socketPair(t)
	up, server := socketPair(t)
	done := carryInBackground(t, d, h, local, up)
	fill := func(c *net.UnixConn) {
		chunk := make([]byte, 32<<10)
		c.SetWriteDeadline(time.Now().Add(100 * time.Millisecond))
		for {
			if _, err := c.Write(chunk); err != nil {
				return
			}
		}
	}
	fill(server) // until the holder's write to the client blocks
	fill(client) // until the holder's write to the server blocks
	waitDone(t, done, 5*time.Second, "both directions stalled")
	assertClosed(t, "local", local)
	assertClosed(t, "upstream", up)
	if n := streams(d); n != 0 {
		t.Errorf("the destination counts %d streams after the relay ended, want 0", n)
	}
}

// The server sent a reply the client is slow to read, then closed: the
// client's next bytes fail to reach it at once. That write did not stall, so
// the reply must still reach the client in full however long it takes.
func TestRelayDeliversAReplyAfterAPromptWriteFailure(t *testing.T) {
	setWriteStall(t, 200*time.Millisecond)
	h := testHolder()
	d := h.dest("tcpbogus")
	local, client := socketPair(t)
	up, server := socketPair(t)
	done := carryInBackground(t, d, h, local, up)
	server.SetWriteDeadline(time.Now().Add(100 * time.Millisecond))
	sent, _ := server.Write(make([]byte, 4<<20)) // until the buffers are full
	server.Close()
	if _, err := client.Write(make([]byte, 1024)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * writeStall)
	got, err := io.Copy(io.Discard, client)
	if err != nil || got != int64(sent) {
		t.Errorf("the client read %d bytes, %v; want all %d the server sent", got, err, sent)
	}
	client.Close()
	waitDone(t, done, 5*time.Second, "reply delivered")
}

// An upload that is slow but moving, longer in all than writeStall, is not
// cut: the bound is on one write.
func TestRelayKeepsASlowUploadThatMoves(t *testing.T) {
	setWriteStall(t, 300*time.Millisecond)
	h := testHolder()
	d := h.dest("tcpbogus")
	local, client := socketPair(t)
	up, server := socketPair(t)
	done := carryInBackground(t, d, h, local, up)
	const total = 2 << 20
	read := make(chan int, 1)
	go func() {
		n := 0
		buf := make([]byte, 8<<10)
		for {
			m, err := server.Read(buf)
			n += m
			if err != nil {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		read <- n
		server.Close()
	}()
	start := time.Now()
	chunk := make([]byte, 32<<10)
	for sent := 0; sent < total; sent += len(chunk) {
		if _, err := client.Write(chunk); err != nil {
			t.Fatalf("the upload was cut after %d bytes, %v in: %v", sent, time.Since(start), err)
		}
	}
	client.CloseWrite()
	if n := <-read; n != total {
		t.Errorf("the server read %d bytes, want %d", n, total)
	}
	if took := time.Since(start); took < 2*writeStall {
		t.Errorf("the upload took only %v; it does not show that a bound of %v leaves a long upload alone", took, writeStall)
	}
	client.Close()
	waitDone(t, done, 5*time.Second, "slow upload done")
}

// A dial that fails marks the destination bad while another stream, whose
// local side has closed, lingers on a server that will never answer. Once that
// stream has ended under the bound, the next attempt gets a new Client rather
// than errDestinationBad.
func TestBadDestinationGetsANewClientAfterAClosedStreamLingers(t *testing.T) {
	setLocalEndDrain(t, 200*time.Millisecond)
	h := testHolder()
	d := h.dest("tcpbogus")
	local, client := socketPair(t)
	up, _ := socketPair(t)
	old, _, err := d.acquire(h)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.carry(old, local, up)
	}()

	// A dial through the old Client fails while the old stream is open.
	c, gen, err := d.acquire(h)
	if err != nil {
		t.Fatal(err)
	}
	d.dialFailed(c, gen)
	if _, _, err := d.acquire(h); !errors.Is(err, errDestinationBad) {
		t.Fatalf("while the old stream lingers the destination gave %v, want errDestinationBad", err)
	}

	// Its client closes it; the server never answers.
	client.Close()
	waitDone(t, done, 5*time.Second, "the lingering stream")
	fresh, _, err := d.acquire(h)
	if err != nil {
		t.Fatalf("after the old stream ended, the next attempt gave %v", err)
	}
	defer d.release(fresh)
	if fresh == old {
		t.Error("the next attempt got the old Client back")
	}
}
