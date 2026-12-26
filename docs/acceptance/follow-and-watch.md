---
search:
  exclude: true
---

# Live events acceptance: `follow` and `allmyram watch` on the laptop, three runners and the sink

These runs went from Gavin's laptop (macOS 27.2, arm64) on 2026-12-15, between
18:09 and 18:30 Pacific time (2026-12-16 02:09 to 02:30 UTC), with the
default client config. Times below are UTC, as `watch` prints them. The client
under test was built from `wip/hoard-app-design` at 2dd220d into a scratch
directory (`v0.1.3-0.20261216015654-2dd220d3cff2`); the installed client,
v0.1.2, was not replaced. A client was also built from `main` at 40e6f85 into
the scratch directory, for Step 3. The design is [the live events
design](../superpowers/specs/2026-12-15-hoard-events-design.md), and the
events are those of [Runs and hoard JSON](../reference/hoard-json.md#events-allmyram-watch).

The machines, with the names this page uses:

| Name | Machine | Build |
|---|---|---|
| `alpha` | the Linux test host, which also runs the sink | runner at 2dd220d (`v0.1.3-0.20261216015654-2dd220d3cff2`), started 02:04:32 |
| `collector` | the sink, on the Linux test host | the same binary, started 02:04:32 |
| `bravo` | the desktop runner | v0.1.2 at the part 2 trial; not checked again |
| `charlie` | the Mac runner | v0.1.2 at the part 2 trial; not checked again |

Steps 3 to 6 administered nothing on any host; Step 7 restarted the sink's
service twice, at 02:43 and 04:30 UTC, and was run with a client built at
2da856f. Otherwise the trial only read over ssh
(`systemctl is-active`, `systemctl show`, `journalctl -u allmyram-sink`,
`allmyram version`). Its jobs ran `docker.io/library/alpine:3.20` on `alpha`
from a scratch git repository with `--no-compose --cpus 1 --memory 1G
--time-limit 2m`, and added lines to the laptop's real ledger. No command
prompted for Touch ID. The raw event files stay in the scratch directory.

## Step 1: new laptop, old sink — not run on real machines

The sink on `alpha` had already been upgraded to this branch, with the owner's
approval, before the trial began, so a new `watch` against a v0.1.2 sink could
not be seen. What it would show, `disconnected` with `sink "collector": the
sink is too old to follow; upgrade it` and a retry 5 minutes later, is covered
in parts. `TestFollowOlderSink` (`internal/client`) and
`TestFollowSinkOlderSink` (`internal/owner`) have a test SSH server answer
`follow` as an unknown command, as v0.1.2 does, and check that it becomes
"too old". `TestWatchOlderSinkRetriesSlowly` and the `too old` case of
`TestWatchRetrySchedule` (`internal/hoard`) start from that error, already
classified, and check the event and the 5-minute retry. The `disconnected`
case of `cmd/allmyram/watch_test.go` checks how the event is printed. No
test runs `watch` end to end against a server that refuses `follow`, and no
v0.1.2 sink binary answered a `follow` in this trial.

## Step 2: the sink upgraded

Done before the trial. `alpha`'s `allmyram version` is
`v0.1.3-0.20261216015654-2dd220d3cff2`, and `allmyram-sink` and the runner
were active.

## Step 3: old laptop, new sink

The installed v0.1.2 client has no `hoard`, `runs` or `sink-query`: its
command list ends at `sync-sink` (`allmyram: unknown command`). So the step
was run with a client built from `main` (40e6f85), which has the part 2
commands but not `follow`, against the new sink:

| Command (main build) | Exit | Wall time | Result |
|---|---|---|---|
| `hoard` | 0 | 1.72 s (started the tunnel) | three runners `up`, `sink collector: answered`, every certificate line |
| `runs` | 0 | 0.72 s | the ledger's runs with the sink's endings |
| `sink-query runners` | 0 | 0.53 s | three rows, as in the part 2 trial |
| `sink-query active` | 0 | | no rows, no bytes |
| `hoard --json`, `runs --json` | 0 | | `sink`: `{"name":"collector","asked":true,"answered":true,"day_key_busy":false,...}` |

The v0.1.2 client's own use of the new sink was seen in Step 4: a job it sent
ran, and its heartbeats and ending reached the sink and `watch`. **Pass**,
with the v0.1.2 commands substituted as above.

## Step 4: events

`nohup ./allmyram watch > events.jsonl 2> events.err` ran from 02:10:53 to
02:15:21 (interrupted with SIGINT; exit 0, stderr empty). The sink logged
`follower joined` at 02:10:53 and `follower left ... reason="the session
ended"` at 02:15:21.

The first line was a `snapshot` (02:10:53.952) with all three runners `up`,
the sink answered, and the laptop's day key and client certificate. Then
`runner` events came every 30 s for each runner, each 5-9 ms after the
heartbeat's own time: `alpha` at :02 and :32, `bravo` at :24 and :54,
`charlie` at :20 and :50.

### Three jobs

| Job | Event | Ledger or heartbeat time | Event time | Delay |
|---|---|---|---|---|
| `sh -c 'sleep 45; echo done'` (key `e272…`, `r-73a6…`) | `run` `no_reply` | submit 02:11:04.007910 | 02:11:04.111650 | 104 ms |
| | `run` `started` | started 02:11:04.453446 | 02:11:04.554912 | 101 ms |
| | `runner` `alpha` listing it, and `run` `running` with `live` | heartbeat 02:11:32.441699 | 02:11:32.448559 | 7 ms (28 s after `started`, the next heartbeat) |
| | `run` `ended`, `end.from` `client`, `Completed` 0 | ended 02:11:50.482203 | 02:11:50.583942 | 102 ms |
| | `run` `ended`, `end.from` `sink` | the sink's ending, 02:11:50.451837254 | 02:11:50.659254 | 207 ms (two clocks) |
| `false` (key `b3f4…`, `r-91ce…`) | `run` `no_reply` | submit 02:11:53.933773 | 02:11:54.036589 | 103 ms |
| | `run` `started` | started 02:11:54.375165 | 02:11:54.476688 | 102 ms |
| | `run` `ended`, `client`, `Error` 1 | ended 02:11:55.391322 | 02:11:55.492751 | 101 ms |
| | `run` `ended`, `sink`, `Error` 1 | the sink's ending, 02:11:55.380360963 | 02:11:55.524413 | 144 ms |
| v0.1.2 client, `sleep 45` (`r-6af3…`, from elsewhere) | `runner` `alpha` and `run` `running`, `elsewhere` true, with `live` | heartbeat 02:12:02.441701 | 02:12:02.446971 | 5 ms (submitted 02:11:59.3) |
| | `run` `ended`, `elsewhere` true, `end.from` `sink` | the v0.1.2 client returned at 02:12:46.09 | 02:12:46.236312 | |

Every ledger event came 101-104 ms after its line was written: the ledger
watcher's settling time (`ledger.Settle`, 100 ms). The failing job's events
came in order, `no_reply`, `started`, `ended` from the laptop, then `ended`
from the sink; its sink ending arrived 31 ms after the laptop's own ending
and after its `started` line, and was not lost. It never appeared as
`running`: no heartbeat came while it ran. The sink's endings of the
laptop's two runs were each saved to the ledger once (`"from":"sink"`), by
`watch`, as no `runs` ran in between; the run from elsewhere's ending was
sent and not saved, as the reference says.

After the trial, the last `run` event for each of the laptop's two keys was
compared with that run in `runs --json`: identical, field for field.

Step 4 **passes**: a snapshot first, a `runner` event every 30 s for each up
runner, ledger events within 105 ms, `running` from the next heartbeat, and
`ended` from both sides. Finding 2 is about the `runner` events an ending
also brings.

### Checked by machine

Over all 39 lines (`jq`):

- Every line parses as one JSON object; re-encoding each with `jq -c` gives
  the file byte for byte, so each line is compact and whole, ending in a
  newline.
- Every event has a string `type` and a `time`, and every time string in the
  file (event times, heartbeats, certificate expiries, run times) matches
  `^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{9}Z$`. The laptop's times end in
  `000`: macOS gives microseconds.
- Types: 1 `snapshot`, 27 `runner`, 11 `run`.
- Every `runner` object, in events and in the snapshot, has all of
  `active_runs`, `age_seconds`, `hoardable_bytes`, `host_cert`,
  `last_heartbeat`, `name`, `state`.
- Every `run` event has a `key` or a `run_id`: the laptop's runs carry `key`
  (and `run_id` once started); the run from elsewhere carries `run_id` and
  `elsewhere`. `no_reply` and `started` runs carry `submit`; `running` ones
  `live`; `ended` ones `end` and the figures. No `ended` event lacked an
  `end`.

### Snapshots

One snapshot in 4 min 28 s, the one that opened the stream. The laptop's
files did not change, so none followed: no snapshot came without a change.
Each of the three short `watch`es below and the Step 5 `watch` likewise sent
exactly one. A snapshot sent because the files changed was not seen.

### A runner going quiet

`charlie` sent its last heartbeat at 02:13:20.530807 and then fell silent:
the sink logged `timeout waiting for PING response runner=charlie` at
02:13:50 and failed dials to it from 02:14:01 on. At 02:14:20.538958 `watch`
sent a `runner` event for `charlie` with state `quiet` and `age_seconds`
60.004566118, from the sink's word; the short `watch`es after it opened with
`charlie` `quiet` in their snapshots (ages 65.9 and 74.2 s). The trial did
not touch the Mac, and did not try to wake it.

### Followers joining and leaving

Three more `watch`es were started and interrupted (SIGINT after their
snapshot and 5 s), at 02:14:18, 02:14:26 and 02:14:34; each exited 0 with
nothing on stderr. A fourth ran as `./allmyram watch | head -1`: `head` took
the snapshot and exited, and `watch` exited at its next event, 8 s after it
started (02:15:02). The sink's log, read over ssh:

| `watch` | `follower joined` | `follower left` |
|---|---|---|
| Step 4's | 02:10:53 | 02:15:21 |
| short 1 | 02:14:18 | 02:14:23 |
| short 2 | 02:14:26 | 02:14:31 |
| short 3 | 02:14:34 | 02:14:39 |
| `watch \| head -1` | 02:14:54 | 02:15:02 |

Five joined and five left, each `reason="the session ended"`; no follower
was left behind. **Pass.**

## Step 5: idle ten minutes

`watch` was started again at 02:16:45 (`nohup ./allmyram watch >
events-step5.jsonl`). It did not start a tunnel of its own: a `sink-query`
eight seconds before had started one, and `watch` used it. That tunnel then
had no other user that the trial knows of, so the figures below are for the
process that held `watch`'s stream. Readings at the start, 73 s after `watch` started, and ten
minutes later, with no jobs:

| Process | Reading | 02:17:58 | 02:28:03 | Change in 605 s |
|---|---|---|---|---|
| `watch` | CPU time (`ps -o time=`) | 0.03 s | 0.09 s | 0.06 s |
| | idle wake-ups (`top -l 1 -stats pid,time,idlew`, cumulative) | 3 | 32 | 29, 0.048 a second |
| | RSS | 24,704 KiB | 21,648 KiB | -3.0 MiB |
| | `lsof -p PID \| wc -l` | 17 | 17 | 0 |
| the tunnel | CPU time | 0.08 s | 0.48 s | 0.40 s |
| | idle wake-ups | 116 | 700 | 584, 0.97 a second |
| | RSS | 31,200 KiB | 32,352 KiB | +1.1 MiB (30,192 KiB a minute later) |
| | `lsof -p PID \| wc -l` | 24 | 24 | 0 |

(`lsof`'s count includes its header line.) `watch` used 0.06 s of CPU in
ten minutes: **pass** (under 1 s). Neither process grew in memory or
descriptors; the tunnel's RSS moved by about a megabyte either way between
readings.

The wake-ups do not match their expected sources one for one. The sources
`watch` has are the SSH keepalive every 15 s (4 a minute) and two runners'
events every 30 s (4 a minute; `charlie` was quiet throughout), 8 a minute;
`top` counted 2.9 a minute. `top`'s `IDLEW` counts only the wake-ups that took
the process out of idle, so it is a lower bound, and the trial has no count
of every wake-up to attribute. The tunnel, which `watch` keeps open for as
long as it runs, woke about once a second and used about seven times
`watch`'s CPU (see finding 1).

The stream sent 1 `snapshot` (the first) and 48 `runner` events from 02:16:45
to 02:28:46, 24 for each of `alpha` and `bravo`: heartbeats arrived from
known runners all along, the laptop's files were read again at most once a
minute, and they did not change, so no further snapshot came.

## Step 6: a hundred jobs at once

A scratch config directory held copies of `client.json` and `owner.pub`
only, mode 0700. `./allmyram watch --config s6cfg/client.json` printed one
event, `disconnected` with `the laptop has no sink` and `skipped` (no
`sink-record` file was copied, and that file is what names the laptop's
sink), and nothing on stderr. It asked for no other file, and made `ledger/`
(mode 0700) itself.

300 ready-made lines (a `submit`, a `started` and an `ended` from the client
for each of 100 keys, one 72,700-byte file) were appended at
02:28:35.886657 with one `cat lines >> s6cfg/ledger/2026-W51.jsonl`.

- 100 `run` events came, one for each key, all with state `ended`, `end`
  from `client`, and all with the time 02:28:35.991826: 105 ms after the
  append, one settling time. **Pass.**
- `watch`'s CPU time went from 0.02 s to 0.03 s across the append: 0.01 s,
  the resolution of `ps`.
- The 101 lines passed the same checks as Step 4's.

`watch` was interrupted (exit 0, stderr empty) and the scratch directory
deleted at 02:28:46.

## After Step 6

The Step 5 `watch` was interrupted at 02:28:46 (exit 0, stderr empty; the
sink logged its `follower left` the same second). Its tunnel exited at
02:29:47, 61 s later, as its tailcat client closed after a minute unused. A
`ps` then showed no `allmyram` process and no job of the trial's; all three
jobs had ended in Step 4. The Step 4 tunnel had likewise exited 62 s after
its `watch` (02:15:21 to 02:16:23).

Over the trial the sink logged 6 `follower joined` and 6 `follower left`, one
pair for each `watch` against the real config, before the last one below was
started.

## Step 7: the sink restarted under a watching laptop

Run twice, each time with `sudo systemctl restart allmyram-sink` on `alpha`
and one `watch` from a scratch client already connected.

### First run: failed, a fault in the laptop's tunnel

The sink was restarted at 02:43:01. `watch` printed `disconnected` 20 s
later and again at 31 s, as it should. Every retry after that was refused by
the laptop's own tunnel, and `watch` printed `connected` and a snapshot only
13 min 31 s after the restart, unaided. The snapshot showed all three runners
`up`.

The cause was in the tunnel holder (`internal/tunnel/holder.go`), in released
v0.1.2 as well. The sink's network stack lives in its process, so a restarted
sink sends no reset. The tunnel's read from the old connection never
returned, the stream stayed counted as open, and a destination with an open
stream was not redialled. It cleared when the networking library gave up on
the old connection.

Two fixes followed, both on the laptop side, each with tests that hang on the
old code:

- Once the local end of a stream has gone, the far side has 5 s of silence
  before the stream is dropped. Each byte that reaches the local side renews
  it, so a client that has finished sending and still reads is not cut.
- Each write to the far side has 60 s, never the whole transfer. A slow
  upload that keeps moving is not cut; one that has stopped is dropped.

`docs/acceptance/client-tunnel.md` has the dated note.

### Second run: passed

With a `watch` and tunnel built from `2da856f` and connected for 55 minutes,
the sink (unchanged, still the build of Step 2) was restarted at 04:30:17.

| Event | Time | After the restart |
|---|---|---|
| sink logs `follower left`, stops and starts | 04:30:17 | 0 s |
| `disconnected`, "lost the connection to sink" | 04:30:45.003 | 27 s |
| `connected` and a `snapshot` | 04:30:56.157 | 39 s |
| sink logs `follower joined` | 04:30:56 | 39 s |

One `disconnected`, one `connected`, one snapshot; `watch` and its tunnel
kept their process IDs. The tunnel's tests use ordinary sockets, so that the
real networking library honours the new deadlines was confirmed by reading
its code and by this run.

## Step 8: sleep and wake — not run

Dropped at the owner's decision. The tunnel's own acceptance covers a sleep
(`docs/acceptance/client-tunnel.md`), a test covers an unanswered keepalive,
and Step 7 exercises the same reconnect path.

## Step 9: a Touch ID prompt held open

Passed. The owner started `allmyram renew-day-key` from the installed v0.1.2
client and left its Touch ID prompt unanswered. A second `watch` from the
2da856f scratch client was started at 04:35:30, standing in for a
reconnection: the first connection and every later one are the same loop
(`followSink` in `internal/hoard/watch.go`).

| Event | Time |
|---|---|
| `disconnected`, "the day key is in use by another allmyram process, which may be waiting for Touch ID" (the text of that build; it now ends "waiting for you to approve a signature"), with `sink.day_key_busy` true | 04:35:40.433 |
| the owner answers the prompt | between the two |
| `connected` and a `snapshot` | 04:35:53.497 |

`watch` raised no prompt of its own here or anywhere in the trial, and its
stderr was empty. Both scratch `watch` processes were then stopped.

## Findings

1. **An always-on `watch` keeps the tunnel up, and the tunnel costs more
   than `watch`.** Idle for ten minutes, the tunnel used 0.40 s of CPU and
   woke from idle 584 times (0.97 a second), against `watch`'s 0.06 s and 29.
   Without `watch` the tunnel exits a minute after its last use; with it, it
   never does. Step 5's pass is for `watch` alone; the whole cost is about
   2.8 s of CPU an hour and a wake-up a second. This bears on the plan's
   question about the 15 s keepalive. The trial did not find where the
   tunnel's wake-ups come from. Possible sources are its holder's one-second
   ticker (`internal/tunnel/holder.go`), tailcat's own traffic and the SSH
   keepalives it forwards; a count of idle wake-ups cannot separate them.
2. **A run's ending can send a `runner` event with no heartbeat, once for
   each side's ending.** It happens while the runner's latest heartbeat still
   lists the run. When the 45 s job ended, `watch` sent a `runner` event for
   `alpha` with the laptop's ending (02:11:50.583942) and another with the
   sink's (02:11:50.659254), both with `last_heartbeat` 02:11:32.441699 and
   empty `active_runs`, differing only in `age_seconds`, as both endings came
   before the next heartbeat; the run from elsewhere's ending sent a third.
   The `false` job, never listed by a heartbeat, sent none. [The
   reference](../reference/hoard-json.md#events-allmyram-watch) says a
   `runner` event comes when a heartbeat arrives or the runner's state
   changes to `quiet` or `lost`; this case is not listed. The code means it
   (`runnersListing`: an ending takes the run out of the runner's active
   runs), so it is a gap in the reference, and the second event repeats the
   first. A viewer that replaces by name is not misled.
3. **Step 3 cannot be run as written.** The installed v0.1.2 client has no
   `hoard`, `runs` or `sink-query`; the step was run with a `main` build
   instead (see Step 3). A fault in the brief, not the product.

Observed, not findings against this work:

- `charlie` stopped sending heartbeats at 02:13:20 and was still quiet at
  02:29:51; the sink logged a ping timeout and failed dials to it. The trial
  did not touch it. This gave the one real `quiet` transition of the trial,
  which `watch` reported as the reference says.
- The sink logged a `query answered query=active` at 02:14:14 from this
  laptop's client key that no command of this trial sent; another process on
  the laptop used the sink then, through the same key.
- The laptop's times end in `000`: macOS's clock gives microseconds.

Nothing else differed from the references.
