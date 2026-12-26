// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package owner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"time"

	"golang.org/x/crypto/ssh"

	"allmyram.org/internal/laptopdir"
	"allmyram.org/internal/skew"
	"allmyram.org/internal/trust"
)

// MemberInfo is one runner or sink in client.json.
type MemberInfo struct {
	Name string
	// HostCertExpires is when its host certificate ends, as last seen on
	// connecting; zero when never seen.
	HostCertExpires time.Time
}

// Info is the laptop's state, as Laptop.Info reads it.
type Info struct {
	// OwnerFingerprint is owner.pub's; OwnerInAgent says whether the agent
	// offers that key, and AgentErr why the agent could not be asked.
	OwnerFingerprint string
	OwnerInAgent     bool
	AgentErr         error
	// OwnerAgentIsHoard says the agent is Hoard's, which Info started if it
	// was not running; AgentErr then wraps ErrHoardNotRunning if it would not
	// start, and is ErrHoardAgentSilent if it started and its agent did not
	// answer.
	OwnerAgentIsHoard bool
	// ClientKeyFingerprint is the active client key's. ApprovalOK says its
	// saved approval is of this key and verifies under owner.pub;
	// ClientKeyRevoked that the laptop holds a revocation of it.
	ClientKeyFingerprint string
	ApprovalOK           bool
	ClientKeyRevoked     bool
	// DayKeyExpires and ClientCertExpires are when the certificates end;
	// zero when there is none.
	DayKeyExpires     time.Time
	ClientCertExpires time.Time
	// Runners and Sinks are the runners and the sinks in client.json, each
	// sorted by name.
	Runners []MemberInfo
	Sinks   []MemberInfo
	// Revocations is how many revocations the laptop holds.
	Revocations int
	// LaptopClock is the laptop's last measurement of its own clock, taken
	// when it last disagreed with a runner; Unknown when there is none.
	// NTPOff says client.json turns the measurement off.
	LaptopClock skew.Offset
	NTPOff      bool
	// LaptopClockFailedAt is when the laptop's last check of its clock
	// failed; zero when it did not.
	LaptopClockFailedAt time.Time
}

// Info reports the laptop's state. It reads files and asks the agent only
// which keys it holds, so it never prompts. An unreachable agent is reported
// in AgentErr, not as an error.
func (l *Laptop) Info(ctx context.Context) (Info, error) {
	if err := ctx.Err(); err != nil {
		return Info{}, err
	}
	cfg, err := l.Dir.ReadConfig()
	if err != nil {
		return Info{}, err
	}
	ownerPub, err := l.Dir.OwnerPub()
	if err != nil {
		return Info{}, err
	}
	info := Info{OwnerFingerprint: ssh.FingerprintSHA256(ownerPub)}
	if socket, err := l.Dir.AgentSocket(); err != nil {
		info.AgentErr = err
	} else {
		info.OwnerAgentIsHoard = l.isHoard(socket)
		if info.AgentErr = l.reachHoard(ctx, socket); info.AgentErr == nil {
			listing := ctx
			if info.OwnerAgentIsHoard {
				var cancel context.CancelFunc
				listing, cancel = context.WithTimeout(ctx, l.hoardListWait())
				defer cancel()
			}
			info.OwnerInAgent, info.AgentErr = trust.AgentHasKey(listing, socket, ownerPub)
			if info.OwnerAgentIsHoard && errors.Is(info.AgentErr, context.DeadlineExceeded) && ctx.Err() == nil {
				info.AgentErr = hoardDidNotAnswer(socket, info.AgentErr)
			}
			info.AgentErr = hoardRefused(l.HoardSocket, socket, info.AgentErr)
		}
	}

	active, err := l.clientKey(cfg)
	if err != nil {
		return Info{}, err
	}
	clientPub := active.PublicKey()
	info.ClientKeyFingerprint = ssh.FingerprintSHA256(clientPub)
	if info.ApprovalOK, err = l.approvalOK(ownerPub, clientPub); err != nil {
		return Info{}, err
	}
	revs, err := l.Dir.Revocations()
	if err != nil {
		return Info{}, err
	}
	info.ClientKeyRevoked = revs.Has(clientPub)
	info.Revocations = revs.Len()

	ex, err := l.expiries(cfg)
	if err != nil {
		return Info{}, err
	}
	info.DayKeyExpires, info.ClientCertExpires = ex.DayKey, ex.ClientCert
	info.Runners, info.Sinks = ex.Runners, ex.Sinks
	info.NTPOff = skew.NTPServer(cfg.NTPServer) == ""
	if off, at, ok := skew.ReadLaptopOffset(l.Dir.File(laptopdir.ClockOffsetFile)); ok {
		info.LaptopClock = off
		if off.Kind == skew.Unknown {
			info.LaptopClockFailedAt = at
		}
	}
	return info, nil
}

// Expiries is when the laptop's certificates end, and its runners and
// sinks with theirs, as Info has them.
type Expiries struct {
	// DayKey and ClientCert are when those certificates end; zero when
	// there is none.
	DayKey, ClientCert time.Time
	// Runners and Sinks are the runners and the sinks in client.json, each
	// sorted by name.
	Runners, Sinks []MemberInfo
}

// Expiries reads the laptop's Expiries. It reads files only, and never asks
// the agent.
func (l *Laptop) Expiries() (Expiries, error) {
	cfg, err := l.Dir.ReadConfig()
	if err != nil {
		return Expiries{}, err
	}
	return l.expiries(cfg)
}

func (l *Laptop) expiries(cfg laptopdir.Config) (Expiries, error) {
	var ex Expiries
	var err error
	if ex.DayKey, err = certExpiry(l.Dir.File(laptopdir.DayCertFile)); err != nil {
		return Expiries{}, err
	}
	if ex.ClientCert, err = l.clientCertExpires(cfg); err != nil {
		return Expiries{}, err
	}
	hosts, err := l.Dir.HostExpiries()
	if err != nil {
		return Expiries{}, err
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.Runners)) {
		ex.Runners = append(ex.Runners, MemberInfo{Name: name, HostCertExpires: hosts[name]})
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.Sinks)) {
		ex.Sinks = append(ex.Sinks, MemberInfo{Name: name, HostCertExpires: hosts[name]})
	}
	return ex, nil
}

// ClientCertExpires is when the client certificate ends; zero when there
// is none. It reads files only.
func (l *Laptop) ClientCertExpires() (time.Time, error) {
	cfg, err := l.Dir.ReadConfig()
	if err != nil {
		return time.Time{}, err
	}
	return l.clientCertExpires(cfg)
}

func (l *Laptop) clientCertExpires(cfg laptopdir.Config) (time.Time, error) {
	return certExpiry(laptopdir.DefaultsBeside(l.Dir.ConfigPath)(cfg.ClientCert, laptopdir.ClientCertFile))
}

// approvalOK reports whether the saved approval is of clientPub and verifies
// under ownerPub. A missing or unparseable approval is not OK.
func (l *Laptop) approvalOK(ownerPub, clientPub ssh.PublicKey) (bool, error) {
	b, err := os.ReadFile(l.Dir.File(laptopdir.ApprovalFile))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	a, err := trust.ParseApproval(b)
	if err != nil {
		return false, nil
	}
	return bytes.Equal(a.Key.Marshal(), clientPub.Marshal()) && a.Verify(ownerPub) == nil, nil
}

// certExpiry is when the certificate saved at path ends; zero if there is
// none.
func certExpiry(path string) (time.Time, error) {
	text, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey(text)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s: %w", path, err)
	}
	cert, ok := pub.(*ssh.Certificate)
	if !ok {
		return time.Time{}, fmt.Errorf("%s holds a plain key, not a certificate", path)
	}
	return time.Unix(int64(cert.ValidBefore), 0), nil
}
