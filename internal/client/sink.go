// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/ssh"

	"allmyram.org/internal/sinkquery"
	"allmyram.org/internal/trust"
)

// maxRunnerList is the most the sink's runner-list command reads.
const maxRunnerList = 64 << 10

// ListedRunner is one runner in the list the laptop sends the sink. The
// address is a secret.
type ListedRunner struct {
	Name    string `json:"name"`
	Address string `json:"address"`
}

// SendRunnerList connects to the sink, exchanging trust as every connection
// does, and replaces the sink's runner list with runners: every runner it
// should dial, by name and address.
func (c *Client) SendRunnerList(ctx context.Context, runners []ListedRunner) error {
	if c.role != trust.RoleSink {
		return fmt.Errorf("%q is not a sink, so it takes no runner list", c.name)
	}
	if runners == nil {
		runners = []ListedRunner{} // the sink wants an array, even an empty one
	}
	body, err := json.Marshal(runners)
	if err != nil {
		return err
	}
	if len(body) > maxRunnerList {
		return fmt.Errorf("the runner list is %d bytes, more than the %d the sink takes", len(body), maxRunnerList)
	}
	_, err = c.call(ctx, "runner-list", bytes.NewReader(body))
	return err
}

// Query runs one named query on the sink and returns its rows as JSON
// lines. It fails before dialling for a request that does not validate or a
// client that is not a sink's. It obeys ctx throughout. Its errors name the
// sink once (`sink "collector": ...`); an older sink's wraps
// sinkquery.ErrUnsupported.
func (c *Client) Query(ctx context.Context, req sinkquery.Request) ([]byte, error) {
	if c.role != trust.RoleSink {
		return nil, fmt.Errorf("%q is not a sink, so it answers no queries", c.name)
	}
	if err := req.Validate(); err != nil {
		return nil, err
	}
	out, err := c.call(ctx, "query "+strings.Join(req.Args(), " "), bytes.NewReader(req.Stdin()))
	var refused refusalError
	switch {
	case errors.As(err, &refused) && refused.status == unknownCommand:
		return nil, fmt.Errorf("%s: %w", c.member(), sinkquery.ErrUnsupported)
	case errors.As(err, &refused), isPermanent(err):
		return nil, err // the sink answered, or can never be reached as it is
	case err != nil && ctx.Err() != nil:
		// call ends a cancelled command by closing the connection, which
		// reads as a lost connection; the caller needs to know it was late.
		return nil, fmt.Errorf("%s: %w", c.member(), ctx.Err())
	}
	return out, err
}

// ErrFollowClosed means the sink closed the follow stream without saying
// why, as it does to a follower that fell behind (the reason is in the
// sink's log). Following again starts with a new snapshot.
var ErrFollowClosed = errors.New("the sink closed the follow stream, perhaps dropping this follower for falling behind; follow again for a new snapshot")

// Follow runs the sink's follow command on one connection, kept alive as
// every connection is, and calls line with each line the sink sends,
// without its newline, until ctx ends, line fails or the stream does. The
// bytes line gets are its own to keep. It always returns an error: line's
// own at once; ctx's, naming the sink, when ctx ends, after which no more
// lines are handed over; one wrapping sinkquery.ErrFollowUnsupported from a
// sink older than follow; the sink's words when it refuses; one wrapping
// ErrFollowClosed when the sink closed the stream without an exit status;
// and otherwise one saying the connection was lost or the sink ended the
// stream. A line longer than sinkquery.MaxFollowLineBytes ends the stream
// with an error naming that cap. It refuses a client that is not a sink's
// before dialling. It closes the connection before it returns; the
// connection's own goroutines end once it has closed.
func (c *Client) Follow(ctx context.Context, line func([]byte) error) error {
	if c.role != trust.RoleSink {
		return fmt.Errorf("%q is not a sink, so it has nothing to follow", c.name)
	}
	client, err := c.connect(ctx, nil)
	if err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("%s: %w", c.member(), ctx.Err())
		}
		return err
	}
	defer client.Close()
	stop := context.AfterFunc(ctx, func() { client.Close() })
	defer stop()
	sess, err := client.NewSession()
	if err != nil {
		return c.followEnded(ctx, fmt.Errorf("lost the connection to %s: %w", c.member(), err))
	}
	defer sess.Close()
	out, err := sess.StdoutPipe()
	if err != nil {
		return fmt.Errorf("%s: %w", c.member(), err)
	}
	var stderr bytes.Buffer
	sess.Stderr = &limitedBuffer{buf: &stderr, max: 64 << 10}
	if err := sess.Start(sinkquery.FollowCommand); err != nil {
		return c.followEnded(ctx, fmt.Errorf("lost the connection to %s: %w", c.member(), err))
	}

	// One more byte than the longest line, for its newline: a line that
	// does not fit is too long.
	r := bufio.NewReaderSize(out, sinkquery.MaxFollowLineBytes+1)
	for {
		b, err := r.ReadSlice('\n')
		switch {
		case err == nil:
			// Lines already buffered are not handed over once ctx has ended.
			if ctx.Err() != nil {
				return fmt.Errorf("%s: %w", c.member(), ctx.Err())
			}
			if lerr := line(bytes.Clone(b[:len(b)-1])); lerr != nil {
				return lerr
			}
			continue
		case errors.Is(err, bufio.ErrBufferFull):
			return fmt.Errorf("%s sent a follow line longer than %d bytes, the most the laptop reads", c.member(), sinkquery.MaxFollowLineBytes)
		}
		// The stream ended, perhaps part way through a line, which is
		// dropped: the sink ended the command or the connection went.
		return c.followEnded(ctx, c.whyFollowEnded(client, sess.Wait(), stderr.String()))
	}
}

// whyFollowEnded says why the follow session on client ended, from its
// result werr and what the sink wrote to stderr.
func (c *Client) whyFollowEnded(client *ssh.Client, werr error, stderr string) error {
	var refused refusalError
	var noStatus *ssh.ExitMissingError
	switch serr := sessionError(c.member(), werr, stderr); {
	case errors.As(werr, &noStatus) && connectionAnswers(client):
		// A session ends without an exit status both when the sink closes
		// it and when the connection goes; only in the first does the
		// connection still answer.
		return fmt.Errorf("%s: %w", c.member(), ErrFollowClosed)
	case werr == nil:
		return fmt.Errorf("%s ended the follow stream", c.member())
	case errors.As(serr, &refused) && refused.status == unknownCommand:
		return fmt.Errorf("%s: %w", c.member(), sinkquery.ErrFollowUnsupported)
	default:
		return serr
	}
}

// connectionAnswers reports whether client's connection still answers a
// keepalive. A connection that has closed fails at once; one that stops
// answering is closed by the keepalive, or by Follow when ctx ends.
func connectionAnswers(client *ssh.Client) bool {
	_, _, err := client.SendRequest("keepalive@openssh.com", true, nil)
	return err == nil
}

// followEnded is err, or ctx's error naming the sink when ctx has ended,
// since closing the connection for a cancelled ctx reads as losing it. It is
// checked last, after anything that waited on the connection.
func (c *Client) followEnded(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("%s: %w", c.member(), ctx.Err())
	}
	return err
}
