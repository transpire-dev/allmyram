---
search:
  exclude: true
---

# Seeing the hoard: a ledger, a JSON API and a Mac app

Status: design, 2026-12-14. Not built. Kata allmyram#ja60 (the UI half),
#pxvd (the laptop reads sink data), #7q6w (list a client's runs).

## Why

Gavin wants a macOS desktop application for the hoard. He named three things
it must show:

- **History.** What ran, where, how it went, what it used.
- **Health.** Is every runner, the sink and every certificate all right.
- **Live state**, as part of health, pushed from the sink and not polled
  from each runner.

Today none of this can be answered from the laptop. `status`, `attach` and
`cancel` need a runner name and a run ID. Nothing lists runs. The sink holds
every runner's heartbeats, run ends and output, and the laptop cannot read
them (#pxvd). The sink deliberately does not know what a run *was*: the repo
and the command stay on the laptop, and the laptop keeps no record of them.

## Goals

- The laptop records every job it submits, so a run's identity can be put
  back together with the sink's figures.
- One JSON API answers history, health and live state. The CLI prints it and
  a local HTTP server serves it.
- A SwiftUI app shows it: a menu bar item and a window.
- Every piece below the app works and is tested from the CLI before a window
  exists.

## Non-goals

- A web app. Gavin expects one later (Linux, KDE); the HTTP API is what it
  will use. Nothing else is built for it now.
- Actions beyond cancelling a run. Invites, renewals, upgrades and removals
  stay in the CLI.
- History of jobs sent from another machine. The ledger is per laptop.
- Arbitrary SQL against the sink (decided on #pxvd, 2026-11-25).
- Signing, notarising or distributing the app. A local build is enough.

## Anti-goals

- Logic in Swift. If the app computes anything the CLI cannot print, the
  design has failed: agents, scripts and the later web app would lack it.
- A status shown by colour alone (Gavin, 2026-12-14). Every state has its own
  symbol and words; colour is extra.
- The sink learning what a job was. The laptop sends run IDs only.
- A second always-on process on runners or the sink.

## Approaches

For where the logic lives there was one sensible way, and Gavin confirmed it:
JSON is the API, printed by the CLI and also served over HTTP.

For the window:

- **A. Native SwiftUI app** (chosen). A real Mac app: menu bar item, system
  notifications, accessibility from the platform. Costs a second language
  and Xcode in a Go repo, and a Mac-only CI job.
- **B. Go serving a local web page.** One language, and it would work on a
  Linux desktop too. It is a browser tab, with a menu bar helper that needs
  cgo. Gavin wants this later as well as A, not in its place.
- **C. A web page in a native shell** (Wails and the like). Dropped: both
  toolchains, and still not native.

Gavin picked A, with the JSON API served over HTTP so B can follow.

## The parts, in build order

Each part is useful alone and gets its own plan. Later parts may change when
earlier ones teach us something.

1. The laptop's ledger, and `allmyram runs` over it.
2. The sink answers named queries; `runs` gains the sink's figures;
   `allmyram hoard`.
3. The sink's follow stream; `allmyram watch`.
4. `allmyram serve`: the same JSON over local HTTP.
5. The SwiftUI app.

### 1. The ledger

Decided with Gavin:

- It lives with the client's own files, in `ledger/` inside the config
  directory (`~/.config/allmyram/ledger/` by default), so it follows
  `--config` and has the directory's 0700.
- JSON lines, one file per ISO week: `2026-W51.jsonl`.
- Finished weeks are compressed with zstd to `2026-W50.jsonl.zst`. The
  current week stays plain. DuckDB 2.0.1 reads `.zst` JSON lines and one
  glob over plain and compressed files (checked 2026-12-14, noted on #ja60).
- No retention setting. Every week is kept.

My calls:

- Three kinds of line, each a whole JSON object with `kind`, `time` and
  `key` (the submit's idempotency key, which `run` already makes):
  - `submit`, written before the request is sent: runner, repo path, origin
    URL, branch, snapshot commit, command, image or Compose file and service,
    the limits asked for, the client's version.
  - `started`, when the runner's reply arrives: the run ID.
  - `ended`, when this client sees the run end: exit code, reason, and the
    usage figures from the end-of-run line. Also when the runner refuses
    the submit, so no run exists: reason `Refused`, the key and no run ID.
- No environment values, since they can carry secrets.
- Lines are appended with one `write` on a file opened `O_APPEND`, so many
  `run` processes can write at once without a lock. A line stays well under
  the size at which appends could interleave; the builder confirms the limit
  on macOS and Linux and caps a line (a very long command is truncated with a
  marker).
- The first `run` in a new week compresses older plain files: write to a
  temporary name, rename, remove the plain file, under a lock file so two
  processes do not both do it. `klauspost/compress` is already a dependency.
- A ledger that cannot be written never fails a run. `run` warns once on
  stderr and carries on.
- `attach` adds an `ended` line when it sees a run end. `cancel` only sends
  the request and never sees the end, so it adds nothing. A run attached to
  twice gets two `ended` lines; readers keep the first.

`allmyram runs` reads it:

```
allmyram runs [--since 24h] [--repo PATH] [--runner NAME] [--state STATE] [--json]
```

Without `--json` it prints a table. A submit with no `started` or `ended`
line shows as "submitted, no reply", with its key. That is the lost-reply case of #7q6w.
Cancelling by key needs the runner to look a run up by key; that is left
for #7q6w and is not part of this design.

### 2. The sink answers questions

Decided on #pxvd: queries run on the sink, next to the data. The sink runs
the DuckDB CLI on demand with `sink.sql`, from a command on its SSH server.
Named queries only.

The command is `query NAME [ARG...]`, beside the existing `runner-list`.
Rows come back as JSON lines. Arguments are validated in Go as numbers or
run IDs before they reach SQL; nothing from the laptop is pasted into SQL as
text. The queries:

| Name | Argument | Gives |
|---|---|---|
| `runners` | none | each runner's last heartbeat and latest readings |
| `runs` | run IDs on stdin | the run-end record of each, where one exists |
| `active` | none | runs with a usage reading in each runner's latest heartbeat and no run-end record |
| `usage` | hours | hoardable against used memory and CPU |
| `output` | one run ID, a starting offset | what the run printed from that offset, in order, up to a size cap per answer |

My calls:

- Who may ask: any client whose certificate chains to the owner key, which
  is who may run `runner-list` today (`sshsrv` has one rule for all
  commands). Every client in a hoard is the owner's, so any of them may read
  any run's figures and output.
- `active` and `runs` are new views in `sink.sql`; the per-run readings they
  need (`allmyram.run.memory`, keyed by `run_id`) are already sent.
- The sink finds DuckDB from a `--duckdb PATH` flag on `allmyram sink`,
  defaulting to `duckdb` on its PATH. On the Linux test host DuckDB is in Gavin's home
  directory, which the sink's user cannot reach, so installing it where the
  service can run it is a set-up step. The sink does not install it.
- Without DuckDB, `query` fails with one line saying so, and the laptop
  degrades: `runs` prints ledger-only rows, and `hoard` marks sink figures as
  unavailable and says why.
- `sink.sql` is embedded in the binary, so the sink and its views are always
  the same version.
- One query runs at a time per connection, with a time limit and DuckDB's
  memory limit set low. The builder picks both from measurements on the Linux
  test host's data.

On the laptop:

- `allmyram runs` joins the ledger with `runs` and `active`. A ledger entry
  with no `ended` line gets its ending from the sink. The sink's answer for a
  finished run does not change, so the laptop caches it in the ledger as an
  `ended` line with `"from": "sink"`. Where the client and the sink both
  recorded an ending, the sink's figures are shown: the runner measured
  them, and an older runner sends the client none.
- A run the sink knows and the ledger does not (sent from another machine)
  is listed with its runner and figures and "sent from elsewhere" where the
  repo and command would be. `watch` and the app follow the same rule.
- Certificate days left come from what the laptop already keeps and `info`
  prints (`laptopdir.HostExpiries`). The laptop signs and renews every host
  certificate, so its record is the current one; nothing is added to
  heartbeats.
- `allmyram hoard [--json]` prints health: for each runner, its state, last
  heartbeat, hoardable memory, active runs and certificate days left; for the
  sink, whether it answered and its certificate; for the laptop, its day key
  and client certificate. Runner states are `up`, `quiet` (no heartbeat for
  more than two intervals; the interval is 30 seconds on every runner) and `lost` (quiet with a run in flight). A runner
  that sleeps when idle, like a desktop, is `quiet`, shown as "asleep or
  off, last seen 14:02", and is not a problem. A runner sends nothing when it goes to sleep, so
  "asleep" is only ever inferred. A quiet runner's last active runs are
  shown as "unknown since 14:02", not as running.

### 3. Live state, pushed

The sink already receives everything as it happens. A `follow` command on
its SSH server streams it:

- On connect it sends a snapshot: each runner's latest heartbeat, from a
  small table the sink keeps in memory. This needs no DuckDB.
- Then one JSON line per event as records arrive: `heartbeat` (runner and
  its readings, with the runs active in it), `run_end`, and `runner_quiet`
  when a runner misses two intervals.
- Job output is not in the stream. It is fetched per run.
- `Store.Append` already decodes each batch to stamp the runner's name. The
  follow stream is fed from there, after the write, through a non-blocking
  send, and the in-memory table is updated in the same place. The files are
  not tailed.
- A subscriber that reads too slowly is dropped, never waited for. The sink's
  store must not block on a viewer.

`allmyram watch` holds that stream open through the tunnel holder (the
holder already serves sinks as members, and keeps a connection for as long
as a stream is open on it, as it does for `attach`), adds the
ledger's identity to each run it knows, and prints JSON lines. It reconnects
with backoff and prints a `disconnected` and `connected` event around a gap,
so a viewer can show that its picture is stale.

### 4. The API over HTTP

`allmyram serve` serves the same JSON:

| Request | Same as |
|---|---|
| `GET /v1/hoard` | `hoard --json` |
| `GET /v1/runs?since=&repo=&runner=&state=` | `runs --json` |
| `GET /v1/runs/ID` | one run, with its usage |
| `GET /v1/runs/ID/output` | the run's output, from the sink |
| `POST /v1/runs/ID/cancel` | `cancel` |
| `GET /v1/events` | `watch`, as a WebSocket: one JSON event per message |

My calls:

- It listens on loopback only, on a port it picks unless `--listen` says
  otherwise, and prints one JSON line with its address and a random token
  when ready. Every request must carry the token in an `Allmyram-Token`
  header, and the `Host` header must be the loopback address. The header is
  our own because Apple lists `Authorization` as reserved for URLSession and
  says its handling may change; the spike (below) found it works today. That keeps other local users
  and web pages in a browser out.
- The Mac app starts `serve` as a child and reads that line. No fixed port,
  no token file, and it stops when the app quits. `serve` also exits when its
  standard input closes: the app gives it a pipe, so a killed app does not
  leave it running. The spike showed the child outliving a killed app without
  this, and gone within two seconds with it. A later web app would
  start it with `--listen` and its own way of handing over the token; that
  is not designed here.
- The event stream is a WebSocket over plain HTTP/1.1 (decided with Gavin,
  2026-12-14). Server-sent events over HTTP/1.1 hold one of a browser's six
  connections per origin for every open tab, and HTTP/2 would need a TLS
  certificate on loopback that nothing here can issue. A WebSocket has
  neither problem, and Swift and browsers both have a client built in. Every
  new connection starts with the snapshot `serve` holds, if any, then the
  latest `disconnected`, if the sink is out of reach, then live events, so
  there is no replay; see [the serve contract](2026-12-15-serve-api-design.md#events). The token
  cannot ride in a header from a browser; the Mac app sends it in the
  `Allmyram-Token` header, and how a web page sends it is left with the web app.
- Go's standard library has no WebSocket server. The builder picks a small
  maintained library (`coder/websocket` is the likely one) after reading its
  current state, per the repo's rule of preferring small libraries.
- One `serve` holds one `follow` stream however many viewers connect.
- The JSON shapes are written down once, in `docs/reference/`, with the
  types in one Go package that the CLI and the server both use.

### 5. The Mac app

A SwiftUI app with no logic of its own: it starts `allmyram serve`, holds the
`/v1/events` WebSocket open, and asks the other endpoints when a view needs them.

The menu bar item:

```
 ✓ hoard                          (or ⚠ 1, or ✕ 2)
 ─────────────────────────────────
 ⚠ alpha's certificate expires in 3 days
 ─────────────────────────────────
 ✓ alpha      2 running   41 GiB hoardable
 ◌ bravo      asleep or off, last seen 14:02
 ✓ charlie    idle
 ─────────────────────────────────
 Running now
   transpire  just check     12m   alpha
   allmyram   test-linux      2m   alpha
 ─────────────────────────────────
 Open hoard…          ⌘O
```

- Three states, each with its own symbol and a count: all well; needs
  attention (a certificate within days of expiry, the sink unreachable, the
  picture stale); wrong (a runner `lost`, a certificate expired).
- The first line of the menu says what is wrong in words.

The window:

- **Runs**: the history list, newest first: repo, command, runner, state,
  duration, peak memory. Filters for repo, runner and state. Selecting a run
  shows its details, usage and output, and a Cancel button while it runs.
- **Hoard**: one row per runner, the sink and the laptop's own keys, with the
  same figures as `hoard`.

Notifications: a run that failed; a run that ended after more than five
minutes; a change to "needs attention" or "wrong". Nothing for short runs
that pass.

My calls:

- The app lives in `app/macos/` as a Swift package, built with `swift build`
  from a `just` recipe, so no Xcode project file is checked in. A spike
  (2026-12-14, `spike/mac-app/` on `wip/mac-app-spike`, not merged) showed
  this works: the recipe wraps the built binary in a minimal `.app`
  directory, writes its `Info.plist`, then signs the bundle ad hoc
  (`codesign --force --sign -`). Without that signature the notification
  prompt never appears. No certificate or entitlement is needed on the
  owner's own Mac. The spike saw the menu bar item and the WebSocket work;
  nobody has yet seen a banner, the menu or the window, which need a click.
- The app asks for notification permission once and keeps running until the
  owner answers. Quitting with the prompt still up leaves the app denied
  with no second prompt.
- It finds `allmyram` on the PATH or at a path in its settings.
- Tests: the view models are tested against recorded API JSON. The app's
  look is Gavin's to judge from mockups before it is built.

## Constraints

- The sink's data is read only where it lies. Nothing is copied to the
  laptop but answers.
- Gavin's real host names, addresses and tailnet name stay out of the repo,
  tests and recorded JSON included.
- Degrade, don't refuse: no sink, no DuckDB or an unreadable ledger each
  remove some of the picture and say so. None stops a job.
- New messages between machines (`query`, `follow`) are additions an older
  sink answers with "unknown command". The laptop treats that as "this sink
  cannot answer" and degrades. No minor version bump is needed.

## Left to the builder

- Field names and exact JSON shapes, within what each part lists.
- The line-size cap and how a long command is truncated.
- Query time and memory limits on the sink.
- How `watch` backs off.
- The Swift package's layout and view structure.

## Open, for later designs

- Cancelling a submit whose reply was lost (#7q6w).
- Job kinds in the ledger (#t7n3) and choosing a runner from history (#8yd4).
- Compressing the sink's own hourly files.
- The web app and how it gets the token.
- TLS on `serve`. Apple's "Creating an identity for local network TLS" shows
  the way: a local certificate authority, a leaf certificate naming the
  address, and the authority's certificate trusted on each client. The Mac
  app could skip the authority and pin a certificate `serve` makes at start.
  A browser cannot: it needs the authority installed and trusted, a manual
  step on every machine. With the event stream a WebSocket, HTTP/2 has no
  job left that would pay for this, so it waits for a reason.
