# The hoard over HTTP: `allmyram serve`

`allmyram serve` answers the hoard's questions over HTTP on loopback, for
the Mac app and any later viewer. It serves the documents of
[Runs and hoard JSON](hoard-json.md), which this page does not repeat, and
a few small shapes of its own, given here. A viewer codes against this
page.

## Starting and stopping

```
allmyram serve [--config FILE] [--listen ADDR]
```

- `ADDR` defaults to `127.0.0.1:0`, a port the system picks. An address
  that is not loopback is refused.
- Once it is listening it prints one line on stdout, and nothing more
  there:

  ```json
  {"listen":"127.0.0.1:49152","token":"q3Jx8m0Zr5tY1uVwB2cD4eF6gH8iJ0kL2mN4oP6qR8s","version":"v0.1.0"}
  ```

  `token` is 32 random bytes, base64url without padding, new each start.
- It exits 0 when its standard input reaches end of file, and on SIGINT or
  SIGTERM. A viewer that starts it gives it a pipe, so `serve` stops when
  the viewer does, however the viewer ends. Warnings go to stderr, one a
  line.
- It never asks for the owner key. A request that would need
  the day key renewed, or that finds another `allmyram` process holding
  it, is answered with the words the command line gives for that.

## Every request

- Must carry `Allmyram-Token: TOKEN`. Without it, or with another: `401`.
- `Host` must be the listening address, by number or as `localhost` with
  its port: else `403`.
- A request with an `Origin` header is refused with `403`: no browser page
  is a client yet.
- Every HTTP answer is `application/json`, but for the `101` that upgrades
  `/v1/events` to a WebSocket. An error is

  ```json
  {"error":"run \"k9\": no such run in this laptop's ledger"}
  ```

  with one of these statuses. An output's or a cancel's `502` carries
  `day_key_problem` too when the laptop's day key stopped it, so a new one
  (`allmyram renew-day-key`) mends it: `ended`, `missing` or `broken`, as
  in [`hoard --json`'s sink](hoard-json.md); it is left out otherwise. Read
  it, never `error`'s words. A run's own answer is a `200` whose `sink`
  says so instead.

| Status | When |
|---|---|
| `400` | a parameter that cannot be read, such as `since=soon` or a negative offset; one the path does not take, so that a typo is seen; one given twice |
| `401` | no token, or the wrong one |
| `403` | a `Host` that is not the listening address, or any `Origin` |
| `404` | no such path; no run with that key or run ID in this laptop's ledger, read whole; for output and cancel, a run that never started, or whose run ID this laptop never heard (its submit's reply was lost) |
| `405` | a method the path does not take |
| `409` | cancel refused because the runner is still stopping the run's sandbox, with the runner's words |
| `500` | the laptop's own files cannot be read well enough to answer: `client.json` or the files naming the sink, or the ledger, including a run not found in a ledger that could not be read whole |
| `502` | the runner or the sink could not be reached or asked, the day key's words included; the laptop has no sink, for output; the runner refused a cancel for any reason but a sandbox still stopping, with its words |
| `503` | too many viewers of `/v1/events` |

A list, a health or a run whose sink could not be asked is still a `200`:
its `sink` object says so, as on the command line.

## Endpoints

| Request | Answer |
|---|---|
| `GET /v1/hoard` | a [`Health`](hoard-json.md#health), as `hoard --json` |
| `GET /v1/runs?since=&repo=&runner=&state=&sink=` | a [`RunList`](hoard-json.md#runlist), as `runs --json` with the same flags; `since` defaults to `24h`; `sink=0` is `--no-sink` |
| `GET /v1/runs/ID` | `{"run":Run,"sink":SinkStatus}` |
| `GET /v1/runs/ID/output?stdout=N&stderr=N` | `{"frames":[…],"more":bool}` |
| `POST /v1/runs/ID/cancel` | `{"cancelled":true}` |
| `GET /v1/events` | a WebSocket of events, below |

`ID` is a run's `key` or its `run_id`, looked up in this laptop's whole
ledger, every week of it. A run from elsewhere, which only the sink knows,
is not found.

The time each request takes is that of its command, with one exception:
the sink gets 10 seconds for `hoard` and one run, as `allmyram hoard` and
`allmyram runs` give it, and 30 for the run list and output, as
`sink-query` gives it; cancel, like `allmyram cancel`, has no limit of its
own beyond the runner connection's. `serve` builds every answer afresh, with no
cache of its own; like `runs`, it reads an ending the sink gave from the
ledger, where `runs` saved it, and does not ask for it again. A viewer that
wants a list at once asks with `sink=0`, then again without it.

### `GET /v1/hoard`

```json
{"time":"2026-12-15T14:07:00.250000000Z","verdict":"attention","problems":[{"level":"attention","text":"alpha's certificate expires in 3 days"}],"notes":[],"runners":[{"name":"alpha","state":"up","last_heartbeat":"2026-12-15T14:06:59.850000000Z","age_seconds":0.4,"hoardable_bytes":8589934592,"available_for_jobs_bytes":2147483648,"active_runs":[],"host_cert":{"expires":"2026-12-18T20:00:00.000000000Z","days_left":3}}],"sink":{"name":"collector","asked":true,"answered":true,"day_key_busy":false,"host_cert":{"expires":"2027-01-14T00:00:00.000000000Z","days_left":29}},"laptop":{"day_key":{"expires":"2026-12-16T09:00:00.000000000Z","days_left":0},"client_cert":{"expires":"2026-12-16T09:00:00.000000000Z","days_left":0}}}
```

`verdict` and `problems` are the hoard in a word and, worst first, each
problem with its level and a sentence: see [Verdict](hoard-json.md#verdict).
`notes` are the runs past their [usual time](hoard-json.md#usual-time),
which change neither.

### `GET /v1/runs`

```json
{"runs":[{"key":"6f1c0e2a9b7d4c3e","run_id":"r-00000000000000a1","runner":"alpha","state":"running","submitted":"2026-12-15T14:01:02.000000000Z","started":"2026-12-15T14:01:03.500000000Z","submit":{"repo_path":"/src/example","repo_key":"3b18e512dba79e4c8300dd08aeb37f8e728b8dad","snapshot":"9fceb02d0ae598e95dc970b74767f19372d61af8","image":"busybox","command":["just","check"],"limits":{"memory_bytes":2147483648,"cpu_millis":2000,"pids":1024},"client_version":"v0.1.0"},"live":{"seen":"2026-12-15T14:06:59.850000000Z","age_seconds":0.4,"memory_bytes":1048576,"cpu_seconds":12.5},"duration_seconds":357.75}],"ledger":{"skipped_lines":0,"unread_files":[]},"sink":{"name":"collector","asked":true,"answered":true,"day_key_busy":false}}
```

| Parameter | Default | As `runs` |
|---|---|---|
| `since` | `24h` | `--since`: a Go duration such as `90m`, whole days such as `7d`, or `all` |
| `repo` | | `--repo`: a path on this machine, to any clone or worktree of the repo |
| `runner` | | `--runner` |
| `state` | | `--state`: `no_reply`, `started`, `running`, `unknown` or `ended` |
| `sink` | `1` | `0` is `--no-sink`: the ledger alone, with no connection |

### `GET /v1/runs/ID`

```json
{"run":{"key":"6f1c0e2a9b7d4c3e","run_id":"r-00000000000000a1","runner":"alpha","state":"ended","submitted":"2026-12-15T14:01:02.000000000Z","started":"2026-12-15T14:01:03.500000000Z","ended":"2026-12-15T14:09:11.000000000Z","submit":{"repo_path":"/src/example","repo_key":"3b18e512dba79e4c8300dd08aeb37f8e728b8dad","snapshot":"9fceb02d0ae598e95dc970b74767f19372d61af8","image":"busybox","command":["just","check"],"limits":{"memory_bytes":2147483648,"cpu_millis":2000,"pids":1024},"client_version":"v0.1.0"},"end":{"state":"Exited","reason":"Completed","exit_code":0,"from":"client"},"duration_seconds":487.5},"sink":{"name":"collector","asked":true,"answered":true,"day_key_busy":false}}
```

The run is the one `runs` would list, found however old it is, joined with
the sink as `runs` joins it: within 10 seconds the sink is asked whether it
is running and, when the run has a run ID and the ledger holds no ending
from the sink for it, how it ended. `sink` says how that went.

A run in a macOS VM (`allmyram run --target macos`) has `"target":"macos"`
in its `submit`, an empty `image` and zero `limits`: only its time limit
applies. A Linux run has no `target`, and neither does a run the ledger
recorded before targets were.

```json
{"run":{"key":"0c4f9a7e21d3b856","run_id":"r-00000000000000b2","runner":"macbook","state":"ended","submitted":"2026-12-15T14:01:02.000000000Z","started":"2026-12-15T14:01:40.000000000Z","ended":"2026-12-15T14:04:00.000000000Z","submit":{"target":"macos","repo_path":"/src/example","repo_key":"3b18e512dba79e4c8300dd08aeb37f8e728b8dad","snapshot":"9fceb02d0ae598e95dc970b74767f19372d61af8","image":"","command":["swift","test"],"limits":{"memory_bytes":0,"cpu_millis":0,"pids":0},"time_limit_seconds":900,"client_version":"v0.1.0"},"end":{"state":"Exited","reason":"Completed","exit_code":0,"from":"client"},"duration_seconds":140},"sink":{"name":"collector","asked":true,"answered":true,"day_key_busy":false}}
```

### `GET /v1/runs/ID/output`

```json
{"frames":[{"binary":false,"bytes":6,"offset":0,"stream":"stdout","text":"hello\n","time":1797343620250000001}],"more":false}
```

The rows of the sink's [`output`](sink-queries.md#output) query for the
run's `run_id`, each as the sink sent it but without its `more` field, from
the offsets `stdout` and `stderr` (bytes of each stream already read, 0 when
left out). `more` is true when frames remain past these, as when the answer
reached the sink's 256 KiB limit: ask again from each stream's last
`offset` plus its `bytes`. A frame's `time` is the sink's: whole
nanoseconds since the epoch, as a JSON number. `frames` is `[]` when there
are none.

The sink is asked to read only its hourly files from about the run's submit
to now: as many hours back from its current hour as the run's submit in the
ledger is old, rounded up, and one hour more. The sink counts back, and
names its files, by its own clock, so a steady difference between the
laptop's clock and the sink's does not matter; the extra hour allows for
that difference changing by up to an hour while the run's output arrives. A
run the ledger has no submit for, such as one this laptop only attached to,
is asked for from every file the sink keeps. Serve keeps what it read of
the ledger for output and cancel, once it has read the whole ledger, and
reads it again when a ledger file has changed, or after a read that could
not read every file.

### `POST /v1/runs/ID/cancel`

```json
{"cancelled":true}
```

Cancels the run on the runner the ledger names, as `allmyram cancel` does.
Cancelling a run that has ended and whose sandbox is stopped does nothing,
and is still `200`. A run whose sandbox the runner is still stopping, ended
or not, gives `409`, with the runner's words:

```json
{"error":"runner \"alpha\": run r-00000000000000a1 is not stopped yet: the warden could not stop it, and the runner keeps trying (details in the runner's log)"}
```

Unlike `allmyram cancel`, `serve` never renews the runner's host
certificate on the way, and never renews the day key.

A run with no run ID gives `404`: one the runner refused never started, and
one whose submit got no reply has a run ID this laptop never heard, so it
cannot name the run to its runner. When part of the ledger cannot be read,
and the run's run ID may be in that part, it is `500` instead. Any other refusal from the runner is a
`502` with the runner's words.

## `GET /v1/events`

A WebSocket over plain HTTP/1.1, carrying the hoard as it changes.

- One text message per event, each exactly a line
  [`allmyram watch`](hoard-json.md#events-allmyram-watch) would print.
- `serve` runs one watch inside itself however many viewers connect,
  started with the first viewer and kept until `serve` exits.
- A new viewer first receives a `snapshot` built from what `serve` holds,
  if it holds one: the last `Health`, with each runner as the latest
  `runner` event gave it. If the sink is out of reach it then receives the
  latest `disconnected`. If `serve` holds no snapshot yet, the viewer
  receives the latest `disconnected`, if there is one. Either way it is not
  held back: live events follow at once, and the snapshot when `watch`
  sends it. A laptop with no sink gets one `disconnected`, with `error`
  `the laptop has no sink` and `sink.skipped` the same, and never a
  snapshot; `/v1/hoard` and `/v1/runs` still answer.
- If the watch inside `serve` stops, as it does when the laptop's own
  files cannot be read, `serve` sends a `disconnected` of its own, with
  `error` `allmyram serve could not watch the hoard: ` and the reason, and
  no `sink`, since `serve` has not asked the sink. It holds that event as
  the latest `disconnected`, so a viewer always gets a first event, until a
  `connected` or `snapshot` follows. It starts the watch again after
  1 second, then 2, 4 and so on up to 30, starting again from 1 after a
  watch that ran longer than 30 seconds.
- Runs are not in that snapshot. A viewer connects to events first, waits
  for the first event of any type (a `disconnected` will do: `watch` has
  then read the ledger), then asks `/v1/runs`, and applies `run` events by
  key from then on, by the
  [rules for a viewer](hoard-json.md#rules-for-a-viewer).
- `serve` pings every 15 seconds and closes a viewer that has not answered
  within 30. The viewer may ping too.
- A viewer that falls 256 events behind is closed with status `1013`; it
  reconnects and starts again as a new viewer, above. At most 16 viewers; the next is refused
  with `503`.
- Messages from the viewer are ignored.

```json
{"type":"runner","time":"2026-12-15T14:07:30.250000000Z","runner":{"name":"alpha","state":"up","last_heartbeat":"2026-12-15T14:07:29.850000000Z","age_seconds":0.4,"hoardable_bytes":8589934592,"available_for_jobs_bytes":2147483648,"active_runs":[],"host_cert":{"expires":"2027-01-14T00:00:00.000000000Z","days_left":29}}}
```

## Not served

TLS, a browser client, a fixed default port (`--listen` can name one),
more than one config, and any write other than cancel.
