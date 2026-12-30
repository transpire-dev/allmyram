// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package limavm

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"
)

// sshPath is macOS's own ssh; PATH is never searched. A variable so that tests
// can stand in for it.
var sshPath = "/usr/bin/ssh"

// sshHost is the VM's name in the ssh.config Lima writes for it.
const sshHost = "lima-" + instanceName

// podProbeTimeout bounds asking whether a pod's port accepts connections.
const podProbeTimeout = 5 * time.Second

// pipeWaitDelay bounds waiting for an ssh that has ended to have its pipes
// closed.
const pipeWaitDelay = time.Second

// ssh builds a call of ssh with the VM's ssh.config, which shares the
// connection Lima keeps open to the VM.
func (v *VM) ssh(ctx context.Context, args ...string) *exec.Cmd {
	config := filepath.Join(v.cfg.Home, instanceName, "ssh.config")
	return exec.CommandContext(ctx, sshPath, append([]string{"-F", config, "-o", "BatchMode=yes"}, args...)...)
}

// DialPod connects to a port of a pod in the VM. The stream lasts until it is
// closed or ctx ends. The error is ECONNREFUSED if nothing accepts connections
// there.
func (v *VM) DialPod(ctx context.Context, pod netip.AddrPort) (podConn, error) {
	// ssh -W does not say when it has connected, so ask first. The VM image
	// has nc: its check, deploy/vmimage/check.sh, runs it too.
	probe, cancel := context.WithTimeout(ctx, podProbeTimeout)
	defer cancel()
	nc := v.ssh(probe, sshHost, "nc", "-z", "-w", "2", pod.Addr().String(), strconv.Itoa(int(pod.Port())))
	nc.WaitDelay = pipeWaitDelay // the shared connection holds nc's output pipes open
	out, err := nc.CombinedOutput()
	if err != nil {
		var exit *exec.ExitError
		// nc -z exits 1 when nothing accepts. Any other status, ssh's own
		// 255 and a missing nc's 127 among them, says nothing of the port.
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			return nil, fmt.Errorf("limavm: nc to %s in the VM (%v): %w", pod, err, syscall.ECONNREFUSED)
		}
		return nil, fmt.Errorf("limavm: asking the VM about %s: %w: %s", pod, err, tail(string(out), 2000))
	}

	cmd := v.ssh(ctx, "-W", pod.String(), sshHost)
	cmd.WaitDelay = pipeWaitDelay // so that Close does not hang on a held pipe
	s := &podStream{cmd: cmd}
	cmd.Stderr = &s.stderr
	if s.in, err = cmd.StdinPipe(); err != nil {
		return nil, fmt.Errorf("limavm: %w", err)
	}
	if s.out, err = cmd.StdoutPipe(); err != nil {
		return nil, fmt.Errorf("limavm: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("limavm: %w", err)
	}
	s.wait = sync.OnceValue(cmd.Wait)
	return s, nil
}

// podConn is runner.PodConn, which this package cannot import: a test of the
// runner's imports this package.
type podConn = interface {
	io.ReadWriteCloser
	CloseWrite() error
}

// podStream is an ssh -W process as the connection it carries.
type podStream struct {
	cmd    *exec.Cmd
	in     io.WriteCloser
	out    io.Reader
	stderr bytes.Buffer // may be read once wait has returned
	wait   func() error
}

// Read reports the end of the stream only if ssh says it ended well.
func (s *podStream) Read(p []byte) (int, error) {
	n, err := s.out.Read(p)
	if err == io.EOF {
		if werr := s.wait(); werr != nil {
			err = fmt.Errorf("limavm: ssh to the pod: %w: %s", werr, tail(s.stderr.String(), 2000))
		}
	}
	return n, err
}

func (s *podStream) Write(p []byte) (int, error) { return s.in.Write(p) }

// CloseWrite ends the stream to the pod; the pod's reply still flows.
func (s *podStream) CloseWrite() error { return s.in.Close() }

// Close ends ssh and waits for it.
func (s *podStream) Close() error {
	_ = s.cmd.Process.Kill() // fails only if ssh has ended
	_ = s.wait()
	return nil
}
