# How to collect telemetry with a sink

The sink collects every runner's logs, job output and metrics on an
always-on machine: a runner or any other Linux host. Only install needs
root; the sink itself runs as an unprivileged user.
[What the sink sees](../explanation/how-allmyram-runs.md#what-the-sink-sees)
explains what it collects and why.

## Add the sink

1. Download, check and unpack the linux/amd64 release, then copy
   `allmyram` and `allmyram-warden` to the sink machine, side by side. Steps
   1 to 3 of [How to add a Linux runner](add-a-linux-runner.md#steps) do
   this. The sink's own commands run as the `allmyram-sink` user, which
   install creates.

2. On the laptop, start the invite. It waits for the sink, which has 15
   minutes to join.

    ```sh
    allmyram invite --sink
    ```

3. On the sink machine, install the sink role and paste the invite when it
   asks. `NAME` is a DNS label, different from every runner's name; without
   `--name` it is the short hostname.

    ```sh
    sudo ~/allmyram-install/allmyram-warden install --role sink --name NAME --join
    ```

    Install creates the `allmyram-sink` user and `/var/lib/allmyram-sink`,
    copies the binaries to `/usr/local/bin`, adds you (the user who ran
    `sudo`) to the `allmyram-sink` group so you can read the telemetry (log
    in again afterwards), joins, and installs and starts
    `allmyram-sink.service`. On a host that is also a runner, the runner is
    left alone, unless the copied `allmyram` differs from the one it runs:
    then install restarts it, and its running jobs end.

4. Compare the fingerprint with the laptop's and approve there. Touch ID
   asks once, to sign the record naming the sink, which the laptop sends to
   every runner. The laptop prints `sink NAME joined`, then `reached: ` and
   the runners that took the record; a runner it couldn't reach is reported
   on stderr. It then waits up to 2 minutes for the sink's service to take
   the runner list.

5. Install exits 0 when the sink is joined and running, 1 on a failure, and
   2 when it installed everything but the sink has not joined (its unit
   then stays disabled and stopped). In that case run `allmyram invite
   --sink` again and rerun install with `--join`.

6. If the invite gave up waiting for the service and warned, run
   `allmyram sync-sink` on the laptop to send the runner list.

Telemetry lands in `/var/lib/allmyram-sink/data` as hourly `logs-*.jsonl`
and `metrics-*.jsonl` files. The unit keeps 30 days and at most 10 GiB.

## Upgrade the sink

Download, check and unpack the new release and copy its two binaries to the
sink machine, as in step 1. Then run the new copy, without `--join`:

```sh
sudo ~/allmyram-install/allmyram-warden install --role sink
```

It keeps the sink's identity and data. A joined sink restarts when its
files changed, and starts if it was stopped. On a sink that is also a runner, both roles run
`/usr/local/bin/allmyram`, so whichever role's install replaces it restarts
the other role too and says so; a restarted runner ends its running jobs.
Upgrading the runner first, as [Upgrade a
runner](add-a-linux-runner.md#upgrade-a-runner) says, upgrades the sink with
it.

Then check that `allmyram version`, on the sink machine, prints the new
version first.

## Let the laptop ask the sink

The sink answers the laptop's [named queries](../reference/sink-queries.md)
by running the DuckDB CLI, which install does not put in place. Copy the
`duckdb` binary for the sink machine (DuckDB 2.0.1 is the version tested)
where the `allmyram-sink` user can run it:

```sh
sudo install -m 0755 duckdb /usr/local/bin/duckdb
```

No restart is needed: the sink looks for DuckDB at each query. Until then
the sink collects as before, logs a warning at start, and answers every
query with `DuckDB is not installed where the sink can run it`; the
laptop's commands that ask the sink show what they know without it and say
why the sink could not answer. To keep DuckDB elsewhere, start the sink with
`--duckdb PATH`.

To check, on the laptop:

```sh
allmyram sink-query runners
```

It prints a line of JSON for each runner the sink has heard from in the
last 7 days. Two failures mean the sink is not ready yet:

- `allmyram sink-query: sink "NAME": query: DuckDB is not installed where
  the sink can run it ...`: the sink cannot find DuckDB. Install it as above, or check
  the path given to `--duckdb`.
- `allmyram sink-query: sink "NAME": the sink is too old to answer
  queries; upgrade it`: the sink runs a release from before queries.
  Upgrade it as above.

## Read the telemetry

On the sink, as a member of the `allmyram-sink` group, with the DuckDB CLI
and `deploy/linux/sink.sql`:

```sh
duckdb -init sink.sql
```

DuckDB needs at least one metrics file and one logs file in the data
directory. A sink that has not yet heard from a runner has neither, so
DuckDB stops with `No files found`.

- `from runners;` shows each runner's last heartbeat.
- `from jobs(24);` shows the jobs that ended in the last 24 hours, by
  outcome.
- `from usage(24);` shows how much idle memory and CPU jobs used.
- `from active;` shows the runs each runner's latest heartbeat listed that
  have not ended.

The other views are `run_ends`, `job_output`, `runner_logs` and
`metric_points`. The file's header has more examples. `run_ends` has, besides
each run's memory and CPU use, `tmp_peak` and `overlay_peak`: the most the
job held in `/tmp` (memory) and wrote elsewhere to its disk, both lost when
it ended, and null for a run where no measurement worked. It has no
directory names.

## Keep the sink's certificate current

The host certificate lasts 30 days and renews by itself once under 10 days
are left. `run`, `attach` and `status` reach the sink when it is due; if the
sink is off they warn and carry on, and the first of them run an hour or
more later tries again. Runner joins and removals, `revoke`,
`rotate-client-key` and `sync-sink` also renew it when they reach the sink
and it has under 10 days left. `allmyram info`
adds a hint once a sink's certificate has under 10 days left. To renew it
now, or after it has expired, run `allmyram renew NAME` (with
`--config PATH` before NAME if you use a config other than the default; the
hint `info` prints says so).

## Retire or move the sink

1. On the laptop: `allmyram remove NAME`. Touch ID signs a record saying
   there is no sink, and every runner stops keeping telemetry.
2. On the old sink: `sudo allmyram-warden uninstall --role sink`, which
   stops and removes the unit and keeps the state and data; add `--purge` to
   remove those and the user. A sink left running keeps dialing runners, which turn it
   away, and its log says so. A runner turns a sink away when its telemetry is
   off, when it has no sink record yet, or when its sink record does not name
   that sink.
3. To move it, add the sink again on the new machine.
