package client

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"allmyram/internal/trust"
)

// HostRenewBefore is how little must be left on a runner's host certificate
// for a connection to send it a new one.
const HostRenewBefore = 10 * 24 * time.Hour

// maxSyncReply caps the revocation set read from a runner. A set within
// trust.MaxRevocations always fits.
const maxSyncReply = 64 << 10

// trustExchangeTimeout bounds the trust exchange (trust-sync, then
// renew-host-cert) that follows each handshake.
const trustExchangeTimeout = 30 * time.Second

// SyncTrust connects to the runner and swaps revocations with it, as every
// connection does, returning what went wrong with the swap instead of only
// warning.
func (c *Client) SyncTrust(ctx context.Context) error {
	client, hostCert, err := c.handshake(ctx, nil)
	if err != nil {
		return err
	}
	defer client.Close()
	syncErr, renewErr := c.exchangeTrust(ctx, client, hostCert, false)
	if err := ctx.Err(); err != nil {
		return err
	}
	c.warnIf(renewErr)
	return syncErr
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
	syncErr, renewErr := c.exchangeTrust(ctx, client, hostCert, true)
	if err := ctx.Err(); err != nil {
		return err
	}
	c.warnIf(syncErr)
	return renewErr
}

// exchangeTrust does what every connection does after the handshake, in
// order: note when the runner's host certificate ends in the expiry cache,
// swap revocations with the runner, and send the runner a new host
// certificate when SignHost is set and under HostRenewBefore is left (or
// always, with forceRenew). A failure to note the expiry is warned about
// here; the other two are returned. The swap and the renewal together get
// trustTimeout; when it runs out, the one step it cut short fails and the
// rest is skipped, so the caller has at most one thing to warn about.
func (c *Client) exchangeTrust(ctx context.Context, client *ssh.Client, hostCert *ssh.Certificate, forceRenew bool) (syncErr, renewErr error) {
	stop := context.AfterFunc(ctx, func() { client.Close() })
	defer stop()
	exCtx, cancel := context.WithTimeout(ctx, c.trustTimeout)
	defer cancel()
	ends := time.Unix(int64(hostCert.ValidBefore), 0)
	if err := c.dir.RecordHostExpiry(c.name, ends); err != nil {
		c.warnIf(fmt.Errorf("could not note the host certificate's expiry: %w", err))
	}
	if err := c.syncRevocations(exCtx, client); err != nil {
		syncErr = fmt.Errorf("could not swap revocations: %w", err)
	}
	if exCtx.Err() != nil {
		return syncErr, nil
	}
	if forceRenew || (c.signHost != nil && time.Until(ends) < HostRenewBefore) {
		if err := c.renewHostCert(exCtx, client, hostCert); err != nil {
			renewErr = fmt.Errorf("could not renew the host certificate, which ends %s: %w", ends.Format(time.DateTime), err)
		}
	}
	return syncErr, renewErr
}

// syncRevocations sends the runner the laptop's revocations and adds the
// ones in its reply that the laptop lacks. A reply that does not verify under
// owner.pub changes nothing.
func (c *Client) syncRevocations(ctx context.Context, client *ssh.Client) error {
	ours, err := c.dir.Revocations()
	if err != nil {
		return err
	}
	reply, err := c.runCommand(ctx, client, "trust-sync", ours.Marshal(), maxSyncReply)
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
		ownKeyRevoked = revs.Has(c.clientKey)
		return nil
	})
	if err != nil {
		return err
	}
	if ownKeyRevoked {
		c.warnIf(fmt.Errorf("the laptop's client key %s is revoked; run `allmyram rotate-client-key` to replace it", ssh.FingerprintSHA256(c.clientKey)))
	}
	return nil
}

// renewHostCert signs a new certificate for the host key current certifies
// and sends it to the runner.
func (c *Client) renewHostCert(ctx context.Context, client *ssh.Client, current *ssh.Certificate) error {
	cert, err := c.signHost(current.Key, c.name)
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
			done <- fmt.Errorf("lost the connection to runner %q: %w", c.name, err)
			return
		}
		stop := context.AfterFunc(sessCtx, func() { sess.Close() })
		defer stop()
		defer sess.Close()
		sess.Stdin = bytes.NewReader(stdin)
		sess.Stdout = &limitedBuffer{buf: &stdout, max: max + 1}
		sess.Stderr = &limitedBuffer{buf: &stderr, max: 64 << 10}
		if err := sess.Run(command); err != nil {
			done <- sessionError(c.name, err, stderr.String())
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
		return nil, fmt.Errorf("the runner did not answer %s within %s: %w", command, c.trustTimeout, ctx.Err())
	}
	if stdout.Len() > max {
		return nil, fmt.Errorf("runner %q sent more than %d bytes", c.name, max)
	}
	return stdout.Bytes(), nil
}

// warnIf writes err to Options.Warn as one line naming the runner.
func (c *Client) warnIf(err error) {
	if err == nil {
		return
	}
	msg := strings.Join(strings.Fields(err.Error()), " ")
	fmt.Fprintf(c.warn, "allmyram: warning: runner %q: %s\n", c.name, msg)
}
