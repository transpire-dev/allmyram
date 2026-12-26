// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package owner

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"

	"golang.org/x/crypto/ssh"

	"allmyram.org/internal/laptopdir"
	"allmyram.org/internal/trust"
)

// errNoDayKey means the laptop has no day key yet.
var errNoDayKey = errors.New("no day key")

// errDayKeyExpired means the day key's certificate has ended.
var errDayKeyExpired = errors.New("the day key has expired")

// brokenDayKeyError is a day key whose files cannot be used as they are: the
// certificate is missing or unparseable, belongs to another key, or fails its
// check. Renewing replaces them; nothing else can.
type brokenDayKeyError struct {
	err     error
	renewal string // the command that replaces the day key
}

func (e brokenDayKeyError) Error() string {
	return e.err.Error() + "; run `" + e.renewal + "` to replace the day key"
}
func (e brokenDayKeyError) Unwrap() error { return e.err }

// DayKeyProblem names it for laptopdir.DayKeyProblemOf, so serve reports it.
func (e brokenDayKeyError) DayKeyProblem() laptopdir.DayKeyProblem { return laptopdir.DayKeyBroken }

// loadDayKey reads the saved day key and checks its certificate at now. It
// returns errNoDayKey if there is none and errDayKeyExpired if it has ended.
// A brokenDayKeyError means the files are wrong; other errors (permissions,
// unreadable files) are for the owner to look at.
func (l *Laptop) loadDayKey(ownerPub ssh.PublicKey, now time.Time) (trust.DayKey, error) {
	renewal := l.command("renew-day-key")
	keyPath := l.Dir.File(laptopdir.DayKeyFile)
	if err := laptopdir.CheckPrivate(keyPath, "the day key's private key"); errors.Is(err, fs.ErrNotExist) {
		return trust.DayKey{}, errNoDayKey
	} else if err != nil {
		return trust.DayKey{}, err
	}
	keyPEM, err := os.ReadFile(keyPath)
	if err != nil {
		return trust.DayKey{}, err
	}
	certPath := l.Dir.File(laptopdir.DayCertFile)
	certText, err := os.ReadFile(certPath)
	if errors.Is(err, fs.ErrNotExist) {
		return trust.DayKey{}, brokenDayKeyError{fmt.Errorf("%s is missing", certPath), renewal}
	} else if err != nil {
		return trust.DayKey{}, err
	}
	day, err := trust.LoadDayKey(keyPEM, certText)
	if err != nil {
		return trust.DayKey{}, brokenDayKeyError{fmt.Errorf("%s, %s: %w", keyPath, certPath, err), renewal}
	}
	if !now.Before(time.Unix(int64(day.Cert.ValidBefore), 0)) {
		return trust.DayKey{}, errDayKeyExpired
	}
	if err := trust.CheckDayCert(ownerPub, day.Cert, now); err != nil {
		return trust.DayKey{}, brokenDayKeyError{fmt.Errorf("%s: %w", certPath, err), renewal}
	}
	return day, nil
}

// makeDayKey has the owner key, in the ssh-agent, certify a new day key and
// saves it. The agent may ask the owner to approve the signature.
func (l *Laptop) makeDayKey(ctx context.Context, ownerPub ssh.PublicKey, now time.Time) (trust.DayKey, error) {
	socket, err := l.Dir.AgentSocket()
	if err != nil {
		return trust.DayKey{}, err
	}
	day, keyPEM, err := l.newDayKey(ctx, socket, ownerPub, now)
	if err != nil {
		return trust.DayKey{}, err
	}
	return day, l.saveDayKey(day, keyPEM)
}

// newDayKey has the owner key in the agent at socket certify a new day key.
func (l *Laptop) newDayKey(ctx context.Context, socket string, ownerPub ssh.PublicKey, now time.Time) (trust.DayKey, []byte, error) {
	o, err := l.connectOwner(ctx, socket, ownerPub)
	if err != nil {
		return trust.DayKey{}, nil, err
	}
	defer o.Close()
	return trust.NewDayKey(o.Signer(), now)
}

// saveDayKey writes the day key's files.
func (l *Laptop) saveDayKey(day trust.DayKey, keyPEM []byte) error {
	// A crash between the two writes leaves a certificate for another key,
	// which loadDayKey reports.
	if err := laptopdir.WriteSecret(l.Dir.File(laptopdir.DayCertFile), ssh.MarshalAuthorizedKey(day.Cert)); err != nil {
		return err
	}
	return laptopdir.WriteSecret(l.Dir.File(laptopdir.DayKeyFile), keyPEM)
}
