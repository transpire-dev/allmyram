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

1. **A holder process per destination, a Unix socket, bytes copied (recommended).**
   `allmyram tunnel`, started by the first client that needs it, owns the
   `Client` for one runner or sink. It listens on a Unix socket; for each
   accepted local connection it calls `DialTCPPort(22)` and `ProxyConns`.
   The local hop is a plain kernel Unix stream, which is not ours. Our
   request before the copy is nothing: clients dial only the SSH port (the
   sink's telemetry port is dialed by the sink, with its own key), so one
   socket per destination means the port is implied and no byte of ours is on
   the wire. Costs: a second process to start, find, and replace; one extra
   copy of every byte (not measured); a holder's memory (not measured).
2. **The first client process is the holder.** Same socket, no helper
   process. Its exit kills every other client's streams (the copy dies with
   it), and "first" needs an election anyway. Rejected: strictly worse than 1.
3. **A user service (launchd or a systemd user unit).** Always there, but it
   is an install on the laptop and a lifetime to manage across upgrades.
   Rejected: on-demand covers it.
4. **No sharing: a node key per client process.** The runner must admit
   keys it has never seen. The laptop would hold a pool of N keys (a file
   each, a slot taken with `flock`), and sync the N public keys to every
   runner with the trust exchange that already runs after each handshake;
   the runner calls `AllowClient` for them. No helper process, no local
   socket, no copy. But admission, `revoke` and `rotate-client-key` all work
   per client key today, so they become per pool; N is a hard cap on
   concurrent clients, and agents run many (kata 8yd4, 0nns), so the cap is
   the first thing a busy laptop meets; every process also pays its own
   tailcat start-up (about 0.1 to 1 s in experiment 38). It has fewer
   moving parts than approach 1, but it changes the trust model on
   every runner and bounds concurrency. Set aside by Gavin; I agree.

One holder for all members would save a process but share one lifetime and
one failure; one holder per (client key, destination) isolates a wedged `Client`
to one runner. Per member.

## Design

### The holder

`allmyram tunnel --config PATH --member NAME` (hidden, like `git-ssh`; it
reads the address and key from the config itself, so nothing secret is on
the command line or in `ps`). It:

- takes `flock(LOCK_EX|LOCK_NB)` on `<dir>/<id>.lock`; if it fails, another
  holder exists and it exits 0. Under the lock it unlinks any old socket and
  listens on `<dir>/<id>.sock`, so a stale socket after a crash or reboot is
  harmless: the kernel dropped the lock with the process.
- builds the `Client` with the same options `transport.DialPort` uses today
  (key from the client key file, `refuseDebugAddr`, tailcat's log filtered
  by `filterTailcatLog`) and writes the filtered log to `<dir>/<id>.log`
  (0600, truncated at start).
- for each accepted connection, dials the SSH port and `ProxyConns`. A dial
  failure closes the local connection, which the client sees as a failed
  dial, as today.
- exits after 2 minutes with no open streams. That keeps the tunnel warm
  between a run's commands without leaving a process around. To exit it
  stops accepting and unlinks the socket, then accepts for 100 ms more;
  if anything arrived it listens again and cancels the exit, otherwise it
  closes its `Client` and releases the lock last, so two clients with one
  key never overlap. A starter that exits because the lock is held and
  finds no socket retries, so a command arriving during the exit still
  gets a holder within the 10 s window.

`<dir>` is `~/.config/allmyram/run`, mode 0700 (the user's own home, so no
other user can reserve it and no `TMPDIR` can give two commands different
locks, which would start a second `Client` with the same key, experiment
38's failure), created and checked (owner, mode, not a symlink) on use. A
Unix socket path is limited to about 104 bytes on macOS; the full path's
length is checked before a holder starts, with a plain error when it is too
long. `<id>` is the first 16 hex of `sha256(client public key || address)`:
the destination, not the member's name, so a runner listed under two names
(a rejoin) shares one holder and its SSH name and host-key checks stay in
each caller; a new address gets a new holder. The id leaks neither the name
nor the address. The caller computes `<id>` from its own snapshot of the
config and passes it with `--id`; a holder that computes a different one
from the config it reads exits at once, and the caller reloads and retries.
The socket is 0600 in a 0700 directory: same uid only.

### The client side

`internal/tunnel.Dial(ctx, configPath, member)` replaces `dialRunner`, the
default for `Options.Dial`:

1. Connect to the socket; success returns the connection.
2. Otherwise start `allmyram tunnel` detached (`setsid`, stdio to the log),
   and retry the connect every 50 ms for up to 10 s. If two clients race,
   both spawn, one holder wins the lock and the other exits; both clients
   connect to the winner. No client-side lock is needed. On timeout, the
   error carries the last lines of the holder's log.

A connected socket says only that a holder is there. If the holder's own
dial to the runner fails, it logs the redacted error and closes the local
connection; the connection `tunnel.Dial` returns turns an end of stream
before any byte was read into an error naming the holder's log, so the SSH
handshake's failure is not a bare EOF. This adds no bytes to the stream.

The `Options.Dial` seam already exists, so `run`, `attach`, `status`,
`cancel`, `renew`, `sync-sink`, trust sync and the git-ssh helper change by
this one default. Tests that inject `Dial` do not change.

### Lifetime, upgrade, skew

There is no local protocol, so there is no version skew to check: a newer
client uses an older holder, which is a byte pipe to port 22. A fix in how
the holder drives tailcat takes effect once the old holder idles out (2
minutes after its last stream) or is killed; no replacement mechanism is
built (YAGNI). If the holder dies, every local connection ends, each
client's SSH keepalive or read error ends its connection, and the next dial
starts a new holder. What happens then is each command's existing
behaviour: `run` (following output) and `attach` reconnect and the job
survives (the runner owns it); the snapshot push, `status` and `cancel`
return an error, as they do today when a direct connection breaks.

### Sleep, wake, network change

SSH keepalives (every 15 s, 15 s to answer) already close a dead
connection in each client, which reconnects through the holder. tailcat
rebinds on link changes and re-handshakes after 15 s of silence on its own
(the mini's runner log shows a major-link-change rebind, the spike logs a retry after 15 s). If it does not recover, a new stream's
`DialTCPPort` fails or times out (20 s). The holder then marks its `Client` bad: it admits no new dials,
lets dials in flight finish and streams end under their own timeouts (so no
stream is cut for another's failed dial, and a quiet push keeps going until
git-ssh's own five-minute timeout), and builds a new `Client` when both are
done. Bytes arriving on a surviving stream clear the mark (the link has
recovered), so a quiet push that resumes does not lock `status` out; a
wedged `Client` with no live stream is not fed requests forever. This rule is my inference from
tailcat's behaviour, not tested.

### Security

- The holder holds the client node key, which every client process reads
  from the key file today, and the runner address from the config. It never
  sees the owner key, the day key or plaintext: SSH is end to end inside
  each client process, over the local stream.
- Runner addresses are not in socket or lock names, argv, or the log
  (`filterTailcatLog` shortens them, as now).
- The directory check refuses another owner's or a loose-mode directory.

### Each dial site

| site | today | change |
| --- | --- | --- |
| `run`, `attach`, `status`, `cancel` | `Client.handshake` dials per connect and per reconnect | the default `Dial` goes through the holder; reconnect logic unchanged |
| git-ssh helper (a process git starts) | its own dial, sequential with `run`'s | same default, so the push and the run share one `Client` |
| trust sync, `renew`, `sync-sink` (a sink is a member) | same `handshake` | same; a sink gets its own holder |
| `join`, `invite` | `DialInvite` with a random key per dial | unchanged: different key per use, not affected by the one-peer rule |
| the sink's collection (`sink.Pool`, `DialPort` to the telemetry port, the sink's key) | one `Client` per connection | not changed. By reading, one collector per runner means one connection per (sink key, runner), so the rule is not triggered; two sink processes with one key would trigger it (not tested) |
| `-verbose` | tailcat lines on stderr | they go to the holder's log; `-verbose` prints the log path |

### Limits

One goroutine pair and one netstack stream per local connection. A `Client`
is a WireGuard device, a netstack and a magicsock; I have not measured its
memory or a copy's throughput, and the acceptance below measures both
(RSS of the holder with 20 streams; a snapshot push through and around it).
No stream cap is built; tailcat's own limits apply.

## What stays out

- Any protocol on the socket, version check, or holder replacement.
- A service install, a cap on holders, a stream cap, idle time as a flag.
- Windows, TCP loopback listening, `SO_PEERCRED` checks.

## Tests

- A transport-level integration test, experiment 38's case b through the
  shared path: one tailcat server, a first client holding a stream with
  traffic, a second, same key file, which must connect within seconds and
  neither stalls. It is written first against today's `transport.DialPort`,
  where it fails, then against `tunnel.Dial`.
- Unit tests of the holder on a local TCP listener standing in for tailcat:
  single holder under a race of 10 starters, stale socket and lock after
  `kill -9`, a connection arriving as the holder idles out, a failed
  upstream dial surfacing the log, idle exit, directory-mode refusal, no address in names or log.
- N concurrent `run`s to one in-process runner complete with no reconnect.

Acceptance, per member type, against the real thing:

- Linux runner (smaug): `status` answers in under 2 s during a `sleep 90`
  run; three runs started together all finish without a reconnect message.
- Mac runner (the mini): the same, and `status --runner smaug` during it.
  If kata 9y0v is still open this is expected to pass anyway, since only
  one `Client` talks to the mini.
- Sink: `sync-sink` during a collection.
- Kill the holder after the runner has accepted the job: `run` reconnects
  and finishes. Close the
  laptop lid for a minute mid-run: it recovers with no human.

## Implementation outline

About 300 lines of production code and 300 of tests: `internal/tunnel`
(holder ~120, `Dial` ~90, directory and id helpers ~40), `cmd/allmyram/tunnel.go`
(~40), the default in `internal/client/client.go` (~10), `-verbose` and
the CLI reference. Files touched: 4 new, 3 changed.

## Recommendation

Approach 1: a holder process per (client key, tailcat destination), started on demand,
2 minutes idle, a 0600 Unix socket per destination that carries nothing but the
SSH bytes, copied with tailcat's own `ProxyConns`. Nothing of ours rides on
a tunnel, and every dial site changes through one existing seam.

## Questions for Gavin

1. Is one extra byte copy through the holder acceptable for snapshot pushes (I have not measured it), or do you want it measured before building?
2. Is a 2 minute idle exit right, or should the holder stay until the laptop restarts?
3. Is `~/.config/allmyram/run` fine for the sockets, failing with a clear error if the home path makes the socket path too long?
4. Should `-verbose` read the holder's log, or is a path to it enough?
