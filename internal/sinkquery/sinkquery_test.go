// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package sinkquery

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"
)

const (
	id1 = "r-0000000000000001"
	id2 = "r-0000000000000002"
)

// accepted is every accepted form of TestParse: the words after "query",
// standard input, and the Request they give.
var accepted = []struct {
	args  []string
	stdin string
	want  Request
}{
	{[]string{"runners"}, "", Request{Name: Runners}},
	{[]string{"active"}, "", Request{Name: Active}},
	{[]string{"runs"}, id1 + "\n\n" + id2 + "\n" + id1 + "\n", Request{Name: Runs, RunIDs: []string{id1, id2}}},
	{[]string{"runs"}, "", Request{Name: Runs}},
	{[]string{"runs", "48"}, id1 + "\n", Request{Name: Runs, RunIDs: []string{id1}, Hours: 48}},
	{[]string{"usage", "24"}, "", Request{Name: Usage, Hours: 24}},
	{[]string{"output", id1}, "", Request{Name: Output, RunIDs: []string{id1}}},
	{[]string{"output", id1, "10", "20"}, "", Request{Name: Output, RunIDs: []string{id1}, StdoutOffset: 10, StderrOffset: 20}},
	{[]string{"output", id1, "10", "20", "48"}, "", Request{Name: Output, RunIDs: []string{id1}, StdoutOffset: 10, StderrOffset: 20, Hours: 48}},
}

func TestParse(t *testing.T) {
	for _, tc := range accepted {
		got, err := Parse(tc.args, strings.NewReader(tc.stdin))
		if err != nil {
			t.Errorf("Parse(%q, %q): %v", tc.args, tc.stdin, err)
			continue
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("Parse(%q, %q) = %+v; want %+v", tc.args, tc.stdin, got, tc.want)
		}
	}
}

// manyIDs is n distinct valid run IDs, one per line.
func manyIDs(n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "r-%016x\n", i)
	}
	return b.String()
}

func TestParseRefuses(t *testing.T) {
	for _, tc := range []struct {
		args  []string
		stdin string
	}{
		{nil, ""},
		{[]string{"nope"}, ""},
		{[]string{"runners", "x"}, ""},
		{[]string{"usage"}, ""},
		{[]string{"usage", "abc"}, ""},
		{[]string{"usage", "0"}, ""},
		{[]string{"usage", "8761"}, ""},
		{[]string{"usage", "24", "x"}, ""},
		{[]string{"runs", "-1"}, ""},
		{[]string{"runs"}, "r-123\n"},
		{[]string{"runs"}, id1 + "'; select 1\n"},
		{[]string{"runs"}, manyIDs(501)},
		{[]string{"runs"}, manyIDs(500) + id1 + "\n"}, // 501 lines, one repeated
		{[]string{"output"}, ""},
		{[]string{"output", "R-0000000000000001"}, ""},
		{[]string{"output", id1, "5"}, ""},
		{[]string{"output", id1, "-1", "0"}, ""},
	} {
		_, err := Parse(tc.args, strings.NewReader(tc.stdin))
		if err == nil {
			t.Errorf("Parse(%q, %.40q) accepted it", tc.args, tc.stdin)
			continue
		}
		if msg := err.Error(); !strings.HasPrefix(msg, "query: ") || strings.Contains(msg, "\n") {
			t.Errorf("Parse(%q, %.40q) = %q; want one line starting \"query: \"", tc.args, tc.stdin, msg)
		}
	}
}

// countingReader counts the bytes read through it.
type countingReader struct {
	r io.Reader
	n int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

func TestParseReadsNoMoreThanItNeeds(t *testing.T) {
	flood := manyIDs((10 << 20) / 19) // 19 bytes a line: 10 MiB
	cr := &countingReader{r: strings.NewReader(flood)}
	_, err := Parse([]string{"runs"}, cr)
	if err == nil || !strings.Contains(err.Error(), "500") {
		t.Errorf("Parse(runs, 10 MiB) = %v; want the too-many-IDs error", err)
	}
	if cr.n >= 64<<10 {
		t.Errorf("Parse read %d bytes of the flood; want less than 64 KiB", cr.n)
	}

	cr = &countingReader{r: strings.NewReader(id1 + "\n")}
	if _, err := Parse([]string{"runners"}, cr); err != nil {
		t.Fatal(err)
	}
	if cr.n != 0 {
		t.Errorf("Parse(runners) read %d bytes of stdin; want none", cr.n)
	}
}

func TestArgsAndStdinRoundTrip(t *testing.T) {
	for _, tc := range accepted {
		r := tc.want
		got, err := Parse(r.Args(), bytes.NewReader(r.Stdin()))
		if err != nil {
			t.Errorf("Parse(%q, %q): %v", r.Args(), r.Stdin(), err)
			continue
		}
		if !reflect.DeepEqual(got, r) {
			t.Errorf("round trip of %+v gave %+v", r, got)
		}
	}
}

func TestValidateMatchesParse(t *testing.T) {
	for _, r := range []Request{
		{Name: Runs, RunIDs: []string{"r-123"}},
		{Name: Output, RunIDs: []string{"R-0000000000000001"}},
		{Name: Runs, RunIDs: strings.Fields(manyIDs(501))},
		{Name: Output, RunIDs: []string{id1}, StdoutOffset: -1},
		{Name: Output, RunIDs: []string{id1}, StderrOffset: -1},
		{Name: "nope"},
		{Name: Usage, Hours: 9000},
		{Name: Runs, Hours: 9000},
	} {
		if err := r.Validate(); err == nil {
			t.Errorf("Validate(%.80v) accepted it", r)
		}
	}
	for _, tc := range accepted {
		if err := tc.want.Validate(); err != nil {
			t.Errorf("Validate(%+v): %v", tc.want, err)
		}
	}
}

func TestTimeRoundTrip(t *testing.T) {
	at := time.Date(2026, 12, 14, 22, 2, 0, 123456789, time.UTC).In(time.FixedZone("odd", 5*3600))
	b, err := json.Marshal(Time{at})
	if err != nil || string(b) != "1797285720123456789" {
		t.Fatalf("Marshal = %s, %v; want 1797285720123456789", b, err)
	}
	var back Time
	if err := json.Unmarshal(b, &back); err != nil || !back.Equal(at) || back.Location() != time.UTC {
		t.Errorf("Unmarshal = %v, %v; want %v in UTC", back, err, at)
	}
}

func TestDecode(t *testing.T) {
	rows := `{"runner":"alpha","run_id":"r-0000000000000001","reason":"exited","exit_code":0,"created":null,"finished":1797285720123456789,"tmp_peak_bytes":null,"new_column":1}
{"runner":"bravo","run_id":"r-0000000000000002","reason":"killed","exit_code":137,"tmp_peak_bytes":4096}
`
	got, err := Decode[RunEnd]([]byte(rows))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("Decode gave %d rows; want 2", len(got))
	}
	if got[0].Runner != "alpha" || got[0].RunID != id1 || got[1].ExitCode != 137 {
		t.Errorf("Decode = %+v", got)
	}
	if got[0].TmpPeakBytes != nil {
		t.Errorf("null tmp_peak_bytes decoded to %d; want nil", *got[0].TmpPeakBytes)
	}
	if got[1].TmpPeakBytes == nil || *got[1].TmpPeakBytes != 4096 {
		t.Errorf("tmp_peak_bytes = %v; want 4096", got[1].TmpPeakBytes)
	}
	want := time.Date(2026, 12, 14, 22, 2, 0, 123456789, time.UTC)
	if got[0].Finished == nil || !got[0].Finished.Equal(want) || got[0].Finished.Location() != time.UTC {
		t.Errorf("finished = %v; want %v", got[0].Finished, want)
	}
	if got[0].Created != nil || got[1].Finished != nil {
		t.Errorf("null and missing times decoded to %v and %v; want nil", got[0].Created, got[1].Finished)
	}
	if _, err := Decode[RunEnd]([]byte(`{"finished":"2026-12-14T22:02:00.123456Z"}` + "\n")); err == nil {
		t.Error("Decode of a time in text gave no error; the sink sends nanoseconds")
	}

	none, err := Decode[RunEnd](nil)
	if err != nil || len(none) != 0 {
		t.Errorf("Decode(empty) = %v, %v; want no rows and no error", none, err)
	}
	if _, err := Decode[RunEnd]([]byte("not json\n")); err == nil {
		t.Error("Decode(not json) gave no error")
	}
}
