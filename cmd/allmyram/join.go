// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"
	"tailscale.com/types/key"

	"allmyram.org/internal/hosttrust"
	"allmyram.org/internal/join"
	"allmyram.org/internal/runner"
	"allmyram.org/internal/transport"
	"allmyram.org/internal/trust"
)

// drainTimeout bounds how long join waits for its last bytes to reach the
// laptop before it exits.
const drainTimeout = 5 * time.Second

// A sink's state directory holds its keys beside what a join saves there
// (host-cert.pub, revocations, tailcat-key.json) and its trust.json.
const (
	sinkHostKeyFile   = "host_key"
	sinkClientKeyFile = "tailcat-client.json"
)

func runJoin(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := newFlagSet("join", "on a runner, from `install.sh --join`, which runs it as allmyram-runner. It reads the invite on stdin, connects to the laptop, and shows the fingerprint to compare with the laptop's on stderr, with its progress. Once the owner approves, it saves the host certificate and revocations in the state directory and writes the signed trust bundle on stdout, for `allmyram install-step write-trust`. With --sink it joins this machine as the sink instead, from an invite made by `allmyram invite --sink`: there is no root step, and it keeps everything, trust.json and its keys included, in the state directory.", stderr)
	sink := fs.Bool("sink", false, "join as the sink, which collects the runners' telemetry: it makes its host key (host_key) and tailcat keys (tailcat-key.json, tailcat-client.json) in the state directory if missing, and writes trust.json there itself; --host-key and --trust-file do not apply")
	name := fs.String("name", "", "this runner's (or sink's) name, a DNS label")
	hostKeyPath := fs.String("host-key", "", "the runner's SSH host private key")
	stateDir := fs.String("state-dir", "", "the runner's state directory: host-cert.pub, revocations and tailcat-key.json")
	trustFile := fs.String("trust-file", "/etc/allmyram/trust.json", "the trust settings from an earlier join, if any; a rejoin sends the laptop the owner key and revocations this runner holds")
	verbose := verboseFlag(fs)
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	role := trust.RoleRunner
	if *sink {
		role = trust.RoleSink
		var misplaced string
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "host-key" || f.Name == "trust-file" {
				misplaced = f.Name
			}
		})
		if misplaced != "" {
			fmt.Fprintf(stderr, "allmyram join: --%s does not apply to a sink, which keeps its host key and trust.json in --state-dir\n", misplaced)
			return 2
		}
		if !requireFlags(fs, stderr, requiredFlag{"name", *name}, requiredFlag{"state-dir", *stateDir}) {
			return 2
		}
		*trustFile = filepath.Join(*stateDir, hosttrust.TrustFileName)
	} else if !requireFlags(fs, stderr, requiredFlag{"name", *name}, requiredFlag{"host-key", *hostKeyPath}, requiredFlag{"state-dir", *stateDir}) {
		return 2
	}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "allmyram join: %v\n", err)
		return 1
	}
	inv, err := hosttrust.CheckInvite(stdin)
	if err != nil {
		return fail(err)
	}
	var hostKey ssh.Signer
	var clientKey key.NodePublic
	if *sink {
		if err = prepareSinkStateDir(*stateDir); err != nil {
			return fail(err)
		}
		if hostKey, err = sinkHostKey(*stateDir); err != nil {
			return fail(err)
		}
		if clientKey, err = transport.ClientPublicKey(filepath.Join(*stateDir, sinkClientKeyFile)); err != nil {
			return fail(fmt.Errorf("this sink's tailcat client key: %w", err))
		}
	} else if hostKey, err = loadHostKey(*hostKeyPath); err != nil {
		return fail(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	var logOut io.Writer
	if *verbose {
		logOut = stderr
	}
	bundle, err := joinByInvite(ctx, inv, join.RunnerParams{
		Role: role, Name: *name, HostKey: hostKey, ClientNodeKey: clientKey,
	}, *stateDir, *trustFile, logOut, stderr)
	if err != nil {
		return fail(err)
	}
	// A sink wrote its trust.json as it saved, but a runner that scrapes
	// the sink's telemetry needs the signed bundle too, so it goes on stdout
	// for both.
	if _, err := stdout.Write(bundle); err != nil {
		return fail(err)
	}
	fmt.Fprintln(stderr, "joined")
	return 0
}

// joinByInvite joins the member p describes (its role, name, host key and,
// for a sink, client node key) to the laptop the invite names, over tailcat:
// `allmyram join` on Linux and for a sink, and `allmyram install --join` on a
// Mac. It saves the owner-signed results in stateDir and returns the trust
// bundle. A rejoin sends the owner key and revocations an earlier join left
// in trustFile and stateDir. The fingerprint and progress go to stderr, and
// tailcat's own log to logOut when it is not nil.
func joinByInvite(ctx context.Context, inv join.Invite, p join.RunnerParams, stateDir, trustFile string, logOut, stderr io.Writer) ([]byte, error) {
	var err error
	if p.Owner, p.Revocations, err = previousTrust(trustFile, stateDir, p.Role, stderr); err != nil {
		return nil, err
	}
	if p.Address, err = transport.ServerAddress(ctx, runner.Config{StateDir: stateDir}.TailcatKeyFile()); err != nil {
		return nil, fmt.Errorf("this %s's tailcat address: %w", p.Role, err)
	}
	fmt.Fprintln(stderr, "connecting to the laptop...")
	conn, nodeKey, err := transport.DialInvite(ctx, inv.Addr, logOut)
	if err != nil {
		return nil, err
	}
	defer func() {
		// Drain so the last message reaches the laptop before the process
		// exits; a failure here leaves nothing to do.
		dctx, cancel := context.WithTimeout(context.Background(), drainTimeout)
		defer cancel()
		conn.Drain(dctx)
		conn.Close()
	}()
	p.NodeKey = nodeKey
	return joinOver(ctx, conn, inv, p, stateDir, stderr)
}

// joinOver runs the member's side of a join over conn, saving the
// owner-signed results in stateDir, and returns the trust bundle. A sink,
// which has no root step, also saves the bundle's trust settings as
// stateDir/trust.json. A runner joining another owner than p.Owner drops
// its sink record and telemetry. The fingerprint and progress go to stderr.
func joinOver(ctx context.Context, conn net.Conn, inv join.Invite, p join.RunnerParams, stateDir string, stderr io.Writer) ([]byte, error) {
	p.ShowFingerprint = func(fp string) {
		fmt.Fprintf(stderr, "fingerprint: %s\ncheck that the laptop shows the same fingerprint, and approve there\n", fp)
	}
	store := runner.FileStore{Config: runner.Config{StateDir: stateDir}}
	save := func(res join.RunnerResult) error {
		if p.Role == trust.RoleSink {
			if err := writeSinkTrust(stateDir, inv, p, res.Bundle); err != nil {
				return err
			}
		} else if p.Owner == nil || !bytes.Equal(p.Owner.Marshal(), res.Owner.Marshal()) {
			if err := dropSinkState(store.Config); err != nil {
				return err
			}
		}
		// Revocations first: a host certificate is what makes the member
		// serve, and it must never serve without them.
		if err := store.SaveRevocations(res.Revocations); err != nil {
			return err
		}
		return store.SaveHostCert(res.HostCert)
	}
	res, err := join.RunRunner(ctx, conn, inv, p, save)
	if err != nil {
		if res.HostCert != nil {
			again := "run `allmyram invite` and `install.sh --join` again (`allmyram install --join` on a Mac)"
			if p.Role == trust.RoleSink {
				again = "run `allmyram invite --sink` and `allmyram join --sink` again"
			}
			return nil, fmt.Errorf("saved the host certificate, but the laptop did not confirm the join: %w; "+
				"if the laptop does not list this %s, %s", err, p.Role, again)
		}
		return nil, err
	}
	return res.Bundle, nil
}

// dropSinkState deletes a runner's sink record and the telemetry kept for
// that sink. A runner joining a new owner does this: the old owner's record
// would not verify under the new owner, and the backlog kept for the old
// owner's sink must never reach the new owner's.
func dropSinkState(cfg runner.Config) error {
	if err := os.Remove(cfg.SinkRecordFile()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.RemoveAll(cfg.TelemetryDir())
}

// writeSinkTrust verifies a sink's trust bundle against the invite and the
// sink's name and host key, and writes its trust settings to
// stateDir/trust.json, 0600.
func writeSinkTrust(stateDir string, inv join.Invite, p join.RunnerParams, bundle []byte) error {
	tf, err := join.VerifyBundle(inv, bundle, p.Name, p.HostKey.PublicKey(), trust.RoleSink)
	if err != nil {
		return err
	}
	b, err := json.Marshal(tf)
	if err != nil {
		return err
	}
	return hosttrust.WriteFileAtomic(filepath.Join(stateDir, hosttrust.TrustFileName), append(b, '\n'), 0o600)
}

// prepareSinkStateDir makes the sink's state directory if it is missing and
// refuses one that others can enter or that another user owns, since it
// holds the sink's private keys.
func prepareSinkStateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	info, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	if info.Mode().Perm() != 0o700 {
		return fmt.Errorf("%s has mode %04o; it holds the sink's private keys, so it must be 0700 (chmod 700 it)", dir, info.Mode().Perm())
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%s is owned by uid %d, not the user running join (uid %d)", dir, st.Uid, os.Getuid())
	}
	return nil
}

// sinkHostKey reads the sink's SSH host key from stateDir/host_key, making
// it first (both halves 0600) if there is none.
func sinkHostKey(stateDir string) (ssh.Signer, error) {
	path := filepath.Join(stateDir, sinkHostKeyFile)
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		pub, priv, err := hosttrust.NewHostKeyPair()
		if err != nil {
			return nil, err
		}
		if err := hosttrust.CreatePair(path+".pub", pub, 0o600, path, priv); err != nil {
			return nil, err
		}
	}
	return loadHostKey(path)
}

// previousTrust returns the owner key an earlier join of a member in role
// left in trustFile and the revocations held under it in stateDir, or nil
// for both when trustFile does not exist (a first join).
//
// A join saves the new owner's revocations in stateDir before trust.json is
// rewritten, so a join that failed after saving leaves revocations signed by
// another owner key than trustFile names. Those cannot apply to trustFile's
// owner, and the laptop sends its own set during the join, so they are set
// aside with a note on stderr rather than stopping every later join.
func previousTrust(trustFile, stateDir string, role trust.Role, stderr io.Writer) (ssh.PublicKey, *trust.Revocations, error) {
	// unusable is the error for an earlier join's file that cannot be read,
	// with the way forward: a join without it.
	unusable := func(path string, err error) error {
		again := "`sudo bash install.sh --join` (`allmyram install --join` on a Mac)"
		if role == trust.RoleSink {
			again = "`allmyram join --sink`"
		}
		return fmt.Errorf("%s: %w; move it aside and rerun %s", path, err, again)
	}
	b, err := os.ReadFile(trustFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	_, owner, err := hosttrust.ParseMemberTrust(b, role)
	if err != nil {
		return nil, nil, unusable(trustFile, err)
	}
	revsFile := runner.Config{StateDir: stateDir}.RevocationsFile()
	rb, err := os.ReadFile(revsFile)
	if errors.Is(err, os.ErrNotExist) {
		return owner, trust.NewRevocations(owner), nil
	}
	if err != nil {
		return nil, nil, err
	}
	revs, err := trust.ParseRevocations(owner, rb)
	if errors.Is(err, trust.ErrBadSignature) {
		fmt.Fprintf(stderr, "allmyram join: set aside the revocations in %s: they belong to another owner key than %s names\n", revsFile, trustFile)
		return owner, trust.NewRevocations(owner), nil
	}
	if err != nil {
		return nil, nil, unusable(revsFile, err)
	}
	return owner, revs, nil
}

const installStepUsage = `usage: allmyram install-step <step> [flags]

These are steps of install.sh, not for direct use.

  check-invite      check the form of the invite on stdin
  host-key          make the runner's SSH host key
  write-trust       verify a join's trust bundle and write trust.json
  set-tailnet-peer  change the tailnet peer in trust.json

Run "allmyram install-step <step> -h" for details.
`

func runInstallStep(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, installStepUsage)
		return 2
	}
	switch args[0] {
	case "check-invite":
		return runCheckInvite(args[1:], stdin, stderr)
	case "host-key":
		return runHostKey(args[1:], stdout, stderr)
	case "write-trust":
		return runWriteTrust(args[1:], stdin, stdout, stderr)
	case "set-tailnet-peer":
		return runSetTailnetPeer(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "allmyram install-step: unknown step %q\n%s", args[0], installStepUsage)
		return 2
	}
}

func runCheckInvite(args []string, stdin io.Reader, stderr io.Writer) int {
	fs := newFlagSet("install-step check-invite", "only from install.sh, not directly: it checks the form of the invite on stdin, without the network, so a bad paste fails before anything is installed.", stderr)
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if _, err := hosttrust.CheckInvite(stdin); err != nil {
		fmt.Fprintf(stderr, "allmyram install-step check-invite: %v\n", err)
		return 1
	}
	return 0
}

func runHostKey(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("install-step host-key", "only from install.sh, not directly: it makes the runner's ed25519 SSH host key, writing FILE (0600) and FILE.pub, and refuses to overwrite either.", stderr)
	out := fs.String("out", "", "path for the private key; the public key goes to <out>.pub")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if !requireFlags(fs, stderr, requiredFlag{"out", *out}) {
		return 2
	}
	if err := hosttrust.GenerateHostKey(*out); err != nil {
		fmt.Fprintf(stderr, "allmyram install-step host-key: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "wrote %s and %s.pub\n", *out, *out)
	return 0
}

func runWriteTrust(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := newFlagSet("install-step write-trust", "only from install.sh, as root, not directly: it verifies the trust bundle `allmyram join` wrote against the invite on stdin (the one install.sh read itself) and this runner's name and host key, then writes DIR/trust.json (0640).", stderr)
	etc := fs.String("etc", "", "the directory to write trust.json in")
	name := fs.String("name", "", "this runner's name")
	hostKeyPath := fs.String("host-key", "", "the runner's SSH host public key (.pub)")
	bundlePath := fs.String("bundle", "", "the trust bundle allmyram join wrote")
	peerFlag := fs.String("tailnet-peer", "", "use this tailnet IP for the egress self-check instead of the laptop's")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if !requireFlags(fs, stderr, requiredFlag{"etc", *etc}, requiredFlag{"name", *name}, requiredFlag{"host-key", *hostKeyPath}, requiredFlag{"bundle", *bundlePath}) {
		return 2
	}
	var peer netip.Addr
	if *peerFlag != "" {
		var err error
		if peer, err = netip.ParseAddr(*peerFlag); err != nil {
			fmt.Fprintf(stderr, "allmyram install-step write-trust: --tailnet-peer: %v\n", err)
			return 2
		}
	}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "allmyram install-step write-trust: %v\n", err)
		return 1
	}
	inv, err := hosttrust.CheckInvite(stdin)
	if err != nil {
		return fail(err)
	}
	pubText, err := os.ReadFile(*hostKeyPath)
	if err != nil {
		return fail(err)
	}
	hostKey, _, _, _, err := ssh.ParseAuthorizedKey(pubText)
	if err != nil {
		return fail(fmt.Errorf("%s: %w", *hostKeyPath, err))
	}
	bundle, err := os.ReadFile(*bundlePath)
	if err != nil {
		return fail(err)
	}
	// install.sh gives trust.json its group afterwards, so the group stays
	// as it is (-1).
	if err := hosttrust.WriteTrust(*etc, *name, hostKey, inv, bundle, peer, -1); err != nil {
		return fail(fmt.Errorf("%s: %w", *bundlePath, err))
	}
	fmt.Fprintf(stdout, "wrote %s\n", filepath.Join(*etc, hosttrust.TrustFileName))
	return 0
}

func runSetTailnetPeer(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSetWithArgs("install-step set-tailnet-peer", "IP", "only from install.sh, as root, not directly: it sets the tailnet IP the egress self-check proves a job cannot reach in DIR/trust.json, keeping the rest.", stderr)
	etc := fs.String("etc", "", "the directory holding trust.json")
	operands, code, ok := parseFlagsWithArgs(fs, args, 1)
	if !ok {
		return code
	}
	if !requireFlags(fs, stderr, requiredFlag{"etc", *etc}) {
		return 2
	}
	peer, err := netip.ParseAddr(operands[0])
	if err != nil {
		fmt.Fprintf(stderr, "allmyram install-step set-tailnet-peer: %v\n", err)
		return 2
	}
	if err := hosttrust.SetTailnetPeer(*etc, peer, -1); err != nil {
		fmt.Fprintf(stderr, "allmyram install-step set-tailnet-peer: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "wrote %s\n", filepath.Join(*etc, hosttrust.TrustFileName))
	return 0
}
