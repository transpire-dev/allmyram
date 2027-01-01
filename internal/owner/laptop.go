// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package owner is what the laptop does with the owner key: keep a day key
// certified by it, and sign the laptop's client certificate with that day key.
// The owner key stays in an ssh-agent; it is asked for a signature once a day.
package owner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"time"

	"golang.org/x/crypto/ssh"

	"allmyram.org/internal/filelock"
	"allmyram.org/internal/laptopdir"
	"allmyram.org/internal/skew"
	"allmyram.org/internal/trust"
)

// EarlyRenewal is how little of a day key's life must be left for a command
// run at a terminal to renew it ahead of time, while the owner is there to
// approve the signature. Commands without a terminal wait until it expires.
const EarlyRenewal = 8 * time.Hour

// Laptop is the laptop's keys and certificates.
type Laptop struct {
	Dir laptopdir.Dir
	// Now is the clock; tests set it.
	Now func() time.Time
	// Dial is passed to the clients the laptop makes as client.Options.Dial:
	// nil means tailcat; tests reach in-process runners through it.
	Dial func(ctx context.Context, addr, tailcatKey string, logOut io.Writer) (net.Conn, error)
	// NTPQuery measures the laptop's clock; nil means skew.QueryNTP. Tests
	// set it.
	NTPQuery skew.QueryFunc
	// Warn receives one line for each thing that went wrong without failing
	// what was asked, such as the sink's runner list left out of date by a
	// runner joining or being removed. nil discards them.
	Warn io.Writer
	// HoardSocket is where Hoard's ssh-agent listens; Open sets it on a Mac
	// and leaves it empty elsewhere. Commands that need the owner key from
	// that socket start Hoard when nothing answers there.
	HoardSocket string
	// StartHoard launches Hoard; nil means the package's StartHoard. Tests set
	// it so that nothing is ever launched.
	StartHoard HoardStarter
	// HoardWait is how long to wait for Hoard's agent after launching it; zero
	// means HoardStartWait. Tests shorten it.
	HoardWait time.Duration
	// HoardListWait is how long Hoard may take to list its keys; zero means
	// hoardListTimeout. Tests shorten it.
	HoardListWait time.Duration
}

// warn is Warn, or io.Discard.
func (l *Laptop) warn() io.Writer {
	if l.Warn == nil {
		return io.Discard
	}
	return l.Warn
}

// ClockOffset is how far the laptop's clock is from true time, measured over
// NTP from client.json's ntp_server at most once an hour (see
// skew.LaptopOffset); unknown when that is "off" or the query fails. Callers
// ask only when the laptop disagrees with a runner.
func (l *Laptop) ClockOffset() skew.Offset {
	cfg, err := l.Dir.ReadConfig()
	if err != nil {
		return skew.Offset{}
	}
	query := l.NTPQuery
	if query == nil {
		query = skew.QueryNTP
	}
	return skew.LaptopOffset(l.Dir.File(laptopdir.ClockOffsetFile), skew.NTPServer(cfg.NTPServer), query, l.Now())
}

// command is the command line to tell the user to run for this laptop: it
// names the laptop's config unless that is the default.
func (l *Laptop) command(sub string, args ...string) string {
	return laptopdir.Command(l.Dir.ConfigPath, sub, args...)
}

// connectOwner is trust.ConnectOwner for the laptop, after making sure Hoard
// is running when the agent at socket is Hoard's; when the agent lacks the
// owner key it says how to start over.
func (l *Laptop) connectOwner(ctx context.Context, socket string, pub ssh.PublicKey) (*trust.Owner, error) {
	if err := l.reachHoard(ctx, socket); err != nil {
		return nil, err
	}
	// Hoard answers a listing within moments or is stuck; any other agent
	// is waited for. The wait ends before the first signature.
	var wait time.Duration
	if l.isHoard(socket) {
		wait = l.hoardListWait()
	}
	o, err := trust.ConnectOwnerWithin(socket, pub, wait)
	if wait > 0 && errors.Is(err, os.ErrDeadlineExceeded) {
		err = hoardDidNotAnswer(socket, err)
	}
	err = hoardRefused(l.HoardSocket, socket, err)
	if errors.Is(err, trust.ErrOwnerKeyMissing) {
		err = fmt.Errorf("%w. If it is lost, %s, then rejoin each runner", err, l.newOwnerSteps(socket))
	}
	return o, err
}

// newOwnerSteps says how to replace a lost owner key whose agent is at
// socket. A key in another agent is not Hoard's, so `init` must name it:
// with no --owner-key it would take Hoard's key instead.
func (l *Laptop) newOwnerSteps(socket string) string {
	if l.isHoard(socket) {
		return "make a new owner key in Hoard's Settings"
	}
	return fmt.Sprintf("make a new key in your ssh-agent and run `%s` (add --agent-socket if that agent isn't $SSH_AUTH_SOCK's)", l.newOwnerCommand())
}

// newOwnerCommand is the `init` command that replaces the owner key with one
// held in another ssh-agent, whose fingerprint the owner fills in.
func (l *Laptop) newOwnerCommand() string {
	return l.command("init", "--new-owner", "--owner-key", "SHA256:...")
}

// Open opens the laptop directory that holds the config at configPath.
func Open(configPath string) (*Laptop, error) {
	d, err := laptopdir.Open(configPath)
	if err != nil {
		return nil, err
	}
	l := &Laptop{Dir: d, Now: time.Now}
	if home, err := os.UserHomeDir(); err == nil {
		l.HoardSocket = hoardSocketFor(home)
	}
	return l, nil
}

// EnsureClientCert makes sure the client certificate is valid and follows the
// current day key, asking the owner key for a new day key when the old one has
// expired, or, when atTerminal, has under EarlyRenewal left. Concurrent callers
// share one renewal. A refused or unreachable agent is an error at once.
func (l *Laptop) EnsureClientCert(ctx context.Context, atTerminal bool) error {
	return l.ensure(ctx, atTerminal, false)
}

// RenewDayKey gets a new day key from the owner key now, whatever is left of
// the old one, and re-signs the client certificate.
func (l *Laptop) RenewDayKey(ctx context.Context) error {
	return l.ensure(ctx, false, true)
}

func (l *Laptop) ensure(ctx context.Context, atTerminal, force bool) error {
	unlock, err := filelock.Lock(l.Dir.File(laptopdir.DayKeyLock))
	if err != nil {
		return err
	}
	defer unlock()
	ownerPub, err := l.Dir.OwnerPub()
	if err != nil {
		return err
	}
	now := l.Now()
	day, err := l.loadDayKey(ownerPub, now)
	var broken brokenDayKeyError
	renew := force
	switch {
	case errors.Is(err, errNoDayKey), errors.Is(err, errDayKeyExpired):
		renew = true
	case errors.As(err, &broken) && force:
		renew = true // renewing is the repair
	case err != nil:
		return err
	case atTerminal && time.Unix(int64(day.Cert.ValidBefore), 0).Sub(now) < EarlyRenewal:
		renew = true
	}
	// Validate the client under the day-key lock before asking the owner
	// to sign or replacing either day-key file.
	client, certPath, err := l.clientForCert()
	if err != nil {
		return err
	}
	if renew {
		if err := ctx.Err(); err != nil {
			return err
		}
		if day, err = l.makeDayKey(ctx, ownerPub, now); err != nil {
			return err
		}
	}
	return l.signClientCert(ownerPub, day, now, client, certPath)
}

// CurrentDayKey returns the day key without asking the owner for anything. It
// is an error if there is none or it has expired.
func (l *Laptop) CurrentDayKey() (trust.DayKey, error) {
	// Under the lock, so a renewal's two file writes are never seen half done.
	// This can wait behind another process's request for the owner's
	// approval, but never asks for one itself.
	unlock, err := filelock.Lock(l.Dir.File(laptopdir.DayKeyLock))
	if err != nil {
		return trust.DayKey{}, err
	}
	defer unlock()
	ownerPub, err := l.Dir.OwnerPub()
	if err != nil {
		return trust.DayKey{}, err
	}
	return l.currentDayKeyLocked(ownerPub)
}

// currentDayKeyLocked is CurrentDayKey for a caller holding the day key lock.
func (l *Laptop) currentDayKeyLocked(ownerPub ssh.PublicKey) (trust.DayKey, error) {
	day, err := l.loadDayKey(ownerPub, l.Now())
	switch {
	case errors.Is(err, errNoDayKey):
		return trust.DayKey{}, laptopdir.DayKeyError(laptopdir.NoDayKey, "the laptop has no day key yet; run an allmyram command at a terminal to make one")
	case errors.Is(err, errDayKeyExpired):
		return trust.DayKey{}, laptopdir.DayKeyError(laptopdir.DayKeyEnded, "the day key has expired; run an allmyram command at a terminal to renew it")
	}
	return day, err
}

// RefreshClientCert makes the client certificate follow the current day
// key, as EnsureClientCert does, but never asks the owner key for anything:
// a missing or expired day key is an error that names `allmyram renew-day-key`.
// It waits for the day key lock only until ctx ends, so another process's
// unanswered request for the owner's approval cannot hold it past its
// caller's deadline.
func (l *Laptop) RefreshClientCert(ctx context.Context) error {
	// Signing under the lock too: RotateClientKey writes the client key and
	// its approval under it, and a certificate signed between those writes
	// would pair the new key with the old approval and look current.
	unlock, err := l.Dir.LockDayKey(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	ownerPub, err := l.Dir.OwnerPub()
	if err != nil {
		return err
	}
	day, err := l.currentDayKeyLocked(ownerPub)
	if err != nil {
		return fmt.Errorf("%w (or run `%s`)", err, l.command("renew-day-key"))
	}
	client, certPath, err := l.clientForCert()
	if err != nil {
		return err
	}
	return l.signClientCert(ownerPub, day, l.Now(), client, certPath)
}

func (l *Laptop) clientForCert() (ssh.PublicKey, string, error) {
	cfg, err := l.Dir.ReadConfig()
	if err != nil {
		return nil, "", err
	}
	client, err := l.clientKey(cfg)
	if err != nil {
		return nil, "", err
	}
	certPath := laptopdir.DefaultsBeside(l.Dir.ConfigPath)(cfg.ClientCert, laptopdir.ClientCertFile)
	return client.PublicKey(), certPath, nil
}

// signClientCert signs the client key with day unless the saved certificate
// already comes from this day key and lasts as long.
func (l *Laptop) signClientCert(ownerPub ssh.PublicKey, day trust.DayKey, now time.Time, client ssh.PublicKey, certPath string) error {
	if current(certPath, client, day) {
		return nil
	}
	approvalPath := l.Dir.File(laptopdir.ApprovalFile)
	approvalBytes, err := os.ReadFile(approvalPath)
	if err != nil {
		return err
	}
	approval, err := trust.ParseApproval(approvalBytes)
	if err != nil {
		return fmt.Errorf("%s: %w", approvalPath, err)
	}
	if err := approval.Verify(ownerPub); err != nil {
		return fmt.Errorf("%s: %w", approvalPath, err)
	}
	cert, err := day.SignClient(client, approval, now)
	if err != nil {
		return err
	}
	return laptopdir.WriteSecret(certPath, ssh.MarshalAuthorizedKey(cert))
}

// clientKey loads the laptop's client key named in cfg.
func (l *Laptop) clientKey(cfg laptopdir.Config) (ssh.Signer, error) {
	keyPath := laptopdir.DefaultsBeside(l.Dir.ConfigPath)(cfg.ClientKey, laptopdir.ClientKeyFile)
	if err := laptopdir.CheckPrivate(keyPath, "the client's SSH private key"); err != nil {
		return nil, err
	}
	keyPEM, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, err
	}
	client, err := ssh.ParsePrivateKey(keyPEM)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", keyPath, err)
	}
	if client.PublicKey().Type() != ssh.KeyAlgoMLDSA87P384 {
		return nil, fmt.Errorf("%s: expected an ssh-mldsa87-p384 client key, set up the laptop afresh", keyPath)
	}
	return client, nil
}

// current reports whether the certificate saved at path is for client, carries
// day's certificate, and lasts as long as day does. Anything unreadable is not
// current: the file is derived, and gets replaced.
func current(path string, client ssh.PublicKey, day trust.DayKey) bool {
	text, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey(text)
	if err != nil {
		return false
	}
	cert, ok := pub.(*ssh.Certificate)
	if !ok || !bytes.Equal(cert.Key.Marshal(), client.Marshal()) {
		return false
	}
	embedded, err := trust.DayCertOf(cert)
	if err != nil || !bytes.Equal(embedded.Marshal(), day.Cert.Marshal()) {
		return false
	}
	return cert.ValidBefore >= day.Cert.ValidBefore
}
