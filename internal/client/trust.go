// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"allmyram.org/internal/trust"
)

// HostRenewBefore is how little must be left on a runner's host certificate
// for a connection to send it a new one.
const HostRenewBefore = 10 * 24 * time.Hour

// unknownCommand is the exit status of a command the member does not offer.
const unknownCommand = 127

// trustExchangeTimeout is the base budget for the trust exchange (trust-sync, sink-record,
// then renew-host-cert) that follows each handshake.
const trustExchangeTimeout = 30 * time.Second

// The upload and reply are sequential. Allow up to another 30 seconds
// for a full upload, in whole seconds so small sets add no delay.
func revocationUploadTime(size int) time.Duration {
	return time.Duration(30*min(size, trust.MaxRevocationBytes)/trust.MaxRevocationBytes) * time.Second
}

// SinkRecordError is SyncTrust swapping revocations with the runner but
// failing to swap sink records with it.
type SinkRecordError struct{ Err error }

func (e *SinkRecordError) Error() string { return e.Err.Error() }
func (e *SinkRecordError) Unwrap() error { return e.Err }

// SyncTrust connects to the runner and swaps revocations and sink records
// with it, as every connection does, returning what went wrong with the
// swaps instead of only warning. A failed revocation swap is returned as it
// is (and a failed sink record swap with it only warned about); a failed
// sink record swap alone is a *SinkRecordError.
func (c *Client) SyncTrust(ctx context.Context) error {
	return c.syncTrust(ctx, false)
}

// SyncTrustForRenewal bounds automatic sink connection attempts separately
// so a connected peer still gets the full trust exchange budget.
func (c *Client) SyncTrustForRenewal(ctx context.Context) error {
	return c.syncTrust(ctx, true)
}

func (c *Client) syncTrust(ctx context.Context, automaticRenewal bool) error {
	connect, cancel := ctx, func() {}
	if automaticRenewal {
		connect, cancel = context.WithTimeout(ctx, handshakeTimeout)
	}
	client, hostCert, err := c.handshake(connect, nil)
	cancel()
	if err != nil {
		return err
	}
	defer client.Close()
	syncErr, sinkErr, renewErr := c.exchangeTrust(ctx, client, hostCert, false)
	if err := ctx.Err(); err != nil {
		return err
	}
	c.warnIf(renewErr)
	if syncErr != nil {
		c.warnIf(sinkErr)
		return syncErr
	}
	if sinkErr != nil {
		return &SinkRecordError{sinkErr}
	}
	return nil
}

// RenewHostCert connects to the runner and sends it a new host certificate
// from Options.SignHost, however long the current one has left. With
// Options.RelaxHostExpiry it reaches a runner whose certificate has expired.
func (c *Client) RenewHostCert(ctx context.Context) error {
	if c.signHost == nil {
		return errors.New("client: RenewHostCert needs Options.SignHost")
	}
	client, hostCert, err := c.handshake(ctx, nil)
	if err != nil {
		return err
	}
	defer client.Close()
	syncErr, sinkErr, renewErr := c.exchangeTrust(ctx, client, hostCert, true)
	if err := ctx.Err(); err != nil {
		return err
	}
	c.warnIf(syncErr)
	c.warnIf(sinkErr)
	return renewErr
}

// exchangeTrust does what every connection does after the handshake, in
// order: note when the runner's host certificate ends in the expiry cache,
// swap revocations with the runner, swap sink records with it, and send the
// runner a new host certificate when SignHost is set and under
// HostRenewBefore is left (or always, with forceRenew). A failure to note
// the expiry is warned about here; a failed revocation swap is syncErr, a
// failed sink record swap sinkErr and a failed renewal renewErr. The swaps
// and renewal share a deadline. A forced renewal reports if the swaps
// used up its time.
func (c *Client) exchangeTrust(ctx context.Context, client *ssh.Client, hostCert *ssh.Certificate, forceRenew bool) (syncErr, sinkErr, renewErr error) {
	stop := context.AfterFunc(ctx, func() { client.Close() })
	defer stop()
	ours, syncErr := c.dir.Revocations()
	var upload []byte
	if syncErr == nil {
		upload = ours.Marshal()
	}
	exCtx, cancel := context.WithTimeout(ctx, c.trustTimeout+revocationUploadTime(len(upload)))
	defer cancel()
	ends := time.Unix(int64(hostCert.ValidBefore), 0)
	if err := c.dir.RecordHostExpiry(c.name, ends); err != nil {
		c.warnIf(fmt.Errorf("could not note the host certificate's expiry: %w", err))
	}
	if syncErr == nil {
		syncErr = c.syncRevocations(exCtx, client, ours, upload)
	}
	if syncErr != nil {
		syncErr = fmt.Errorf("could not swap revocations: %w", syncErr)
	}
	if exCtx.Err() == nil {
		if err := c.syncSinkRecord(exCtx, client); err != nil {
			sinkErr = fmt.Errorf("could not swap the sink record: %w", err)
		}
	}
	if err := exCtx.Err(); err != nil {
		if forceRenew {
			renewErr = fmt.Errorf("trust exchange ended before sending the host certificate: %w", err)
		}
		return syncErr, sinkErr, renewErr
	}
	if forceRenew || (c.signHost != nil && ends.Sub(c.now()) < HostRenewBefore) {
		if err := c.renewHostCert(exCtx, client, hostCert); err != nil {
			renewErr = fmt.Errorf("could not renew the host certificate, which ends %s: %w", ends.Format(time.DateTime), err)
		}
	}
	return syncErr, sinkErr, renewErr
}

// syncRevocations sends the runner the laptop's revocations and adds the
// ones in its reply that the laptop lacks. A reply that does not verify under
// owner.pub changes nothing.
func (c *Client) syncRevocations(ctx context.Context, client *ssh.Client, ours *trust.Revocations, upload []byte) error {
	reply, err := c.runCommand(ctx, client, "trust-sync", upload, trust.MaxRevocationBytes)
	if err != nil {
		return err
	}
	theirs, err := trust.ParseRevocations(c.owner, reply)
	if err != nil {
		return err
	}
	var missing []trust.Revocation
	for _, r := range theirs.List() {
		if !ours.Has(r.Key) {
			missing = append(missing, r)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	var ownKeyRevoked bool
	err = c.dir.UpdateRevocations(func(revs *trust.Revocations) error {
		if _, err := revs.Merge(missing); err != nil {
			return err
		}
		ownKeyRevoked = revs.Has(c.ownKey())
		return nil
	})
	if err != nil {
		return err
	}
	if ownKeyRevoked {
		c.warnIf(fmt.Errorf("the laptop's client key %s is revoked; run `%s` to replace it", ssh.FingerprintSHA256(c.ownKey()), c.command("rotate-client-key")))
	}
	return nil
}

// syncSinkRecord sends the runner the laptop's sink record (nothing, if it
// holds none) and keeps the runner's reply if it is newer than the record
// the laptop holds by then. A reply that does not verify under owner.pub
// changes nothing. A laptop record that cannot be read is warned about and
// not sent, and the runner's record replaces it. A member that does not
// offer sink-record, such as a sink, is skipped.
func (c *Client) syncSinkRecord(ctx context.Context, client *ssh.Client) error {
	ours, err := c.dir.ReadSinkRecord(c.owner)
	if err != nil {
		c.warnIf(fmt.Errorf("could not read the laptop's sink record, so it was not sent: %w", err))
		ours = nil
	}
	var send []byte
	if ours != nil {
		send = ours.Marshal()
	}
	reply, err := c.runCommand(ctx, client, "sink-record", send, trust.MaxSinkRecordBytes)
	var refused refusalError
	if errors.As(err, &refused) && refused.status == unknownCommand {
		return nil
	}
	if err != nil {
		return err
	}
	if len(reply) == 0 {
		return nil
	}
	theirs, err := trust.ParseSinkRecord(reply)
	if err != nil {
		return err
	}
	if err := theirs.Verify(c.owner); err != nil {
		return err
	}
	if ours != nil && !theirs.NewerThan(*ours) {
		return nil
	}
	// Other connections may have saved a record since ours was read: keep
	// whichever is newest.
	return c.dir.UpdateSinkRecord(c.owner, func(held *trust.SinkRecord) (*trust.SinkRecord, error) {
		if held != nil && !theirs.NewerThan(*held) {
			return nil, nil
		}
		return &theirs, nil
	})
}

// renewHostCert signs a new certificate for the host key current certifies
// and sends it to the runner.
func (c *Client) renewHostCert(ctx context.Context, client *ssh.Client, current *ssh.Certificate) error {
	cert, err := c.signHost(current.Key, c.name, c.role)
	if err != nil {
		return err
	}
	_, err = c.runCommand(ctx, client, "renew-host-cert", ssh.MarshalAuthorizedKey(cert), 0)
	if err != nil {
		return err
	}
	if err := c.dir.RecordHostExpiry(c.name, time.Unix(int64(cert.ValidBefore), 0)); err != nil {
		c.warnIf(fmt.Errorf("could not note the renewed host certificate's expiry: %w", err))
	}
	return nil
}

// runCommand runs command on a new session of client with stdin, returning
// its stdout, which may be at most max bytes (0: it must be empty). Opening
// the session and running the command both fall within ctx. When ctx ends
// first it returns without waiting for the session: a runner that never
// answers may not answer the close either. The session is closed once it is
// open, and the connection's own close ends a session that never opens.
func (c *Client) runCommand(ctx context.Context, client *ssh.Client, command string, stdin []byte, max int) ([]byte, error) {
	sessCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var stdout, stderr bytes.Buffer
	done := make(chan error, 1)
	go func() {
		sess, err := client.NewSession()
		if err != nil {
			done <- fmt.Errorf("lost the connection to %s: %w", c.member(), err)
			return
		}
		stop := context.AfterFunc(sessCtx, func() { sess.Close() })
		defer stop()
		defer sess.Close()
		sess.Stdin = bytes.NewReader(stdin)
		sess.Stdout = &limitedBuffer{buf: &stdout, max: max + 1}
		sess.Stderr = &limitedBuffer{buf: &stderr, max: 64 << 10}
		if err := sess.Run(command); err != nil {
			done <- sessionError(c.member(), err, stderr.String())
			return
		}
		done <- nil
	}()
	select {
	case err := <-done:
		if err != nil {
			return nil, err
		}
	case <-ctx.Done():
		return nil, fmt.Errorf("%s did not answer %s before the trust exchange ended: %w", c.member(), command, ctx.Err())
	}
	if stdout.Len() > max {
		return nil, fmt.Errorf("%s sent more than %d bytes", c.member(), max)
	}
	return stdout.Bytes(), nil
}

// OneLine is s on one line: its lines trimmed, the empty ones dropped, the
// rest joined by single spaces. Spaces inside a line stay as they are, since
// a command a message quotes may name a path that has them.
func OneLine(s string) string {
	var lines []string
	for line := range strings.SplitSeq(s, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, " ")
}

// warnIf writes err to Options.Warn as one line naming the runner.
func (c *Client) warnIf(err error) {
	if err == nil {
		return
	}
	msg := OneLine(err.Error())
	fmt.Fprintf(c.warn, "allmyram: warning: %s: %s\n", c.member(), msg)
}
