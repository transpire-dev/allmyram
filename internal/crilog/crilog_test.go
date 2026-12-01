// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package crilog

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const ts = "2026-11-22T10:00:00.000000001Z"

func writeLog(t *testing.T, lines ...string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "0.log")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func noFollow() bool { return false }

func readAll(t *testing.T, path string, from map[string]int64) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	err := ReadFrames(context.Background(), path, from, noFollow, func(f Frame) error {
		out[f.Stream] = append(out[f.Stream], f.Data...)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestParseCRILine(t *testing.T) {
	stream, partial, content, err := ParseCRILine([]byte(ts + " stdout F hello"))
	if err != nil || stream != "stdout" || partial || string(content) != "hello" {
		t.Fatalf("got %q %v %q %v", stream, partial, content, err)
	}
	stream, partial, content, err = ParseCRILine([]byte(ts + " stderr P a b"))
	if err != nil || stream != "stderr" || !partial || string(content) != "a b" {
		t.Fatalf("got %q %v %q %v", stream, partial, content, err)
	}
	// An empty written line has empty content after the tag.
	_, _, content, err = ParseCRILine([]byte(ts + " stdout F "))
	if err != nil || len(content) != 0 {
		t.Fatalf("empty content: %q %v", content, err)
	}
	for _, bad := range []string{"", "garbage", ts + " stdout", ts + " sideways F x", ts + " stdout X x", "notatime stdout F x"} {
		if _, _, _, err := ParseCRILine([]byte(bad)); err == nil {
			t.Errorf("%q: expected error", bad)
		}
	}
}

func TestFramesReassemblePartials(t *testing.T) {
	p := writeLog(t, ts+" stdout P ab", ts+" stdout F c", ts+" stderr F e")
	got := readAll(t, p, nil)
	if string(got["stdout"]) != "abc\n" || string(got["stderr"]) != "e\n" {
		t.Fatalf("got %q", got)
	}
	// Output with no trailing newline ends in P lines and yields exactly the written bytes.
	p = writeLog(t, ts+" stdout F line", ts+" stdout P tail")
	got = readAll(t, p, nil)
	if string(got["stdout"]) != "line\ntail" {
		t.Fatalf("got %q", got["stdout"])
	}
}

// firstBytes returns the first n stdout bytes by aborting the stream once enough have arrived.
func firstBytes(t *testing.T, path string, n int) []byte {
	t.Helper()
	var out []byte
	if n == 0 {
		return nil
	}
	enough := errors.New("enough")
	err := ReadFrames(context.Background(), path, nil, noFollow, func(f Frame) error {
		out = append(out, f.Data...)
		if len(out) >= n {
			return enough
		}
		return nil
	})
	if err != nil && !errors.Is(err, enough) {
		t.Fatal(err)
	}
	return out[:n]
}

func TestFramesFromOffsets(t *testing.T) {
	p := writeLog(t, ts+" stdout P ab", ts+" stdout F cd", ts+" stdout F efg")
	full := readAll(t, p, nil)["stdout"]
	if string(full) != "abcd\nefg\n" {
		t.Fatalf("full %q", full)
	}
	if got := readAll(t, p, map[string]int64{"stdout": 2})["stdout"]; string(got) != "cd\nefg\n" {
		t.Fatalf("from 2: %q", got)
	}
	// Reattach guarantee: a read up to any split plus a read from it equals one full read.
	for split := 0; split <= len(full); split++ {
		head := firstBytes(t, p, split)
		tail := readAll(t, p, map[string]int64{"stdout": int64(split)})["stdout"]
		joined := append(append([]byte{}, head...), tail...)
		if !bytes.Equal(joined, full) {
			t.Fatalf("split %d: %q + %q != %q", split, head, tail, full)
		}
	}
	// A frame carries the offset of its first byte.
	var offs []int64
	err := ReadFrames(context.Background(), p, map[string]int64{"stdout": 3}, noFollow, func(f Frame) error {
		offs = append(offs, f.Offset)
		return nil
	})
	if err != nil || len(offs) == 0 || offs[0] != 3 {
		t.Fatalf("offsets %v err %v", offs, err)
	}
}

// Offsets are per stream: resuming stdout at one point and stderr at another
// from an interleaved log yields exactly each stream's remainder, and an
// offset at or beyond a stream's end yields nothing rather than an error.
func TestFramesFromOffsetsPerStream(t *testing.T) {
	p := writeLog(t,
		ts+" stdout P ab", ts+" stderr F xyz", ts+" stdout F cd",
		ts+" stderr P pq", ts+" stderr F r", ts+" stdout F efg")
	full := readAll(t, p, nil)
	if string(full["stdout"]) != "abcd\nefg\n" || string(full["stderr"]) != "xyz\npqr\n" {
		t.Fatalf("full %q", full)
	}
	for so := 0; so <= len(full["stdout"]); so++ {
		for se := 0; se <= len(full["stderr"]); se++ {
			got := readAll(t, p, map[string]int64{"stdout": int64(so), "stderr": int64(se)})
			if !bytes.Equal(got["stdout"], full["stdout"][so:]) || !bytes.Equal(got["stderr"], full["stderr"][se:]) {
				t.Fatalf("from stdout %d stderr %d: got %q", so, se, got)
			}
		}
	}
	past := map[string]int64{"stdout": int64(len(full["stdout"])) + 100, "stderr": int64(len(full["stderr"])) + 1}
	if got := readAll(t, p, past); len(got) != 0 {
		t.Fatalf("offsets past the end: got %q", got)
	}
}

func TestFramesFollowPicksUpAppendedLines(t *testing.T) {
	p := writeLog(t, ts+" stdout F one")
	appendTo := func(s string) {
		f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.WriteString(s); err != nil {
			t.Fatal(err)
		}
	}
	polls := 0
	var got []byte
	err := ReadFrames(context.Background(), p, nil, func() bool {
		polls++
		switch polls {
		case 1:
			appendTo(ts + " stdout F tw") // a torn line: no newline yet
		case 2:
			appendTo("o\n")
		}
		return polls < 3
	}, func(f Frame) error {
		got = append(got, f.Data...)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "one\ntwo\n" {
		t.Fatalf("got %q", got)
	}
}

func TestFramesCancelled(t *testing.T) {
	p := writeLog(t, ts+" stdout F one")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := ReadFrames(ctx, p, nil, func() bool { return true }, func(Frame) error { return nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
}

func TestFramesMalformedLine(t *testing.T) {
	p := writeLog(t, ts+" stdout F ok", "garbage")
	err := ReadFrames(context.Background(), p, nil, noFollow, func(Frame) error { return nil })
	if err == nil {
		t.Fatal("expected parse error")
	}
}

func TestFramesBoundedMemory(t *testing.T) {
	if testing.Short() {
		t.Skip("writes a 200 MiB log")
	}
	p := filepath.Join(t.TempDir(), "big.log")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	line := []byte(ts + " stdout F " + strings.Repeat("x", 1013) + "\n")
	chunk := bytes.Repeat(line, 1024)
	const total = 200 << 20
	for written := 0; written < total; {
		n, err := f.Write(chunk)
		if err != nil {
			t.Fatal(err)
		}
		written += n
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	runtime.GC()
	var peak uint64
	var count, frames int64
	var ms runtime.MemStats
	err = ReadFrames(context.Background(), p, nil, noFollow, func(fr Frame) error {
		count += int64(len(fr.Data))
		frames++
		if frames%4096 == 0 {
			runtime.ReadMemStats(&ms)
			peak = max(peak, ms.HeapInuse)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if count < 150<<20 {
		t.Fatalf("streamed only %d bytes", count)
	}
	if peak > 32<<20 {
		t.Fatalf("HeapInuse peaked at %d MiB", peak>>20)
	}
}

func TestFramesTruncatedFinalLine(t *testing.T) {
	p := filepath.Join(t.TempDir(), "0.log")
	if err := os.WriteFile(p, []byte(ts+" stdout F one\n"+ts+" stdout F tor"), 0o644); err != nil {
		t.Fatal(err)
	}
	var got []byte
	err := ReadFrames(context.Background(), p, nil, noFollow, func(f Frame) error {
		got = append(got, f.Data...)
		return nil
	})
	if !errors.Is(err, ErrTruncatedFinalLine) {
		t.Fatalf("want ErrTruncatedFinalLine, got %v", err)
	}
	if string(got) != "one\n" {
		t.Fatalf("frames before the torn line: %q", got)
	}
}

// lineOfLen builds a CRI line that is n bytes long including its newline.
func lineOfLen(n int) string {
	prefix := ts + " stdout F "
	return prefix + strings.Repeat("x", n-len(prefix)-1) + "\n"
}

func TestFramesLineLimit(t *testing.T) {
	t.Run("exactly the limit including newline is accepted", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "0.log")
		if err := os.WriteFile(p, []byte(lineOfLen(maxLine)), 0o644); err != nil {
			t.Fatal(err)
		}
		got := readAll(t, p, nil)["stdout"]
		if len(got) != maxLine-len(ts+" stdout F ") {
			t.Fatalf("got %d bytes", len(got))
		}
	})
	t.Run("one byte over is a hard error and keeps earlier frames", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "0.log")
		if err := os.WriteFile(p, []byte(ts+" stdout F ok\n"+lineOfLen(maxLine+1)), 0o644); err != nil {
			t.Fatal(err)
		}
		var got []byte
		err := ReadFrames(context.Background(), p, nil, noFollow, func(f Frame) error {
			got = append(got, f.Data...)
			return nil
		})
		if err == nil || errors.Is(err, ErrTruncatedFinalLine) {
			t.Fatalf("want line-limit error, got %v", err)
		}
		if string(got) != "ok\n" {
			t.Fatalf("earlier frames: %q", got)
		}
	})
	t.Run("over-limit line growing across follow polls", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "0.log")
		big := lineOfLen(maxLine + 1)
		if err := os.WriteFile(p, []byte(big[:maxLine/2]), 0o644); err != nil {
			t.Fatal(err)
		}
		polls := 0
		err := ReadFrames(context.Background(), p, nil, func() bool {
			polls++
			f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if polls == 1 {
				f.WriteString(big[maxLine/2 : maxLine])
			} else {
				f.WriteString(big[maxLine:])
			}
			return polls < 5
		}, func(Frame) error { return nil })
		if err == nil || errors.Is(err, ErrTruncatedFinalLine) {
			t.Fatalf("want line-limit error, got %v", err)
		}
		if polls > 3 {
			t.Fatalf("limit not enforced promptly: %d polls", polls)
		}
	})
}

// ReadFramesFlushing calls flush each time the read reaches the end of what
// the file holds, before it polls for more and before it returns.
func TestFramesFlushAtEnd(t *testing.T) {
	p := writeLog(t, ts+" stdout F one", ts+" stdout F two", ts+" stderr F three")
	var events []string
	polls := 0
	err := ReadFramesFlushing(context.Background(), p, nil, func() bool {
		polls++
		if polls == 1 {
			f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if _, err := f.WriteString(ts + " stdout F four\n" + ts + " stdout F fi"); err != nil {
				t.Fatal(err)
			}
		}
		if polls == 2 {
			f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if _, err := f.WriteString("ve\n"); err != nil {
				t.Fatal(err)
			}
		}
		return polls < 3
	}, func(f Frame) error {
		events = append(events, strings.TrimSuffix(string(f.Data), "\n"))
		return nil
	}, func() error {
		events = append(events, "flush")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// The torn line "fi" waits for its newline; the last flush comes from
	// the final read after follow said stop.
	want := "one two three flush four flush five flush flush"
	if got := strings.Join(events, " "); got != want {
		t.Fatalf("events = %q, want %q", got, want)
	}
}

// A flush that fails ends the read with its error, and output that ends in
// an unfinished line is flushed before the read reports it.
func TestFramesFlushErrors(t *testing.T) {
	p := writeLog(t, ts+" stdout F one")
	boom := errors.New("boom")
	err := ReadFramesFlushing(context.Background(), p, nil, noFollow, func(Frame) error { return nil }, func() error { return boom })
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the flush's", err)
	}

	p = filepath.Join(t.TempDir(), "0.log")
	if err := os.WriteFile(p, []byte(ts+" stdout F one\n"+ts+" stdout F cut"), 0o644); err != nil {
		t.Fatal(err)
	}
	flushes := 0
	err = ReadFramesFlushing(context.Background(), p, nil, noFollow, func(Frame) error { return nil }, func() error { flushes++; return nil })
	if !errors.Is(err, ErrTruncatedFinalLine) || flushes == 0 {
		t.Fatalf("err = %v after %d flushes, want ErrTruncatedFinalLine after a flush", err, flushes)
	}
}
