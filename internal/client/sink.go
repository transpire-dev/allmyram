// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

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
