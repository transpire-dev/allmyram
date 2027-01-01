# How to collect telemetry with a sink

The sink collects every runner's logs, job output and metrics on an
always-on machine: a Linux host or a Mac, which may also be a runner.
[What the sink sees](../explanation/how-allmyram-runs.md#what-the-sink-sees)
explains what it collects and why.

A hoard has one sink at a time: adding a sink makes it the runners' sink in
place of any other, which keeps running and is turned away; [Move the sink,
or switch back](#move-the-sink-or-switch-back) says how to return to it.

On Linux, only install needs root; the sink itself runs as an unprivileged
user. On a Mac, the sink runs as you, as a LaunchAgent, with no `sudo`
anywhere. Each section below has a part for each; follow the one for your
sink's machine.

## Add the sink on Linux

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

4. Compare the fingerprint with the laptop's and approve there. The owner key
   asks you to approve once, to sign the record naming the sink, which the laptop sends to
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
Its log: `sudo journalctl -u allmyram-sink`.

## Add the sink on a Mac

The sink runs on any Apple-silicon Mac you stay logged in to. It needs no
Lima and no Linux machine anywhere in the hoard: a laptop, Mac runners and a
Mac sink are a whole hoard. If this Mac is also a runner, the sink is set up
beside it, with its own copy of `allmyram` and its own files, and installing
or removing either leaves the other alone.

Run install, the first time and for every upgrade, as the account the sink
belongs to, while that account is logged in to the Mac's desktop: at the
Mac itself or over Screen Sharing. Install stops the agent with `launchctl
bootout` and starts it with `launchctl bootstrap` in that login session. An
ssh session to an account that is also logged in at the desktop works too.
With no desktop login,
the bootstrap fails: install exits 1 saying the agent needs a logged-in
graphical session, after it has put the new binary and agent file in place,
so the sink starts at your next login, or when you rerun install in one.

1. On the Mac, make a directory for the release and download the
   darwin/arm64 tarball and `SHA512SUMS` from the newest `vX.Y.Z` release
   on the [releases page](https://github.com/transpire-dev/allmyram/releases),
   with the release's version in place of `vX.Y.Z`. It must be a release
   whose CHANGELOG lists "The sink runs on a Mac"; until there is one, build
   from a checkout as step 4 says, skip steps 1 and 2, and run the laptop's
   commands from that build too (`dist/darwin-arm64/allmyram`), since the
   laptop's `sink-query` is as new. Use `gh` or `curl`, not
   a browser: macOS quarantines a file a browser downloads, and the
   release's binary is unsigned, so macOS then refuses to run it.

    ```sh
    mkdir allmyram-vX.Y.Z && cd allmyram-vX.Y.Z
    gh release download vX.Y.Z --repo transpire-dev/allmyram --pattern '*darwin-arm64*' --pattern SHA512SUMS
    ```

2. Check the download, and unpack it only if the checks pass:

    ```sh
    shasum -a 512 -c SHA512SUMS --ignore-missing \
      && gh attestation verify allmyram-vX.Y.Z-darwin-arm64.tar.gz --repo transpire-dev/allmyram \
      && tar -xzf allmyram-vX.Y.Z-darwin-arm64.tar.gz
    ```

    Step 2 of [How to add a Mac runner](add-a-mac-runner.md#steps) says
    what each check shows and what to do when one fails. If this Mac is
    the laptop and you [installed it from a
    release](set-up-the-laptop.md#install-allmyram), you already have this
    directory; `cd` into it.

3. On the laptop, start the invite. It waits for the sink, which has 15
   minutes to join. If the sink's Mac is the laptop, use two terminal
   windows.

    ```sh
    allmyram invite --sink
    ```

4. On the Mac, in the `allmyram-vX.Y.Z` directory, install the sink and
   paste the invite when it asks `Invite: `. `NAME` is a DNS label,
   different from every runner's name, even a runner on this same Mac;
   without `--name` it is the short hostname, lowercased.

    ```sh
    allmyram-vX.Y.Z-darwin-arm64/allmyram install --role sink --name NAME --join
    ```

    For a binary you built with `just build-darwin`, run
    `dist/darwin-arm64/allmyram install --role sink --name NAME --join` in
    the checkout instead.

5. After `== join`, the Mac prints a fingerprint:

    ```
    fingerprint: ABCD-EFGH
    check that the laptop shows the same fingerprint, and approve there
    ```

    The laptop asks:

    ```
    Approve NAME (new sink), fingerprint ABCD-EFGH? [y/N]
    ```

    If the name and the fingerprint match, type `y` or `yes`; anything else
    refuses the join. The owner key asks you to approve signing the record naming the
    sink, which the laptop sends to every runner. The laptop prints `sink
    NAME joined`, then `reached: ` and the runners that took the record; a
    runner it couldn't reach is reported on stderr. It then waits up to 2
    minutes for the sink to take the runner list. The Mac prints `joined as
    NAME`.

6. Install starts the agent `name.allmyram.sink` and waits up to 2 minutes
   for the sink to start collecting. It prints `sink: collecting`, the
   sink's log and the version it installed, and exits 0. It exits 1 on a
   failure, printing the sink's error when the sink logged one, and 2 when
   it installed everything but the sink has not joined (no agent is then
   installed). In that case run `allmyram invite --sink` again and rerun
   install with `--join`.

7. If the invite gave up waiting for the sink and warned, run
   `allmyram sync-sink` on the laptop to send the runner list.

8. Allow the sink under Local Network and keep the Mac awake, as the next
   two sections say.

Install puts everything under your home:

| Path | What it is |
|---|---|
| `~/Library/Application Support/allmyram-sink/bin/allmyram` | the sink: a copy of the binary install ran from |
| `~/Library/Application Support/allmyram-sink/state/` | the sink's keys, host certificate, `trust.json` and runner list, 0700 |
| `~/Library/Application Support/allmyram-sink/data/` | the telemetry: hourly `logs-*.jsonl` and `metrics-*.jsonl` files, 30 days and at most 10 GiB |
| `~/Library/Application Support/allmyram-sink/sink-name` | the name, so a rerun can omit `--name` |
| `~/Library/LaunchAgents/name.allmyram.sink.plist` | the agent: `KeepAlive`, and a `PATH` with Homebrew's directories first, where the sink looks for DuckDB |
| `~/Library/Logs/allmyram-sink/sink.log` | the sink's log; nothing trims it |

### Allow the sink under Local Network

macOS's Local Network privacy applies to every LaunchAgent, the sink as
well as the Mac runner: until the sink is allowed, packets it starts sending
to machines on your own network fail, so its connections to runners there,
and the laptop's to it, go through tailcat's relay more often. It keeps
collecting either way, more slowly. This follows from what [experiment
39](../experiments/39-mac-runner-local-network.md) found for the runner; it
has not been measured for the sink. macOS records the setting against the
program's path, so the sink needs its own entry even when this Mac's runner
is already allowed.

Open System Settings > Privacy & Security > Local Network. If the list has
an entry for the sink, turn it on. If it has none, macOS 27.2 and later
have a + button under the list: add
`~/Library/Application Support/allmyram-sink/bin/allmyram` with it. Then
restart the sink:

```sh
launchctl kickstart -k gui/$(id -u)/name.allmyram.sink
```

To see whether it is happening, count the failures in the last thousand
lines of the sink's log; any count above 0 is a reason to check the list:

```sh
tail -n 1000 ~/Library/Logs/allmyram-sink/sink.log | grep -c 'no route to host'
```

The log has only the failures of the side that serves the laptop. The
sink's own connections to runners log nothing of tailcat's, so a count of 0
does not show that those go direct.

[The runner is slow to reach from the same
network](add-a-mac-runner.md#the-runner-is-slow-to-reach-from-the-same-network)
says more about these failures; they are the same for the sink.

### Keep the Mac awake and logged in

A sink that sleeps collects nothing while it sleeps, and nothing is lost
for a while:

- Each runner keeps what the sink has not taken: in memory, then, after
  30 s, on disk, up to its `telemetry_spill_cap` (64 MiB by default). Past
  that it drops its oldest records and counts them in
  `allmyram.shipper.dropped`. See [Telemetry
  buffering](../reference/linux-runner.md#telemetry-buffering).
- When the Mac wakes, the sink dials each runner again, waiting at most 60 s
  between tries, and the runners send what they kept, oldest first.
- While it sleeps, the laptop's `runs`, `hoard` and `sink-query` cannot
  reach it, and say so; `runs` and `hoard` show what the laptop knows
  without it.

So set the Mac not to sleep. On a Mac mini, in System Settings > Energy,
turn on "Prevent automatic sleeping when the display is off", and "Start up
automatically after a power failure" if you want it back after one.
`pmset -g` lists the power settings in force; `sleep 0` means the Mac never
sleeps on its own.

The sink is a LaunchAgent, so it runs only while you are logged in, as the
Mac runner does. After a restart it starts when you log in. With automatic
login (System Settings > Users & Groups) it starts on its own; macOS does
not offer automatic login while FileVault is on.

## Upgrade the sink on Linux

[Check existing client and host keys](set-up-the-laptop.md#check-existing-client-and-host-keys)
before upgrading. Ed25519 client or host keys require a fresh setup.
If the same machine runs a runner with an Ed25519 host key, upgrade
and rejoin the runner first. The sink installer checks the installed
runner's key before replacing their shared binary.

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

Then check that `allmyram --version`, on the sink machine, prints the new
version first.

## Upgrade the sink on a Mac

[Check existing client and host keys](set-up-the-laptop.md#check-existing-client-and-host-keys)
before upgrading. Ed25519 client or host keys require a fresh setup.

Download, check and unpack the new release on the Mac, as in steps 1 and 2,
with the new version in place of `vX.Y.Z`. Then, in that directory, run the
new binary's install with `--role sink` and no other flag; the name is kept:

```sh
allmyram-vX.Y.Z-darwin-arm64/allmyram install --role sink
```

It stops the agent, copies the new binary into place, starts the agent
again and waits for the sink to collect, as on a first install. The first
signed release changes the binary's signing identity, so the sink may need
its Local Network allowance granted again once, as for [a Mac
runner](add-a-mac-runner.md#upgrade-a-mac-runner). The sink's
identity and data are kept. `--role sink` is never remembered: without it,
install upgrades this Mac's runner instead. Run it while you are logged in
to the Mac's desktop, as for the first install: with no desktop login the
sink stays stopped, on the new binary, until your next login or a rerun in
one.

On a Mac that is also a runner, the sink and the runner each run their own
copy, so upgrading one leaves the other on its old version: run both
installs, the runner's (`allmyram install`, as [Upgrade a Mac
runner](add-a-mac-runner.md#upgrade-a-mac-runner) says) and the sink's.

Then check that the sink's copy is the new version. The first line is
`allmyram vX.Y.Z`:

```sh
~/Library/Application\ Support/allmyram-sink/bin/allmyram --version
```

If the Local Network failures come back after an upgrade, check the
sink's entry in the Local Network list again.

## Let the laptop ask the sink

The sink answers the laptop's [named queries](../reference/sink-queries.md)
by running the DuckDB CLI, which install does not put in place. DuckDB
2.0.1 is the version tested.

On Linux, copy the `duckdb` binary for the sink machine where the
`allmyram-sink` user can run it:

```sh
sudo install -m 0755 duckdb /usr/local/bin/duckdb
```

On a Mac, install it with Homebrew:

```sh
brew install duckdb
```

The Mac sink looks for `duckdb` in `/opt/homebrew/bin`, then
`/usr/local/bin`, then the system's directories. Without Homebrew, put the
`duckdb` binary in `/usr/local/bin`. Mac install warns when none of these
holds one, and installs anyway.

No restart is needed: the sink looks for DuckDB at each query. Until then
the sink collects as before, logs a warning at start, and answers every
query with `DuckDB is not installed where the sink can run it`; the
laptop's commands that ask the sink show what they know without it and say
why the sink could not answer. To keep DuckDB elsewhere on Linux, start the
sink with `--duckdb PATH`.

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

With the DuckDB CLI and `deploy/linux/sink.sql` from the allmyram
repository. On Linux, on the sink, as a member of the `allmyram-sink`
group:

```sh
duckdb -init sink.sql
```

On a Mac, on the sink, point it at the sink's data directory:

```sh
duckdb -cmd "set variable sink_dir = '$HOME/Library/Application Support/allmyram-sink/data'" -cmd ".read sink.sql"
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

## Query an archive offline

Before replacing a laptop setup or retiring a sink, let the last
jobs finish and wait for their output to reach the sink. On the laptop,
save the run history in a new directory:

```sh
allmyram archive history
```

On the Linux sink, as a member of the `allmyram-sink` group, run:

```sh
allmyram archive --sink-dir /var/lib/allmyram-sink/data telemetry
```

For a Mac sink, use
`"$HOME/Library/Application Support/allmyram-sink/data"` as the source.
Copy the completed `telemetry` directory beside `history` on the laptop.
Keep both private. They can contain job output and command arguments.

From their parent directory, start `duckdb` and load the saved queries:

```sql
set variable sink_dir = 'telemetry';
.read telemetry/sink.sql
select run_id, runner, finished from run_ends order by finished desc limit 10;
select count(*) from job_output;
```

To compare the laptop's records with the sink's, join on the run ID
and runner. Declare the columns so the join works even if no submission
got a run ID. The left join also keeps runs whose logs have expired.

```sql
select h.run_id, h.runner, h.state, e.finished, e.exit_code
from read_json('history/runs.json', format = 'array',
    columns = {run_id: 'VARCHAR', runner: 'VARCHAR', state: 'VARCHAR',
               submitted: 'TIMESTAMPTZ'}) h
left join run_ends e using (runner, run_id)
order by h.submitted desc limit 10;
```

Use `run_ends` for older archives. Queries such as `jobs(24)` count back
from the current time. See [`allmyram archive`](../reference/cli.md#allmyram-archive)
for copying both sources on one machine.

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

## Retire the sink

1. On the laptop: `allmyram remove NAME`. The owner key signs, once you approve, a record saying
   there is no sink, and every runner stops keeping telemetry and deletes
   what it held for the sink.
2. On the sink, stop it and remove what install added. A sink left
   running keeps dialing runners, which turn it away, and its log says so.
   A runner turns a sink away when its telemetry is off, when it has no
   sink record yet, or when its sink record does not name that sink.

    On Linux, `sudo allmyram-warden uninstall --role sink` stops and
    removes the unit and keeps the state and data; add `--purge` to remove
    those and the user.

    On a Mac, stop the agent, then remove its plist, its log and its
    directory:

    ```sh
    launchctl bootout gui/$(id -u)/name.allmyram.sink
    rm ~/Library/LaunchAgents/name.allmyram.sink.plist
    rm -r ~/Library/Logs/allmyram-sink ~/Library/Application\ Support/allmyram-sink
    ```

    The directory holds the telemetry in `data/`; move that elsewhere first
    to keep it. A runner on the same Mac is left alone. Remove the sink's
    entry from the Local Network list too, if you added one.

## Move the sink, or switch back

A hoard has one sink at a time: the one the laptop's signed sink record
names, which `allmyram hoard` shows on its `sink` line. Joining a sink makes
it that one, in place of the sink before. Give a new sink a name of its own:
a sink that joins under a name the laptop already lists replaces that entry
in `client.json`.

1. Join the sink you want: a new one as [on Linux](#add-the-sink-on-linux)
   or [on a Mac](#add-the-sink-on-a-mac) above. To switch back to an earlier
   sink that is still installed, run `allmyram invite --sink` on the laptop
   and its install again with `--join`, under its own name: on Linux,
   from the directory of the release it runs,
   `sudo ~/allmyram-install/allmyram-warden install --role sink --name NAME --join`;
   on a Mac, logged in to its desktop, with the binary you installed it
   from: `allmyram-vX.Y.Z-darwin-arm64/allmyram install --role sink --name
   NAME --join` in its release directory, or `dist/darwin-arm64/allmyram
   install --role sink --name NAME --join` in the checkout.
   The rejoin keeps its data and gives it a new host certificate.

    The runners take the new record, send what they still hold to the sink
    it names, and turn the other sink away from then on. A runner the
    invite could not reach, which it reports on stderr, gets the record at
    the laptop's next connection to it, and until then keeps its telemetry
    for the sink before.

2. Check before you go on. The invite must have ended with `sink NAME
   joined` and no error saying that making it the runners' sink failed (if
   it did, invite and join it again), and `allmyram hoard` must show it on
   its `sink` line with every runner `up`. A runner shows `up` there once
   the new sink hears from it. That needs a sink that answers queries
   (DuckDB, and a release with the Mac sink or later). For one that
   cannot, count each runner's name in the sink's newest `metrics-*.jsonl`
   file with `grep -c`, and again a minute later: every runner's count
   must grow.
3. The sink you left keeps running unless you stop it: it dials the
   runners, they turn it away, and its log says so. It keeps the telemetry
   it collected, and the laptop still lists it in `client.json`.
4. On the laptop, `allmyram remove OLDNAME` drops the sink you left from
   `client.json`. The sink record names the other sink, so this changes
   nothing for the runners and signs nothing.
   Then remove what install added on its machine, as in step 2 of [Retire
   the sink](#retire-the-sink), or keep it to switch back later.

Do it in this order. Removing the current sink first signs a record saying
there is no sink, and every runner then deletes the telemetry it held.
