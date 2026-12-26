# Runs and hoard JSON

`allmyram runs --json` prints one `RunList` object and `allmyram hoard
--json` one `Health` object, each on one line. These are the documents
`allmyram serve` serves to the Mac app, as `GET /v1/runs` and `GET
/v1/hoard` (see [The hoard over HTTP](serve-api.md)), and this page is the
one place their shapes are written down.
`allmyram watch` prints the same objects as they change, as a stream of
[events](#events-allmyram-watch).

Every time in both documents has one shape: UTC, RFC 3339, with exactly
nine fractional digits and a `Z`, such as `2026-12-15T14:07:00.250000000Z`.
That holds for the times of the ledger and of the sink too, whatever zone
they were recorded in, and keeps their nanoseconds.

Fields may be added; none will be renamed or change meaning. A reader should
ignore fields it does not know. Ages, and the states
that come from them, go by the sink's clock when it answered, so a laptop
whose clock is off does not change whether a runner is up.

Neither command fails for a sink that cannot answer, or for a ledger that
cannot be read: each leaves out what it could not get and says why in the
document. Everything the table shows is in the JSON, and nothing a reader
needs goes only to stderr.

## `RunList`

| Field | Meaning |
|---|---|
| `runs` | the runs, newest first; `[]` when there are none, never null |
| `ledger` | what of the laptop's ledger could not be used, as below |
| `sink` | whether the sink's part is there, as below |

### `Run`

A run has every field of a ledger run, at the top level, as
[`allmyram runs`](cli.md#allmyram-runs) lists them (`key`, `run_id`,
`runner`, `state`, `submitted`, `started`, `ended`, `submit`, `end`), and
these besides. A field that does not apply is left out.

| Field | Meaning |
|---|---|
| `state` | one of the five states below |
| `elsewhere` | `true` for a run the sink knows and this laptop's ledger does not: it was sent from another machine, so it has no `submit`. Left out otherwise, and also when the ledger could not be read whole, since then the laptop cannot tell where a run came from |
| `live` | for a `running` or `unknown` run, the run's reading in its runner's latest heartbeat: `seen` (that heartbeat's time), `age_seconds` (seconds since it, by the sink's clock), `memory_bytes` and `cpu_seconds` |
| `duration_seconds` | how long the run took: `end.sink.finished` minus `end.sink.created` when the sink's ending has them; else `ended` minus `started`; for a `running` run, the laptop's clock minus `started`. Left out otherwise, as for an `unknown` run |
| `peak_memory_bytes` | an `ended` run's peak memory, `end.usage.memory_peak_bytes`, when its ending has usage with a peak above 0. For a native macOS run it is the largest sampled sum of guest process memory, as the [Mac runner reference](mac-runner.md#native-macos-jobs) says. Left out otherwise, since a peak of 0 was not measured; a `running` or `unknown` run's memory so far is `live.memory_bytes` |
| `usual_seconds` | how long the same command usually takes, in seconds: the median of its history, as [below](#usual-time). Left out when it has too little history, and for a run from elsewhere. An `ended` run keeps it |
| `overdue_at` | when the run, if the sink says it is still running, has run well past its usual time, as below: its `started` plus the threshold. Left out with `usual_seconds`, and for a run that has ended or has no `started` |

An ending the sink gave has `end.from` `sink` and an `end.sink` object with
`created`, `finished`, `memory_limit_bytes`, `used_gib_minutes`,
`reserved_gib_minutes` and `core_minutes`, as in the sink's
[`runs` query](sink-queries.md#runs); `used_gib_minutes` is left out when
the sink did not give it, and `created` when the sink's record lacks it. A
sink ending with no `finished` time is not used: the run stays as this
laptop's ledger has it, and the next `runs` asks again. An ending only the sink gave has no `end.state`:
that is the run's final state as the runner told a client that was
watching the run, and the sink does not record it. `runs` writes the
sink's ending to the ledger, and does not ask the sink about that run
again.

An ending has `end.artifacts` when `run` or `attach` on this laptop saw
the run end with artifacts, or with the runner's reason for keeping none.
It is what the runner kept then, and stays as it was after a fetch or
expiry has deleted them; the sink's ending has none, and a run whose
ending is the sink's keeps the laptop's `artifacts`.

| Field | Meaning |
|---|---|
| `files` | how many files the archive holds; `0` when none were kept |
| `bytes` | the encrypted archive's size; `0` when none were kept |
| `skipped` | entries the runner left out: links, special files, and files it could not read. Left out when none were |
| `expires` | when the runner deletes the archive unfetched. Left out when none were kept |
| `not_kept` | why none were kept, such as `artifacts over 1 GiB, not kept`. Left out when they were |

A run is in one of five states:

| State | Meaning |
|---|---|
| `no_reply` | the client submitted the job and the runner's answer never arrived |
| `started` | the runner answered, and `runs` has no ending for the run it can use (this laptop saw none, and the sink gave none with a `finished` time) and no heartbeat listing it as running; it may have ended while the laptop was not watching |
| `running` | the latest heartbeat of the run's runner lists it, and that heartbeat is recent: the runner is up |
| `unknown` | the run was listed as running when its runner went quiet; it may have ended since. `live.seen` is when it was last seen |
| `ended` | this laptop or the sink saw the run end |

A run from another machine is listed only while it is `running` or
`unknown`: once it ends the sink no longer lists it as active.

### `ledger`

| Field | Meaning |
|---|---|
| `error` | why the ledger could not be read at all, such as a directory that cannot be listed; the list then holds only what the sink gave. Left out when it was read |
| `skipped_lines` | how many lines could not be read and were skipped |
| `unread_files` | the ledger files that could not be read to the end; `[]` when none |
| `cache_error` | why an ending the sink gave could not be written to the ledger; left out when every one was |

### `sink`

| Field | Meaning |
|---|---|
| `name` | the sink's name in `client.json`, read from the laptop's own files, so it is there with `--no-sink` too; left out when the laptop has no sink or those files cannot name it |
| `asked` | whether the laptop set out to ask the sink: `false` with `--no-sink` or when the laptop has no sink. It is `true` when the day key was busy, though the query then stopped before it reached the sink |
| `answered` | whether every query answered |
| `day_key_busy` | `true` when the sink could not be asked because another `allmyram` process held the day key, as while it waits for you to approve a signature; `asked` is then `true`, `answered` `false`, and `error` says so. `false` otherwise |
| `day_key_problem` | why the sink could not be asked when it was the laptop's day key, which only a new one (`allmyram renew-day-key`) mends: `ended` when the day key, or the client certificate it signed, has ended; `missing` when the laptop has no day key yet; `broken` when the day key's files can't be used as they are. `asked` is then `true`, `answered` `false`, and `error` says so. Left out otherwise |
| `too_old` | `true` when the sink is too old for what the laptop asked of it: the `query` command behind `runs` and `hoard`, or `watch`'s `follow`. `asked` is then `true`, `answered` `false`, and `error` says so. Left out otherwise |
| `error` | why the sink's part is missing, in words, whether the query stopped before it reached the sink or the sink did not answer. Read it as words for a person; test `day_key_busy` to tell a busy day key, `day_key_problem` one a renewal mends, and `too_old` to tell a sink too old. Those an owner will meet: an older sink's `the sink is too old to answer queries; upgrade it`, the sink's DuckDB line, `the sink is busy with other queries; try again`, an expired day key's (naming `allmyram renew-day-key`, with `day_key_problem` `ended`), `the day key is in use by another allmyram process, which may be waiting for you to approve a signature` (with `day_key_busy` true), or `the sink did not answer within 10s` (`within 30s` in a list from `GET /v1/runs`, which gives the sink 30 seconds; `allmyram runs`, `allmyram hoard` and `GET /v1/hoard` give it 10), each perhaps ending with how many runs were not asked about when an earlier batch was answered; or a fault in the laptop's own files, such as a missing `owner.pub` beside `client.json`. Present only when `asked` is true and `answered` false |
| `skipped` | why the sink was not asked, in words: `not asked (--no-sink)`, or `the laptop has no sink`, also when it has no client config and with `--no-sink`. Present only when `asked` is false |

A reader warns only when `asked` is true and `answered` false.

### Usual time

A run's history is the earlier runs in this laptop's ledger with the same
repo (`submit.repo_key`), the same `submit.target`, the same `runner` and
the same command, every argument equal, that completed (`end.reason`
`Completed`) with exit code 0 and have a duration, submitted before the
run and no more than 30 days before it; the newest ten of them. A run whose
command was cut short in the ledger (`submit.command_truncated`), or has
none, has no history and is in none. A refused, failed, cancelled or
timed-out run is in no history. The runner is part of the match because the
same command can take different times on different machines.

With fewer than five runs in its history a run has no usual time, and
neither `usual_seconds` nor `overdue_at`. Otherwise:

- `usual_seconds` is the median of their durations, each as
  `duration_seconds` gives it.
- The threshold is the later of Tukey's upper fence over the durations,
  Q3 + 1.5 × (Q3 − Q1), and the median plus 5 minutes. Quartiles are taken
  by linear interpolation between the sorted durations, at position
  p × (n − 1) counting from 0. The fence follows the job's own spread, and
  one long run in the history barely moves it: nine runs of 2 minutes and
  one of 50 give a fence of 2 minutes. The 5 minutes keep a job that always
  takes the same time from being marked a second past it, so that job is
  marked at 7 minutes.
- A run has run past its usual time when its `state` is `running` and the
  laptop's clock is after `overdue_at`. A `started` run is not marked,
  since it may have ended without this laptop seeing it, as a detached run
  can; nor an `unknown` run. A viewer compares `overdue_at` with its own
  clock, so the mark appears without a new event.

The mark is for information. It changes no verdict and no exit status, and
nothing stops the run.

`runs` reads the ledger weeks before its window that the history of its runs
reaches. A file among those weeks that cannot be read is not reported in
`ledger`: the runs have less history.

## `Health`

| Field | Meaning |
|---|---|
| `time` | the laptop's clock when it asked |
| `verdict` | `ok`, `attention` or `wrong`: the hoard in one word, as [below](#verdict); the worst `level` in `problems`, or `ok` when there are none |
| `problems` | why, worst first, each `{"level":"wrong","text":"…"}`: `level` is `wrong` or `attention`, `text` a sentence for a person; `[]` when the verdict is `ok` |
| `notes` | each run of this laptop's the sink lists as running on an up runner that has run past its [usual time](#usual-time), newest first, as `{"run_id":"…","runner":"alpha","text":"r-… on alpha has run 36m; it usually takes 2m"}`; `text` is a sentence for a person. They change neither `verdict` nor `problems`. `[]` when there are none. Left out when they could not be checked: the sink was asked and did not answer, or the ledger of the last 8 days could not be read whole (it could not be listed, a file could not be read, or a line was skipped), or a file of the weeks before them that those runs' history reaches could not be read (a skipped line there costs at most one run of history, and does not count); then nothing is said either way. Left out of a snapshot's `health` on the event stream too: its `run` events carry `overdue_at` instead |
| `runners` | every runner in `client.json`, by name |
| `sink` | the sink: the fields of `RunList`'s `sink`, and `host_cert` |
| `laptop` | `day_key` and `client_cert`, each a certificate as below |

### Verdict

| Verdict | When |
|---|---|
| `wrong` | a runner is `lost`, or a runner's or the sink's host certificate has ended |
| `attention` | nothing is wrong, but a host certificate ends within 7 days, an up runner's memory left for new jobs is unknown because it or the sink is older, or the sink was asked and did not answer |
| `ok` | neither |

`problems` has one entry for each, everything `wrong` first, then
everything that needs `attention`; within each, lost runners, then
certificates, runners before the sink, then runners whose memory left for
new jobs is unknown, then the sink not answering. Their
`text`, with times in UTC and the date when it is not the day of `time`:

- `alpha is lost, with 2 runs in flight when last seen 14:02 UTC`
- `alpha's certificate expired 2026-12-12 09:00 UTC`
- `alpha's certificate expires in 3 days` (`in 1 day`, `within a day`)
- `the sink collector's certificate expires in 3 days`
- `how much memory alpha has left for new jobs is unknown: it or the sink runs an older allmyram`
- `the sink did not answer: ` and the sink's `error`; with `day_key_busy`,
  `the sink could not be asked: ` and the same

Show `text` as words and draw by `level`; never parse `text`. Test
`verdict`, `level` and the fields themselves.
A `quiet` runner is not a problem: one that sleeps when idle is quiet most of
the day. Neither are the laptop's day key and client certificate, which last
a day. A new day key takes the owner key's signature (with Hoard's key, a
macOS prompt for your password, Touch ID or Apple Watch), from `allmyram renew-day-key` or a command such
as `run`; `hoard`, `watch` and `serve` never get one, though they re-sign
the client certificate from a day key that is still valid. A
query stopped by an expired day key shows as the sink not answering, in
words that name `allmyram renew-day-key`.

### A runner

| Field | Meaning |
|---|---|
| `name` | its name in `client.json` |
| `state` | `up`, `quiet` or `lost`, as below; null when the sink did not answer |
| `last_heartbeat` | the time of its latest heartbeat; null when the sink has none from it in the last 7 days, or did not answer |
| `age_seconds` | seconds since that heartbeat, by the sink's clock; null as above |
| `hoardable_bytes` | bytes of memory it lends to jobs in all at that heartbeat, counting what its running jobs hold. A Mac runner adds nothing back for what its running jobs hold, so its figure can fall while a job runs. Null as above, or when the heartbeat could not read the host |
| `available_for_jobs_bytes` | bytes of that memory left for new jobs; null as `hoardable_bytes` is, and when the runner or the sink is older than this field, which the verdict then points out while the runner is up |
| `active_runs` | the runs its latest heartbeat lists that have not ended, each `run_id`, `memory_bytes` and `cpu_seconds`; `[]` when none, or when the sink did not answer. For a runner that is not up they are as of `last_heartbeat`: unknown since then, not running |
| `host_cert` | its host certificate, as the laptop last saw it on connecting |

A runner is in one of three states:

| State | Meaning |
|---|---|
| `up` | its latest heartbeat is at most 60 seconds old: two intervals of 30 seconds |
| `quiet` | no heartbeat for more than 60 seconds, and no run in flight. The laptop infers it is asleep or off; a quiet runner is not a problem. It does not mean the runner is broken, only that it has not been heard from |
| `lost` | quiet with a run in flight at its last heartbeat. Those runs are `unknown` in `runs` |

### A certificate

| Field | Meaning |
|---|---|
| `expires` | when it ends, as the laptop's own files say; null when the laptop has not seen it |
| `days_left` | whole days left, rounded down; negative once it has ended; null with `expires` |

The certificates come from the laptop's files, so they are there also when
the sink did not answer. The sink's is read after the sink was asked, since
connecting notes the certificate it presents.

## Events: `allmyram watch`

`allmyram watch` prints the hoard as it changes, one event a line, each a
JSON object, so a viewer can keep its picture current without asking
again. `allmyram serve` sends the same events as WebSocket messages (see
[`GET /v1/events`](serve-api.md#get-v1events)).
Under it, the sink's [`follow`](sink-queries.md#follow) command feeds the
laptop, and `watch` also reads the laptop's own ledger as it grows. The
new week's first line compresses and removes the old week's plain file, so
an old-week line is missed by that live read if the file is gone before the
read opens it, as it can be for a line appended just before the week turns;
the line stays in the ledger.

**Every event carries a whole object in a shape this page defines, and a
viewer replaces what it holds by key.** There are no deltas and nothing to
replay: a viewer that understands `hoard --json` and `runs --json`
understands the events. Times have the one shape above, fields may be added
and none renamed, and a reader ignores event types and fields it does not
know.

Every event has `type` and `time`, the laptop's clock when it printed the
event.

| `type` | Carries | Sent when | A viewer does |
|---|---|---|---|
| `snapshot` | `health`: a whole [`Health`](#health) | first on every connection to the sink, and so after every reconnect; and when the laptop's files have changed, such as a runner added or removed or a certificate renewed. `watch` reads them again when a heartbeat arrives from a runner it does not know, and otherwise at most once a minute when a heartbeat arrives; a runner the files still lack, as another laptop's, is then known until the next read. Such a snapshot comes on the same connection; no question to the sink follows it, and no `run` events but those of runs on runners `client.json` lacks, below. And after `runner` events that change the [verdict](#verdict) or its problems, as when a runner goes `lost` or a run on a lost runner ends, so a viewer that replaces runners by name never keeps a stale verdict; not while the stream is lost | replaces everything it holds about the runners, the sink and the certificates |
| `runner` | `runner`: one runner, as in `Health`'s `runners` | a heartbeat from it arrives; its state changes to `quiet` or `lost`; or a run on it ends while its latest heartbeat still lists the run | replaces that runner by `name` |
| `run` | `run`: one [`Run`](#run), as in `RunList`'s `runs` | this laptop's ledger gains a line for it; a heartbeat first lists it, or its runner's next heartbeat no longer lists it, as below; the sink sees it end; its runner goes quiet while it runs (state `unknown`); a snapshot changes it, as below | replaces that run, or adds it. `watch` sends no `run` event for an ending the sink sends again for a run the sink already ended, nor for the sink's ending `watch` saved, read back from the ledger. A run's identity is its `key` when it has one (every run this laptop sent, from before it has a `run_id`), else its `run_id` (a run from elsewhere). An event that carries both `key` and `run_id` also replaces any row the viewer holds under that `run_id` alone |
| `disconnected` | `error`: why, in words; `sink`: the sink's status, in the shape of `RunList`'s [`sink`](#sink), as `hoard` would give it for the same failure | the stream to the sink is lost, or could not be opened | marks its picture stale, and keeps showing it |
| `connected` | nothing more | the stream is back; a `snapshot` follows at once | waits for the snapshot |

### What the events mean

- A `runner` event arrives about every 30 seconds for each runner that is
  up. Its `active_runs` is the whole list, so a run that left the list
  without a `run` event is gone from it.
- Runner states are judged as for `hoard`: `up` within 60 seconds of a
  heartbeat by the sink's clock, then `quiet`, or `lost` with a run in
  flight. When the sink says a runner has gone quiet, `watch` takes its
  word: the runner is `quiet` or `lost` until its next heartbeat or
  snapshot. Its `age_seconds`, and its runs' `live.age_seconds`, are then
  reckoned from the sink's clock: the time since the heartbeat's own time,
  or since the sink received it when that is longer, as for a runner whose
  clock runs ahead. From a sink too old to send its time with that word,
  they go on by the laptop's clock instead. Either way they are never 60
  or less. In a snapshot, a runner whose
  latest heartbeat the sink received more than 60 seconds before is
  `quiet` or `lost`, its age reckoned the same way. A runner the sink has
  not heard from since it started has a null state until the sink has
  listened for 60 seconds, and is `quiet` after, with a `runner` event
  saying so.
- A snapshot's `verdict` and `problems` are as `hoard` would give them at
  that moment. `watch` sends a new snapshot when a `runner` event changes
  them, and has no timer: a certificate that comes within 7 days of its
  end shows with the next `runner` event, as an up runner's heartbeat
  every 30 seconds, or the next snapshot.
  While the stream is lost, a viewer's picture is stale whatever the last
  verdict said; `disconnected` carries the sink's status.
- A snapshot lists only the runners in `client.json`. Every snapshot is
  followed by a `run` event for each run that the latest heartbeat of a
  runner `client.json` lacks, as another laptop's runner, lists and that
  has not ended, `running` or `unknown`, even when its state is unchanged,
  so a viewer following rule 2 below keeps it. A run of this laptop's
  whose ledger lines `watch` does not hold gets no `run` event while
  `watch` remembers its run ID, though a runner's `active_runs` may list
  it. `watch` learns the run IDs of every ledger line it can read when it starts, and
  holds the lines of the last 8 days, and keeps the lines of a run last
  sent live, or still listed by a heartbeat it holds, past those 8 days.
- A `run` event has the fields `runs --json` would give that run at that
  moment: the ledger's `submit` when this laptop sent it, `elsewhere` when
  it did not, `live` while it runs, `end` once it has ended, and
  `usual_seconds` and `overdue_at` as `runs` gives them. `watch` finds a
  run's history in the ledger lines it reads when it starts, from the 30
  days and a week before the 8 days it holds, and in the lines the ledger
  gains while it runs.
- An ending the sink gives for a run in this laptop's ledger is saved to
  the ledger, as `runs` saves it: only when it has a `finished` time and
  the ledger has no ending from the sink for that run yet.
- A run from elsewhere gets a last event with state `ended` when it ends,
  so a viewer can drop it, as `runs` does. Its ending is not saved.
- A `snapshot` does not carry the run history. A viewer that shows history
  reads `runs --json` once and applies `run` events to it. After the
  snapshot that opens a connection come `run` events for the runs it newly
  lists as running, and for each run `watch` last sent as `running` or
  `unknown` that the snapshot no longer lists: such a run of this laptop's is sent with no
  `live`, as `started`, and one from elsewhere as `ended` with no `end`.
  `watch` then asks the sink's [`runs`](sink-queries.md#runs) query once
  for those runs' endings, and sends a `run` event for each ending it gets.
  If that query fails, the runs stay as the snapshot left them.
- A runner's heartbeat that no longer lists a run `watch` last sent as
  `running` or `unknown` on it, with no ending known, settles that run: a
  run of this laptop's is sent as its ledger has it, with no `live`
  (usually `started`), and one from elsewhere as `ended` with no `end`.
  Unlike after a snapshot, `watch` asks the sink nothing; an ending that
  arrives after is still sent.
- Runs this laptop submits appear at once, from its ledger: `no_reply`
  when the runner's answer never arrived, `started` when it answered,
  `ended` when this laptop saw the end. A submit whose reply was lost shows
  up live only this way, and these events come with the sink out of reach
  too. They are the same `run` events as the sink's, so when both tell of
  the same change, a viewer gets two events with the same run.
- If the ledger directory cannot be watched, `watch` says so once on stderr
  and goes on with the sink's events alone.
- A line from the sink that `watch` cannot read is skipped, and the stream
  goes on. `watch` says so on stderr once for each connection, naming the
  sink but not repeating the line. A line longer than 1 MiB ends the
  stream, and `watch` connects again.
- Job output and usage totals are not in the events. A viewer reads them
  with `runs` and the sink's [`output`](sink-queries.md#output) and
  [`usage`](sink-queries.md#usage) queries.

### Rules for a viewer

A viewer that follows these rules holds what `hoard --json` and
`runs --json` would give, with two differences. A `run` event carries a
running run's `live` only when the run's state changes: the newest
memory and CPU readings are in its runner's `active_runs`, by `run_id`,
and their time and age are the runner's `last_heartbeat` and
`age_seconds`. And the viewer keeps runs that have passed out of the
window `runs` lists, since no event tells it they have.

1. Its first run list comes from `runs --json`, read once after `watch`
   has printed its first event: `watch` has then read the ledger, and
   sends any change after that. `watch` sends no run history.
2. A `snapshot` replaces the runners, the sink and the certificates. After
   each snapshot, the viewer drops every run from elsewhere (`elsewhere`
   true) that no runner's `active_runs` in the snapshot lists.
3. A `runner` event replaces the runner of that `name`, and adds it when
   the viewer holds no runner of that name. A runner added to
   `client.json` while `watch` runs comes in a `snapshot`.
4. A `run` event replaces the run of the same identity, as the table
   above gives it, or adds it, but for the events of rule 6.
5. To tell its user that a run of this laptop's ended, a viewer notifies on
   the first event for a `key` whose state is `ended` and that carries an
   `end`, and on no later event for that `key`.
6. A `run` event with state `ended` and neither `end` nor `key` means
   "drop this run from elsewhere": `watch` no longer sees it running and
   does not know how it ended. A sink that restarts can send this for a
   run that is still running; the runner's next heartbeat lists the run
   again, and its `run` event adds it back. A `run` event with state
   `ended` and `elsewhere` true is a run from elsewhere that ended: drop
   it too, as `runs` lists a run from elsewhere only while it runs. A
   keyless run in this laptop's ledger, as `attach` alone records one, has
   no `elsewhere` and ends with an `end`, so it is kept.

### Connecting

`watch` never prompts for the owner key, and does not hold the day key
while the stream is open. With no sink, a busy or expired day key, or a
sink that cannot be reached, it prints `disconnected` with the reason, in
`error` and in `sink`: `skipped` with no sink, `day_key_busy` true with a
busy day key, `day_key_problem` with an expired, missing or broken one, `too_old` true with a sink too old to follow, and otherwise
`asked` true with the words in `error`. It
keeps trying: after 1 second, then 2, 4 and so on up to 30, starting again
from 1 after an attempt that lasted longer than 30 seconds, connecting
included, so a sink that
sends a snapshot and ends the stream at once is not tried every second. A sink that drops `watch` for falling
behind ends the stream the same way, and the next connection brings a new
snapshot. Against a sink too old to follow, the reason is
`sink "collector": the sink is too old to follow; upgrade it`, and `watch`
tries again every 5 minutes. `watch` exits only when its output closes or
it is interrupted.

### One event of each type

```json
{"type":"snapshot","time":"2026-12-15T14:07:00.250000000Z","health":{"time":"2026-12-15T14:07:00.250000000Z","verdict":"ok","problems":[],"runners":[{"name":"alpha","state":"up","last_heartbeat":"2026-12-15T14:06:59.850000000Z","age_seconds":0.4,"hoardable_bytes":8589934592,"available_for_jobs_bytes":2147483648,"active_runs":[{"run_id":"r-0000000000000001","memory_bytes":1048576,"cpu_seconds":12.5}],"host_cert":{"expires":"2027-01-14T00:00:00.000000000Z","days_left":29}}],"sink":{"name":"collector","asked":true,"answered":true,"day_key_busy":false,"host_cert":{"expires":"2027-01-14T00:00:00.000000000Z","days_left":29}},"laptop":{"day_key":{"expires":"2026-12-16T09:00:00.000000000Z","days_left":0},"client_cert":{"expires":"2026-12-16T09:00:00.000000000Z","days_left":0}}}}
{"type":"runner","time":"2026-12-15T14:07:00.250000000Z","runner":{"name":"bravo","state":"quiet","last_heartbeat":"2026-12-15T14:05:59.000000000Z","age_seconds":61.25,"hoardable_bytes":null,"available_for_jobs_bytes":null,"active_runs":[],"host_cert":{"expires":"2027-01-14T00:00:00.000000000Z","days_left":29}}}
{"type":"run","time":"2026-12-15T14:07:00.250000000Z","run":{"run_id":"r-0000000000000001","runner":"alpha","state":"running","elsewhere":true,"live":{"seen":"2026-12-15T14:06:59.850000000Z","age_seconds":0.4,"memory_bytes":1048576,"cpu_seconds":12.5}}}
{"type":"run","time":"2026-12-15T14:07:00.250000000Z","run":{"key":"k-0000000000000002","run_id":"r-0000000000000002","runner":"alpha","state":"ended","submitted":"2026-12-15T13:59:58.125000000Z","started":"2026-12-15T14:00:00.500000000Z","ended":"2026-12-15T14:05:00.750000000Z","submit":{"repo_path":"/home/me/src/proj","repo_key":"0123456789abcdef0123456789abcdef01234567","branch":"main","snapshot":"89abcdef0123456789abcdef0123456789abcdef","image":"docker.io/library/golang:1.27","command":["go","test","./..."],"limits":{"memory_bytes":4294967296,"cpu_millis":4000,"pids":4096},"client_version":"v0.1.2"},"end":{"state":"Exited","reason":"Error","exit_code":1,"artifacts":{"files":3,"bytes":20480,"skipped":1,"expires":"2026-12-15T16:05:01.000000250Z"},"from":"client"},"duration_seconds":300.25}}
{"type":"disconnected","time":"2026-12-15T14:07:00.250000000Z","error":"the laptop has no sink","sink":{"asked":false,"answered":false,"day_key_busy":false,"skipped":"the laptop has no sink"}}
{"type":"connected","time":"2026-12-15T14:07:00.250000000Z"}
```
