// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"allmyram.org/internal/hoard"
)

// hoardNow is the laptop's clock in the hoard tests: midday, so an hour
// either side is the same day.
var hoardNow = time.Date(2026, 12, 15, 12, 0, 0, 0, time.Local)

// testHealth has an up runner with two runs in flight, a quiet runner last
// seen today, one never seen, a lost runner with one run in flight, and a
// sink that answered.
func testHealth() hoard.Health {
	upBeat, quietBeat, lostBeat := hoardNow.Add(-10*time.Second), hoardNow.Add(-90*time.Minute), hoardNow.Add(-20*time.Minute)
	cert := func(d time.Duration) hoard.Cert {
		t := hoardNow.Add(d)
		days := int(d / (24 * time.Hour))
		return hoard.Cert{Expires: &hoard.Time{Time: t}, DaysLeft: &days}
	}
	return hoard.Health{
		Time: hoard.Time{Time: hoardNow},
		Runners: []hoard.RunnerHealth{
			{Name: "alpha", State: hoard.RunnerUp, LastHeartbeat: &hoard.Time{Time: upBeat}, AgeSeconds: ptr(10.0), HoardableBytes: ptr(int64(44_238_372_864)), AvailableForJobsBytes: ptr(int64(12 << 30)),
				ActiveRuns: []hoard.ActiveRun{{RunID: "r-00000000000000a1"}, {RunID: "r-00000000000000a2"}}, HostCert: cert(30 * 24 * time.Hour)},
			{Name: "bravo", State: hoard.RunnerQuiet, LastHeartbeat: &hoard.Time{Time: quietBeat}, AgeSeconds: ptr(5400.0), ActiveRuns: []hoard.ActiveRun{}, HostCert: cert(29 * 24 * time.Hour)},
			{Name: "charlie", State: hoard.RunnerQuiet, ActiveRuns: []hoard.ActiveRun{}},
			{Name: "delta", State: hoard.RunnerLost, LastHeartbeat: &hoard.Time{Time: lostBeat}, AgeSeconds: ptr(1200.0),
				ActiveRuns: []hoard.ActiveRun{{RunID: "r-00000000000000d1"}}, HostCert: cert(28 * 24 * time.Hour)},
		},
		Sink: hoard.SinkHealth{
			SinkStatus: hoard.SinkStatus{Name: "collector", Asked: true, Answered: true},
			HostCert:   cert(80*24*time.Hour + 2*time.Hour),
		},
		Laptop: hoard.LaptopHealth{DayKey: cert(9*time.Hour + 12*time.Minute), ClientCert: cert(9*time.Hour + 12*time.Minute)},
	}
}

// hoardLines prints h as a table and returns its lines, by their first word.
func hoardLines(t *testing.T, h hoard.Health) (map[string]string, string) {
	t.Helper()
	var out bytes.Buffer
	if code := printHoard(&out, h, false, hoardNow); code != 0 {
		t.Fatalf("code %d", code)
	}
	lines := map[string]string{}
	for _, l := range strings.Split(strings.TrimRight(out.String(), "\n"), "\n") {
		first, _, _ := strings.Cut(l, " ")
		lines[first] = l
	}
	return lines, out.String()
}

func TestPrintHoardTable(t *testing.T) {
	t.Parallel()
	lines, out := hoardLines(t, testHealth())
	if f := strings.Fields(lines["RUNNER"]); strings.Join(f, " ") != "RUNNER STATE HEARTBEAT HOARDABLE TOTAL RUNS HOST CERT" {
		t.Errorf("header %q", lines["RUNNER"])
	}
	at := func(d time.Duration) string { return hoardNow.Add(d).Format("15:04") }
	for name, want := range map[string][]string{
		"alpha":   {" up ", hoardNow.Add(-10 * time.Second).Format("15:04:05"), "2 running", "ends "},
		"bravo":   {" quiet ", "asleep or off, last seen " + at(-90*time.Minute) + " ", "ends "},
		"charlie": {" quiet ", "asleep or off, not seen in 7 days", "not seen yet"},
		"delta":   {" lost ", "last seen " + at(-20*time.Minute) + " ", "1 unknown since " + at(-20*time.Minute)},
		"sink":    {"sink collector: answered; host certificate " + describeExpiry(hoardNow.Add(80*24*time.Hour+2*time.Hour), hoardNow)},
		"laptop:": {"laptop: day key " + describeExpiry(hoardNow.Add(9*time.Hour+12*time.Minute), hoardNow) + "; client certificate " + describeExpiry(hoardNow.Add(9*time.Hour+12*time.Minute), hoardNow)},
	} {
		for _, w := range want {
			if !strings.Contains(lines[name], w) {
				t.Errorf("line %q lacks %q\n%s", lines[name], w, out)
			}
		}
	}
	// What is left for new jobs, then the total the runner lends.
	if f := strings.Fields(lines["alpha"]); len(f) < 7 || strings.Join(f[3:7], " ") != "12.0 GiB 41.2 GiB" {
		t.Errorf("alpha's line %q; want 12.0 GiB hoardable and 41.2 GiB total", lines["alpha"])
	}
	if strings.Contains(lines["delta"], "asleep") {
		t.Errorf("a lost runner is not asleep: %q", lines["delta"])
	}
}

// The verdict and its problems come first, before the table.
func TestPrintHoardProblemsFirst(t *testing.T) {
	t.Parallel()
	h := testHealth()
	h.Verdict = hoard.VerdictWrong
	h.Problems = []hoard.Problem{
		{Level: hoard.VerdictWrong, Text: "delta is lost, with 1 run in flight when last seen 11:40 UTC"},
		{Level: hoard.VerdictAttention, Text: "alpha's certificate expires in 3 days"},
	}
	_, out := hoardLines(t, h)
	want := "hoard: wrong\n  wrong: delta is lost, with 1 run in flight when last seen 11:40 UTC\n  attention: alpha's certificate expires in 3 days\nRUNNER"
	if !strings.HasPrefix(out, want) {
		t.Errorf("output starts\n%s\nwant it to start\n%s", out, want)
	}

	h.Verdict, h.Problems = hoard.VerdictOK, []hoard.Problem{}
	if _, out = hoardLines(t, h); !strings.HasPrefix(out, "hoard: ok\nRUNNER") {
		t.Errorf("output starts\n%s\nwant hoard: ok, then the table", out)
	}
}

// A runner older than available_for_jobs_bytes gives only its total: the
// HOARDABLE column says nothing rather than show the total as what is left.
func TestPrintHoardOlderRunner(t *testing.T) {
	t.Parallel()
	h := testHealth()
	h.Runners[0].AvailableForJobsBytes = nil
	lines, _ := hoardLines(t, h)
	if f := strings.Fields(lines["alpha"]); len(f) < 6 || f[3] != "-" || f[4]+" "+f[5] != "41.2 GiB" {
		t.Errorf("line %q; want - for hoardable and 41.2 GiB total", lines["alpha"])
	}
}

func TestPrintHoardQuietRunnerSeenOnAnotherDay(t *testing.T) {
	t.Parallel()
	h := testHealth()
	before := hoardNow.Add(-36 * time.Hour)
	h.Runners[1].LastHeartbeat = &hoard.Time{Time: before}
	lines, _ := hoardLines(t, h)
	if want := "asleep or off, last seen " + before.Format("2006-01-02 15:04"); !strings.Contains(lines["bravo"], want) {
		t.Errorf("line %q lacks %q", lines["bravo"], want)
	}
}

func TestPrintHoardWhenTheSinkDidNotAnswer(t *testing.T) {
	t.Parallel()
	h := testHealth()
	for i := range h.Runners {
		r := &h.Runners[i]
		r.State, r.LastHeartbeat, r.AgeSeconds, r.HoardableBytes, r.AvailableForJobsBytes, r.ActiveRuns = "", nil, nil, nil, nil, []hoard.ActiveRun{}
	}
	h.Sink.SinkStatus = hoard.SinkStatus{Name: "collector", Asked: true, Error: "the sink did not answer within 10s"}
	lines, out := hoardLines(t, h)
	for _, name := range []string{"alpha", "bravo", "charlie", "delta"} {
		f := strings.Fields(lines[name])
		if len(f) < 6 || f[1] != "unknown" || f[2] != "-" || f[3] != "-" || f[4] != "-" || f[5] != "-" {
			t.Errorf("line %q; want unknown and - for heartbeat, hoardable, total and runs", lines[name])
		}
	}
	if !strings.Contains(lines["alpha"], "ends ") || !strings.Contains(lines["charlie"], "not seen yet") {
		t.Errorf("the certificates are missing:\n%s", out)
	}
	if want := "sink collector: did not answer: the sink did not answer within 10s; host certificate ends "; !strings.HasPrefix(lines["sink"], want) {
		t.Errorf("sink line %q, want it to start %q", lines["sink"], want)
	}
	if !strings.HasPrefix(lines["laptop:"], "laptop: day key ends ") {
		t.Errorf("laptop line %q", lines["laptop:"])
	}

	busy := "the day key is in use by another allmyram process, which may be waiting for you to approve a signature"
	h.Sink.SinkStatus = hoard.SinkStatus{Name: "collector", Asked: true, DayKeyBusy: true, Error: busy}
	lines, _ = hoardLines(t, h)
	if want := "sink collector: could not be asked: " + busy + "; host certificate ends "; !strings.HasPrefix(lines["sink"], want) {
		t.Errorf("day key busy: sink line %q, want it to start %q", lines["sink"], want)
	}
}

func TestPrintHoardNoSink(t *testing.T) {
	t.Parallel()
	h := testHealth()
	h.Sink = hoard.SinkHealth{SinkStatus: hoard.SinkStatus{Skipped: "the laptop has no sink"}}
	for i := range h.Runners {
		h.Runners[i].State = ""
	}
	lines, _ := hoardLines(t, h)
	if lines["sink:"] != "sink: none" {
		t.Errorf("sink line %q, want sink: none", lines["sink:"])
	}
}

func TestPrintHoardJSON(t *testing.T) {
	t.Parallel()
	h := testHealth()
	// JSON keeps the instant and its offset, not the Location.
	h.Time = hoard.Time{Time: h.Time.UTC()}
	for i := range h.Runners {
		r := &h.Runners[i]
		if r.LastHeartbeat != nil {
			r.LastHeartbeat = &hoard.Time{Time: r.LastHeartbeat.UTC()}
		}
		if r.HostCert.Expires != nil {
			r.HostCert.Expires = &hoard.Time{Time: r.HostCert.Expires.UTC()}
		}
	}
	for _, c := range []*hoard.Cert{&h.Sink.HostCert, &h.Laptop.DayKey, &h.Laptop.ClientCert} {
		c.Expires = &hoard.Time{Time: c.Expires.UTC()}
	}
	var out bytes.Buffer
	if code := printHoard(&out, h, true, hoardNow); code != 0 {
		t.Fatalf("code %d", code)
	}
	if strings.Count(out.String(), "\n") != 1 || !strings.HasSuffix(out.String(), "\n") {
		t.Fatalf("want one JSON object and a newline: %q", out.String())
	}
	var got hoard.Health
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, h) {
		t.Errorf("decoded\n%+v\nwant\n%+v", got, h)
	}
}

func TestHoardOnABareDirectory(t *testing.T) {
	t.Parallel()
	config := ledgerConfig(t)
	code, out, errs := runCmd(t, "hoard", "--config", config)
	if code != 1 || out != "" || !strings.HasPrefix(errs, "allmyram hoard: ") || !strings.Contains(errs, "client.json") {
		t.Errorf("code %d, stdout %q, stderr %q; want 1 naming client.json", code, out, errs)
	}
}

func TestSinkQueryRefusesBadWords(t *testing.T) {
	t.Parallel()
	// The config's directory does not exist: a query that got past Parse
	// would fail to open it and exit 1.
	config := filepath.Join(t.TempDir(), "absent", "client.json")
	for _, words := range [][]string{{"nope"}, {"usage"}, {}} {
		code, out, errs := runCmd(t, append([]string{"sink-query", "--config", config}, words...)...)
		if code != 2 || out != "" || !strings.HasPrefix(errs, "allmyram sink-query: query: ") {
			t.Errorf("%v: code %d, stdout %q, stderr %q; want 2 with Parse's line", words, code, out, errs)
		}
	}
	if _, err := os.Stat(filepath.Dir(config)); !os.IsNotExist(err) {
		t.Errorf("the config directory was made: %v", err)
	}
}

func TestSinkQueryWithoutASink(t *testing.T) {
	t.Parallel()
	config, _ := laptopWithDayKey(t, time.Hour)
	code, out, errs := runCmd(t, "sink-query", "--config", config, "runners")
	if code != 1 || out != "" || errs != "allmyram sink-query: the laptop has no sink\n" {
		t.Errorf("code %d, stdout %q, stderr %q", code, out, errs)
	}
}

func TestUsageListsHoardAndSinkQuery(t *testing.T) {
	t.Parallel()
	var errOut bytes.Buffer
	run(nil, nil, &bytes.Buffer{}, &errOut)
	for _, want := range []string{
		"hoard              show the health of every runner, the sink and this laptop's keys",
		"sink-query         run one of the sink's named queries and print its rows",
	} {
		if !strings.Contains(errOut.String(), want) {
			t.Errorf("usage lacks %q:\n%s", want, errOut.String())
		}
	}
}

// fullWriter takes room bytes, then fails every write, as a full disk does.
type fullWriter struct{ room int }

func (w *fullWriter) Write(p []byte) (int, error) {
	if len(p) > w.room {
		n := w.room
		w.room = 0
		return n, errors.New("disk full")
	}
	w.room -= len(p)
	return len(p), nil
}

// A write that fails anywhere, the table or either line after it, exits 1.
func TestPrintHoardWriteError(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	printHoard(&out, testHealth(), false, hoardNow)
	lines := strings.SplitAfter(out.String(), "\n")
	table := len(out.String()) - len(lines[len(lines)-2]) - len(lines[len(lines)-3])
	for _, room := range []int{0, table, table + len(lines[len(lines)-3])} {
		if code := printHoard(&fullWriter{room: room}, testHealth(), false, hoardNow); code != 1 {
			t.Errorf("room for %d of %d bytes: code %d, want 1", room, out.Len(), code)
		}
	}
	if code := printHoard(&fullWriter{}, testHealth(), true, hoardNow); code != 1 {
		t.Errorf("--json: code %d, want 1", code)
	}
}

// A write that fails is said on stderr, with --json and without.
func TestHoardSaysWhenItCannotWrite(t *testing.T) {
	t.Parallel()
	config, _ := laptopWithDayKey(t, time.Hour)
	for _, args := range [][]string{{"--json"}, {}} {
		var errOut bytes.Buffer
		code := run(append([]string{"hoard", "--config", config}, args...), nil, &fullWriter{}, &errOut)
		if code != 1 || errOut.String() != "allmyram hoard: could not write the output\n" {
			t.Errorf("%v: code %d, stderr %q", args, code, errOut.String())
		}
	}
}

// A run past its usual time is a line under the table, apart from the
// verdict and its problems, which it does not change.
func TestPrintHoardNotes(t *testing.T) {
	t.Parallel()
	h := testHealth()
	h.Verdict, h.Problems = hoard.VerdictOK, []hoard.Problem{}
	var plain bytes.Buffer
	if code := printHoard(&plain, h, false, hoardNow); code != 0 {
		t.Fatalf("code %d", code)
	}
	text := "r-00000000000000a1 on alpha has run 36m; it usually takes 2m"
	h.Notes = []hoard.Note{{RunID: "r-00000000000000a1", Runner: "alpha", Text: text}}
	var out bytes.Buffer
	if code := printHoard(&out, h, false, hoardNow); code != 0 {
		t.Fatalf("code %d", code)
	}
	if !strings.HasPrefix(out.String(), "hoard: ok\nRUNNER") {
		t.Errorf("output starts\n%s\nwant hoard: ok, then the table", out.String())
	}
	table, rest, _ := strings.Cut(plain.String(), "sink ")
	if want := table + text + "\nsink " + rest; out.String() != want {
		t.Errorf("output\n%s\nwant\n%s", out.String(), want)
	}
	for _, word := range []string{"overdue", "warning", "attention", "slow"} {
		if strings.Contains(out.String(), word) {
			t.Errorf("output says %q:\n%s", word, out.String())
		}
	}

	out.Reset()
	if code := printHoard(&out, h, true, hoardNow); code != 0 {
		t.Fatalf("code %d", code)
	}
	if want := `"problems":[],"notes":[{"run_id":"r-00000000000000a1","runner":"alpha","text":"` + text + `"}]`; !strings.Contains(out.String(), want) {
		t.Errorf("JSON %s lacks %s", out.String(), want)
	}
}

// When the ledger could not be read whole, hoard says the run times were
// not compared, where the notes would be; in no other case.
func TestPrintHoardNotesLedgerUnread(t *testing.T) {
	t.Parallel()
	const line = "run times not compared with the usual: the laptop's ledger could not be read whole\n"
	print := func(h hoard.Health) string {
		t.Helper()
		var out bytes.Buffer
		if code := printHoard(&out, h, false, hoardNow); code != 0 {
			t.Fatalf("code %d", code)
		}
		return out.String()
	}
	h := testHealth()
	h.Verdict, h.Problems = hoard.VerdictOK, []hoard.Problem{}
	plain := print(h)

	unread := h
	unread.NotesLedgerUnread = true
	table, rest, _ := strings.Cut(plain, "sink ")
	if got, want := print(unread), table+line+"sink "+rest; got != want {
		t.Errorf("output\n%s\nwant\n%s", got, want)
	}
	var js bytes.Buffer
	if code := printHoard(&js, unread, true, hoardNow); code != 0 || strings.Contains(js.String(), "notes") || strings.Contains(js.String(), "unread") {
		t.Errorf("code %d, JSON %s; want no notes and nothing new", code, js.String())
	}

	// The sink did not answer: its own line says so.
	sinkDown := h
	sinkDown.Sink.Answered, sinkDown.Sink.Error = false, "connection refused"
	// Notes given, or none: nothing to say.
	given, none := h, h
	given.Notes = []hoard.Note{{RunID: "r-00000000000000a1", Runner: "alpha", Text: "r-00000000000000a1 on alpha has run 36m; it usually takes 2m"}}
	none.Notes = []hoard.Note{}
	for name, h := range map[string]hoard.Health{"sink down": sinkDown, "notes": given, "no notes": none} {
		if strings.Contains(print(h), "not compared") {
			t.Errorf("%s: says the run times were not compared", name)
		}
	}
}
