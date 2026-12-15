# Runs and hoard JSON

`allmyram runs --json` prints one `RunList` object and `allmyram hoard
--json` one `Health` object, each on one line. These are the documents
`allmyram serve` will serve to the Mac app, as `GET /v1/runs` and `GET
/v1/hoard`, and this page is the one place their shapes are written down.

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
| `peak_memory_bytes` | an `ended` run's peak memory, `end.usage.memory_peak_bytes`, when its ending has usage. Left out otherwise; a `running` or `unknown` run's memory so far is `live.memory_bytes` |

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
| `day_key_busy` | `true` when the sink could not be asked because another `allmyram` process held the day key, as while it waits for Touch ID; `asked` is then `true`, `answered` `false`, and `error` says so. `false` otherwise |
| `error` | why the sink's part is missing, in words, whether the query stopped before it reached the sink or the sink did not answer. Read it as words for a person; test `day_key_busy` to tell a busy day key. Those an owner will meet: an older sink's `the sink is too old to answer queries; upgrade it`, the sink's DuckDB line, `the sink is busy with other queries; try again`, an expired day key's (naming `allmyram renew-day-key`), `the day key is in use by another allmyram process, which may be waiting for Touch ID` (with `day_key_busy` true), or `the sink did not answer within 10s`, each perhaps ending with how many runs were not asked about when an earlier batch was answered; or a fault in the laptop's own files, such as a missing `owner.pub` beside `client.json`. Present only when `asked` is true and `answered` false |
| `skipped` | why the sink was not asked, in words: `not asked (--no-sink)`, or `the laptop has no sink`, also when it has no client config. Present only when `asked` is false |

A reader warns only when `asked` is true and `answered` false.

## `Health`

| Field | Meaning |
|---|---|
| `time` | the laptop's clock when it asked |
| `runners` | every runner in `client.json`, by name |
| `sink` | the sink: the fields of `RunList`'s `sink`, and `host_cert` |
| `laptop` | `day_key` and `client_cert`, each a certificate as below |

### A runner

| Field | Meaning |
|---|---|
| `name` | its name in `client.json` |
| `state` | `up`, `quiet` or `lost`, as below; null when the sink did not answer |
| `last_heartbeat` | the time of its latest heartbeat; null when the sink has none from it in the last 7 days, or did not answer |
| `age_seconds` | seconds since that heartbeat, by the sink's clock; null as above |
| `hoardable_bytes` | bytes of memory it could lend to jobs at that heartbeat; null as above, or when the heartbeat could not read the host |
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
the sink did not answer.
