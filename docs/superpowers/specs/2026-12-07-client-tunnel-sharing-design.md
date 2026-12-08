# Sharing one tailcat Client between client processes

Status: draft for Gavin, 2026-12-07. Kata allmyram#x7b8. Evidence:
[experiment 38](../../experiments/38-two-clients-one-tailcat-key.md).

## Why

Every client process dials its runner with a new `tailcat.Client` and the
laptop's one client key (`transport.DialPort`). A runner keeps one WireGuard
peer per node key, so a second process with the same key takes the session
from the first: in experiment 38 the earlier client stalled (smaug, the Mac
from ssh, relayed) or the later one never connected (a Mac server under
launchd). That is `allmyram status` hanging during a run, and three runs
started together resetting each other. Streams from one `Client` to one
server worked (case d), and so did one key to different servers (case e).

Gavin's rule: no stream multiplexing, framing or reliability layer of ours
over a tunnel. What is shared is a tailcat `Client`, and what it hands out
are tailcat's own TCP streams.

## Goals

- Any number of client processes on a laptop (run, attach, status, cancel,
  the git-ssh helper, renew, sync-sink, many agents at once) reach a runner
  together, each over its own SSH connection, with no process affecting
  another.
- No new protocol: bytes on a local socket and tailcat's TCP, nothing of
  ours on top.
- SSH stays end to end in each client process.

Non-goals: the Mac runner under launchd (kata 9y0v); this design does not
depend on it. Windows (not a platform). Fixing how a `Client` behaves when
two nodes share a key (the design avoids that state).

## What a stream is, and what tailcat offers

Read in tailcat v0.7.0 and tailscale.com at the pinned commit.

- `Client.DialTCPPort` returns the connection from `tsdial.Dialer.UserDial`,
  with `NetstackDialTCP` set to `ns.DialContextTCP` (`Client.initLocked`),
  which is a gVisor `*gonet.TCPConn`. A userspace TCP endpoint in the
  process's memory has no file descriptor, so it cannot be passed to another
  process (`SCM_RIGHTS` carries kernel objects). Passing a stream across
  processes is impossible; something in the holder must copy bytes.
- `tailcat.ProxyConns(a, b net.Conn)` is exported: it copies both ways, passes
  half-close with `CloseWrite`, and drains a gVisor close properly. The holder
  uses it as it is.
- `tailcat forward` and `tailcat socks` are the command line's (`package
  main`), so not importable, and they listen on loopback TCP ports that any
  local user can reach. Run as a subprocess they would need the tailcat
  binary and an unauthenticated port. Rejected.
- A `Client` is made for one server address (`tailcat.NewClient(server)`).
  So the shared thing is one `Client` per client key per destination (a runner or
  sink), not one per laptop. Case e shows several of them with one key work.
- A `Client` with no `Key` makes an ephemeral node key; the server admits
  only keys on its list, with `AddAllowedClient` at runtime (`Listener.AllowClient`).

## Approaches

1. **One holder process per client key, a socket per member, bytes copied
   (recommended; Gavin's shape).** `allmyram tunnel` owns every tailcat
   `Client` for one client key. It listens on one Unix socket per member (runner
   or sink) in the client config, so the socket a client connects to says
   which destination it wants. Clients dial only the SSH port, so the
   socket carries nothing but SSH bytes: no request, header or protocol of
   ours. For each accepted connection the holder dials port 22 on that
   destination's `Client` and copies with `ProxyConns`. A `Client` is created
   on the first connection to its socket and closed after it has been idle;
   the process exits when it holds no `Client` and no connection. Costs: a
   second process to start and find; one extra copy of every byte (assumed
   acceptable, to be measured in acceptance, not decided); a holder's memory
   (unmeasured); a config the holder must keep in step; one crash or wedge
   touches every destination.
2. **One holder per destination (considered).** Same sockets and copy, one
   process per (client key, address). Its real advantages: a crash or wedge
   touches one runner, and no config reload (the address arrives at spawn
   and a member added or re-addressed is simply a new process). Its cost, in
   Gavin's words, is that a process per node could get kinda wild with many
   runners, and every start-up is a spawn.
3. **The first client process is the holder.** Its exit kills every other
   client's streams, and "first" needs an election. Strictly worse than 1.
4. **A user service (launchd, a systemd user unit).** An install on the
   laptop and a lifetime across upgrades; on-demand covers it.
5. **No sharing: a node key per client process.** The runner must admit keys
   it has never seen: a pool of N keys on the laptop (a file each, a slot
   taken with `flock`), their public keys synced to every runner with the
   trust exchange that already runs after each handshake, `AllowClient` on
   the runner. No helper, no socket, no copy. But admission, `revoke` and
   `rotate-client-key` work per client key today and would become per pool,
   N caps concurrent clients, and agents run many (kata 8yd4, 0nns). Set
   aside by Gavin; I agree.

## Design

### Layout, and which key a holder serves

All under `~/.config/allmyram/run` (mode 0700, in the user's own home, so no
other user can reserve it and no `TMPDIR` can give two commands different
locks; created and checked on use for owner, mode and symlinks):

```text
run/<kid>/lock          flock held for the holder's life
run/<kid>/nudge.sock    a connection here means "re-read the config"; no bytes
run/<kid>/config        the config path it was started with
run/<kid>/log           filtered log, 0600, truncated at start
run/<kid>/<mid>.sock    one per member, mode 0600
```

`<kid>` is the first 16 hex of `sha256(client public key)`: one holder per
client key, which is what the one-peer rule needs, and a directory per key,
so a holder can only ever serve the key its directory is named for.
`<mid>` is the first 16 hex of `sha256` of the length-prefixed tuple (client public key, config real path,
member name, address)`: one socket per configured member, so removing one name retires
only its socket, and a client whose snapshot has an older address finds no
socket and reloads. Two names for one runner (a rejoin) have two sockets and
share one `Client`, which the holder keys by address. Neither id leaks a
name or an address. Two configs with
two keys (`~/.config/allmyram` and `~/.config/allmyram-join`) get two
holders. Two configs with the same key share a holder, which serves the
config recorded in `config`; a client from the other config gets an error
naming that path. The config's real path is in `<mid>`, so even a same
member name and address in two configs never reach one socket, whichever
holder is running. A client checks `config` before it connects, on the fast path
too, comparing real paths. The socket path must stay under about 104 bytes (macOS); the full
path is checked before a holder starts, with a plain error when too long.

### The holder

`allmyram tunnel --config PATH` (hidden, like `git-ssh`; it reads
addresses and the key from the config, so nothing secret is on the command
line or in `ps`):

- takes `flock(LOCK_EX|LOCK_NB)` on `lock`; if held, a holder is running,
  so it connects to `nudge.sock` (the holder re-reads the config; no pid and
  no signal, so no stray process can be hit) and exits 0. Under the lock it
  unlinks stale sockets, so a crash or reboot leaves nothing that matters:
  the kernel drops the lock with the process.
- listens on one socket per member in the config.
- on the first accepted connection to a socket, builds that destination's
  `Client` (the options `transport.DialPort` uses today: key from the key
  file, `refuseDebugAddr`, tailcat's log through `filterTailcatLog`). Each
  later connection calls `DialTCPPort(22)` on it and `ProxyConns`. A failed
  dial closes the local connection.
- stays up for at least 10 s after it has said `ready`, so the command that
  started it can connect before any wind-down. Then it closes a `Client` after 2 minutes with no open stream and no dial in flight.
  When no `Client` and no connection is left, it stops accepting, unlinks
  its sockets, accepts for 100 ms more (the nudge socket too), and if anything arrived listens
  again and carries on; otherwise it closes everything and releases the lock
  last. So two `Client`s with one key never overlap.

Two numbers, and why. The `Client` idle close is 2 minutes: an agent's
commands against a runner are seconds apart, and a warm `Client` makes the
next `status` take milliseconds instead of the 0.1 to 1 s of experiment 38's
start-up, while an idle `Client` costs a DERP connection and keepalive
traffic. The process has no separate idle timer: with no `Client`, no
connection and no pending dial it holds almost nothing and is quick to start
again (a spawn and a few `listen` calls, unmeasured), so it winds down at
once, except in the first 10 s after it said `ready`, when it keeps its
listeners for the command that started it. That is the one shutdown rule.

### Starting it, and what a client waits on

`internal/tunnel.Dial(ctx, config, member)` replaces `dialRunner`. It
computes `<mid>` from its own snapshot of the config and connects to the
socket. If that fails (no such file, or refused):

- **Fresh start.** It starts `allmyram tunnel`, detached (`setsid`), with an
  inherited pipe. The holder writes one line `ready` and closes the pipe
  once every socket is listening, or an error line and exits. The client
  waits on the pipe (at most 10 s), then connects. No polling.
- **A holder is running and lacks this member** (a member added or
  re-addressed). The started process finds the lock held, nudges the holder
  and exits 0, and the pipe closes with no line. The client then waits for
  its socket, polling every 50 ms, the only polling in the design, because
  the running holder, not the child, makes the socket. If the socket does
  not appear because that holder was winding down (the nudge found nothing),
  the client starts again, up to 10 s in all.
- **Lost race** (two clients start together). One child gets the lock, the
  other signals it and exits, as above; both clients end up connecting to
  the winner.

A socket that connects only says a holder is there. If the holder's dial to
the runner fails, it logs the redacted error and closes the local
connection; the connection `tunnel.Dial` returns turns an end of stream
before any byte was read into an error naming the log, not a bare EOF. No
byte is added to the stream.

### Config changes while it runs

The holder re-reads the config on a nudge and when the file's mtime has
changed, checked on each accept. It keeps one table, member to destination:

- **added:** a new socket. **Re-addressed** (a rejoin): a new `<mid>`, so a
  new socket, on the `Client` of the new address.
- **removed or re-addressed:** the old socket goes at once; a connection
  already accepted on a retired socket is closed, and the client retries once
  when its snapshot has changed (refreshing destination and pinned host key
  together, all host checks on). `Client`s are keyed by address and owned by
  the members that use it: a re-addressed member joins the `Client` of the
  new address if one exists, never a second one, and the old `Client` closes
  when no member, stream or dial uses it.
  Live streams are left to end. They are SSH sessions that were
  authenticated when they began, and revoking a key is the runner's job
  (`revoke`), as today a config edit does not kill a running client.
- A client that computed `<mid>` from an older snapshot than the holder's
  fails to connect, reloads its own config and retries once. The SSH
  host-name and pinned-key checks stay in each client (`Client.handshake`),
  with the destination and the pinned key taken from the client's own
  snapshot. A rejoin that changes only the host key leaves the socket the
  same, and a client with the old snapshot fails the host check, as a direct
  dial does today in that window; the next command loads the new config.

### Failure of the one process

Read from the code of this repository: `run` and `attach` reconnect when
their connection ends; the snapshot push, `status` and `cancel` return an
error, as they do today when a direct connection breaks. So a holder crash
ends every local connection, the commands do that, a run's job survives (the
runner owns it), and the next dial starts a new holder. A panic in a
per-connection goroutine is recovered and logged, closing that connection
only. A `Client` that has wedged cannot be isolated from a panic inside
tailcat; that is the one case where it takes down every destination.

A wedged `Client` for one destination, after sleep/wake or a network change,
is handled per destination. Read from tailcat's code and logs: it rebinds on
link changes (the mini's runner log shows `LinkChange: major, rebinding`)
and re-handshakes after 15 s of silence (the spike logs). Inference, to test
in the prototype: if it still does not recover, a new stream's `DialTCPPort`
fails or times out (20 s). The holder then marks that destination's `Client`
bad: it admits no new dials to it, lets dials in flight finish and streams
end under their own timeouts, and builds a new `Client` when both are done.
Bytes arriving on a surviving stream clear the mark, and only failures of
dials admitted after that recovery set it again, so a late timeout cannot
lock `status` out. Other destinations' `Client`s are not
touched.

### Security and logs

- The holder holds the client node key, which every client process reads
  from the key file today, and the addresses in the config. It never sees
  the owner key, the day key or plaintext: SSH is end to end inside each
  client, over the local stream.
- Socket, lock and directory names, argv and the log carry neither names nor
  addresses; tailcat's lines pass `filterTailcatLog` (which shortens
  addresses and keys).
- Each log line carries a tag, the first 6 hex of a hash of the `Client`'s
  address, so one destination's failures can be told from another's without
  naming it, whichever member's connection hit them; the client's error
  message maps its own member to the tag.
- The socket is 0600 in a 0700 directory: same uid only.

### Each dial site

| site | today | change |
| --- | --- | --- |
| `run`, `attach`, `status`, `cancel` | `Client.handshake` dials per connect and per reconnect | the default `Dial` connects to the member's socket; reconnect logic unchanged |
| git-ssh helper (a process git starts) | its own dial, sequential with `run`'s | same default, so the push and the run share one `Client` |
| trust sync, `renew`, `sync-sink` (a sink is a member) | same `handshake` | same; a sink is one more socket and `Client` in the same holder |
| `join`, `invite` | `DialInvite` with a random key per dial | unchanged: a different key per use, not affected by the one-peer rule |
| the sink's collection (`sink.Pool`, `DialPort` to the telemetry port, the sink's key) | one `Client` per connection | not changed, and has no holder. By reading, one collector per runner means one connection per (sink key, runner), so the rule is not triggered; two sink processes with one key would trigger it (not tested) |
| `-verbose` | tailcat lines on stderr | they go to the holder's log; `-verbose` prints the log path |

### Limits

One goroutine pair and one netstack stream per local connection. A `Client`
is a WireGuard device, a netstack and a magicsock; I have not measured its
memory or a copy's throughput. Acceptance measures both: the holder's RSS
idle with one `Client`, with five, and during a 500 MB snapshot push, and
the push's time through the holder against today's. No stream cap is built;
tailcat's own limits apply.

## What stays out

- Any protocol on the socket, a version check, or holder replacement: a
  newer client uses an older holder, a byte pipe to port 22, which idles out.
- A service install, a cap on streams, the idle times as flags.
- Windows, TCP loopback listening, `SO_PEERCRED` checks.
- Choosing among many runners, and waking a sleeping runner. One holder per
  laptop key is the one place that could later be given a list of nodes to
  talk to out of a larger list (kata 8yd4). It is also the one place on the
  client side that knows a dial to a destination is failing, so the natural
  place to ask for a wake later (onyx and the Mac mini sleep when idle; 8yd4
  lists sleeping runners as open). Who could send a local-only signal such
  as a wake-on-LAN packet depends on where the laptop is: the laptop when it
  is on the runner's LAN, otherwise some always-on member on that LAN
  (another runner or the sink), asked to do it. Neither is designed or
  built, nothing here depends on either, and nothing here forecloses them.

## Tests

- Experiment 38's case b through the shared path, as a transport-level
  integration test: one tailcat server, a first client holding a stream with
  traffic, a second with the same key file, which must connect within
  seconds while neither stalls. Written first against today's
  `transport.DialPort`, where it fails, then against `tunnel.Dial`.
- Holder unit tests on a local TCP listener standing in for tailcat: one
  holder under a race of 10 starters; stale socket and lock after `kill -9`;
  readiness line, and the error line when listening fails; a connection
  arriving as the holder winds down; a failed upstream dial surfacing the
  log; a `Client` closing after its idle time and the process exiting after
  the last; a member added, re-addressed and removed (live streams survive,
  new connections go to the new socket); a client with a stale snapshot
  retrying once; two keys in one home never sharing a holder or a socket;
  directory-mode refusal; no name or address in any path or log line.
- N concurrent `run`s to one in-process runner complete with no reconnect.

Acceptance, per member type, against the real thing:

- Linux runner (smaug): `status` answers in under 2 s during a `sleep 90`
  run; three runs started together all finish without a reconnect message.
- Mac runner (the mini): the same, and `status --runner smaug` during it. If
  kata 9y0v is still open this should pass anyway, since only one `Client`
  talks to the mini.
- Sink: `sync-sink` during a collection.
- Kill the holder after the runner has accepted the job: `run` reconnects
  and finishes. Close the laptop lid for a minute mid-run: it recovers with
  no human, and a second runner's streams are not disturbed by the first's
  reset.
- The memory and copy measurements under Limits.

## Implementation outline

About 450 lines of production code and 400 of tests. `internal/tunnel`:
holder with sockets, per-destination `Client`s and idle closing (~200),
`Dial` with the start-up pipe and wait (~110), config table diff (~40),
paths and ids (~40); `cmd/allmyram/tunnel.go` (~50); the default in
`internal/client/client.go` (~10); `-verbose` and the CLI reference. Files:
5 new, 3 changed. The per-destination design was about 300 and 300.

## Recommendation

Approach 1: one `allmyram tunnel` per client key, a 0600 socket per member
carrying only the SSH bytes, copied with tailcat's `ProxyConns`; a `Client`
per destination created on first use and closed after 2 idle minutes; the
process gone when it holds nothing. Nothing of ours rides on a tunnel, and
every dial site changes through one existing seam. The price against one
holder per destination is a config reload and a shared failure domain.

## Questions for Gavin

1. Is closing a `Client` after 2 idle minutes right (the process exits when none is left)?
2. When a member is removed or re-addressed, may its live streams run to their end?
3. Should `-verbose` print the holder's log path, or stream its lines?

Assumed, not decided: the extra local copy is measured in acceptance, not before building.
