---
search:
  exclude: true
---

# Mac sink acceptance: the sink on a Mac that is also a runner

**Status: not yet run.** Everything below is the plan for the first trial of
`allmyram install --role sink` on a real Mac. Nothing on this page has
happened yet; the tests in `cmd/allmyram/install_sink_darwin_test.go` are
all that has checked the install so far, against scratch home directories
and with no launchd.

The machines, with the names this page uses:

| Name | Machine |
|---|---|
| the laptop | the owner's Mac, holding the owner key |
| `charlie` | the always-on Mac, already a runner (`name.allmyram.runner`), which becomes the sink too |
| `collector-mac` | the trial sink's name; it must differ from every sink the laptop lists (`./dist/darwin-arm64/allmyram info`, once step 2 has built it), since a sink joining under a listed name replaces that entry |

**Decide first.** A hoard has one sink at a time: the one the laptop's
signed sink record names. Joining `collector-mac` makes it that sink in place of
the current one, here called `OLDNAME`: the name on the `sink` line of
`./dist/darwin-arm64/allmyram hoard` run after step 2 and before step 3
(`info` lists every sink, not which is current). While it is displaced, `OLDNAME` keeps running, keeps its data and
stays in `client.json`; the runners turn its connections away, and its log
says so. Step 11 is the way back. This page does not cover a trial that
keeps the current sink: a second laptop config beside the live one shares
its sink record, so it would need its own config directory, set up from
scratch.

Every install on `charlie` runs while its account is logged in to the
desktop, in Terminal at the console or over Screen Sharing: install's
`launchctl bootstrap` needs that login session.

## 1. Before: what the runner looks like

On `charlie`, keep this output to compare with in step 6:

```sh
launchctl print gui/$(id -u)/name.allmyram.runner | grep -E '^\s*(state|pid) ='
shasum -a 256 ~/Library/Application\ Support/allmyram/bin/allmyram ~/Library/LaunchAgents/name.allmyram.runner.plist
ls /opt/homebrew/bin/duckdb /usr/local/bin/duckdb
pmset -g | grep -w sleep
```

## 2. Build and copy

On the laptop, in the checkout at the commit under test. Every laptop
command on this page then runs this build as `./dist/darwin-arm64/allmyram`,
in the checkout, with the default config: `hoard` and `sink-query` are newer
than v0.1.2.

```sh
just build-darwin
ssh charlie mkdir -p allmyram-sink-trial
scp dist/darwin-arm64/allmyram charlie:allmyram-sink-trial/allmyram
```

## 3. Install and join

On the laptop:

```sh
./dist/darwin-arm64/allmyram invite --sink
```

On `charlie`, pasting the invite at `Invite: `:

```sh
~/allmyram-sink-trial/allmyram install --role sink --name collector-mac --join
echo "exit $?"
```

Expected: the fingerprint, matching the laptop's (approve there; Touch ID
asks to sign the sink record); `joined as collector-mac`; a `warning: no DuckDB CLI` line if step 1
found no `duckdb`; `sink: collecting`; `Its log:
.../Library/Logs/allmyram-sink/sink.log`; the version; `exit 0`. On the
laptop, `sink collector-mac joined`, the runners reached, and no warning about
the runner list (else run `./dist/darwin-arm64/allmyram sync-sink`).

## 4. The agent and its files

On `charlie`:

```sh
launchctl print gui/$(id -u)/name.allmyram.sink | grep -E '^\s*(state|pid) ='
ls -la ~/Library/Application\ Support/allmyram-sink ~/Library/Application\ Support/allmyram-sink/state
tail -n 20 ~/Library/Logs/allmyram-sink/sink.log
```

Expected: `state = running`; `state/` and the directory itself `drwx------`;
the log has a `sink collecting` line (on a first join it says
`runners=0`: the laptop sends the list once the sink listens), then
`runner list applied` with `runners=N`, N the number of runners.

## 5. Telemetry arrives

Wait 2 minutes, then on `charlie`:

```sh
ls ~/Library/Application\ Support/allmyram-sink/data
```

Expected: `logs-*.jsonl` and `metrics-*.jsonl` files for this hour. If
DuckDB was already there in step 1, `./dist/darwin-arm64/allmyram hoard` on
the laptop shows the sink and each runner `up`; otherwise check that in
step 8.

## 6. The runner was left alone

Rerun step 1's first two commands on `charlie`. Expected: the same `pid`
and the same two checksums as before.

## 7. Local Network

Measure the same way before and after allowing the sink. Each measurement:
on `charlie`, note the log's length with
`wc -l < ~/Library/Logs/allmyram-sink/sink.log`; from the laptop, on the
same network as `charlie`, run `./dist/darwin-arm64/allmyram sink-query
runners` five times; then on `charlie`, with the noted length as `N`:

```sh
tail -n +$((N + 1)) ~/Library/Logs/allmyram-sink/sink.log | grep -c 'no route to host'
tail -n +$((N + 1)) ~/Library/Logs/allmyram-sink/sink.log | grep -cE 'query (answered|failed)'
```

The second count must be 5 both times (a query fails without DuckDB,
which is fine here). Measure once, then allow the sink in System Settings >
Privacy & Security > Local Network (add `~/Library/Application Support/allmyram-sink/bin/allmyram`
with + if it has no entry), then:

```sh
launchctl kickstart -k gui/$(id -u)/name.allmyram.sink
```

and measure again. Expected: fewer failures than before, ideally 0; a
first count of 0 shows nothing either way. These lines come only from the
side that serves the laptop; the sink's connections to runners log nothing of tailcat's, so this step cannot
show whether those go direct. Record whether the list had an entry for the
sink before you added one, and under what name.

## 8. DuckDB

If step 1 found no `duckdb`, first on the laptop:

```sh
./dist/darwin-arm64/allmyram sink-query runners
```

Expected: exit 1 with `DuckDB is not installed where the sink can run it`.
Then on `charlie` run `brew install duckdb`, and with no restart run the
query again. Expected: one JSON line per runner, and `hoard` shows each
runner `up`. Then copy `deploy/linux/sink.sql` from the checkout to `charlie` (`scp deploy/linux/sink.sql charlie:`), and on `charlie`, by hand:

```sh
echo 'from runners;' | duckdb -cmd "set variable sink_dir = '$HOME/Library/Application Support/allmyram-sink/data'" -cmd ".read sink.sql"
```

## 9. Upgrade and rename

On `charlie`, the same binary again, as an upgrade:

```sh
~/allmyram-sink-trial/allmyram install --role sink; echo "exit $?"
~/allmyram-sink-trial/allmyram install --role sink --name other; echo "exit $?"
```

Expected: the first stops and starts the sink, prints `sink: collecting`
and exits 0; the second exits 1 with `this sink is joined as "collector-mac"`
and changes nothing (`launchctl print` still shows the sink running). Step
7's count stays where it ended.

## 10. Sleep and wake (optional)

Put `charlie` to sleep for 10 minutes (Apple menu > Sleep), wake it, wait 2
minutes and check the sink's log for runners reconnecting and `data/` for
records from the sleep, as the runners resend them.

## 11. Way back: make `OLDNAME` the sink again

In this order; removing `collector-mac` first would sign a record naming no
sink, and every runner would delete the telemetry it holds.

1. On the laptop, `./dist/darwin-arm64/allmyram invite --sink`. On
   `OLDNAME`'s Linux host, from the directory of the release it runs:

    ```sh
    sudo ~/allmyram-install/allmyram-warden install --role sink --name OLDNAME --join
    ```

    Approve on the laptop. The runners take the new record, send what they
    still hold to `OLDNAME`, and turn `collector-mac` away. `OLDNAME` keeps the
    data it had and gets a new host certificate.

2. Check before going on: the invite ended with `sink OLDNAME joined` and
   no error saying making it the runners' sink failed (if it did, repeat
   step 1), any runner it reported on stderr as not reached has since been
   reached, and `./dist/darwin-arm64/allmyram hoard` shows `sink OLDNAME`
   on its `sink` line with every runner `up` (that needs DuckDB on
   `OLDNAME` and a release of it that answers queries; otherwise, on `OLDNAME`'s host, count each runner's name in the newest
   `/var/lib/allmyram-sink/data/metrics-*.jsonl` with `grep -c`, and again
   a minute later: every count must grow). `sudo journalctl -u allmyram-sink` on `OLDNAME`'s host shows
   `runner list applied`.

3. On the laptop, `./dist/darwin-arm64/allmyram remove collector-mac`. The
   record names `OLDNAME`, so this only drops `collector-mac` from
   `client.json`.

4. On `charlie`, to keep the trial's telemetry, move
   `~/Library/Application Support/allmyram-sink/data` elsewhere first. Then:

    ```sh
    launchctl bootout gui/$(id -u)/name.allmyram.sink
    rm ~/Library/LaunchAgents/name.allmyram.sink.plist
    rm -r ~/Library/Logs/allmyram-sink ~/Library/Application\ Support/allmyram-sink
    ```

    Remove its Local Network entry too.

5. Rerun step 6 on `charlie`. Expected: the runner unchanged, and
   `./dist/darwin-arm64/allmyram hoard` still shows `sink OLDNAME`.
