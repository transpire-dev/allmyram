# Sink queries

The sink answers a small set of named queries over its telemetry, so the
laptop can show what the runners reported without copying their data. The
laptop sends a query's name, run IDs and numbers; no SQL crosses from the
laptop to the sink. The sink answers by running the DuckDB CLI over its data
directory with the fixed queries in `deploy/linux/sink.sql`, and replies
with JSON lines, one row a line. The sink's [`follow`](#follow) command
streams what it hears as it hears it, without DuckDB.

## Who may ask

`query` is admitted exactly as `runner-list` is: the laptop reaches the
sink over tailcat from a node key the sink's `trust.json` allows, with an
SSH client certificate that holds the owner's approval of its key, is valid
now, and comes from a day key the owner signed that is valid now too; the
SSH client key must not be revoked. Any such client may run any query; every query
reads only telemetry.

## The command

```text
query runners
query active
query runs [HOURS]                                    run IDs on stdin, one per line
query usage HOURS
query output RUN [STDOUT_OFFSET STDERR_OFFSET [HOURS]]
```

- `runs` takes up to 500 run IDs on stdin. Blank lines are ignored and a
  repeated ID is answered once, though repeats count toward the 500. With no
  IDs it answers no rows.
- `HOURS` is a whole number from 1 to 8760.
- `RUN` is a run ID: `r-` and 16 lowercase hex digits.
- `STDOUT_OFFSET` and `STDERR_OFFSET` are where to resume each stream: a
  frame's `offset` plus its `bytes`, from the previous page. Both default to
  0.

On success `query` exits 0 and prints the rows; a query that finds none
prints nothing, not even a blank line. On failure it exits 1 and
prints one line on stderr.

## Rows

Times are JSON integers: the nanoseconds since the Unix epoch that the
runner recorded, all of them, such as `1797285720123456789` for
2026-12-14T22:02:00.123456789Z. A field said to be null is JSON `null`.

### `runners`

One row per runner with a heartbeat in the window, by runner name.

| Field | Meaning |
|---|---|
| `runner` | the runner's name |
| `last_heartbeat` | the time of its latest heartbeat |
| `age_seconds` | seconds since that heartbeat, by the sink's clock when it answered |
| `uptime_seconds` | how long the runner had run at that heartbeat |
| `hoardable_bytes` | bytes of memory the runner lends to jobs in all, counting what its running jobs hold, at its latest heartbeat. A Mac runner adds nothing back for what its running jobs hold, so its figure can fall while a job runs. Null when that heartbeat could not read the host, whatever earlier ones read |
| `available_for_jobs_bytes` | bytes of that memory left for new jobs, at its latest heartbeat; null as above, and when that heartbeat came from an older runner |
| `idle_cores` | average idle cores since the last heartbeat whose host CPU ticks advanced, which is the heartbeat before unless ticks repeated; null as above, and when that heartbeat had no reading of them: a runner's first, or one whose host CPU tick counters did not advance. An older runner's first heartbeat gives 0 instead |
| `memory_pressure_some` | memory pressure stall, `some`, 10-second average, in percent; null as above, and from a Mac runner |
| `memory_pressure_level` | a Mac runner's memory pressure level: `normal`, `warn` or `critical`; null as above, and from a Linux runner. A sink older than it leaves the key out |
| `cpu_pressure_some` | CPU pressure stall, `some`, 10-second average, in percent; null as above, and from a Mac runner |

### `active`

One row per run listed in its runner's latest heartbeat that has not ended,
by runner and run ID.

| Field | Meaning |
|---|---|
| `runner`, `run_id` | the runner and the run |
| `seen` | the time of the heartbeat that listed it |
| `age_seconds` | seconds since that heartbeat, by the sink's clock |
| `memory_bytes` | the run's memory at that heartbeat, in bytes |
| `cpu_seconds` | the run's CPU time so far, in seconds |

### `runs`

One row per asked run that has ended, as its runner reported the end, by run
ID. A run the sink has no end for has no row.

| Field | Meaning |
|---|---|
| `runner`, `run_id` | the runner and the run |
| `reason` | how it ended, such as `Completed`, `Error` or `OOMKilled` |
| `exit_code` | the job's exit code |
| `created`, `finished` | when the run was created and when it ended; each null when the runner's record lacks it or gives the zero time (year 1) |
| `memory_peak_bytes`, `memory_limit_bytes` | the most memory it held, and its limit, in bytes |
| `used_gib_minutes` | memory it used times the minutes it held it; 0 means unknown (a run that ended before the runner's first one-second poll, or that a restarted runner finished) |
| `reserved_gib_minutes` | its memory limit times the minutes it ran |
| `core_minutes` | CPU it used, in core-minutes |
| `tmp_peak_bytes` | the most it held in `/tmp`, in bytes; null when no probe measured it |
| `overlay_peak_bytes` | the most it wrote to the rest of its root filesystem, in bytes; null as above |
| `artifact_files`, `artifact_bytes` | how many files the run's kept artifacts archive holds and the archive's stored size in bytes (compressed and encrypted); null when no archive was kept or the runner is older. Never a name or content |

### `usage`

One row per runner, over the last `HOURS`: of the memory and CPU that sat
idle, how much jobs used. Runs count in the window they end in.

| Field | Meaning |
|---|---|
| `runner` | the runner's name |
| `jobs` | runs that ended in the window |
| `hoardable_gib_hours` | hoardable memory over the window, in GiB-hours; null with no heartbeat in the window |
| `used_gib_hours`, `reserved_gib_hours` | memory jobs used and reserved, in GiB-hours |
| `used_of_hoardable` | `used_gib_hours` over `hoardable_gib_hours`, as a fraction; null when that is null or 0 |
| `idle_core_hours` | idle CPU over the window, in core-hours; null with no heartbeat in the window |
| `used_core_hours` | CPU jobs used, in core-hours |
| `used_of_idle_cpu` | `used_core_hours` over `idle_core_hours`, as a fraction; null when that is null or 0 |

For a Mac runner, `used_of_hoardable` and `used_of_idle_cpu` overstate: its
hoardable and idle sums leave out the memory and CPU its jobs used, which
the VM holds. A native macOS run reports its memory, sampled as the
[Mac runner reference](mac-runner.md#native-macos-jobs) says, and no CPU
use, so it adds to `used_gib_hours` and adds 0 to `used_core_hours`.

### `output`

The run's output frames at or past each stream's offset, as many as fit in
256 KiB of output but always at least one. Each stream's frames come in
offset order, and the two streams are merged by the latest `time` seen so
far in each stream's offset order. A runner whose
clock stepped back stamps a later frame with an earlier `time`, so `time`
can go backward within an answer; offset order is kept so the next page
resumes without skipping a frame.

| Field | Meaning |
|---|---|
| `stream` | `stdout` or `stderr` |
| `offset` | bytes of this stream before the frame |
| `bytes` | the frame's length as the job wrote it; the stream's next frame starts at `offset` + `bytes` |
| `time` | when the runner read the frame |
| `text` | the frame's text |
| `binary` | the frame was not UTF-8, and `text` is an escaped rendering |
| `more` | the same on every row: frames remain past this answer |

## What each query reads

The telemetry has no index, so each query reads only a window of the hourly
files, chosen by the hour in their names. Each window counts the current
hour.

| Query | Reads |
|---|---|
| `runners`, `active` | the last 7 days of metrics and logs files. A runner silent for longer has no row |
| `usage HOURS` | `HOURS` of metrics and logs files |
| `runs`, `output` | logs files only: the last `HOURS` when given, else every file the sink keeps |

## Limits

| Limit | Value |
|---|---|
| a query's wait for a sink-wide slot | 3 s; then the sink answers that it is busy, well within the laptop's 10 s |
| a query's wait for a sink-wide slot and its run, together | 20 s; the wait for its connection's turn and the reading of its request come before and are not counted |
| queries at once, across the sink | 2 |
| queries at once on one SSH connection | 1; the next waits its turn, for as long as that takes |
| DuckDB's memory and threads | 256 MiB, 2 threads, no spill to disk |
| run IDs in one `runs` query | 500 |
| `HOURS` | 8760 |
| job output in one `output` answer | 256 KiB |
| any answer | 4 MiB |

## Errors

Each is one line on stderr, with exit status 1.

| Case | Line |
|---|---|
| bad arguments | starts `query: `, then what is wrong |
| no DuckDB | `query: DuckDB is not installed where the sink can run it (looked for "duckdb"): put the DuckDB CLI on the sink's PATH or start the sink with --duckdb PATH` |
| no slot within 3 s | `query: the sink is busy with other queries; try again` |
| the time limit ended while DuckDB ran | `query NAME: took longer than 20s, so the sink stopped it` |
| anything else | `query NAME: ` and the error, such as `the answer was too large` or `DuckDB failed: ` and DuckDB's first line |

A sink older than this command answers `unknown command` with exit status
127. The laptop treats that as a sink that cannot answer, and carries on
without its figures.

## What DuckDB may touch

The sink runs DuckDB only while a query is being answered, as the sink's own
user, in memory, with `-no-init` and an environment holding only the
query's arguments. The SQL is fixed and only reads: a query never writes to
the data directory or anywhere else. Before the query the sink sets DuckDB
to reach no file outside the data directory and `/dev/null`, and no network,
and locks those settings.

## `--duckdb`

`allmyram sink --duckdb PATH` names the DuckDB CLI: a path, or a name found
on the PATH. The default is `duckdb`, which the sink's unit finds in
`/usr/local/bin`. The sink looks it up at each query, so installing it needs
no restart. Without it the sink logs a warning at start, still collects
everything, and every query fails with the line above. DuckDB 2.0.1 is the
version tested.

## `follow`

`follow` streams what the sink hears from the runners, as it hears it, so a
laptop can keep a picture of the hoard current without asking again. It is
the stream under [`allmyram watch`](hoard-json.md#events-allmyram-watch). It
is admitted exactly as `query` is, takes no arguments, and reads nothing
from stdin:

```text
follow
```

The sink keeps the latest heartbeat of each runner in memory. Nothing reads
the telemetry files and DuckDB is not involved, so `follow` works on a sink
without DuckDB. That memory is empty when the sink starts.

### Lines

The sink writes one JSON object a line, until the laptop hangs up or the
sink drops the follower. Every line has `type`; a reader ignores a type or
a field it does not know, as later sinks may add them. Times are JSON
integers of nanoseconds since the Unix epoch, as in the [rows](#rows).

| `type` | Carries | Sent when |
|---|---|---|
| `snapshot` | `time`, `sink_started`, `runners` | first, once |
| `heartbeat` | `heartbeat`: one runner's heartbeat | a metrics batch from a runner holds a heartbeat newer than the one the sink holds for it |
| `run_end` | `run_end`: how one run ended | a logs batch holds a run's end; a line for each |
| `runner_quiet` | `time`; `runner_quiet`: the runner and its last heartbeat | 60 seconds pass, by the sink's clock, with no heartbeat arriving from a runner |

A `snapshot` has these fields:

| Field | Meaning |
|---|---|
| `time` | the sink's clock as it sent the snapshot |
| `sink_started` | when the sink started listening. A runner the sink has not heard from since is not in `runners`; the laptop shows it with a null state until 60 seconds after `sink_started`, and `quiet` after |
| `runners` | for each runner the sink has heard from since it started, its latest heartbeat, as below, by runner name; left out when there are none |

A heartbeat, in `heartbeat` and in a snapshot's `runners`:

| Field | Meaning |
|---|---|
| `runner` | the runner's name |
| `time` | the heartbeat's own time, by the runner's clock |
| `received` | the sink's clock when the batch holding it arrived |
| `uptime_seconds` | how long the runner had run at that heartbeat |
| `hoardable_bytes`, `available_for_jobs_bytes`, `idle_cores`, `memory_pressure_some`, `memory_pressure_level`, `cpu_pressure_some` | as in the [`runners`](#runners) row; each null when the heartbeat had no reading of the host |
| `active_runs` | the runs the heartbeat lists as running, each `run_id`, `memory_bytes` (the run's memory, in bytes) and `cpu_seconds` (its CPU time so far); `[]` when none |

A batch that holds several heartbeats of one runner, as a resent backlog
does, gives one line, for the newest. A heartbeat older than the one the
sink holds for that runner gives none.

A `run_end` holds the fields of a [`runs`](#runs) row, with the same
meanings. A `runner_quiet` line has `time`, the sink's clock as it sent the
line, and `runner_quiet`, which holds `runner` and `last_heartbeat`, the
time of the latest heartbeat the sink holds for it. It is sent once for
each silence: any heartbeat that arrives from the runner, even an older
one, starts the 60 seconds again. A sink built before `runner_quiet` had
`time` sends the line without it; the laptop then reckons the runner's age
by its own clock.

One line of each type:

```json
{"type":"snapshot","time":1765807620500000000,"sink_started":1765800000000000000,"runners":[{"runner":"alpha","time":1765807620250000000,"received":1765807620400000000,"uptime_seconds":3600,"hoardable_bytes":8589934592,"available_for_jobs_bytes":2147483648,"idle_cores":2.5,"memory_pressure_some":0.1,"memory_pressure_level":null,"cpu_pressure_some":0,"active_runs":[{"run_id":"r-0000000000000001","memory_bytes":1048576,"cpu_seconds":12.5}]}]}
{"type":"heartbeat","heartbeat":{"runner":"alpha","time":1765807620250000000,"received":1765807620400000000,"uptime_seconds":3600,"hoardable_bytes":8589934592,"available_for_jobs_bytes":2147483648,"idle_cores":2.5,"memory_pressure_some":0.1,"memory_pressure_level":null,"cpu_pressure_some":0,"active_runs":[{"run_id":"r-0000000000000001","memory_bytes":1048576,"cpu_seconds":12.5}]}}
{"type":"run_end","run_end":{"runner":"alpha","run_id":"r-0000000000000001","reason":"Completed","exit_code":0,"created":1765807500000000000,"finished":1765807615000000000,"memory_peak_bytes":268435456,"memory_limit_bytes":1073741824,"used_gib_minutes":0.5,"reserved_gib_minutes":1.75,"core_minutes":1.25,"tmp_peak_bytes":4096,"overlay_peak_bytes":null,"artifact_files":3,"artifact_bytes":2048}}
{"type":"runner_quiet","time":1765807620500000000,"runner_quiet":{"runner":"bravo","last_heartbeat":1765807560000000000}}
```

A snapshot of a sink that has heard from no runner yet:

```json
{"type":"snapshot","time":1765807620500000000,"sink_started":1765800000000000000}
```

Job output and usage totals are not in the stream: they stay the
[`output`](#output) and [`usage`](#usage) queries.

### Followers

| Limit | Value |
|---|---|
| followers at once, across the sink | 8 |
| lines waiting for one follower | 64 |
| the longest line the laptop reads | 1 MiB |

A laptop holds one `follow` stream. The ninth follower is refused at once,
with exit status 1 and this line on stderr:

```text
follow: the sink already serves 8 followers, the most it takes
```

The sink's work of storing what the runners send never waits for a
follower. Each follower has a queue of 64 lines; a follower that falls so
far behind that its queue is full when a line is due is dropped: the sink
sends it nothing more and closes its session, which ends with no exit
status, even when the laptop had stopped reading. Its reason, in the sink's
`follower left` log line, is `follow: this follower fell behind and was
dropped; reconnect for a new snapshot`. A laptop whose stream ends, for that or any other reason,
reconnects and starts again from a new snapshot, so no line ever needs
sending twice.

A sink older than this command answers `follow` with `unknown command` and
exit status 127. The laptop reads that as `the sink is too old to follow;
upgrade it`.
