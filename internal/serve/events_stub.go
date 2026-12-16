// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package serve

import "net/http"

// This file stands in for events.go until it is merged, which deletes it.

type eventHub struct{}

func newEventHub(Backend) *eventHub { return &eventHub{} }

func (*eventHub) stop() {}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	writeError(w, http.StatusServiceUnavailable, "events are not served yet")
}
