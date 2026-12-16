// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package serve

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"allmyram.org/internal/hoard"
	"allmyram.org/internal/ledger"
)

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The small answers have the contract's shapes.
func TestWireShapes(t *testing.T) {
	for _, c := range []struct {
		v    any
		want string
	}{
		{Ready{Listen: "127.0.0.1:49152", Token: "dG9rZW4", Version: "v0.1.0"}, `{"listen":"127.0.0.1:49152","token":"dG9rZW4","version":"v0.1.0"}`},
		{ErrorBody{Error: "no such run"}, `{"error":"no such run"}`},
		{CancelAnswer{Cancelled: true}, `{"cancelled":true}`},
		{OutputAnswer{Frames: []json.RawMessage{json.RawMessage(`{"stream":"stdout"}`)}, More: true}, `{"frames":[{"stream":"stdout"}],"more":true}`},
		{RunAnswer{Run: hoard.Run{Run: ledger.Run{Key: "k1", State: ledger.StateNoReply}}, Sink: hoard.SinkStatus{Skipped: "the laptop has no sink"}},
			`{"run":{"key":"k1","state":"no_reply"},"sink":{"asked":false,"answered":false,"day_key_busy":false,"skipped":"the laptop has no sink"}}`},
	} {
		if got := mustJSON(t, c.v); got != c.want {
			t.Errorf("%T marshals to\n %s\nwant %s", c.v, got, c.want)
		}
	}
}

// The WebSocket library upgrades a request over HTTP/1.1 and carries a text
// message each way.
func TestWebSocketEcho(t *testing.T) {
	// The handler outlives the hijacked request, and httptest does not wait
	// for it: it reports here, and the test waits for its report.
	handled := make(chan error, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handled <- func() error {
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				return fmt.Errorf("accept: %w", err)
			}
			defer c.CloseNow()
			typ, msg, err := c.Read(r.Context())
			if err != nil {
				return fmt.Errorf("server read: %w", err)
			}
			if err := c.Write(r.Context(), typ, msg); err != nil {
				return fmt.Errorf("server write: %w", err)
			}
			return c.Close(websocket.StatusNormalClosure, "")
		}()
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		c.CloseNow()
		select {
		case err := <-handled:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("the handler did not return within 5s of the client closing")
		}
	}()
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Errorf("status %d; want 101", resp.StatusCode)
	}
	if err := c.Write(ctx, websocket.MessageText, []byte(`{"type":"connected"}`)); err != nil {
		t.Fatal(err)
	}
	typ, msg, err := c.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if typ != websocket.MessageText || string(msg) != `{"type":"connected"}` {
		t.Errorf("echo = %v %q; want the text message back", typ, msg)
	}
	if _, _, err := c.Read(ctx); websocket.CloseStatus(err) != websocket.StatusNormalClosure {
		t.Errorf("after the echo: %v; want a normal close", err)
	}
}
