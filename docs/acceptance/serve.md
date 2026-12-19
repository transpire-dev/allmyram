---
search:
  exclude: true
---

# `allmyram serve` acceptance: the laptop, one runner and the sink

These runs went from the owner's laptop (macOS 27.2, arm64) on 2026-12-16
between 07:05 and 07:17 UTC, with the default client config. The client
under test was built from `wip/sv-t4` at 3b1fb1c into a scratch directory
(`v0.1.3-0.20261216070502-3b1fb1c3bc40`); nothing was installed. The
contract is [The hoard over HTTP](../reference/serve-api.md).

| Name | Machine |
|---|---|
| `alpha` | the Linux runner the trial's jobs ran on |
| `collector` | the sink |
| `bravo`, `charlie` | the other two runners, only read |

Nothing on any machine was administered, and no shell was opened on one.
Two jobs ran on `alpha` from a scratch git repository, with
`--no-compose --image docker.io/library/alpine:3.20 --cpus 1 --memory 1G
--time-limit 5m`, and added lines to the laptop's real ledger. No command
prompted for Touch ID, and `serve` wrote nothing on stderr from start to
end.

`serve` ran with its standard input on a FIFO that a `sleep` held open.
Requests went with `curl`; the events with a small WebSocket viewer that
prints each message with the time it arrived. Times in the tables are
`curl`'s `time_total`.

## Every request is checked

| Request | Status | Time |
|---|---|---|
| `GET /v1/hoard` with the token | 200 | 1.18 s, 1.21 s |
| the same with `Host: localhost:PORT` | 200 | 1.27 s |
| no token; another token | 401 | 0.5 ms, 0.3 ms |
| `Host: example.org` | 403 | 0.4 ms |
| an `Origin` | 403 | 0.8 ms |
| `/v1/runs`, `/v1/runs/x`, `/v1/runs/x/output`, `/v1/events`, `/nowhere`, `POST …/cancel`, each without the token | 401 | 0.3 to 0.4 ms |
| WebSocket to `/v1/events`: no token; an `Origin`; another `Host` | refused 401; 403; 403, each with an `ErrorBody` | |
| plain `GET /v1/events` (no upgrade) | 400, JSON | |
| `HEAD /v1/events` | 405, `Allow: GET`, `application/json`, no body (a HEAD answer has none) | |
| `GET /v1/runs/x/cancel` | 405, `Allow: POST` | |

Every refusal was `application/json`, and each but the HEAD's had words. **Pass.**

## `/v1/runs`

| Query | Status | Time | Runs |
|---|---|---|---|
| `sink=0` | 200 | 1.2 ms | 6, all `ended`, all on `alpha`; `sink.skipped` `not asked (--no-sink)` |
| (none) | 200 | 0.81 s | the same 6; the sink asked and answered |
| `since=7d&sink=0` | 200 | 0.7 ms | 9 |
| `since=7d` | 200 | 0.62 s | 9 |
| `since=90m` | 200 | 0.62 s | 2 |
| `runner=alpha&since=7d` | 200 | 0.69 s | 9 |
| `state=ended&since=7d` | 200 | 0.63 s | 9 |
| `state=running` | 200 | 0.74 s | 0 |
| `state=no_reply&since=30d&sink=0` | 200 | 0.6 ms | 0 |
| `repo=` the scratch repository | 200 | 0.68 s | 0 (before its first job) |
| `repo=` another clone with runs, `since=30d&sink=0` | 200 | 10 ms | 2 |
| `since=soon`, `state=done`, `sink=2`, `bogus=1`, `sink=0&sink=0`, `repo=/nonexistent` | 400 each, with words | 0.3 ms (8 ms for the repo) | |

With the sink, each list took 0.6 to 0.8 s; from the ledger alone, about
1 ms. **Pass.**

## One run, its output, and cancel

A job printed its run ID, then 4000 lines of about 85 bytes to stdout and
300 to stderr, and exited 0 (1.85 s for the whole `run`).

| Request | Status | Time | Result |
|---|---|---|---|
| `GET /v1/runs/KEY` | 200 | 0.88 s | `ended`, `Exited` `Completed` 0, the sink's usage; `sink` answered |
| `GET /v1/runs/RUN_ID` | 200 | 0.73 s | the same run |
| `GET /v1/runs/nosuchrun` | 404 | 1.1 ms | `run "nosuchrun": no such run in this laptop's ledger` |
| output, page 1 (`stdout=0&stderr=0`) | 200 | 0.22 s | 541 KB of JSON, 2801 frames, `more` true |
| output, page 2 (from each stream's last `offset` plus its `bytes`) | 200 | 0.20 s | 263 KB, 1500 frames, `more` false |
| output past the end | 200 | 0.18 s | `{"frames":[],"more":false}` |
| output with `stdout=-1`, `stdout=x`, `stdout` twice, `from=0` | 400 each | | |
| output of `nosuchrun` | 404 | | |
| `POST …/cancel` of this ended run | 200 | 13 ms | `{"cancelled":true}` |
| `POST /v1/runs/nosuchrun/cancel` | 404 | 0.4 ms | |

The two pages joined, byte for byte, into what `run` had printed on stdout,
and into its stderr without `run`'s own lines. **Pass.**

## A run's events, cancel, and two viewers

Two viewers connected before the job; a third came while it ran.

| Time (UTC) | What |
|---|---|
| 07:08:35.155 | the first viewer ever connects, which starts the watch inside `serve` |
| 07:08:35.350 | its first event, a `snapshot` of three runners `up`: 195 ms, the watch's start |
| 07:08:40.547 | viewers 1 and 2 connect; each has the held `snapshot` 0.2 ms later |
| 07:08:47.800 | `allmyram run … -- sh -c 'hostname; sleep 120'` starts in the background |
| 07:08:48.398 | `run` event, `no_reply` (0.60 s after the start) |
| 07:08:48.839 | `run` event, `started`, with its run ID (1.04 s) |
| 07:09:00.258 | viewer 3 (late) connects; the `snapshot` comes 0.9 ms later |
| 07:09:02.448 | `runner` event, `alpha` with 1 active run; `run` event `running`, with `live` |
| 07:09:32.444 | `POST /v1/runs/RUN_ID/cancel`: 200 `{"cancelled":true}` in 0.27 s |
| 07:09:32.730 | `run` event, `ended`, `Stopped` `Cancelled` (0.29 s after the POST); `runner` event, `alpha` with 0 |
| 07:09:32.829 | a second `run` event `ended` for the same run, and a second `runner` event |
| 07:09:32.847 | the background `run` exits 130, `was cancelled` |

Then `GET /v1/runs/RUN_ID` (200, 0.74 s) gave `ended`, `Stopped`,
`Cancelled`, from the sink. A second `POST …/cancel` gave 200
`{"cancelled":true}` in 13 ms: cancelling a run whose sandbox is gone does
nothing and succeeds, as the contract says.

Viewers 1 and 2 received the same 14 events, in the same order, arriving
within 0.05 ms of each other. **Pass.**

## Idle for five minutes

Viewer 2 was closed and viewer 1 stayed connected, reading, from
07:09:48 to 07:14:51. Meanwhile 30 events came, all `runner` events from the three runners' heartbeats.

| Process | CPU time at start | at end | RSS at start | at end |
|---|---|---|---|---|
| `serve` | 0.24 s | 0.29 s | 24.4 MB | 13.2 MB |
| the tunnel `serve` started | 0.15 s | 0.39 s | 33.2 MB | 19.4 MB |

Five minutes cost `serve` 0.05 s of CPU and the tunnel 0.24 s. **Pass.**

## Stopping

With viewer 1 reading and a second viewer that read nothing at all
connected, the `sleep` holding the FIFO was killed at 07:16:52.9. `serve`
exited 0 **1.02 s** later. Viewer 1 got a close `1001`, `allmyram serve
is stopping`; the viewer that read nothing had its connection cut. The
tunnel `serve` had started exited by itself within a minute, as a tunnel
does once nothing uses it. **Pass.**

## The Mac app's test against this `serve`

The app core's test that starts a real `allmyram serve` builds
`./cmd/allmyram` from the checkout that holds `app/macos`, with no setting
to point it elsewhere, so the app's package was copied beside this branch
for the run and removed after. In the app's own checkout, with no `serve`,
116 tests pass, that one skips and none fails.

Against this `serve` it failed, waiting 10 s for a ready line, and every
other test that starts a process failed beside it. Tracing showed `serve`
writing its whole ready line at once; the app never read it. The app read
the child's stdout and stderr with `FileHandle.bytes`, which holds a thread
of Swift's shared pool while a pipe is quiet; its stand-in for `serve`
writes a warning at once, while `serve` writes nothing on stderr, so each
child held a thread for its life and none was left to read the ready line.
With a temporary line written to stderr at start, `serve` was ready in
under 40 ms, and 116 of the 117 tests passed in 2.4 s. `serve` stays silent
on stderr unless it has a warning; the trial's finding was fixed in the app
by `app: read serve's pipes without holding a pooled thread`, which reads
each pipe with a readability handler on a dispatch queue.

The last failure was in `serve`, not the test: with an empty `{}`
`client.json` and no owner key, `GET /v1/hoard` gave `sink.asked` true,
`answered` false, naming the missing owner key, where the contract and
the test say `asked` false, and the first event was a `disconnected`
naming the owner key, not `the laptop has no sink`. The build under test
read the owner key before it looked for a sink. `owner: say a laptop has
no sink before asking for its owner key` fixed both the answer and the
event. `app: read serve's pipes without holding a pooled thread` had
meanwhile let the test accept `asked` true with an error; `app: date a
stale picture by its newest news, and list where it looked` gave the
test's config an owner public key and restored the strict check of
`asked` false. The test's
other checks passed: 404 with words for an unknown run's details, output
and cancel; a first event; and `serve` gone within 2 s of its input
closing.

## Surprising

- A cancelled run gave two `ended` events 0.1 s apart, each with a `runner`
  event: one, it seems, from the sink's ending and one from the ending
  `run` wrote to the ledger. Both carried the same state, so a viewer that
  applies events by key shows the same thing.
- Every `GET /v1/hoard` takes about 1.2 s, and a list with the sink 0.6 to
  0.8 s, because `serve` asks the sink afresh each time, as the contract
  says. A viewer that wants a list at once asks with `sink=0`.

## Not run

- A `409` for a sandbox still being stopped; a `502` from a runner or a
  sink out of reach; a day key that has expired or is held by another
  process.
- 16 viewers and the 17th's `503`; a viewer 256 events behind (`1013`); a
  viewer that does not answer pings for 30 s.
- A laptop with no sink, and the restart of the watch when the laptop's
  files cannot be read.
- `--listen` with a fixed port, and SIGINT or SIGTERM on the real binary
  (the command's tests cover SIGTERM).
