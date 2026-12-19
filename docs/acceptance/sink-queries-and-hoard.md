---
search:
  exclude: true
---

# Sink queries and `allmyram hoard` acceptance: the laptop, three runners and the sink

These runs went from Gavin's laptop (macOS 27.2, arm64) on 2026-12-15, between
11:36 and 11:48 Pacific time, with the default client config. The client under
test was built from `wip/hoard-app-design` at aa383cb into a scratch directory
(it reports itself as `v0.1.3-0.20261215191258-aa383cb99bba+dirty`: the
checkout held uncommitted changes outside the Go code); the installed client,
v0.1.2, was not replaced. The design is [the hoard app
design](../superpowers/specs/2026-12-14-hoard-app-design.md), and the queries
are those of [Sink queries](../reference/sink-queries.md).

The machines, with the names this page uses:

| Name | Machine | Build |
|---|---|---|
| `alpha` | the Linux test host, which also runs the sink | runner and sink at aa383cb, both restarted at 11:35:05; DuckDB v2.0.1 at `/usr/local/bin/duckdb` |
| `collector` | the sink, on the Linux test host | as above |
| `bravo` | the desktop runner | v0.1.2 |
| `charlie` | the Mac runner | v0.1.2 |

DuckDB was installed and the sink and runner upgraded before the trial. The
trial administered nothing on any host: over ssh it only read (`systemctl`,
`journalctl -u allmyram-sink`, `ls`). Its jobs wrote their usual telemetry to
the sink, which the queries then read. The jobs ran
`docker.io/library/alpine:3.20` on `alpha` from a scratch git repository with
`--no-compose --cpus 1 --memory 1G --time-limit 5m`. The trial added lines to
the laptop's real ledger. No command prompted for Touch ID, and none took
longer than 4 s apart from the two-minute jobs.

## Step 1 and 2: measured on the real data

This was run before the trial, on the Linux test host, with
`TestMeasureRealData` over the sink's real data (470 metrics files, 209 MB; 37
logs files, 57 MB), three times, one query at a time, at 38cf0eb (after the
speed fix and the nanosecond change; the code the trial ran differs from it
only in documentation). It was not run again for this page.

| Query | Run 1 | Run 2 | Run 3 |
|---|---|---|---|
| `runners` | 0.42 s, 79 MiB | 0.42 s, 78 MiB | 0.42 s, 78 MiB |
| `active` | 0.70 s, 88 MiB | 0.72 s, 83 MiB | 0.69 s, 88 MiB |
| `usage 24` | 0.22 s, 85 MiB | 0.22 s, 82 MiB | 0.22 s, 82 MiB |
| `usage 720` | 0.91 s, 110 MiB | 0.89 s, 114 MiB | 0.91 s, 110 MiB |
| `runs` (268 IDs) | 0.17 s, 88 MiB | 0.17 s, 87 MiB | 0.17 s, 88 MiB |
| `runs 24` (268 IDs) | 0.12 s, 56-57 MiB | 0.12 s, 56 MiB | 0.12 s, 56 MiB |
| `output` | 0.15 s, 78 MiB | 0.15 s, 79 MiB | 0.15 s, 79 MiB |

Time is the query's wall time on the sink and memory is the DuckDB process's
peak. The test's log also gives, for each query, the files its window selected,
their size and the rows answered; those were not kept for this page. Before the speed fix the
same data took 2-15 s a query and `usage 720` ran out of memory; the fix is
recorded with the branch's history.

The limits stay as they are. The plan's test was the slowest query under a
quarter of `sink.QueryTimeLimit` (20 s, so 5 s) and the hungriest under half
of `sink.QueryMemoryMiB` (256 MiB, so 128 MiB): the slowest and hungriest,
`usage 720`, took at most 0.91 s and 114 MiB. Lowering the memory limit is not
an option: at 128 MiB every query failed, as DuckDB's JSON reader asks for
16-32 MiB buffers. The 7-day window of `runners` and `active` read about
77 MB of metrics in this data; files kept longer than seven days add nothing
to either query, so the window stays too.

## Step 3: the sink answers

`allmyram sink-query runners` answered JSON lines, one per runner, so DuckDB is
where the sink finds it and the sink is new enough. The two degraded answers
(an older sink, and a sink with no DuckDB) were not seen on the real host: DuckDB
went in at 09:19, before the sink was upgraded at 11:35, and the older sink's
answer in between was not saved. Both are covered by tests
(`TestQuerySinkOlderSink` and `TestQueryNoDuckDB`).

## Step 4: the queries from the laptop

Each query was timed from the laptop with no tunnel running (cold), and again
at once (warm). The sink's own log gives the time it spent on each.

| Query | Cold | Warm | Sink's `took` | Rows |
|---|---|---|---|---|
| `runners` | 0.72 s | 0.50-0.52 s | 0.42-0.48 s | 3 |
| `active` (no runs) | 0.94 s | 0.76-0.77 s | 0.68-0.74 s | 0 |
| `usage 24` | 0.41 s | 0.25-0.28 s | 0.22 s | 3 |
| `runs` (3 IDs) | 0.36 s | 0.22-0.23 s | 0.12-0.17 s | 3 |
| `output RUN` | 0.34 s | 0.18-0.21 s | 0.15 s | 1 |

Warm times sit within 0.1 s of the sink's, which sit on Step 1's figures. A
cold query costs 0.13-0.2 s more, for the tunnel and its tailcat client.

```text
$ allmyram sink-query runners
{"runner":"alpha","last_heartbeat":1797363395234978704,"age_seconds":7.626212,"uptime_seconds":90.000155744,"hoardable_bytes":7863358192,"idle_cores":10.979197121331385,"memory_pressure_some":0.0,"cpu_pressure_some":0.41}
{"runner":"bravo","last_heartbeat":1797363384106395199,"age_seconds":18.754795,"uptime_seconds":20310.00014436,"hoardable_bytes":53691596800,"idle_cores":31.977300229501356,"memory_pressure_some":0.0,"cpu_pressure_some":0.0}
{"runner":"charlie","last_heartbeat":1797363396587111084,"age_seconds":6.274079,"uptime_seconds":373530.000153751,"hoardable_bytes":null,"idle_cores":null,"memory_pressure_some":null,"cpu_pressure_some":null}
```

(Rows reordered here to match the names; the sink sorts by name.) The Mac
runner gives no host readings, so its `hoardable_bytes` and the rest are null.

### Output, page by page

One job printed a known sequence, from an awk program committed to the scratch
repository: 400 stdout lines, every even one 3,001 bytes of a letter that
changes by line, and 300 stderr lines, every fifth one 1,201 bytes, each line
flushed so the runner sent one frame per line. That is 603,292 bytes on stdout
and 74,352 on stderr. The same program run on the laptop made the reference
files.

- `run` printed both streams exactly: stdout byte for byte the reference, and
  stderr the reference once `run`'s own `allmyram:` line is taken out.
- `sink-query output RUN`, then again from the offsets the last frames gave,
  took three pages (299, 299 and 102 frames; 262,080, 260,496 and 155,068 bytes
  of text, each within 256 KiB) until `more` was false. Each stream's frames
  came in offset order, each starting where the last ended: no gap, no frame
  twice, no binary frame. Joined, stdout and stderr were byte for byte the
  reference files and what `run` printed.
- `attach` of the same run after it ended printed the same bytes again.

### Six `usage 720` at once

Six ran at once, once. All six answered with four rows, in three pairs:
1.19 s, 2.31 s and 3.4 s from the laptop, matching the sink-wide cap of two
queries. None waited long enough (3 s for a slot) to be told the sink was busy.
The answers' floating-point sums differ in their last digits from one to the
next, as the measurement noted for two threads.

`usage 720` also lists a fourth runner, `delta`, with three jobs: an earlier
name of the desktop runner. `hoard` lists only the runners in `client.json`, so
it does not show it.

### Refusals

| Command | Exit | stderr |
|---|---|---|
| `sink-query bogus` | 2 | `allmyram sink-query: query: unknown query "bogus"` |
| `sink-query runs` with 501 run IDs on stdin | 2 | `allmyram sink-query: query: more than 500 run IDs` |
| `sink-query runs` with 500 unknown run IDs | 0 | (one empty line on stdout; see finding 1) |
| `sink-query output r-XYZ` | 2 | `allmyram sink-query: query: "r-XYZ" is not a run ID` |
| `sink-query usage 0`, `usage 8761` | 2 | `allmyram sink-query: query: hours 0 is not from 1 to 8760` (and 8761) |

The refusals with exit 2 were made before anything was sent: they took 0.01 s
and left no line in the sink's log.

## Step 5: `runs` and `hoard`

With nothing running, `hoard`:

```text
RUNNER   STATE  HEARTBEAT  HOARDABLE  RUNS  HOST CERT
alpha    up     11:37:35   7.1 GiB    idle  ends 2027-01-13 16:49 PST (29d5h left)
bravo    up     11:37:24   50.0 GiB   idle  ends 2027-01-03 13:10 PST (19d1h left)
charlie  up     11:37:36   -          idle  ends 2026-12-25 16:17 PST (10d4h left)
sink collector: answered; host certificate ends 2027-01-02 14:09 PST (18d2h left)
laptop: day key ends 2026-12-15 16:49 PST (5h11m left); client certificate ends 2026-12-15 16:49 PST (5h11m left)
```

Every certificate line matches `allmyram info` to the minute: the day key, the
client certificate, the three runners' and the sink's host certificates.

The desktop runner was awake for the whole trial (up, heartbeats 12-25 s old),
so `quiet` was not seen on a real runner. Both v0.1.2 runners show as `up`
with their heartbeats; the Mac runner's `HOARDABLE` is `-`, as its heartbeats
carry no host readings.

Then two jobs started at 11:38:57, each sleeping two minutes: one from the
scratch client (`sh -c 'echo sleeping; sleep 120; echo done; exit 7'`), and
one from the installed v0.1.2 client, which keeps no ledger, to stand for a run
sent from elsewhere. Fourteen seconds in:

```text
$ allmyram runs
WHEN              RUNNER  STATE        RUN                 TIME  MEMORY    REPO  COMMAND
2026-12-15 11:39  alpha   running      r-6c196588244afaf3  -     13.3 MiB  -     sent from elsewhere
2026-12-15 11:38  alpha   running      r-38abe56c9bd8ab34  13s   14.1 MiB  repo  sh -c echo sleeping; sleep 120; echo do…
2026-12-15 11:38  alpha   Completed 0  r-1c68ff5fc4061567  1s    16.6 MiB  repo  sh -c awk -f gen.awk
2026-12-14 17:17  alpha   Completed 0  r-a02cb2a1267894d2  1s    14.9 MiB  repo  sh -c echo again
...
$ allmyram hoard
RUNNER   STATE  HEARTBEAT  HOARDABLE  RUNS       HOST CERT
alpha    up     11:39:05   7.4 GiB    2 running  ends 2027-01-13 16:49 PST (29d5h left)
...
```

A `runs` at 11:39:00, before a heartbeat had listed the new run, showed it as
`started` with `-` for time and memory, as the reference says. `hoard --json`
listed both runs under `alpha`'s `active_runs` with their memory and CPU. In
`runs --json` the run from elsewhere had `"elsewhere":true` and a `live`
object, and no `submit`.

Both jobs ended at 11:40:59. At 11:41:08 `runs` listed the scratch client's job
as `Error 7`, `2m`, `18.7 MiB`, and the run from elsewhere had left the list.
Every ended run in `runs --json` had its ending from the sink (`end.from`
`sink`), and the ledger held one `"from":"sink"` line for each run this laptop
sent, five in all; none for the run from elsewhere.

### The sink's figures against `run`'s

| Run | `run` printed | Sink's `runs` row | `runs --json` |
|---|---|---|---|
| the output job | exit 0; `used 16.6 MiB of memory at its peak and 400ms of CPU time` | `Completed`, 0; 1.4627 s; peak 17,387,520 B (16.58 MiB); 0.3707 CPU s; no `/tmp` or disk figure | `ended`, `Completed` 0, `duration_seconds` 1.462712045, `peak_memory_bytes` 17387520 |
| the sleeping job | exit 7; `used 18.7 MiB ... and 300ms of CPU time; /tmp held at most 0 B ..., and at most 0 B sat on disk ...` | `Error`, 7; 121.4969 s; peak 19,619,840 B (18.71 MiB); 0.2944 CPU s; `/tmp` 0, disk 0 | `ended`, `Error` 7, `duration_seconds` 121.496946552, `peak_memory_bytes` 19619840 |

Exit codes, reasons and peaks agree; `run` rounds CPU time to 100 ms. The table
showed `1s` and `2m` for them. The run from elsewhere, asked for by ID, gave
`Completed`, 0, 121.5 s and 17.86 MiB, matching the 17.9 MiB the v0.1.2 client
printed.

### JSON

`runs --json` and `hoard --json` each printed one line that `python3 -m
json.tool` read as one object. Every time string in them (19 in `runs`, 9 in
`hoard`, and 12 in a `runs --since 7d --json` over the earlier trial's runs)
matched `^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{9}Z$`, including ledger times
first recorded with six digits, which read as `.232330000Z`. The sink's part:

```json
{"name":"collector","asked":true,"answered":true,"day_key_busy":false}
```

## Step 6: degraded paths

- `runs --no-sink`, with no tunnel running, listed the ledger's runs and
  exited 0; no tunnel started, and the tunnel's log did not change size. Its
  JSON `sink` was
  `{"asked":false,"answered":false,"day_key_busy":false,"skipped":"not asked (--no-sink)"}`.
- An older sink and a sink without DuckDB: not seen (Step 3).
- A sink that is down: not tried; the trial was to stop nothing. Covered by
  `TestQueryDeadSink` and `TestRunsStopsAskingWhenTheBudgetEnds`.
- A runner that is asleep (`quiet`) or lost: not seen, as no runner slept.

## Step 7: D16 on the real unit

`systemctl show allmyram-sink -p Environment -p ExecStart` shows an empty
`Environment=` and an `ExecStart` with no `--duckdb`, so the sink finds
`duckdb` on systemd's PATH. The sink's journal from its start at 11:35:05 to
the end of the trial has no warning and no line naming DuckDB, and one `query
answered` line per query that reached the sink: 52, with the sink's time and
answer size, and no `query failed`. A query with no run IDs is answered
without DuckDB (`took=13.759µs bytes=0`).

## Findings

1. **A query that finds no rows answers one empty line.** `sink-query active`
   with no runs, and `sink-query runs` with 500 unknown IDs, print `\n` (the
   sink logs `bytes=1`); `runs` with no IDs prints nothing. [The
   reference](../reference/cli.md#allmyram-sink-query) says the rows are one
   JSON object a line, so a reader that parses each line as JSON fails on it.
   `runs` and `hoard` read these answers without trouble. Fixed after the
   trial in a51c92a: an answer with no rows is no bytes. The sink on `alpha`
   ran the earlier build throughout.
2. **`runs --no-sink --json` leaves out `sink.name`.** The laptop has a sink,
   and [the JSON reference](../reference/hoard-json.md#sink) says `name` is
   left out only when the laptop has none (it now adds: or when its local
   files cannot name the sink). Fixed after the trial in c1ceba1.

Nothing else differed from the references.

## Not tried

- The degraded answers of an older sink and a sink without DuckDB, on the real
  host (see Step 3).
- A sink that is down (see Step 6).
- `quiet` and `lost` runners: every runner was awake.
- A sink that answers busy: six queries at once were all answered within the
  3 s wait for a slot.
- A run whose sink ending lacks its finished time.
