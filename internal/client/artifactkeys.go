// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"encoding/json"
	"errors"
	"os"
	"time"

	"filippo.io/age"

	"allmyram.org/internal/filelock"
	"allmyram.org/internal/laptopdir"
)

const artifactWeek = 7 * 24 * time.Hour

type artifactKey struct {
	Created  time.Time `json:"created"`
	Identity string    `json:"identity"`
}

// artifactKeys returns the newest identity first. A submission in the last
// minutes of a key's week still gets two full weeks to collect its archive.
// Serialize the read and replacement across CLI and menu bar processes.
func (c *Client) artifactKeys(submit bool) ([]age.Identity, error) {
	path := c.dir.File("artifact-keys.json")
	unlock, err := filelock.Lock(path + ".lock")
	if err != nil {
		return nil, err
	}
	defer unlock()
	now := c.now().UTC()
	var keys []artifactKey
	invalid := errors.New("invalid artifact key file")
	if err := laptopdir.CheckPrivate(path, "artifact decryption keys"); err == nil {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		if json.Unmarshal(data, &keys) != nil || keys == nil || len(keys) > 3 {
			return nil, invalid
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	var ids []age.Identity
	for i, k := range keys {
		if k.Created.IsZero() || (i > 0 && keys[i-1].Created.Sub(k.Created) < artifactWeek) {
			return nil, invalid
		}
		id, err := age.ParseHybridIdentity(k.Identity)
		if err != nil {
			return nil, invalid
		}
		if now.Sub(k.Created) < 3*artifactWeek {
			ids = append(ids, id)
		}
	}
	changed := len(keys) != len(ids)
	keys = keys[:len(ids)]
	if submit && (len(keys) == 0 || now.Sub(keys[0].Created) >= artifactWeek) {
		id, err := age.GenerateHybridIdentity()
		if err != nil {
			return nil, err
		}
		keys = append([]artifactKey{{Created: now, Identity: id.String()}}, keys...)
		ids = append([]age.Identity{id}, ids...)
		changed = true
	}
	if changed {
		data, err := json.Marshal(keys)
		if err != nil {
			return nil, err
		}
		if err := laptopdir.WriteSecret(path, data); err != nil {
			return nil, err
		}
	}
	return ids, nil
}
