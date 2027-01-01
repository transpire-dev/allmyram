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

// artifactKeys returns the identities newest first and the newest key's
// expiry. Each submission has at least two weeks before its key expires.
// Serialize the read and replacement across CLI and menu bar processes.
func (c *Client) artifactKeys(submit bool) ([]age.Identity, time.Time, error) {
	path := c.dir.File("artifact-keys.json")
	unlock, err := filelock.Lock(path + ".lock")
	if err != nil {
		return nil, time.Time{}, err
	}
	defer unlock()
	now := c.now().UTC()
	var keys []artifactKey
	invalid := errors.New("invalid artifact key file")
	if err := laptopdir.CheckPrivate(path, "artifact decryption keys"); err == nil {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, time.Time{}, err
		}
		if json.Unmarshal(data, &keys) != nil || keys == nil || len(keys) > 3 {
			return nil, time.Time{}, invalid
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, time.Time{}, err
	}
	var ids []age.Identity
	for i, k := range keys {
		if k.Created.IsZero() || (i > 0 && keys[i-1].Created.Sub(k.Created) < artifactWeek) {
			return nil, time.Time{}, invalid
		}
		id, err := age.ParseHybridIdentity(k.Identity)
		if err != nil {
			return nil, time.Time{}, invalid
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
			return nil, time.Time{}, err
		}
		keys = append([]artifactKey{{Created: now, Identity: id.String()}}, keys...)
		ids = append([]age.Identity{id}, ids...)
		changed = true
	}
	if changed {
		data, err := json.Marshal(keys)
		if err != nil {
			return nil, time.Time{}, err
		}
		if err := laptopdir.WriteSecret(path, data); err != nil {
			return nil, time.Time{}, err
		}
	}
	var expires time.Time
	if len(keys) > 0 {
		expires = keys[0].Created.Add(3 * artifactWeek)
	}
	return ids, expires, nil
}
