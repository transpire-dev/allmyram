---
search:
  exclude: true
---

# The hoard API over HTTP: `allmyram serve`

Status: draft, 2026-12-15. Written and built overnight at Gavin's direction;
the calls marked "my call" are for him to check.

This is part 4 of [Seeing the hoard](2026-12-14-hoard-app-design.md), which
decides the endpoints, the token, loopback only, the ready line, exit on a
closed standard input, and a WebSocket over plain HTTP/1.1. This page is the
contract a viewer codes against. The JSON shapes are those of
[Runs and hoard JSON](../../reference/hoard-json.md); nothing here adds a
shape of its own beyond the small ones below.

## Measured first

From the laptop against the real hoard on 2026-12-15, with a client built
from main:

| Call | Time | Answer |
|---|---|---|
| `hoard --json` | 1.3 to 1.5 s | 1 kB |
| `runs --json`, 24 h, 7 d, 30 d | 0.7 s | 5 to 8 kB, 7 runs |
| `runs --json --no-sink` | 0.05 s | 8 kB |
| `sink-query output RUN` | 0.2 to 0.3 s | at most 256 KiB by the sink's own limit |

So every endpoint can ask afresh on each request, with no cache in `serve`.
The slow part is the sink's DuckDB, and a viewer that wants a list at once
asks with `sink=0`.

## Starting and stopping

- `allmyram serve [--config FILE] [--listen ADDR]`. `ADDR` defaults to
  `127.0.0.1:0`. An address that is not loopback is refused.
- When it is listening it prints one line on stdout and nothing more there:
  `{"listen":"127.0.0.1:49152","token":"…","version":"…"}`. The token is 32
  random bytes, base64url.
- It exits 0 when its standard input reaches end of file, and on SIGINT or
  SIGTERM. Warnings go to stderr, one a line.
- It never prompts for the owner key. A request that would need to is
  answered with the `day_key_busy` or expiry error the CLI gives.

## Every request

- Must carry `Allmyram-Token: TOKEN`. Without it or with another: 401.
- `Host` must be the listening address, by number or as `localhost`: else 403.
- A request with an `Origin` header is refused with 403: no browser page is a
  client yet (my call; the web app's design lifts this).
- Answers are `application/json`. An error is `{"error":"words"}` with a
  status: 400 a bad parameter, 401, 403, 404 no such run or path, 405, 409
  cancel refused, 502 the runner or sink could not be reached, 503 too many
  viewers.

## Endpoints

| Request | Answer |
|---|---|
| `GET /v1/hoard` | a `Health`, as `hoard --json` |
| `GET /v1/runs?since=&repo=&runner=&state=&sink=` | a `RunList`, as `runs --json` with the same flags; `sink=0` is `--no-sink`; `since` defaults to `24h` |
| `GET /v1/runs/ID` | `{"run":Run,"sink":SinkStatus}`; `ID` is a run's `key` or its `run_id`; found in the whole ledger |
| `GET /v1/runs/ID/output?stdout=N&stderr=N` | `{"frames":[…],"more":bool}`: the sink's `output` rows without their `more` field, from those offsets (default 0) |
| `POST /v1/runs/ID/cancel` | `{"cancelled":true}`; 409 with the CLI's words when the runner is still stopping the sandbox; 404 for a run that never started |
| `GET /v1/events` | a WebSocket, below |

A `RunList` or run whose sink could not be asked is still a 200: its `sink`
object says so, as on the command line.

## Events

- One text message per event, each exactly a line `allmyram watch` would
  print.
- `serve` runs one `watch` inside itself however many viewers connect, started
  with the first viewer and kept until `serve` exits (my call: stopping it
  with the last viewer saves little and makes the next connection slow).
- A new viewer first receives a `snapshot` built from what `serve` holds, if
  it holds one: the last `Health`, with each runner as the latest `runner`
  event gave it. If the sink is out of reach it then receives the latest
  `disconnected`. If `serve` holds no snapshot yet, the viewer receives the
  latest `disconnected` if there is one. Either way it is not held back: it
  gets live events at once, and the snapshot when `watch` sends it. With no
  sink configured, `watch` sends one `disconnected` saying so ("the laptop
  has no sink") and no snapshot, so a viewer learns why
  (Gavin, 2026-12-15).
- Runs are not in that snapshot, as with `watch`. A viewer connects to events
  first, waits for the first event of any type (a `disconnected` will do),
  then asks `/v1/runs`, and applies events by key from then on.
- Liveness: `serve` pings every 15 s and closes a viewer that has not
  answered within 30 s. The viewer may ping too. This is the "still alive"
  sign part 3 left for here.
- A viewer that falls 256 events behind is closed with status 1013; it
  reconnects and starts again as a new viewer, above. At most 16 viewers; the next is refused
  with 503.
- Messages from the viewer are ignored.

## What is left to the builder

- The WebSocket library: `github.com/coder/websocket` unless reading it
  turns up a reason against.
- Where the code lives: a package `internal/serve`, using `internal/hoard`
  for everything it answers.
- `Hoard.Run` for one run by key or run ID, and how cancel finds the runner
  from the ledger.

## Not in this part

TLS, a browser client, a fixed port, more than one config, and any write
other than cancel.
