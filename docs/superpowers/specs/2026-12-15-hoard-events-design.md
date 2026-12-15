# Live events: the format of `follow` and `watch`

Status: draft for Gavin, 2026-12-15. This fills in part 3 of
[the hoard app design](2026-12-14-hoard-app-design.md) ("Live state,
pushed"). That design left field names and shapes to the builder; part 2
showed that shapes settled by builders one at a time do not add up to one
contract, so this page settles them before any code. Nothing here is built.

## What it is for

The Mac app, and anything else that wants to show the hoard as it is now,
reads one stream and keeps a picture current without polling. `allmyram
watch` prints that stream as JSON lines, and `allmyram serve` will send the
same events as WebSocket messages. Under it, the sink's `follow` command
feeds one laptop.

## Measured first

On the Linux test host's sink, 2026-12-15, with three runners:

| What | Measured |
|---|---|
| Metrics batches an hour, all runners | 244 to 316 |
| Largest metrics batch | 3.4 kB |
| Logs batches an hour (job output and run ends) | 4 to 15, up to 33 kB each |

So the sink hears about five small batches a minute. A stream of whole
objects, with no deltas and no compression, is a few kilobytes a minute.
Job output is the only large thing the sink receives, and it stays out of
the stream.

## One rule for a viewer

**Every event carries a whole object in a shape
[the JSON reference](../../reference/hoard-json.md) already defines, and a
viewer replaces what it holds by key.** There are no deltas and nothing to
replay. A viewer that understands `hoard --json` and `runs --json`
understands the stream.

Rules shared with that reference: times are UTC with nine fractional
digits; fields may be added and none renamed; a viewer ignores event types
and fields it does not know.

## What `watch` prints

One JSON object a line. Every event has `type` and `time` (the laptop's
clock when it printed the event).

| `type` | Carries | Sent when | A viewer does |
|---|---|---|---|
| `snapshot` | `health`: a whole `Health` object | first on every connection to the sink, and so after every reconnect | replaces everything it holds about runners, the sink and certificates |
| `runner` | `runner`: one runner, as in `Health.runners` | a heartbeat from it arrives; or its state changes to `quiet` or `lost` | replaces that runner by `name` |
| `run` | `run`: one `Run`, as in `RunList.runs` | a heartbeat first lists the run; the sink sees it end; its runner goes quiet while it runs (state `unknown`) | replaces that run by `run_id`, or adds it |
| `disconnected` | `error`: why, in words | the stream to the sink is lost | marks its picture stale, keeps showing it |
| `connected` | nothing more | the stream is back; a `snapshot` follows at once | waits for the snapshot |

Notes on what those rows mean:

- A `runner` event arrives about every 30 seconds for each runner that is
  up. Its `active_runs` is the whole list, so a run that left the list
  without an end event is gone from it.
- A `run` event has the same fields `runs --json` would give that run at
  that moment: the ledger's `submit` when this laptop sent it, `elsewhere`
  when it did not, `live` while it runs, `end` once it has ended. A run
  from elsewhere gets an event when it ends too, so a viewer can drop it,
  as `runs` does.
- A run's ending the sink gives is saved to the ledger, as `runs` saves it.
- `snapshot` does not carry the run history. A viewer that shows history
  reads `runs --json` (later `GET /v1/runs`) once and applies `run` events
  to it.
- States are judged as in the reference: `up` within 60 seconds of a
  heartbeat by the sink's clock, then `quiet`, or `lost` if a run was in
  flight.
- `watch` never prompts for the owner key. With the day key busy or no
  sink, it prints `disconnected` with the reason and keeps trying.

`watch` reconnects after 1, 2, 4 seconds and so on up to 30, and resets
when a snapshot arrives. It exits only when its output closes or it is
interrupted.

## What the sink sends on `follow`

This is between the sink and the laptop, and a viewer never sees it. JSON
lines again:

| `type` | Carries | Sent when |
|---|---|---|
| `snapshot` | `sink_started`, `time`, and `runners`: for each runner the sink has heard from since it started, its latest heartbeat and the runs in it | first, once |
| `heartbeat` | one runner's reading and its active runs, with the heartbeat's own time and the sink's clock on arrival | each metrics batch that holds a heartbeat |
| `run_end` | one run's ending, the fields of the `runs` query's row | each logs batch that holds a run end |
| `runner_quiet` | the runner's name and the time of its last heartbeat | 60 seconds pass with no heartbeat from it |

- The sink keeps, in memory, the latest heartbeat of each runner. Nothing
  reads the files and DuckDB is not involved, so live health works on a
  sink without DuckDB.
- That table is empty when the sink starts. `sink_started` tells the laptop
  how long the sink has been listening: a runner the sink has not heard
  from is shown with a null state for the first 60 seconds, and `quiet`
  after.
- The sink's store never waits for a follower. Each follower has a small
  queue; one that falls behind is disconnected, reconnects, and gets a new
  snapshot, which is why no event ever needs replaying.
- A laptop holds one `follow` stream. At most 8 followers per sink; the
  ninth is refused with words that say so.
- An older sink answers `follow` as an unknown command; `watch` prints
  `disconnected` with "the sink is too old to follow; upgrade it" and
  retries slowly.

## Not in the stream

- Job output. It is fetched per run with the `output` query.
- Usage totals. `usage` stays a query.
- Runs that this laptop submitted and no heartbeat has listed yet (see the
  question below).

## Open question for Gavin

A job you start with `allmyram run` is written to the ledger at once, but
the sink first hears of it at the runner's next heartbeat, up to 30 seconds
later. As drawn above, the app would show a new run only then.

The alternative: `watch` also notices new lines in the laptop's own ledger
(checking the current week's file every second or two) and sends a `run`
event as soon as a job is submitted, in state `started`, or `no_reply` if
the runner never answers. That is about 80 more lines, and it is the only
way a submit whose reply was lost shows up live.
