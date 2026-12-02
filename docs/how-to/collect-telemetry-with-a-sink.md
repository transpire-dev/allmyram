# How to collect telemetry with a sink

The sink collects every runner's logs, job output and metrics on an
always-on machine: a runner or any other Linux host. Only install needs
root; the sink itself runs as an unprivileged user.
[What the sink sees](../explanation/how-allmyram-runs.md#what-the-sink-sees)
explains what it collects and why.

## Add the sink

1. Copy `allmyram` and `allmyram-warden` (from `just build-linux`) to the
   sink machine, side by side. The sink's own commands run as the
   `allmyram-sink` user, which install creates.

2. On the laptop, start the invite. It waits for the sink, which has 15
   minutes to join.

    ```sh
    allmyram invite --sink
    ```

3. On the sink machine, install the sink role and paste the invite when it
   asks. `NAME` is a DNS label, different from every runner's name; without
   `--name` it is the short hostname.

    ```sh
    sudo ./allmyram-warden install --role sink --name NAME --join
    ```

    Install creates the `allmyram-sink` user and `/var/lib/allmyram-sink`,
    copies the binaries to `/usr/local/bin`, adds you (the user who ran
    `sudo`) to the `allmyram-sink` group so you can read the telemetry (log
    in again afterwards), joins, and installs and starts
    `allmyram-sink.service`. On a host that is also a runner, the runner is
    left alone.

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

A sink that was set up by hand, with its unit copied from `deploy/linux/`,
is adopted: run `sudo ./allmyram-warden install --role sink` on it. Its
state and telemetry stay, and install replaces only the unit. The sink
keeps its old join, so rejoin it with `--join` to give install its owner
key.

Telemetry lands in `/var/lib/allmyram-sink/data` as hourly `logs-*.jsonl`
and `metrics-*.jsonl` files. The unit keeps 30 days and at most 10 GiB.

## Read the telemetry

On the sink, as a member of the `allmyram-sink` group, with the DuckDB CLI
and `deploy/linux/sink.sql`:

```sh
duckdb -init sink.sql
```

- `from runners;` shows each runner's last heartbeat.
- `from jobs(24);` shows the jobs that ended in the last 24 hours, by
  outcome.
- `from usage(24);` shows how much idle memory and CPU jobs used.

The other views are `run_ends`, `job_output`, `runner_logs` and
`metric_points`. The file's header has more examples.

## Keep the sink's certificate current

The host certificate lasts 30 days and renews when the laptop connects to
the sink with under 10 days left: on a runner join or removal, `revoke`,
`rotate-client-key` and `sync-sink`. If none of those happened for a while,
run `allmyram sync-sink`. After it has expired, run `allmyram renew NAME`.

## Retire or move the sink

1. On the laptop: `allmyram remove NAME`. Touch ID signs a record saying
   there is no sink, and every runner stops keeping telemetry.
2. On the old sink: `sudo allmyram-warden uninstall --role sink`, which
   stops and removes the unit and keeps the state and data; add `--purge` to
   remove those and the user. A sink left running keeps dialing runners, which turn it away; its log warns
   once per runner that the runner's sink record does not name it.
3. To move it, add the sink again on the new machine.
