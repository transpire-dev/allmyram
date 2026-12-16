// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hoard

import (
	"bytes"
	"encoding/json"
	"os"
	"regexp"
	"testing"
)

// exampleBlock is a JSON example in a fenced block of a reference page.
var exampleBlock = regexp.MustCompile("(?ms)^[ \t]*```json[ \t]*\n(.*?)\n[ \t]*```")

// Every line of the event examples in docs/reference/hoard-json.md is an
// Event exactly as watch writes it: decoded with no field left over and
// written again, it is the same bytes. The Mac app's HoardKit reads the
// same lines.
func TestHoardJSONEventExamplesAreWhatWatchWrites(t *testing.T) {
	page, err := os.ReadFile("../../docs/reference/hoard-json.md")
	if err != nil {
		t.Fatal(err)
	}
	types := map[string]bool{}
	for _, b := range exampleBlock.FindAllSubmatch(page, -1) {
		for _, line := range bytes.Split(bytes.TrimSpace(b[1]), []byte("\n")) {
			dec := json.NewDecoder(bytes.NewReader(line))
			dec.DisallowUnknownFields()
			var e Event
			if err := dec.Decode(&e); err != nil {
				t.Errorf("example %s does not decode as an Event: %v", line, err)
				continue
			}
			// What each type must carry, which omitempty would let an
			// example drop and still be written back the same.
			var lacks string
			switch e.Type {
			case "snapshot":
				if e.Health == nil {
					lacks = "health"
				}
			case "runner":
				if e.Runner == nil {
					lacks = "runner"
				}
			case "run":
				if e.Run == nil || (e.Run.Key == "" && e.Run.RunID == "") {
					lacks = "a run with a key or a run ID"
				}
			case "disconnected":
				if e.Error == "" || e.Sink == nil {
					lacks = "error and sink"
				}
			}
			if lacks != "" {
				t.Errorf("example %s lacks %s", line, lacks)
			}
			again, err := json.Marshal(e)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(again, line) {
				t.Errorf("example\n %s\nis written as\n %s", line, again)
			}
			types[e.Type] = true
		}
	}
	for _, want := range []string{"snapshot", "runner", "run", "disconnected", "connected"} {
		if !types[want] {
			t.Errorf("hoard-json.md has no example of a %s event", want)
		}
	}
}
