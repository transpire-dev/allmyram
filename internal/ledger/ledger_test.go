// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package ledger

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"allmyram.org/internal/laptopdir"
	"allmyram.org/job"
)

func openLedger(t *testing.T) (*Ledger, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	d, err := laptopdir.Open(filepath.Join(dir, "client.json"))
	if err != nil {
		t.Fatal(err)
	}
	return Open(d), dir
}

func readLines(t *testing.T, path string) [][]byte {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var lines [][]byte
	r := bufio.NewReaderSize(f, 1<<20)
	for {
		b, err := r.ReadBytes('\n')
		if len(b) > 0 {
			lines = append(lines, b)
		}
		if err != nil {
			break
		}
	}
	return lines
}

func TestWeekFile(t *testing.T) {
	pst := time.FixedZone("PST", -8*3600)
	for _, c := range []struct {
		at   time.Time
		want string
	}{
		{time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC), "2026-W51.jsonl"},
		{time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), "2026-W53.jsonl"},
		{time.Date(2026, 12, 13, 23, 30, 0, 0, pst), "2026-W51.jsonl"},
	} {
		if got := weekFile(c.at); got != c.want {
			t.Errorf("weekFile(%v) = %q, want %q", c.at, got, c.want)
		}
	}
}

func TestAppendWritesOneLine(t *testing.T) {
	l, dir := openLedger(t)
	at := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	want := Line{Kind: KindSubmit, Time: at, Key: "k1", Submit: &Submit{
		RepoPath: "/work/alpha", RepoKey: "rk", Snapshot: "snap", Image: "example.org/img",
		Command: []string{"make", "test"}, ClientVersion: "v1",
	}}
	if err := l.Append(want); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "ledger", "2026-W51.jsonl")
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("file mode %v, want 0600", fi.Mode().Perm())
	}
	di, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if di.Mode().Perm() != 0o700 {
		t.Errorf("dir mode %v, want 0700", di.Mode().Perm())
	}
	lines := readLines(t, path)
	if len(lines) != 1 {
		t.Fatalf("%d lines, want 1", len(lines))
	}
	var got Line
	if err := json.Unmarshal(lines[0], &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("round trip\n got %+v\nwant %+v", got, want)
	}
}

func TestAppendSetsZeroTime(t *testing.T) {
	l, dir := openLedger(t)
	l.now = func() time.Time { return time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC) }
	if err := l.Append(Line{Kind: KindStarted, RunID: "r1"}); err != nil {
		t.Fatal(err)
	}
	lines := readLines(t, filepath.Join(dir, "ledger", "2026-W51.jsonl"))
	var got Line
	if err := json.Unmarshal(lines[0], &got); err != nil {
		t.Fatal(err)
	}
	if !got.Time.Equal(l.now()) {
		t.Errorf("time %v, want %v", got.Time, l.now())
	}
}

// Lines are written in UTC, whatever the clock's zone or the caller's time.
func TestAppendWritesUTC(t *testing.T) {
	l, dir := openLedger(t)
	pst := time.FixedZone("PST", -8*3600)
	l.now = func() time.Time { return time.Date(2026, 12, 14, 9, 0, 0, 0, pst) }
	if err := l.Append(Line{Kind: KindStarted, RunID: "r1"}); err != nil {
		t.Fatal(err)
	}
	if err := l.Append(Line{Kind: KindStarted, RunID: "r2", Time: time.Date(2026, 12, 14, 8, 0, 0, 0, pst)}); err != nil {
		t.Fatal(err)
	}
	lines := readLines(t, filepath.Join(dir, "ledger", "2026-W51.jsonl"))
	want := []string{`"time":"2026-12-14T17:00:00Z"`, `"time":"2026-12-14T16:00:00Z"`}
	if len(lines) != len(want) {
		t.Fatalf("%d lines, want %d", len(lines), len(want))
	}
	for i, w := range want {
		if !bytes.Contains(lines[i], []byte(w)) {
			t.Errorf("line %d %s; want %s", i, lines[i], w)
		}
	}
}

// usageJSON is an ended line's usage as the runner's RunUsage wrote it, with
// every field set.
const usageJSON = `{"kind":"ended","time":"2026-12-14T17:00:00Z","run_id":"r1","end":{"state":"Exited","reason":"Completed","exit_code":0,` +
	`"usage":{"memory_peak_bytes":1073741824,"cpu_seconds":12.5,"discarded":{"tmp_peak_bytes":4096,"overlay_peak_bytes":8192,` +
	`"largest":[{"path":"/tmp/x","bytes":4096,"memory":true},{"path":"/var/y","bytes":2048}],"largest_truncated":true}},"from":"client"}}`

// The ledger's usage reads and writes the JSON the runner's usage does.
func TestUsageMatchesTheRunnersJSON(t *testing.T) {
	var l Line
	if err := json.Unmarshal([]byte(usageJSON), &l); err != nil {
		t.Fatal(err)
	}
	want := &Usage{MemoryPeakBytes: 1 << 30, CPUSeconds: 12.5, Discarded: &Discarded{
		TmpPeakBytes: 4096, OverlayPeakBytes: 8192, LargestTruncated: true,
		Largest: []DirUsage{{Path: "/tmp/x", Bytes: 4096, Memory: true}, {Path: "/var/y", Bytes: 2048}},
	}}
	if l.End == nil || !reflect.DeepEqual(l.End.Usage, want) {
		t.Fatalf("usage %+v, want %+v", l.End, want)
	}
	b, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != usageJSON {
		t.Errorf("marshalled\n %s\nwant\n %s", b, usageJSON)
	}
}

func TestSubmitOfLeavesOutEnv(t *testing.T) {
	entry := []string{"/bin/sh"}
	j := job.Job{
		Image:      "example.org/img:1",
		Entrypoint: &entry,
		Command:    []string{"echo", "hi"},
		Env:        map[string]string{"TOKEN": "s3cret"},
		Limits:     job.Limits{MemoryBytes: 1 << 30, CPUMillis: 2000, Pids: 100},
		TimeLimit:  90 * time.Second,
		GPU:        true,
		Services: []job.Service{{Name: "db", Image: "example.org/pg:16",
			Env: map[string]string{"PGPASSWORD": "s3cret"}}},
	}
	s := SubmitOf(j)
	b, err := json.Marshal(Line{Kind: KindSubmit, Submit: s})
	if err != nil {
		t.Fatal(err)
	}
	out := string(b)
	for _, bad := range []string{"s3cret", "TOKEN", "PGPASSWORD"} {
		if strings.Contains(out, bad) {
			t.Errorf("line contains %q: %s", bad, out)
		}
	}
	for _, want := range []string{"example.org/img:1", `"echo"`, `"memory_bytes":1073741824`, `"cpu_millis":2000`,
		`"pids":100`, `"name":"db"`, "example.org/pg:16", `"time_limit_seconds":90`, `"gpu":true`, "/bin/sh"} {
		if !strings.Contains(out, want) {
			t.Errorf("line lacks %q: %s", want, out)
		}
	}
}

// A macOS job has no image and no container limits; its target says what
// it ran in. A Linux job's line has no target, as lines written before
// targets existed do not.
func TestSubmitOfRecordsTheTarget(t *testing.T) {
	mac := SubmitOf(job.Job{Target: job.TargetMacOS, Command: []string{"xcodebuild"}, TimeLimit: time.Minute})
	if mac.Target != job.TargetMacOS {
		t.Errorf("target %q, want %q", mac.Target, job.TargetMacOS)
	}
	b, err := json.Marshal(mac)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"target":"macos"`) {
		t.Errorf("line lacks the target: %s", b)
	}
	linux, err := json.Marshal(SubmitOf(job.Job{Image: "busybox", Command: []string{"true"}}))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(linux), "target") {
		t.Errorf("a Linux job's line has a target: %s", linux)
	}
	var old Submit
	if err := json.Unmarshal([]byte(`{"repo_path":"/r","repo_key":"k","snapshot":"s","image":"busybox","command":["true"],"limits":{"memory_bytes":1,"cpu_millis":1000,"pids":1},"client_version":"v0.1.0"}`), &old); err != nil {
		t.Fatal(err)
	}
	if old.Target != "" || old.Image != "busybox" {
		t.Errorf("an older line reads as target %q image %q", old.Target, old.Image)
	}
}

func TestAppendCapsALongCommand(t *testing.T) {
	l, dir := openLedger(t)
	at := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	huge := strings.Repeat("é", 512<<10) // 1 MiB of two-byte runes
	err := l.Append(Line{Kind: KindSubmit, Time: at, Submit: &Submit{
		Image: "example.org/img", Command: []string{"make", huge},
	}})
	if err != nil {
		t.Fatal(err)
	}
	lines := readLines(t, filepath.Join(dir, "ledger", "2026-W51.jsonl"))
	if len(lines) != 1 {
		t.Fatalf("%d lines, want 1", len(lines))
	}
	if len(lines[0]) > MaxLineBytes {
		t.Errorf("line is %d bytes, cap %d", len(lines[0]), MaxLineBytes)
	}
	var got Line
	if err := json.Unmarshal(lines[0], &got); err != nil {
		t.Fatal(err)
	}
	if !got.Submit.CommandTruncated {
		t.Error("command_truncated not set")
	}
	if len(got.Submit.Command) == 0 || got.Submit.Command[0] != "make" {
		t.Errorf("first argument not kept: %.40v", got.Submit.Command)
	}
	for _, a := range got.Submit.Command {
		if !utf8.ValidString(a) {
			t.Error("argument is not valid UTF-8")
		}
	}
}

func TestAppendCapsOneHugeFirstArgument(t *testing.T) {
	l, dir := openLedger(t)
	at := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	huge := strings.Repeat("é", 512<<10)
	if err := l.Append(Line{Kind: KindSubmit, Time: at, Submit: &Submit{Command: []string{huge, "x"}}}); err != nil {
		t.Fatal(err)
	}
	lines := readLines(t, filepath.Join(dir, "ledger", "2026-W51.jsonl"))
	if len(lines[0]) > MaxLineBytes {
		t.Errorf("line is %d bytes, cap %d", len(lines[0]), MaxLineBytes)
	}
	var got Line
	if err := json.Unmarshal(lines[0], &got); err != nil {
		t.Fatal(err)
	}
	if !got.Submit.CommandTruncated || len(got.Submit.Command) != 1 || !utf8.ValidString(got.Submit.Command[0]) {
		t.Errorf("unexpected command: truncated=%v n=%d", got.Submit.CommandTruncated, len(got.Submit.Command))
	}
}

func TestConcurrentAppendsStayWhole(t *testing.T) {
	_, dir := openLedger(t)
	d, err := laptopdir.Open(filepath.Join(dir, "client.json"))
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	long := strings.Repeat("a", 12<<10)
	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			l := Open(d)
			for i := 0; i < 200; i++ {
				err := l.Append(Line{Kind: KindSubmit, Time: at, Submit: &Submit{Command: []string{long}}})
				if err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()
	lines := readLines(t, filepath.Join(dir, "ledger", "2026-W51.jsonl"))
	if len(lines) != 3200 {
		t.Fatalf("%d lines, want 3200", len(lines))
	}
	for i, b := range lines {
		var l Line
		if err := json.Unmarshal(b, &l); err != nil {
			t.Fatalf("line %d: %v", i, err)
		}
		if l.Submit == nil || !slices.Equal(l.Submit.Command, []string{long}) {
			t.Fatalf("line %d: command is not the one appended", i)
		}
	}
}

func TestAppendRefusesALineLongOutsideTheCommand(t *testing.T) {
	l, dir := openLedger(t)
	entry := []string{strings.Repeat("x", 2*MaxLineBytes)}
	err := l.Append(Line{Kind: KindSubmit, Submit: &Submit{Entrypoint: &entry, Command: []string{"a"}}})
	if !errors.Is(err, ErrLineTooLong) {
		t.Fatalf("err = %v, want ErrLineTooLong", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "ledger")); err == nil {
		t.Error("ledger directory was created for a refused line")
	}
}

func TestAppendRefusesALongLineWithNoCommand(t *testing.T) {
	l, _ := openLedger(t)
	err := l.Append(Line{Kind: KindEnded, Key: strings.Repeat("x", MaxLineBytes)})
	if !errors.Is(err, ErrLineTooLong) {
		t.Fatalf("err = %v, want ErrLineTooLong", err)
	}
}

// appendEnd appends an ended line with detail and returns what was written.
func appendEnd(t *testing.T, l *Ledger, dir string, end *End) (Line, int) {
	t.Helper()
	at := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	if err := l.Append(Line{Kind: KindEnded, Time: at, Key: "k", End: end}); err != nil {
		t.Fatal(err)
	}
	lines := readLines(t, filepath.Join(dir, "ledger", "2026-W51.jsonl"))
	if len(lines) != 1 {
		t.Fatalf("%d lines, want 1", len(lines))
	}
	var got Line
	if err := json.Unmarshal(lines[0], &got); err != nil {
		t.Fatal(err)
	}
	return got, len(lines[0])
}

func TestAppendCapsALongDetail(t *testing.T) {
	l, dir := openLedger(t)
	// Each "<" is six bytes in JSON.
	end := End{State: "failed", Detail: strings.Repeat("<", 64<<10), From: "client"}
	got, n := appendEnd(t, l, dir, &end)
	if n > MaxLineBytes {
		t.Errorf("line is %d bytes, cap %d", n, MaxLineBytes)
	}
	if !got.End.DetailTruncated || len(got.End.Detail) == 0 || len(got.End.Detail) > MaxDetailBytes {
		t.Errorf("truncated=%v detail %d bytes", got.End.DetailTruncated, len(got.End.Detail))
	}
	if len(end.Detail) != 64<<10 || end.DetailTruncated {
		t.Error("the caller's End was changed")
	}
}

func TestAppendKeepsADetailOfTheCap(t *testing.T) {
	l, dir := openLedger(t)
	got, _ := appendEnd(t, l, dir, &End{Detail: strings.Repeat("d", MaxDetailBytes)})
	if got.End.DetailTruncated || len(got.End.Detail) != MaxDetailBytes {
		t.Errorf("truncated=%v detail %d bytes, want it whole", got.End.DetailTruncated, len(got.End.Detail))
	}
}

func TestAppendCutsADetailOnARuneBoundary(t *testing.T) {
	l, dir := openLedger(t)
	// A three-byte rune straddles the cut.
	detail := strings.Repeat("a", MaxDetailBytes-1) + "€€"
	got, _ := appendEnd(t, l, dir, &End{Detail: detail})
	if !got.End.DetailTruncated || !utf8.ValidString(got.End.Detail) || len(got.End.Detail) > MaxDetailBytes {
		t.Errorf("truncated=%v valid=%v len=%d", got.End.DetailTruncated, utf8.ValidString(got.End.Detail), len(got.End.Detail))
	}
	if got.End.Detail != strings.Repeat("a", MaxDetailBytes-1) {
		t.Error("cut is not at the last whole rune")
	}
}

func TestAppendKeepsASubmitWhoseEntrypointLeavesNoRoomForArguments(t *testing.T) {
	l, dir := openLedger(t)
	for pad := 0; pad < 400; pad++ {
		entry := []string{strings.Repeat("x", MaxLineBytes-450+pad)}
		line := Line{Kind: KindSubmit, Time: time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC),
			Submit: &Submit{Entrypoint: &entry, Command: []string{strings.Repeat("c", 100)}}}
		err := l.Append(line)
		bare := line
		bare.Submit = &Submit{Entrypoint: &entry, Command: []string{}, CommandTruncated: true}
		b, _ := json.Marshal(bare)
		whole, _ := json.Marshal(line)
		if fits := len(b) < MaxLineBytes || len(whole) < MaxLineBytes; fits != (err == nil) {
			t.Fatalf("pad %d: whole line %d bytes, bare line %d bytes, Append err = %v", pad, len(whole), len(b), err)
		}
	}
	for _, b := range readLines(t, filepath.Join(dir, "ledger", "2026-W51.jsonl")) {
		if len(b) > MaxLineBytes {
			t.Errorf("line is %d bytes", len(b))
		}
	}
}

func TestSinkEndLineRoundTrips(t *testing.T) {
	l, dir := openLedger(t)
	at := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	want := Line{Kind: KindEnded, Time: at, RunID: "r1", Runner: "alpha", End: &End{
		Reason: "Error", ExitCode: 3, From: FromSink,
		Usage: &Usage{MemoryPeakBytes: 200, CPUSeconds: 1.5},
		Sink: &SinkEnd{
			Created: at.Add(-time.Hour), Finished: at, MemoryLimitBytes: 1 << 30,
			UsedGiBMinutes: 1.25, ReservedGiBMinutes: 2.5, CoreMinutes: 0.75,
		},
	}}
	if err := l.Append(want); err != nil {
		t.Fatal(err)
	}
	lines := readLines(t, filepath.Join(dir, "ledger", "2026-W51.jsonl"))
	if len(lines) != 1 || !bytes.Contains(lines[0], []byte(`"from":"sink"`)) || !bytes.Contains(lines[0], []byte(`"sink":{`)) {
		t.Fatalf("lines = %q", lines)
	}
	got, _, _, err := l.Read(time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Errorf("round trip\n got %+v\nwant %+v", got, want)
	}

	client := Line{Kind: KindEnded, Time: at, RunID: "r2", End: &End{State: "Exited", From: FromClient}}
	if err := l.Append(client); err != nil {
		t.Fatal(err)
	}
	lines = readLines(t, filepath.Join(dir, "ledger", "2026-W51.jsonl"))
	if bytes.Contains(lines[1], []byte(`"sink"`)) {
		t.Errorf("client line has a sink key: %s", lines[1])
	}
}
