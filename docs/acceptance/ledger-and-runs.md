---
search:
  exclude: true
---

# Ledger and `allmyram runs` acceptance: the laptop and one runner

These runs went from Gavin's laptop (macOS 27.2, arm64) on 2026-12-14, with the
default client config, to a runner that was already installed and unchanged
(`alpha` in this page: Debian 13, x86-64, reached over tailcat). The client
under test was built from `wip/hoard-app-design` at 78aa908 into a scratch
directory; the installed client was not replaced. The change is client-side, so
nothing was installed on the runner. The design is
[the hoard app design](../superpowers/specs/2026-12-14-hoard-app-design.md).

The jobs ran `docker.io/library/alpine:3.20` from a scratch git repository with
one commit, with `--no-compose --cpus 1 --memory 1G --time-limit 2m`. The trial
created `~/.config/allmyram/ledger/` on the laptop for real. Every `allmyram` command below is the scratch build, run by its full path; the installed v0.1.2 has no `runs`.

## Step 1: Linux unit tests

`just test-linux-unit alpha PKG -test.v` for each package, counting the lines
that start `--- PASS` and `--- FAIL` (top-level tests; subtests are indented
and not counted):

| Package | Exit | PASS | FAIL |
|---|---|---|---|
| `./internal/ledger` | 0 | passed (run before this trial; counts not recorded) | |
| `./internal/client` | 0 | 103 | 0 |
| `./internal/snapshot` | 0 | 37 | 0 |

## Step 2: jobs

From inside the scratch repository:

| Command | Exit | Output |
|---|---|---|
| `run ... -- sh -c 'echo hello'` (first try) | 125 | `allmyram run: trust: certify the day key: trust: the ssh-agent would not sign: agent: failed to sign challenge` |
| `run ... -- sh -c 'exit 3'` | 3 | `allmyram: run r-00cb39d173b2c059 used 31.8 MiB of memory at its peak and 100ms of CPU time` |
| `run ... -- sh -c 'echo hello'` (second try) | 0 | `hello`, then `allmyram: run r-71da9ecb26528dd9 used 14.9 MiB ...` |
| `attach --runner alpha r-71da9ecb26528dd9` (after it ended) | 0 | `hello`, then the same end-of-run line |
| `run --runner nosuch ...` | 125 | `allmyram run: <config> names no runner or sink "nosuch"` |

The first `echo hello` failed at once, not by hanging: the ssh-agent would not
sign the day key at that moment. The next command, seconds later, signed it and
ran. Nothing was written to the ledger for the failed command or for the
unknown runner.

## Step 3: `runs`

```text
$ <scratch>/allmyram runs
WHEN              RUNNER  STATE        RUN                 REPO  COMMAND
2026-12-14 16:49  alpha   Completed 0  r-71da9ecb26528dd9  repo  sh -c echo hello
2026-12-14 16:49  alpha   Error 3      r-00cb39d173b2c059  repo  sh -c exit 3
```

Two runs, newest first, with the right states, runner and repository. The
attached run is the second `echo hello`, so it does not add a row: its attach
appended a third `ended` line (no key, from the attach), and `runs` merged it
into the run it belongs to. `runs --repo .`, `runs --state ended` and
`runs --since 1h --json` each listed the same two runs (the JSON as two lines,
one object per run). `runs --repo /tmp/nothere` exits 2 with
`allmyram runs: --repo: git rev-list --max-parents=0 HEAD: exit status 128: fatal: cannot change to '/tmp/nothere': ...`.

One `--json` line (the `exit 3` run):

```json
{"key":"c8665b477126305ccc8430e690bea358","run_id":"r-00cb39d173b2c059","runner":"alpha","state":"ended","submitted":"2026-12-14T16:49:37.047951-08:00","started":"2026-12-14T16:49:37.645236-08:00","ended":"2026-12-14T16:49:38.694964-08:00","submit":{"repo_path":"<scratch>/repo","repo_key":"a943dd6e41150ad54507a437d154095895385e51","branch":"main","snapshot":"f555e5b97c25b0e30dc166a1eb6551321b5a7bb5","image":"docker.io/library/alpine:3.20","command":["sh","-c","exit 3"],"limits":{"memory_bytes":1073741824,"cpu_millis":1000,"pids":4096},"time_limit_seconds":120,"client_version":"v0.1.3-0.20261215004525-78aa908a6260"},"end":{"state":"Exited","reason":"Error","exit_code":3,"usage":{"memory_peak_bytes":33349632,"cpu_seconds":0.141063},"from":"client"}}
```

`ls -ld ~/.config/allmyram/ledger` shows `drwx------`, mode 0700. `ls -l` of it shows
`2026-W51.jsonl` (0600) and also an empty `compress.lock` (0600), so the
directory holds two files, not one. The installed client still prints
`allmyram v0.1.2`.

## Step 4: DuckDB reads the real ledger

```text
duckdb -c "select kind, count(*) from read_json('$HOME/.config/allmyram/ledger/*.jsonl*', format='newline_delimited') group by all"
started  2
ended    3
submit   2
```

Two submits and two starts match the two runs. The three `ended` lines are the
two runs' ends plus the attach's end of the `echo hello` run; DuckDB sees every
line, `runs` shows one row per run.

## After the trial (2026-12-14)

After this trial the line format gained UTC times, `submit.service`,
`submit.compose_files` and the `Refused` reason for a submit the runner
refuses. Unit tests cover all four. Of them, only UTC times were tried on a
real runner, with one more job:

- At bf55e11, `just test-linux-unit alpha ./internal/ledger -test.v` passed
  (48 PASS, 0 FAIL), and so did `just test-linux-unit alpha
  ./internal/client -test.v` (108 PASS, 0 FAIL).
- A scratch client built from bf55e11 ran `run --runner alpha --no-compose
  --image docker.io/library/alpine:3.20 --cpus 1 --memory 1G --time-limit 2m
  -- sh -c 'echo again'` from the same scratch repository, first try. It
  printed `again` and exited 0. Its three lines have UTC times, such as
  `"time":"2026-12-15T01:17:37.23233Z"`. The seven lines from the trial
  above still have local-offset times.
- `runs` read both forms and listed all three runs:

```text
$ <scratch>/allmyram runs
WHEN              RUNNER  STATE        RUN                 REPO  COMMAND
2026-12-14 17:17  alpha   Completed 0  r-a02cb2a1267894d2  repo  sh -c echo again
2026-12-14 16:49  alpha   Completed 0  r-71da9ecb26528dd9  repo  sh -c echo hello
2026-12-14 16:49  alpha   Error 3      r-00cb39d173b2c059  repo  sh -c exit 3
```

A Compose job, with its service and Compose files, and a refused submit were
not tried against a real runner.

## Not tried

- A real week rollover and the compression of a finished week (needs a week to
  pass; only the unit tests cover it).
- Many agents writing the ledger at once on a real workload.
- A lost submit reply (a run with a `submit` line and no `started`).
- A ledger that cannot be written (unwritable directory) against a real run.
- A second runner, or a Mac runner.
