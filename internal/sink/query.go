// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package sink

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"allmyram.org/deploy"
	"allmyram.org/internal/sinkquery"
)

const (
	QueryTimeLimit       = 20 * time.Second // a query's whole life on the sink, waiting included
	QueryMemoryMiB       = 256              // DuckDB's memory_limit
	QueryThreads         = 2
	MaxConcurrentQueries = 2
)

// QuerySlotWait is the most a query waits for a sink-wide slot, within
// QueryTimeLimit. It is well under the laptop's budget for the sink, so a
// busy sink says so rather than looking asleep.
const QuerySlotWait = 3 * time.Second

// recentHours is how far back runners and active read: a week of hourly
// files, counting the current one.
const recentHours = 7 * 24

// stderrKept is how much of DuckDB's stderr is kept for an error message.
const stderrKept = 4 << 10

// answerCap is the most of DuckDB's stdout an answer may be. A variable so
// that a test can make it small.
var answerCap = sinkquery.MaxAnswerBytes

// ErrNoDuckDB means the DuckDB CLI could not be found or run.
var ErrNoDuckDB = errors.New("DuckDB is not installed where the sink can run it")

// Querier answers named queries by running the DuckDB CLI over the
// telemetry files, with deploy.SinkSQL.
type Querier struct {
	Dir    string // the telemetry directory
	DuckDB string // a path, or a name to find on the PATH; "" means "duckdb"
	// Now picks the hourly files a query reads, and nothing else: the ages
	// in the answers come from DuckDB's own clock. nil means time.Now.
	Now func() time.Time
}

// The statement that answers each query, run after deploy.SinkSQL. The
// arguments are SQL variables the prelude read from the environment.
var statements = map[string]string{
	sinkquery.Runners: "from api_runners();",
	sinkquery.Active:  "from api_active();",
	sinkquery.Runs:    "from api_runs(getvariable('q_run_ids'));",
	sinkquery.Usage:   "from api_usage(getvariable('q_hours'));",
	sinkquery.Output: "from api_output(getvariable('q_run_ids')[1], getvariable('q_stdout_offset'), " +
		"getvariable('q_stderr_offset'), getvariable('q_max_bytes'));",
}

// queryFiles are the telemetry files one query reads, as full paths.
type queryFiles struct {
	metrics, logs []string
}

// duckRun is what one DuckDB process answered.
type duckRun struct {
	out   []byte
	state *os.ProcessState
	files queryFiles
}

// Run answers req with JSON lines. It obeys ctx: when ctx ends, DuckDB is
// killed and ctx's error returned. A missing DuckDB wraps ErrNoDuckDB. An
// answer with no rows is no bytes: DuckDB prints a blank line for it, which
// a reader of one JSON object a line would take for a row.
func (q *Querier) Run(ctx context.Context, req sinkquery.Request) ([]byte, error) {
	r, err := q.run(ctx, req)
	if len(bytes.TrimSpace(r.out)) == 0 {
		return nil, err
	}
	return r.out, err
}

func (q *Querier) run(ctx context.Context, req sinkquery.Request) (duckRun, error) {
	if err := req.Validate(); err != nil {
		return duckRun{}, err
	}
	if req.Name == sinkquery.Runs && len(req.RunIDs) == 0 {
		return duckRun{}, nil
	}
	files, err := q.window(req)
	if err != nil {
		return duckRun{}, err
	}
	return q.runScript(ctx, req, files, deploy.SinkSQL+"\n"+statements[req.Name]+"\n")
}

// CheckDuckDB reports whether the DuckDB CLI can be found; its error wraps ErrNoDuckDB.
func (q *Querier) CheckDuckDB() error {
	path := q.duckDB()
	if _, err := exec.LookPath(path); err != nil {
		return noDuckDB(path)
	}
	return nil
}

func (q *Querier) duckDB() string {
	if q.DuckDB == "" {
		return "duckdb"
	}
	return q.DuckDB
}

func noDuckDB(path string) error {
	return fmt.Errorf("%w (looked for %q): put the DuckDB CLI on the sink's PATH or start the sink with --duckdb PATH",
		ErrNoDuckDB, path)
}

// window picks the files req reads by the hour in their names (decision D6
// of the sink queries plan): runners and active the last week of both
// kinds; usage its own hours and the current one, of both; runs and output
// only logs, the last Hours and the current one, or every file when Hours
// is 0. A kind with no file to read is read from /dev/null, which DuckDB
// reads as no rows where an empty list or a glob matching nothing is an
// error.
func (q *Querier) window(req sinkquery.Request) (queryFiles, error) {
	now := time.Now
	if q.Now != nil {
		now = q.Now
	}
	thisHour := now().UTC().Truncate(time.Hour)
	back := func(hours int) time.Time { return thisHour.Add(-time.Duration(hours-1) * time.Hour) }

	// The oldest hour of each kind to read; the zero time reads every file.
	var metricsFrom, logsFrom time.Time
	readMetrics := true
	switch req.Name {
	case sinkquery.Runners, sinkquery.Active:
		metricsFrom, logsFrom = back(recentHours), back(recentHours)
	case sinkquery.Usage:
		metricsFrom, logsFrom = back(req.Hours+1), back(req.Hours+1)
	case sinkquery.Runs, sinkquery.Output:
		readMetrics = false
		if req.Hours > 0 {
			logsFrom = back(req.Hours + 1)
		}
	}

	ents, err := os.ReadDir(q.Dir)
	if err != nil {
		return queryFiles{}, fmt.Errorf("listing the telemetry directory: %w", err)
	}
	var f queryFiles
	for _, e := range ents {
		hour, ok := fileHour(e.Name())
		if !ok {
			continue
		}
		kind, _, _ := strings.Cut(e.Name(), "-")
		path := filepath.Join(q.Dir, e.Name())
		switch {
		case kind == "metrics" && readMetrics && !hour.Before(metricsFrom):
			f.metrics = append(f.metrics, path)
		case kind == "logs" && !hour.Before(logsFrom):
			f.logs = append(f.logs, path)
		}
	}
	if len(f.metrics) == 0 {
		f.metrics = []string{os.DevNull}
	}
	if len(f.logs) == 0 {
		f.logs = []string{os.DevNull}
	}
	return f, nil
}

// prelude is the SQL DuckDB runs before anything else (decision D5 of the
// sink queries plan). It reads the query's arguments from the environment,
// limits DuckDB's memory and threads, gives it no place to spill, lets it
// read only the telemetry directory and /dev/null, turns off every other
// file and network access, and locks those settings. The order matters:
// getenv and temp_directory are refused once external access is off. Only
// names from the sink's own flags and directory listing are written into it
// as SQL text, never anything from the laptop.
func (q *Querier) prelude(files queryFiles) string {
	var b strings.Builder
	for _, line := range []string{
		"set variable q_run_ids = list_filter(string_split(getenv('ALLMYRAM_QUERY_RUN_IDS'), ','), lambda id: id <> '');",
		"set variable q_hours = cast(getenv('ALLMYRAM_QUERY_HOURS') as bigint);",
		"set variable q_stdout_offset = cast(getenv('ALLMYRAM_QUERY_STDOUT_OFFSET') as bigint);",
		"set variable q_stderr_offset = cast(getenv('ALLMYRAM_QUERY_STDERR_OFFSET') as bigint);",
		"set variable q_max_bytes = cast(getenv('ALLMYRAM_QUERY_MAX_BYTES') as bigint);",
		fmt.Sprintf("set memory_limit = '%dMiB';", QueryMemoryMiB),
		fmt.Sprintf("set threads = %d;", QueryThreads),
		"set temp_directory = '';",
		"set allowed_directories = " + sqlList([]string{q.Dir}) + ";",
		"set allowed_paths = " + sqlList([]string{os.DevNull}) + ";",
		"set enable_external_access = false;",
		"set lock_configuration = true;",
		"set variable sink_dir = " + sqlString(q.Dir) + ";",
		"set variable metrics_files = " + sqlList(files.metrics) + ";",
		"set variable logs_files = " + sqlList(files.logs) + ";",
	} {
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return b.String()
}

// sqlString writes s as a single-quoted SQL string.
func sqlString(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func sqlList(items []string) string {
	quoted := make([]string, len(items))
	for i, s := range items {
		quoted[i] = sqlString(s)
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

// queryEnv is DuckDB's whole environment: req's arguments, which the
// prelude reads.
func queryEnv(req sinkquery.Request) []string {
	return []string{
		"ALLMYRAM_QUERY_RUN_IDS=" + strings.Join(req.RunIDs, ","),
		"ALLMYRAM_QUERY_HOURS=" + strconv.Itoa(req.Hours),
		"ALLMYRAM_QUERY_STDOUT_OFFSET=" + strconv.FormatInt(req.StdoutOffset, 10),
		"ALLMYRAM_QUERY_STDERR_OFFSET=" + strconv.FormatInt(req.StderrOffset, 10),
		"ALLMYRAM_QUERY_MAX_BYTES=" + strconv.Itoa(sinkquery.MaxOutputBytes),
	}
}

// runScript runs DuckDB over files with the prelude for req and then sql.
func (q *Querier) runScript(ctx context.Context, req sinkquery.Request, files queryFiles, sql string) (duckRun, error) {
	path := q.duckDB()
	// Cancelling run kills DuckDB: when ctx ends, or when its answer passes answerCap.
	run, kill := context.WithCancel(ctx)
	defer kill()
	cmd := exec.CommandContext(run, path, "-no-init", "-bail", "-jsonlines")
	cmd.Env = queryEnv(req)
	cmd.Stdin = strings.NewReader(q.prelude(files) + sql)
	stdout := &answerBuffer{max: answerCap, overflow: kill}
	stderr := &headBuffer{max: stderrKept}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	// Once DuckDB is killed, wait no longer than this for its pipes to close.
	cmd.WaitDelay = time.Second

	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case stdout.over:
		return duckRun{}, fmt.Errorf("the answer was too large: more than %d bytes", answerCap)
	case ctx.Err() != nil:
		return duckRun{}, ctx.Err()
	case errors.Is(err, exec.ErrNotFound), errors.Is(err, exec.ErrDot), errors.Is(err, fs.ErrNotExist), errors.Is(err, fs.ErrPermission):
		return duckRun{}, noDuckDB(path)
	case errors.As(err, &exit):
		msg, _, _ := strings.Cut(strings.TrimSpace(stderr.buf.String()), "\n")
		if msg == "" {
			msg = exit.Error()
		}
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return duckRun{}, errors.New("DuckDB failed: " + msg)
	case err != nil:
		return duckRun{}, fmt.Errorf("running DuckDB: %w", err)
	}
	return duckRun{out: stdout.buf.Bytes(), state: cmd.ProcessState, files: files}, nil
}

// answerBuffer keeps DuckDB's answer, up to max bytes. A write past max
// calls overflow, which kills DuckDB, and fails.
type answerBuffer struct {
	buf      bytes.Buffer
	max      int
	over     bool
	overflow func()
}

func (a *answerBuffer) Write(p []byte) (int, error) {
	if a.buf.Len()+len(p) > a.max {
		a.over = true
		a.overflow()
		return 0, errors.New("answer too large")
	}
	return a.buf.Write(p)
}

// headBuffer keeps the first max bytes written to it and drops the rest.
type headBuffer struct {
	buf bytes.Buffer
	max int
}

func (h *headBuffer) Write(p []byte) (int, error) {
	if room := h.max - h.buf.Len(); room > 0 {
		h.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}
