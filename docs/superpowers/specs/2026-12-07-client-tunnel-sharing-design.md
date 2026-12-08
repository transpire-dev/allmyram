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
   `Client` for one client key. It listens on one Unix socket per member
   (runner or sink) in the client config, so the socket a client connects to
   says which destination it wants. Clients dial only the SSH port, so the
   socket carries nothing but SSH bytes: no request, header or protocol of
   ours. For each accepted connection the holder dials port 22 on that
   destination's `Client` and copies with `ProxyConns`. A `Client` is created
   on the first connection to its destination and closed after it has been
   idle; the process exits when it holds nothing. Costs: a second process to
   start and find; one extra copy of every byte (assumed acceptable, to be
   measured in acceptance, not decided); a holder's memory (unmeasured); one
   crash or wedge touches every destination.
2. **One holder per destination.** Same sockets and copy, one process per
   (client key, address). Its real advantages: a crash or wedge touches one
   runner, and the address arrives at spawn, so no config is ever stale in a
   running holder. Its cost, in Gavin's words, is that a process per node
   could get kinda wild with many runners.
3. **Reloading the config in a running holder** (adding and removing sockets
   and `Client`s in place, on a nudge or an mtime check). Rejected: it needs
   a control channel or a watcher, per-member add, remove and re-address
   rules, and races around each. A restart is the same event as a network
   drop, which every command already survives (see Restart).
4. **The first client process is the holder.** Its exit kills every other
   client's streams, and "first" needs an election. Strictly worse than 1.
5. **A user service (launchd, a systemd user unit).** An install on the
   laptop and a lifetime across upgrades; on-demand covers it.
6. **No sharing: a node key per client process.** The runner must admit keys
   it has never seen: a pool of N keys on the laptop, their public keys
   synced to every runner, `AllowClient` on the runner. No helper, no socket,
   no copy. But admission, `revoke` and `rotate-client-key` work per client
   key today and would become per pool, N caps concurrent clients, and agents
   run many (kata 8yd4, 0nns). Set aside by Gavin; I agree.

## Design

### Layout

All under `~/.config/allmyram/run` (mode 0700, in the user's own home, so no
other user can reserve it and no `TMPDIR` can give two commands different
locks; created and checked on use for owner, mode and symlinks):

```text
run/<kid>/lock          held by the one running holder for its life
run/<kid>/config        the config's real path; written once the sockets listen
                        (so it also says the holder is ready), removed at exit
run/<kid>/log           filtered log, 0600, truncated at start
run/<kid>/<mid>.sock    one per member, mode 0600
```

`<kid>` is the first 16 hex of `sha256(client public key)`: one holder per
client key, which is what the one-peer rule needs, and a directory per key,
so a holder can only ever serve the key its directory is named for. Two
configs with two keys (`~/.config/allmyram` and `~/.config/allmyram-join`)
get two holders. `<mid>` is the first 16 hex of `sha256` of the
length-prefixed tuple (client public key, config real path, member name,
address): one socket per member, and a member that is added or re-addressed
has a new id, so a client that needs it finds no socket. Neither id leaks a
name or an address. Two configs with the same key share a directory; a
client whose config path is not the one in `config` gets an error naming that
path rather than restarting the other's holder. The full socket path must stay
under about 104 bytes (macOS); it is checked before a holder starts.

### The holder

`allmyram tunnel --config PATH` (hidden, like `git-ssh`; it reads addresses
and the key from the config, so nothing secret is on the command line or in
`ps`):

- takes the lock on `lock` with `fcntl(F_SETLK)` (see Restart), then
  unlinks stale sockets, so a crash or reboot leaves nothing that matters:
  the kernel drops the lock with the process. It reads the config once,
  listens on one socket per member, and says `ready` (below).
- on the first connection to a destination, builds that destination's
  `Client` (the options `transport.DialPort` uses today: key from the key
  file, `refuseDebugAddr`, tailcat's log through `filterTailcatLog`). Each
  connection calls `DialTCPPort(22)` on it and `ProxyConns`. A failed dial
  closes the local connection. `Client`s are keyed by address, so two names
  for one runner share one.
- closes a `Client` after 1 minute with no open stream and no dial in
  flight. With no `Client`, no connection and no pending dial it unlinks its
  sockets, accepts for 100 ms more (anything that arrived is served, and the
  holder listens again and cancels the exit), and exits, releasing the lock last. It does not wind
  down in the first 10 s after `ready`, so the command that started it can
  connect. That is the one shutdown rule.

The two numbers. A `Client` idle-closes after 1 minute (Gavin's choice; 2
was the first proposal). A fresh connection on the LAN is cheap: a whole
`status`, tailcat connect and SSH handshake included, answered in 0.14 to
0.17 s on smaug (the acceptance records), and the spike's direct connects
took about 0.1 s (experiment 38; one took 1.1 s and one 5.4 s after a lost
first handshake). A warm `Client` saves that on the next command; an idle one
costs a DERP connection and keepalive traffic, so a short time is enough. The
cost of a fresh connection off the LAN or over a relay is unmeasured (kata
8xmz), so the number may want revisiting when it is. The process has no timer
of its own: with no `Client` it holds almost nothing and is quick to start
again (unmeasured).

### Starting it, and what a client waits on

`internal/tunnel.Dial(ctx, config, member)` replaces `dialRunner`. It computes
`<kid>` and `<mid>` from its own config and connects to the socket. If there
is none, or it refuses the connection (a killed holder leaves its path behind), it starts `allmyram tunnel`, detached (`setsid`), with the socket id
it wants and an inherited pipe, and waits on the pipe (no polling) up to one
startup deadline of 12 s, which the started process shares and budgets
inside. The started process first reads the config. If the config does not
produce the requested id (the member was removed, or the client's config is
older than the file), it exits at once with a clear error, signalling no
holder; the client reloads its config once and retries, and a removed member
is an error. Otherwise it loops until the deadline:

- if a connection to the socket succeeds, close the pipe with no line and exit (the client
  connects);
- try the lock; if it gets it, become the holder, and write `ready` once the
  sockets listen (or an error line and exit);
- if another holder has the lock and has not yet written `config`, it is
  still starting: keep looping;
- if `config` is there and the socket is not, that holder is stale for this
  member: ask the kernel who holds the lock (`fcntl(F_GETLK)` returns the
  pid; not read from a file, so not a stale record), ask again just before
  sending `SIGTERM` once, and keep looping until the lock frees. A pid reused
  in the microseconds between the second query and the signal is a remaining
  same-uid risk I accept.

A starter that is late, racing or working from an older read of the config
can at worst cause one unnecessary restart, which is a dropped connection;
it cannot cause two holders, because the lock is taken before any socket is
bound and released last, and stale socket paths are removed only under the
lock. At the deadline it fails with an error that names the holder's pid and the
log (a holder that ignores `SIGTERM` is wedged), and the client's wait ends
with it. One deadline covers the observation, the old holder's shutdown, and
the new one's binding.

So there is one start path for a first start, a crash and a config change,
and the client always waits on one thing, the pipe. The old holder releases
the lock last (after its `Client`s are closed), so two `Client`s with one
key never overlap, and a racing child that wrongly signals a fresh holder
costs a restart, not a second holder.

### Restart: config changes are restarts

The holder never reloads. A member added or re-addressed has no socket, so
its client's started process (above) brings up a fresh holder with the new
config and the old one exits on `SIGTERM`. Nothing watches the config and
nothing is signalled except by a client that needs a socket it lacks. A
member that was removed keeps its socket until the holder ends, which does
no harm: no command can name it.

A restart cuts every live stream. That is deliberate and the same event as a
dropped network, which every command already survives: an old holder
draining while a new one dials the same runner would be two `Client`s with
one key to one server, the failure of experiment 38. What each command
already does when its connection drops, from the code: `run` and `attach`
reconnect and the job, owned by the runner, is unaffected; the snapshot push
(`Nothing reconnects`, `internal/client/client.go`), `status`, `cancel`,
trust sync and the owner commands that dial return the error a broken
connection gives today and are rerun. I looked for a command that leaves bad
state behind after a dropped connection and found none: `rotate-client-key`
switches the key before it revokes the old one, and a revoke that fails
reports `RotateRevokeError` for the owner to run `revoke` again
(`internal/owner/manage.go`). This reading is not exhaustive.

`rotate-client-key` changes the SSH client key and certificate, not the
tailcat node key (`switchClientKey` touches no tailcat file), so `<kid>` and
the holder are unchanged; SSH keys live in each client process, not in the
holder. If the tailcat key file itself is replaced, the new key has a new
`<kid>`, hence a new directory and holder, and the old one, which no command
reaches, closes its `Client`s after 1 minute and exits.

### Failure of the one process

Read from this repository: a holder crash ends every local connection; each
command does what a dropped connection makes it do (above), and the next dial
starts a new holder. A panic in a per-connection goroutine is recovered and
logged, closing that connection only; a panic inside tailcat is not isolated
and takes every destination down, the one cost of one process.

A `Client` that has wedged (sleep/wake, network change) is reset per
destination. Read from tailcat's code and logs: it rebinds on link changes
(the mini's runner log shows `LinkChange: major, rebinding`) and re-handshakes
after 15 s of silence (the spike logs). Inference, to test in the prototype:
if it still does not recover, a new stream's `DialTCPPort` fails or times out
(20 s). The holder then marks that destination's `Client` bad: it admits no
new dials to it, lets streams end under their own timeouts, and builds a new
`Client` when none is left. Bytes arriving on a surviving stream clear the
mark, and only failures of dials admitted after that recovery set it again.
Other destinations are not touched.

### Security and logs

- The holder holds the client node key, which every client process reads from
  the key file today, and the addresses in the config. It never sees the
  owner key, the day key or plaintext: SSH is end to end inside each client.
- Socket, lock and directory names, argv and the log carry neither names nor
  addresses; tailcat's lines pass `filterTailcatLog`. Each log line carries a
  short tag (6 hex of a hash of the `Client`'s address), so one destination's
  failures can be told from another's; the client's error message maps its own
  member to the tag.
- The socket is 0600 in a 0700 directory: same uid only.

### Each dial site

| site | today | change |
| --- | --- | --- |
| `run`, `attach`, `status`, `cancel` | `Client.handshake` dials per connect and per reconnect | the default `Dial` connects to the member's socket; reconnect logic unchanged |
| git-ssh helper (a process git starts) | its own dial, sequential with `run`'s | same default, so the push and the run share one `Client` |
| trust sync, `renew`, `sync-sink`, the owner commands that dial (a sink is a member) | same `handshake` | same; a sink is one more socket in the same holder |
| `join`, `invite` | `DialInvite` with a random key per dial | unchanged: a different key per use, not affected by the one-peer rule |
| the sink's collection (`sink.Pool`, `DialPort` to the telemetry port, the sink's key) | one `Client` per connection | not changed, and has no holder. By reading, one collector per runner means one connection per (sink key, runner), so the rule is not triggered (not tested) |
| `-verbose` | tailcat lines on stderr | they go to the holder's log; `-verbose` prints the log path |

A failed holder dial surfaces as an end of stream before any byte; the
connection `tunnel.Dial` returns turns that into an error naming the log. No
byte is added to the stream.

### Limits

One goroutine pair and one netstack stream per local connection. A `Client`
is a WireGuard device, a netstack and a magicsock; its memory and a copy's
throughput are unmeasured. Acceptance measures both: the holder's RSS idle
with one `Client`, with five, and during a 500 MB snapshot push, and the
push's time through the holder against today's.

## What stays out

- Any protocol or control channel on a socket, a version check, a config
  watcher, in-place reload.
- A service install, a cap on streams, the idle times as flags.
- Windows, TCP loopback listening, `SO_PEERCRED` checks.
- Choosing among many runners, and waking a sleeping runner. One holder per
  laptop key is the one place that could later be given a list of nodes to
  talk to out of a larger list (kata 8yd4). It is also the one place on the
  client side that knows a dial to a destination is failing, so the natural
  place to ask for a wake later (onyx and the Mac mini sleep when idle; 8yd4
  lists sleeping runners as open). Who could send a local-only signal such as
  a wake-on-LAN packet depends on where the laptop is: the laptop when it is
  on the runner's LAN, otherwise some always-on member on that LAN (another
  runner or the sink), asked to do it. Neither is designed or built, nothing
  here depends on either, and nothing here forecloses them.

## Tests

- Experiment 38's case b through the shared path, as a transport-level
  integration test: one tailcat server, a first client holding a stream with
  traffic, a second with the same key file, which must connect within seconds
  while neither stalls. Written first against today's `transport.DialPort`,
  where it fails, then against `tunnel.Dial`.
- Holder unit tests on a local TCP listener standing in for tailcat: one
  holder under a race of 10 starters; stale socket and lock after `kill -9`;
  the pipe's `ready` and error lines; a member added or re-addressed
  restarting the holder through `SIGTERM` with the lock the only handover and
  never two holders; a wedged holder failing the child with the pid; a
  connection arriving as the holder winds down; a failed upstream dial
  surfacing the log; a `Client` closing after its idle time and the process
  exiting after the last; two keys in one home never sharing a holder or a
  socket; a second config with the same key refused with the recorded path;
  directory-mode refusal; no name or address in any path or log line.
- N concurrent `run`s to one in-process runner complete with no reconnect.

Acceptance, per member type, against the real thing:

- Linux runner (smaug): `status` answers in under 2 s during a `sleep 90`
  run; three runs started together all finish without a reconnect message.
- Mac runner (the mini): the same, and `status --runner smaug` during it. If
  kata 9y0v is still open this should pass anyway, since only one `Client`
  talks to the mini.
- Sink: `sync-sink` during a collection.
- Kill the holder after the runner has accepted the job: `run` reconnects and
  finishes. Add a runner mid-run: the holder restarts and the run reconnects.
  Close the laptop lid for a minute mid-run: it recovers with no human, and a
  second runner's streams are not disturbed by the first's reset.
- The memory and copy measurements under Limits.

## Implementation outline

About 380 lines of production code and 330 of tests. `internal/tunnel`:
holder with sockets, per-destination `Client`s and idle closing (~170), `Dial`
and the start-up pipe (~110), paths and ids (~40); `cmd/allmyram/tunnel.go`
(~50); the default in `internal/client/client.go` (~10); `-verbose` and the
CLI reference. Files: 5 new, 3 changed. Dropping reload and its tests takes
about 70 lines off each of the production code and the tests (450 and 400
before); a lock-owner lookup and a `SIGTERM` add about 25 to the production
side, included here.

## Recommendation

Approach 1: one `allmyram tunnel` per client key, a 0600 socket per member
carrying only the SSH bytes, copied with tailcat's `ProxyConns`; a `Client`
per destination created on first use and closed after 1 idle minute; the
process gone when it holds nothing. A config change is a restart, started by
the client that needs a socket it lacks, with the lock making the old
holder's exit the precondition. Nothing of ours rides on a tunnel, and every
dial site changes through one existing seam. The price against one holder per
destination is a shared failure domain and a restart that cuts every stream
(a dropped connection, which commands already survive).

## Questions for Gavin

None remain. Assumed, not decided: the extra local copy is measured in
acceptance, not before building; `-verbose` prints the holder's log path and
does not stream the log. Answered: live streams at a restart are cut, and the
`Client` idle close is 1 minute.
