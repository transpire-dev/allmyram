// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package owner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
	"tailscale.com/types/key"

	"allmyram.org/internal/client"
	"allmyram.org/internal/filelock"
	"allmyram.org/internal/laptopdir"
	"allmyram.org/internal/trust"
)

// PushReport says which runners the laptop's revocations reached. A runner
// not reached still admits a revoked key, for as long as it holds a valid
// certificate, and gets the revocation on the laptop's next connection to it.
type PushReport struct {
	Reached    []string
	NotReached map[string]error
	// SinkRecordFailed holds the runners reached whose swap of sink records
	// failed, and why. Each gets the laptop's record on the next connection.
	SinkRecordFailed map[string]error
}

// ErrActiveKey is Revoke refusing the laptop's own active client key.
var ErrActiveKey = errors.New("that is the laptop's active client key")

// activeKeyError is ErrActiveKey saying how to replace the key.
func (l *Laptop) activeKeyError() error {
	return fmt.Errorf("%w; replace it with `%s`, which revokes the old key once the new one is in place", ErrActiveKey, l.command("rotate-client-key"))
}

// fullSetError explains a revocation set at trust.MaxRevocations.
func (l *Laptop) fullSetError() error {
	return fmt.Errorf("%w: run `%s` with a new owner key and rejoin every runner, which starts a new set", trust.ErrTooManyRevocations, l.command("init", "--new-owner"))
}

// Revoke has the owner key sign a permanent revocation of key (a prompt),
// saves it, and pushes it to every runner in client.json and to the sink
// (see pushRevocations). A key already revoked is pushed without asking
// again. It refuses the laptop's active client key (see RotateClientKey)
// and a full set, before any prompt.
func (l *Laptop) Revoke(ctx context.Context, key ssh.PublicKey) (PushReport, error) {
	if key.Type() != ssh.KeyAlgoED25519 {
		return PushReport{}, fmt.Errorf("only ssh-ed25519 client keys can be revoked, not %s", key.Type())
	}
	cfg, err := l.Dir.ReadConfig()
	if err != nil {
		return PushReport{}, err
	}
	active, err := l.clientKey(cfg)
	if err != nil {
		return PushReport{}, err
	}
	if bytes.Equal(active.PublicKey().Marshal(), key.Marshal()) {
		return PushReport{}, l.activeKeyError()
	}
	if err := l.addRevocation(ctx, key); err != nil {
		return PushReport{}, err
	}
	return l.pushRevocations(ctx)
}

// addRevocation saves a revocation of key, having the owner key sign one
// (a prompt) unless the laptop already holds one. The prompt happens under
// the revocations lock, so a full set is refused before asking.
func (l *Laptop) addRevocation(ctx context.Context, key ssh.PublicKey) error {
	return l.Dir.UpdateRevocations(func(revs *trust.Revocations) error {
		if revs.Has(key) {
			return nil
		}
		if revs.Len() >= trust.MaxRevocations {
			return l.fullSetError()
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		socket, err := l.Dir.AgentSocket()
		if err != nil {
			return err
		}
		o, err := connectOwner(l.Dir.ConfigPath, socket, revs.Owner())
		if err != nil {
			return err
		}
		defer o.Close()
		r, err := trust.SignRevocation(o.Signer(), key)
		if err != nil {
			return err
		}
		_, err = revs.Merge([]trust.Revocation{r})
		return err
	})
}

// SetSink has the owner key sign a sink record naming nodeKey as the sink
// (a prompt), saves it, and pushes it to every runner in client.json. A zero
// nodeKey says there is no sink. The record is signed now, or a second after
// the laptop's current record if that is not earlier, since runners keep
// only a record newer than theirs. A runner not reached gets the record on
// the laptop's next connection to it. If a runner holds a record signed
// later still, the laptop adopts it during the push and SetSink fails: run
// it again, and it signs after that one.
func (l *Laptop) SetSink(ctx context.Context, nodeKey key.NodePublic) (PushReport, error) {
	ownerPub, err := l.Dir.OwnerPub()
	if err != nil {
		return PushReport{}, err
	}
	socket, err := l.Dir.AgentSocket()
	if err != nil {
		return PushReport{}, err
	}
	var rec trust.SinkRecord
	err = l.Dir.UpdateSinkRecord(ownerPub, func(held *trust.SinkRecord) (*trust.SinkRecord, error) {
		at := l.Now()
		if held != nil && at.Unix() <= held.Signed.Unix() {
			at = held.Signed.Add(time.Second)
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		o, err := connectOwner(l.Dir.ConfigPath, socket, ownerPub)
		if err != nil {
			return nil, err
		}
		defer o.Close()
		rec, err = trust.SignSinkRecord(o.Signer(), at, nodeKey)
		if err != nil {
			return nil, err
		}
		return &rec, nil
	})
	if err != nil {
		return PushReport{}, err
	}
	rep, err := l.push(ctx)
	if err != nil {
		return rep, err
	}
	held, err := l.Dir.ReadSinkRecord(ownerPub)
	if err != nil {
		return rep, err
	}
	if held == nil {
		return rep, fmt.Errorf("the laptop's sink record went missing during the push; set the sink again")
	}
	if !bytes.Equal(held.Marshal(), rec.Marshal()) {
		return rep, fmt.Errorf("a runner holds a sink record signed later (%s) than the one just signed (%s), and runners keep the newest; check the laptop's clock and set the sink again",
			held.Signed.UTC().Format(time.RFC3339), rec.Signed.UTC().Format(time.RFC3339))
	}
	return rep, nil
}

// pushRevocations is push after the laptop's revocations changed, which
// then also sends them to the sink (see syncSinkTrustOrWarn). SetSink uses
// push alone: a sink it names has just joined and is not up yet (SyncNewSink
// reaches it), and with no sink named there is none to reach.
func (l *Laptop) pushRevocations(ctx context.Context) (PushReport, error) {
	rep, err := l.push(ctx)
	if err == nil {
		l.syncSinkTrustOrWarn(ctx)
	}
	return rep, err
}

// push swaps revocations and sink records with every runner in client.json
// at once. It must not be called holding the revocations lock: each swap
// merges the runner's reply under it.
func (l *Laptop) push(ctx context.Context) (PushReport, error) {
	rep := PushReport{NotReached: map[string]error{}, SinkRecordFailed: map[string]error{}}
	cfg, err := l.Dir.ReadConfig()
	if err != nil {
		return rep, err
	}
	if len(cfg.Runners) == 0 {
		return rep, nil
	}
	// Connecting needs a valid client certificate; an expired day key is
	// renewed here, with its prompt.
	certErr := l.EnsureClientCert(ctx, false)
	var mu sync.Mutex
	var wg sync.WaitGroup
	for name := range cfg.Runners {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := certErr
			if err == nil {
				err = l.syncWith(ctx, name)
			}
			mu.Lock()
			defer mu.Unlock()
			var sinkErr *client.SinkRecordError
			switch {
			case errors.As(err, &sinkErr):
				rep.Reached = append(rep.Reached, name)
				rep.SinkRecordFailed[name] = sinkErr.Err
			case err != nil:
				rep.NotReached[name] = err
			default:
				rep.Reached = append(rep.Reached, name)
			}
		}()
	}
	wg.Wait()
	slices.Sort(rep.Reached)
	return rep, nil
}

func (l *Laptop) syncWith(ctx context.Context, name string) error {
	c, err := client.Load(l.Dir.ConfigPath, name, client.Options{Dial: l.Dial})
	if err != nil {
		return err
	}
	return c.SyncTrust(ctx)
}

// RotateClientKey replaces the laptop's client key with a new one: the owner
// key approves the new key (a prompt), the day key certifies it (renewed first,
// with a prompt, when it has expired, or when atTerminal and under
// EarlyRenewal is left), the laptop switches to it,
// and then the owner key revokes the old key (a prompt), which is pushed as
// Revoke pushes. The new key works at once on every runner, since its approval
// travels in its certificate; runners not reached get the revocation on their
// next connection. A full revocation set is refused before any prompt.
func (l *Laptop) RotateClientKey(ctx context.Context, atTerminal bool) (PushReport, error) {
	cfg, err := l.Dir.ReadConfig()
	if err != nil {
		return PushReport{}, err
	}
	old, err := l.clientKey(cfg)
	if err != nil {
		return PushReport{}, err
	}
	oldPub := old.PublicKey()
	revs, err := l.Dir.Revocations()
	if err != nil {
		return PushReport{}, err
	}
	if !revs.Has(oldPub) && revs.Len() >= trust.MaxRevocations {
		return PushReport{}, l.fullSetError()
	}
	socket, err := l.Dir.AgentSocket()
	if err != nil {
		return PushReport{}, err
	}

	newPub, newPEM, err := newClientKey()
	if err != nil {
		return PushReport{}, err
	}
	if err := ctx.Err(); err != nil {
		return PushReport{}, err
	}
	o, err := connectOwner(l.Dir.ConfigPath, socket, revs.Owner())
	if err != nil {
		return PushReport{}, err
	}
	approval, err := trust.SignApproval(o.Signer(), newPub)
	o.Close()
	if err != nil {
		return PushReport{}, err
	}
	if err := ctx.Err(); err != nil {
		return PushReport{}, err
	}
	if err := l.EnsureClientCert(ctx, atTerminal); err != nil {
		return PushReport{}, err
	}
	if err := l.switchClientKey(newPub, newPEM, approval); err != nil {
		return PushReport{}, err
	}

	if err := l.addRevocation(ctx, oldPub); err != nil {
		return PushReport{}, &RotateRevokeError{OldKey: oldPub, Err: err, ConfigPath: l.Dir.ConfigPath}
	}
	return l.pushRevocations(ctx)
}

// RotateRevokeError is RotateClientKey failing to revoke the old key after
// the laptop switched to the new one. The old key's file is gone, so the error
// carries the key for a later Revoke.
type RotateRevokeError struct {
	OldKey ssh.PublicKey
	Err    error
	// ConfigPath is the laptop's client config, for the command to run.
	ConfigPath string
}

func (e *RotateRevokeError) Error() string {
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(e.OldKey)))
	return fmt.Sprintf("could not revoke the old client key: %v; the new key is in place; revoke the old one with: %s", e.Err, laptopdir.Command(e.ConfigPath, "revoke", line))
}

func (e *RotateRevokeError) Unwrap() error { return e.Err }

// switchClientKey certifies newPub with the current day key and replaces the
// client key, its certificate and its approval, in that order. It holds the
// day-key lock, so a concurrent EnsureClientCert never signs a mix of old and
// new files.
func (l *Laptop) switchClientKey(newPub ssh.PublicKey, newPEM []byte, approval trust.Approval) error {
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
	if err != nil {
		return err
	}
	cert, err := day.SignClient(newPub, approval, now)
	if err != nil {
		return err
	}
	cfg, err := l.Dir.ReadConfig()
	if err != nil {
		return err
	}
	path := laptopdir.DefaultsBeside(l.Dir.ConfigPath)
	if err := laptopdir.WriteSecret(path(cfg.ClientKey, laptopdir.ClientKeyFile), newPEM); err != nil {
		return err
	}
	if err := laptopdir.WriteSecret(path(cfg.ClientCert, laptopdir.ClientCertFile), ssh.MarshalAuthorizedKey(cert)); err != nil {
		return err
	}
	return laptopdir.WriteSecret(l.Dir.File(laptopdir.ApprovalFile), approval.Marshal())
}

// Renew sends runner a new host certificate from the day key, even if its
// current one has expired.
func (l *Laptop) Renew(ctx context.Context, runner string) error {
	if err := l.EnsureClientCert(ctx, false); err != nil {
		return err
	}
	c, err := client.Load(l.Dir.ConfigPath, runner, client.Options{
		SignHost:        l.signHost,
		RelaxHostExpiry: true,
		Dial:            l.Dial,
	})
	if err != nil {
		return err
	}
	return c.RenewHostCert(ctx)
}

// signHost certifies a member's host key, in its role, with the current day
// key.
func (l *Laptop) signHost(hostKey ssh.PublicKey, name string, role trust.Role) (*ssh.Certificate, error) {
	day, err := l.CurrentDayKey()
	if err != nil {
		return nil, err
	}
	return day.SignHost(hostKey, name, role, l.Now())
}

// Remove drops the runner or sink called name from client.json, so the
// laptop stops trusting and using it. Nothing is sent to a removed runner;
// the sink is sent the runners left (see SyncSink), and a failure to is
// only warned about. Removing the sink the laptop's sink record names first
// has the owner key sign a record naming no sink (a prompt) and pushes it
// to every runner, which then stop keeping telemetry; that push's report is
// returned, and nil when no record was signed. If that record cannot be
// signed or pushed, the sink stays in client.json.
func (l *Laptop) Remove(ctx context.Context, name string) (*PushReport, error) {
	cfg, err := l.Dir.ReadConfig()
	if err != nil {
		return nil, err
	}
	if sink, ok := cfg.Sinks[name]; ok {
		return l.removeSink(ctx, name, sink)
	}
	err = l.Dir.UpdateConfig(func(cfg *laptopdir.Config) error {
		if _, ok := cfg.Runners[name]; !ok {
			return fmt.Errorf("%s names no runner or sink %q", l.Dir.ConfigPath, name)
		}
		delete(cfg.Runners, name)
		return nil
	})
	if err != nil {
		return nil, err
	}
	l.syncSinkOrWarn(ctx)
	return nil, nil
}

// removeSink retires sink if the laptop's sink record names it, then drops
// it from client.json.
func (l *Laptop) removeSink(ctx context.Context, name string, sink laptopdir.SinkEntry) (*PushReport, error) {
	ownerPub, err := l.Dir.OwnerPub()
	if err != nil {
		return nil, err
	}
	held, err := l.Dir.ReadSinkRecord(ownerPub)
	if err != nil {
		return nil, err
	}
	var rep *PushReport
	// Another sink the record names stays the runners' sink.
	if held != nil && held.NodeKey.String() == sink.ClientNodeKey {
		r, err := l.SetSink(ctx, key.NodePublic{})
		if err != nil {
			return &r, fmt.Errorf("could not tell the runners there is no sink, so sink %q stays in client.json; run `%s` again: %w", name, l.command("remove", name), err)
		}
		rep = &r
	}
	err = l.Dir.UpdateConfig(func(cfg *laptopdir.Config) error {
		if _, ok := cfg.Sinks[name]; !ok {
			return fmt.Errorf("%s names no runner or sink %q", l.Dir.ConfigPath, name)
		}
		delete(cfg.Sinks, name)
		return nil
	})
	return rep, err
}
