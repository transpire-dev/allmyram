---
search:
  exclude: true
---

# Client tunnel acceptance: the laptop, smaug and a Mac mini

These runs went from Gavin's laptop (macOS 27.2, arm64) over tailcat on
2026-12-07, with the client config `~/.config/allmyram-join/client.json`, to
two runners that were already installed and unchanged: smaug (Debian 13,
x86-64) and the Mac mini `gavins-mac-mini` (macOS 27.2.1, arm64, runner
started by launchd). The change is client-side only, so nothing was installed
on either. The client under test was built from `wip/client-mux` at 12d3bc5
for steps 1 to 4 (the sampled holder in step 4 included), and from a working tree between 12d3bc5 and
b3fe830 (in which the starter is given the config path as the client was given it, and
a holder that no longer owns its directory leaves its files alone) for step 5; the
comparison client was built from `origin/wip/cluster-integration`, which has no tunnel
and dials directly. The design is
[the client tunnel design](../superpowers/specs/2026-12-07-client-tunnel-sharing-design.md);
the failure it removes is [experiment 38](../experiments/38-two-clients-one-tailcat-key.md).

The jobs ran `docker.io/library/alpine:3.20` from scratch git repositories
under the session's scratch directory. Other sessions on this laptop may have
been running the older client against the same runners at the same time, which
can itself knock connections over; nothing odd happened in the tunnel runs.
The onyx runner was not used, and the tunnel never connected to it (a
connection to a member is made only when a command names it).

## Step 1: `status` answers during a run

A run of `sh -c 'hostname; sleep 90'` (the job's hostname is its run ID), and
`allmyram status` from a second process 30 s in, with the same config and key.

```text
smaug, run started 21:22:49, status at 21:23:19:
{"run_id":"r-df1dcd19a5501f29","state":"Running","exit_code":0,"reason":"","created":"2026-12-08T05:22:50.334577085Z","usage":{"memory_peak_bytes":18337792,"cpu_seconds":0.163953,"discarded":{"tmp_peak_bytes":0,"overlay_peak_bytes":0}}}
0.01s user 0.01s system 58% cpu 0.026 total

the Mac mini, run started 21:24:36, status at 21:25:06:
{"run_id":"r-e05b975e8233b8d0","state":"Running","exit_code":0,"reason":"","created":"2026-12-08T05:24:44.43397Z"}
0.01s user 0.01s system 39% cpu 0.037 total

status --runner smaug (an old run) while the mini's run went on: 0.023 s total
```

Both answered at once, 0.026 s and 0.037 s, where the mini's `status` blocked
for 58 to 94 s before (experiment 38, kata x7b8). smaug's reply carries
`usage`; the mini's carried none while the run was going (its runner reports
usage in the `Exited` reply), so "usage" in this step holds for smaug only.
One tunnel process served both runs and all three `status` commands.

## Step 2: three runs started together

Three `run`s at once to one runner, each from its own repository and each
`sh -c 'hostname; sleep 20; echo doneN'`:

| Runner | Started | All finished | Exit statuses | "lost the connection" lines |
|---|---|---|---|---|
| smaug | 21:27:18 | 21:27:40 | 0, 0, 0 | 0 |
| mini | 21:27:40 | 21:28:01 | 0, 0, 0 | 0 |

Each printed its hostname, `doneN` and the closing usage line. An earlier
attempt ran three runs from one repository with one working tree, so one
snapshot commit; the two that lost the race to push it were refused by the
runner (`remote: error: cannot lock ref 'refs/allmyram/<sha>': reference
already exists`, exit 125). That is the runner refusing a snapshot ref that another connection is
creating, and not a connection failure; it was not rerun with the old
client, so I do not know whether it happens there. Three working trees that
differ are the case agents produce, and those all passed.

## Step 3: a snapshot push through the tunnel and direct

A 300 MiB file of random bytes (`/dev/urandom`) beside a one-line tracked file in a
scratch repository, regenerated before each trial so every trial pushed 300
MiB of new objects; `run ... -- true` to smaug, wall time from `date`, tunnel
and direct trials alternating:

| Trial | Through the tunnel | Direct (cluster-integration client) |
|---|---|---|
| 1 | 39.4 s | 101.3 s |
| 2 | 37.5 s | 88.6 s |
| 3 | 38.8 s | 41.3 s |

All six exited 0. Through the tunnel the three runs agree within 2 s (about 7.8 MiB/s);
direct, they range from 41 to 101 s. I do not know why the direct runs varied or why
the first two were slow (other sessions, the Wi-Fi, or smaug's disk are all
possible, and nothing was recorded to tell them apart), so this shows no slowdown through the
tunnel in these trials; the cost of the extra copy is not measured. In the prototype, a copy through
`ProxyConns` on this machine ran at 22 to 38 MiB/s per direction (spec,
prototype results), which is above what the link gave here.

## Step 4: the tunnel's memory

`ps -o rss` of the tunnel process on the laptop.

| State | Real runners (12d3bc5 build) | Three local echo servers (`TestHolderMemory`, run from the working tree that became b3fe830) |
|---|---|---|
| One tailcat Client open | 37.1 MiB (smaug) | 28.9 MiB |
| Two Clients (smaug and the mini) | 40.1 MiB | |
| Three Clients | | 31.7 MiB |
| No Client (all idled out; Go keeps what it has) | | 31.8 MiB |
| During a 300 MiB push to smaug | peak 53.9, 48.9 and 51.0 MiB (the three trials, sampled every 0.25 s) | |
| During a 512 MiB transfer each way | | peak 54.6 MiB (15.7 s) |

The tunnel with no Client at all, before any connection, was not sampled: a
tunnel starts for a command that connects at once.

## Step 5: lifetime and the log

- `allmyram status -verbose` printed `tunnel log: /Users/gavin/.config/allmyram/run/1986ac862d07b6c6/log`
  before its reply. The log's lines are tagged with six hex digits per
  destination; it holds no runner name, no address or address prefix (checked
  against every runner's name and address in the config).
- The tunnel went 61 s after that `status` ended (the command ended 21:37:06;
  the log shows `idle, closing client` at 21:38:07.659 and `nothing left to hold; exiting` at 21:38:07.763).
  The directory then held `lock` and `log`; the sockets and `config` were gone.
- Kill the holder mid-run (that working tree): a `run` printing a line every 5 s,
  `kill -9` of the tunnel at 21:39:07 after the third line:

```text
r-be70f0bcb866daa3
tick 1
tick 2
tick 3
allmyram: lost the connection to runner "smaug": wait: remote command exited without exit status or exit signal; reconnecting
tick 4
tick 5
tick 6
tick 7
tick 8
allmyram: run r-be70f0bcb866daa3 used 18.3 MiB of memory at its peak ...
```

  The run reconnected through a new tunnel, repeated nothing and finished.

## Network change: wired to Wi-Fi, 2026-12-09

Not planned: Gavin moved the laptop from wired to Wi-Fi while two tick runs (the command in
the next section) were going, one on smaug and one on the Mac mini, through one tunnel
built from b9f689e. He reported that the ticks jumped and that it worked. The tunnel's log:

- 15:09:13.99: both tailcat Clients logged `LinkChange: major, rebinding` (default interface
  en7 to en0).
- 15:09:15.79: direct contact with the mini again. 15:09:16.31: direct contact with smaug again.
- No `dial failed` line and no Client replaced; the same tunnel process throughout.

One switch, one direction. Both runs resumed through the same tunnel and later finished.
What the terminals printed was not captured: whether every tick appeared once and in order
is not verified.

## Short sleep: 33 seconds, 2026-12-09

The same two runs, lid closed. macOS logged the sleep at 15:10:41 and the wake at 15:11:14.
At the wake each tailcat Client logged `time jump detected (slept 32s)` and `(slept 35s)`
and nothing else: no rebind, no `dial failed`, no Client replaced. Gavin reported both runs
still ticking afterwards, and both printed their usage line at the end as a finished run does (runs
`r-c27f2726db01140e` and `r-f6bb41b017f071e5`).
Both runs resumed, and the tunnel logged no failed dial and replaced no Client, so its rule
for replacing a Client after a failed dial was not exercised. Whether the original SSH
streams lived through the sleep or the CLI reattached is not known: the terminals were not
captured. A sleep of several minutes is still not run.

## Fault: a restarted server left its destination refused, 2026-12-15

Found while restarting the sink under a running `allmyram watch`, the step
the [follow and watch](follow-and-watch.md) record lists as needing the
owner. The tunnel's code was as released in v0.1.2 (it had not changed
since). `watch` had one stream open to the sink `collector` through
the tunnel when the sink process was restarted. `watch` noticed within 20 s,
closed its connection and dialled again, and was refused for minutes: the
tunnel's log showed one `dial failed: context deadline exceeded`, then
`an earlier connection to it failed, and it has not answered since; it will
be retried once its other connections have ended` at each of `watch`'s
retries. `lsof` showed the tunnel still holding an accepted connection on the
sink's socket while `watch` held none.

The cause: the tunnel copied each stream with tailcat's `ProxyConns`, which
returns only when both directions have ended. When `watch` closed its end,
the copy towards the server ended and passed the close on, but the copy from
the server waited on a server process that no longer existed and would never
send or close. The stream was never released, so the destination's Client,
marked bad by the failed dial, was never replaced: a bad Client is replaced
only once its last stream has ended. `attach` to a run whose runner restarted
would have met the same.

The fix: once a stream's local side has stopped sending (an SSH client never
half-closes, so it has closed), the tunnel ends the stream when the server has
sent nothing for 5 s, and releases it. Once the bad Client's last stream has
ended, the next connection gets a new Client. A stream whose server closes
first still waits for its client, a client that only half-closed keeps
receiving while the server sends, and a stream whose client is still
connected is not cut because another dial failed. A client still connected
to a server that is gone closes its end itself: every allmyram SSH
connection sends a keepalive every 15 s and closes the connection when one
goes unanswered for 15 s (5 minutes for git's), after which the 5 s bound
applies. Until then, once a dial through the stale Client has failed, new
connections to that destination are refused. `watch`, and `run` once its
snapshot has been pushed, reconnect by themselves and get through once the
old streams have ended; a command that fails meanwhile, such as a `run` whose
push is refused, has to be run again.

A second case had the same effect: if the server goes while the tunnel is
blocked writing to it (a push big enough to fill the buffers), the tunnel
reads nothing more from the client, so it never sees the client close, and
the write fails only when tailcat's network stack gives up retransmitting
(gVisor's 15 retries, backing off to 120 s apart: about 18 minutes, worked
out from its constants, not measured). Now each write to the server (up to 32 KiB) has 60 s to finish;
one that takes longer ends the stream both ways, including a write to a
client that has stopped reading. Bytes the server takes part way through a
write do not restart the 60 s. The limit never caps the whole transfer, and
time spent waiting for the client to send is not timed; in that it is like
nginx's `proxy_send_timeout` (60 s by default).

The fix is tested with Unix sockets standing in for both ends
(`internal/tunnel/relay_test.go`); it was not rerun against the real sink.

## Fault: refused for up to minutes after a failed dial, 2026-12-19

Reported in review (kata kbgn), not observed in use: after a sleep or a
runner restart, a dial that failed while another stream still held the
Client marked it bad, and every new connection to that destination was
refused until the old streams' keepalives gave up: 35 s for most, up to 5
minutes 20 s for git's push.

The fix: a failed dial closes the Client at once, cutting its other streams,
when nothing has come from the server through it for 20 s. Every allmyram
SSH connection sends a keepalive every 15 s, so a server that is there is
heard from more often than that; a laptop that slept has heard nothing since
before it slept. If the server was heard from in the last 20 s, one slow dial
does not show the session is dead, so the Client is kept, marked bad, and its
streams left alone; bytes from the server clear the mark, and 20 s of silence
closes it within the tunnel's one-second check. The cut streams' commands do
what a dropped connection makes them do: `run` and `attach` following a run reattach from
where they were, and the Mac app's sink follow reconnects; a snapshot push in
flight fails, as it would have at its own keepalive, and that `run` fails
before it submits.

Tested with a real tailcat echo server (`internal/tunnel/integration_test.go`,
`TestDialWithAStreamOpenAcrossARunnerRestartSucceeds`): with a stream left
open across a server restart, the next connection got through in 4.1 s (one
4 s dial timeout and a new Client); with the old rule it was refused. A real
sleep and wake was not run for this fix.

## Manual check for Gavin: sleep and wake

Run once on 2026-12-09 with a 33 second sleep (recorded above); a longer sleep is not run. With a run going to a runner on the
LAN:

1. In a scratch git repository with one commit, in one terminal, `allmyram run --config ~/.config/allmyram-join/client.json --runner smaug --image docker.io/library/alpine:3.20 -- sh -c 'for i in $(seq 1 120); do echo tick $i; sleep 2; done'`.
2. Close the lid for about a minute (a minute is longer than the tailcat
   Client's 1 minute idle close, which does not run while the laptop sleeps, but the tunnel's connection is as
   idle as it can be), open it, and watch that terminal.
3. Expected: within about 30 s of waking the ticks carry on in order, without a repeat or a
   gap, and the run finishes with exit 0. A line `allmyram: lost the connection to runner
   "smaug": ... reconnecting` before they resume is normal, and its absence is too (the
   connection may survive the sleep). If it prints
   nothing for more than a minute, note the time; read the log named by
   `allmyram status --config ~/.config/allmyram-join/client.json --runner smaug -verbose r-ANY 2>&1 | head -1` and look for `dial failed` lines around the wake.
4. Before sleeping, start a second run, the same command with `--runner gavins-mac-mini`, in a
   third terminal. After waking, both runs should carry on in order: smaug's recovery must not
   disturb the mini's stream: wait until both runs have printed ticks before
   sleeping, and after waking look for a `lost the connection` line in the mini's terminal (there
   should be none if its connection survived the sleep; if there is one, the tunnel was
   restarted or the path to the mini dropped too, and the tunnel's log, `tail` of the path
   `status -verbose` prints, shows which). In a fourth terminal, `allmyram status --config
   ~/.config/allmyram-join/client.json --runner gavins-mac-mini r-ANY` (an unknown run ID is
   an answer) should answer within a few seconds of waking; the same for `--runner smaug` may
   take 10 s longer while the tunnel replaces a stale Client, which is worth noting down.
5. Repeat, switching Wi-Fi networks mid-run instead of sleeping.

What the prototype showed instead (spec, prototype results): a tailcat Client
whose server restarted never recovers by itself, a new one connects in
about 0.1 s, and the tunnel replaces a Client after a dial that timed out (10 s) and tries
again. A stale Client after sleep is the same state, so the first command after waking may wait 10 s
and then connect; that is the one place to look for a slower recovery than the old client had.

## Not verified

- A sleep of several minutes, a switch between two Wi-Fi networks, tick order and
  continuity across any of them, and the second runner's streams staying undisturbed by
  the first's reset. One wired to Wi-Fi switch and one 33 second sleep are recorded above:
  the runs resumed and finished.
- A runner restarting under a live tunnel against the real runners. The prototype
  and `TestDialAfterTheRunnerRestartedSucceeds` (a tailcat echo server killed and started again with the same key)
  show it; the real runners were not restarted.
- Adding or re-addressing a member while a command runs, against the real config
  (not edited: other sessions use it). The tests start a tunnel for a config, change it, and check that
  one new tunnel replaces it and the old one is gone.
- The sink as a member (`sync-sink` during a collection): not run.
- An older client run by another session beside the tunnel, with the one key
  to the same runner: it still dials by itself, so it can still take the session
  from the tunnel's Client. The tunnel only removes the collision between processes
  that use it.
- Pushes over a relayed path, and large transfers over one (the prototype's relayed cases did not finish).
- The usage fields on the mini during a run (absent in its `status`).
- Why the direct pushes were slower in trials 1 and 2.
