// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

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
