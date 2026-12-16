// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package serve

import (
	"bytes"
	"encoding/json"
	"os"
	"regexp"
	"testing"

	"allmyram.org/internal/hoard"
	"allmyram.org/internal/sinkquery"
)

// exampleBlock is a JSON example in a fenced block of the reference page.
var exampleBlock = regexp.MustCompile("(?ms)^[ \t]*```json[ \t]*\n(.*?)\n[ \t]*```")

// Every JSON example in docs/reference/serve-api.md is one of the shapes
// serve sends, exactly as the Go types write it: decoded with no field
// left over and written again, it is the same bytes.
func TestReferenceExamplesAreWhatServeSends(t *testing.T) {
	page, err := os.ReadFile("../../docs/reference/serve-api.md")
	if err != nil {
		t.Fatal(err)
	}
	blocks := exampleBlock.FindAllSubmatch(page, -1)
	seen := map[string]bool{}
	for _, b := range blocks {
		example := bytes.TrimSpace(b[1])
		var keys map[string]json.RawMessage
		if err := json.Unmarshal(example, &keys); err != nil {
			t.Errorf("example %s is not a JSON object: %v", example, err)
			continue
		}
		var v any
		switch {
		case keys["listen"] != nil:
			v = &Ready{}
		case keys["error"] != nil && keys["type"] == nil:
			v = &ErrorBody{}
		case keys["cancelled"] != nil:
			v = &CancelAnswer{}
		case keys["frames"] != nil:
			v = &OutputAnswer{}
		case keys["run"] != nil && keys["type"] == nil:
			v = &RunAnswer{}
		case keys["runs"] != nil:
			v = &hoard.RunList{}
		case keys["verdict"] != nil:
			v = &hoard.Health{}
		case keys["type"] != nil:
			v = &hoard.Event{}
		default:
			t.Errorf("example %s is no shape serve sends", example)
			continue
		}
		dec := json.NewDecoder(bytes.NewReader(example))
		dec.DisallowUnknownFields()
		if err := dec.Decode(v); err != nil {
			t.Errorf("example %s does not decode as %T: %v", example, v, err)
			continue
		}
		if e, ok := v.(*hoard.Event); ok {
			// What each type must carry, which omitempty would let an
			// example drop and still be written back the same. serve's own
			// disconnected, when its watch stops, may have no sink.
			if (e.Type == "snapshot" && e.Health == nil) || (e.Type == "runner" && e.Runner == nil) ||
				(e.Type == "run" && (e.Run == nil || e.Run.Key == "" && e.Run.RunID == "")) ||
				(e.Type == "disconnected" && (e.Error == "" || e.Error == hoard.ErrNoSink.Error() && e.Sink == nil)) {
				t.Errorf("example %s lacks what a %s event carries", example, e.Type)
			}
		}
		again, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(again, example) {
			t.Errorf("example\n %s\nis written by %T as\n %s", example, v, again)
		}
		if out, ok := v.(*OutputAnswer); ok {
			// A frame is the sink's output row: its own fields, its time
			// whole nanoseconds, and no more of its own.
			for _, frame := range out.Frames {
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(frame, &fields); err != nil {
					t.Fatal(err)
				}
				dec := json.NewDecoder(bytes.NewReader(frame))
				dec.DisallowUnknownFields()
				var row sinkquery.OutputFrame
				err := dec.Decode(&row)
				// Written back as the sink writes a row, less more, it is
				// the same: every field there, the time an integer.
				var want map[string]json.RawMessage
				if err == nil {
					b, _ := json.Marshal(row)
					err = json.Unmarshal(b, &want)
					delete(want, "more")
				}
				if _, more := fields["more"]; err != nil || more || mustJSON(t, fields) != mustJSON(t, want) {
					t.Errorf("frame %s is not the sink's row without more: %v", frame, err)
				}
			}
		}
		seen[jsonTypeName(v)] = true
	}
	for _, want := range []string{"Ready", "ErrorBody", "CancelAnswer", "Output", "RunAnswer", "RunList", "Health", "Event"} {
		if !seen[want] {
			t.Errorf("the reference has no example of %s", want)
		}
	}
}

func jsonTypeName(v any) string {
	switch v.(type) {
	case *Ready:
		return "Ready"
	case *ErrorBody:
		return "ErrorBody"
	case *CancelAnswer:
		return "CancelAnswer"
	case *OutputAnswer:
		return "Output"
	case *RunAnswer:
		return "RunAnswer"
	case *hoard.RunList:
		return "RunList"
	case *hoard.Health:
		return "Health"
	case *hoard.Event:
		return "Event"
	}
	return ""
}
