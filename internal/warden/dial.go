// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package warden

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	// dialTimeout bounds finding a run's pod and connecting to it.
	dialTimeout = 5 * time.Second
	// dialDrain is how long a stream with one direction ended may go
	// without a byte in the other before it is closed.
	dialDrain = 10 * time.Second
	// confinementProbeTimeout bounds the confinement check's connect.
	confinementProbeTimeout = time.Second
)

// connectTCP connects to addr, an IPv4 address and port.
func connectTCP(ctx context.Context, addr string) (*net.TCPConn, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp4", addr)
	if err != nil {
		return nil, err
	}
	return conn.(*net.TCPConn), nil
}

// connectToProxy tries to connect to the jobs' egress proxy, an address the
// warden's unit must deny it, and returns how that failed; nil means it
// connected.
func connectToProxy(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, confinementProbeTimeout)
	defer cancel()
	conn, err := connectTCP(ctx, strings.TrimPrefix(ProxyURL, "http://"))
	if err != nil {
		return err
	}
	conn.Close()
	return nil
}

// checkConfined refuses unless the kernel denies the warden a connection
// outside the pods' addresses. Only a denial shows that: a connect that was
// refused or timed out got past any filter, or never met one.
func (s *server) checkConfined(ctx context.Context) error {
	err := s.probeConfinement(ctx)
	switch {
	case err == nil:
		return refuse(DialUnconfinedDetail, errors.New("warden: connected to the egress proxy, which the warden's unit must deny"))
	case errors.Is(err, syscall.EPERM), errors.Is(err, syscall.EACCES):
		return nil
	case errors.Is(err, syscall.EAFNOSUPPORT):
		return refuse("this runner's warden cannot open connections; upgrade the runner's install", fmt.Errorf("warden: confinement check: %w", err))
	default:
		return refuse("this runner could not show that the warden's connections are confined, so it serves no previews", fmt.Errorf("warden: confinement check: %w", err))
	}
}

// refusalDetail is the part of err the client may see, if any.
func refusalDetail(err error) string {
	var ref *refusal
	if errors.As(err, &ref) {
		return ref.detail
	}
	return ""
}

func (s *server) dialCheck(ctx context.Context) DialCheckResponse {
	if err := s.checkConfined(ctx); err != nil {
		s.log.Warn("dial check failed", "err", err)
		return DialCheckResponse{Error: err.Error(), Detail: refusalDetail(err)}
	}
	return DialCheckResponse{}
}

// dial connects to a port of the run's pod, answers on client, and then
// carries bytes both ways until the stream ends. fromClient reads what
// client sends, and may already hold some of it.
func (s *server) dial(ctx context.Context, client *net.UnixConn, fromClient io.Reader, r DialRequest) {
	// Registered first, so a Stop arriving at any later point ends the
	// stream: a sandbox that is killed closes no connection of its own.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer s.startOperating(r.RunID, cancel)()

	pod, err := s.dialPod(ctx, r)
	var resp DialResponse
	if err != nil {
		resp = DialResponse{Error: err.Error(), Detail: refusalDetail(err)}
		level := slog.LevelWarn
		if resp.Detail == fmt.Sprintf(NothingListeningDetail, r.Port) {
			// Taken often, while a preview's server is still starting.
			level = slog.LevelDebug
		}
		s.log.Log(ctx, level, "dial failed", "run_id", r.RunID, "port", r.Port, "err", err)
	} else {
		defer pod.Close()
	}
	_ = client.SetWriteDeadline(time.Now().Add(s.writeTimeout))
	if err := json.NewEncoder(client).Encode(resp); err != nil {
		s.log.Warn("could not send response", "err", err)
		return
	}
	if pod == nil {
		return
	}
	_ = client.SetWriteDeadline(time.Time{})
	s.relay(ctx, client, fromClient, pod)
}

// dialPod connects to r.Port at the address containerd gives for the run's
// pod.
func (s *server) dialPod(ctx context.Context, r DialRequest) (*net.TCPConn, error) {
	if !runIDPattern.MatchString(r.RunID) {
		return nil, fmt.Errorf("warden: run id %q is not of the form r-<16 hex digits>", r.RunID)
	}
	if r.Port < 1 || r.Port > 65535 {
		return nil, fmt.Errorf("warden: port %d is not between 1 and 65535", r.Port)
	}
	if err := s.checkConfined(ctx); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	podID, err := s.runPod(ctx, r.RunID)
	if err != nil {
		return nil, err
	}
	if podID == "" {
		return nil, sandboxGone(r.RunID)
	}
	ip, err := s.cri.PodIP(ctx, podID)
	if err != nil {
		return nil, err
	}
	// Go connects to this machine when the host is empty.
	if ip == "" {
		return nil, fmt.Errorf("warden: run %s's pod has no address", r.RunID)
	}
	pod, err := s.connectPod(ctx, net.JoinHostPort(ip, strconv.Itoa(r.Port)))
	if errors.Is(err, syscall.ECONNREFUSED) {
		return nil, refuse(fmt.Sprintf(NothingListeningDetail, r.Port), fmt.Errorf("warden: %w", err))
	}
	if err != nil {
		return nil, fmt.Errorf("warden: %w", err)
	}
	return pod, nil
}

// relay copies both ways between client and pod, passing on each side's end
// of stream, and closes both once both directions have ended, ctx ends, or
// one direction has ended and the other has been silent for s.dialDrain.
func (s *server) relay(ctx context.Context, client *net.UnixConn, fromClient io.Reader, pod *net.TCPConn) {
	closeBoth := func() {
		client.Close()
		pod.Close()
	}
	defer closeBoth()
	stop := context.AfterFunc(ctx, closeBoth)
	defer stop()

	// silence is set once one direction has ended; each write then puts off
	// the close.
	var silence atomic.Pointer[time.Timer]
	moved := func() {
		if t := silence.Load(); t != nil {
			t.Reset(s.dialDrain)
		}
	}
	ended := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(notifyingWriter{pod, moved}, fromClient)
		_ = pod.CloseWrite()
		ended <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(notifyingWriter{client, moved}, pod)
		_ = client.CloseWrite()
		ended <- struct{}{}
	}()
	<-ended
	t := time.AfterFunc(s.dialDrain, closeBoth)
	defer t.Stop()
	silence.Store(t)
	<-ended
}

// notifyingWriter calls moved after each write.
type notifyingWriter struct {
	w     io.Writer
	moved func()
}

func (n notifyingWriter) Write(p []byte) (int, error) {
	c, err := n.w.Write(p)
	n.moved()
	return c, err
}

// readRequestLine reads one request, up to its newline, which it takes off.
// A request over maxRequestBytes is refused without reading the rest of it.
func readRequestLine(r *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		part, err := r.ReadSlice('\n')
		line = append(line, part...)
		if err == nil {
			line = line[:len(line)-1]
		}
		if len(line) > maxRequestBytes {
			return nil, fmt.Errorf("warden: the request is over %d bytes", maxRequestBytes)
		}
		if err == nil {
			return line, nil
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return nil, err
		}
	}
}
