---
search:
  exclude: true
---

## 38. Two clients with one tailcat key

**Result: tailcat does not support two clients with one node key to one server, and the way it
fails depends on the server's host.** With the same key dialing the same server, the later client
connects and the earlier one stalls (4 of 5 runs, on Linux and on a Mac server started from an ssh
session, direct and relayed). A Mac server started by launchd turned that around, as the Mac runner
does: the earlier client kept working and the later one never connected (30 s). With two different
keys, with one Client opening two streams, and with one key dialing two different servers,
everything worked. This reproduces kata x7b8's `status` blocking on the Mac mini with a 40-line
echo program and no allmyram runner. What makes the launchd server different is not settled.

**Learning goal:** kata x7b8: `allmyram status` started during an `allmyram run` from the same
laptop got no answer until the run ended on the Mac mini, and answered at once on smaug. Is that
tailcat's treatment of one key used by two clients (the coordinator's reading), or something in
the Mac runner?

**Method:** `spike/tailcat_samekey/main.go`, built from the tailcat module (v0.7.0) alone: `serve`
starts a tailcat server with fresh keys that admits the given client keys and echoes lines on port
7000, logging each accepted stream and, every 5 s, each peer's `CurAddr` and `Relay` from
`Server.Status()`. `dial` makes one `tailcat.Client` with a key file, opens N streams with
`DialTCPPort`, sends a line a second and prints each echo's round trip; an echo that takes more
than 20 s ends the stream as `NO ANSWER`. Keys are fresh files made by `genkey`; no allmyram key,
runner or config was touched. Every output line carries the local time (PST; each host
has its own clock, which I did not compare). All four machines sit on one LAN, so every direct path is a LAN path with
about 1 ms round trip. Binaries were copied to `/tmp/tcs-spike-gavin` on smaug and the Mac mini,
`~/tcs-spike-gavin` on onyx (its `/tmp` refuses to execute files), and removed afterwards.

```sh
go build -o tcs ./spike/tailcat_samekey          # GOOS=linux GOARCH=amd64 for smaug and onyx
# 1. on the laptop: make the keys and stage the binary and key on the other hosts
A=$(./tcs genkey kA); B=$(./tcs genkey kB)       # each prints its public key; the files hold the private keys
# 2. on the server host, in its own terminal; it stays in the foreground
./tcs serve -allow "$A,$B" -addrfile addr.txt
# 3. once it has written addr.txt, copy the binary, kA and addr.txt (secrets: 0600, remove afterwards)
#    to each client host, then on each client host
./tcs dial -key kA -addr @addr.txt -secs 50 -tag A1
```

Case b started the first `dial`, then the second 10 s later. The Mac server was run two ways: from
an ssh session (`nohup tcs serve ... &`), and under launchd with `launchctl submit -l org.spike.tcs
-- tcs serve ...` (the user's launchd domain, as the Mac runner's LaunchAgent is; removed with
`launchctl remove` afterwards). Case g set `TS_DEBUG_ALWAYS_USE_DERP=1` on both clients, an
environment knob of the tailscale.com module under tailcat (`wgengine/magicsock/debugknobs.go`);
the run was relayed (round trips 30 ms, against 1 ms, and no `via=direct` line).

**What happened** (A, B are client keys; "first" and "second" are by start time)

| case | server | clients | first client | second client |
| --- | --- | --- | --- | --- |
| a | smaug | A alone | 12 of 12 echoes, 1 ms, direct | none |
| b | smaug | A on the laptop, A on the laptop 10 s later | 11 echoes, then nothing: echo 12 `NO ANSWER` (20 s); server reset its stream | connected after 5.4 s, then every echo |
| b | mini, from ssh | same | 10 echoes, then nothing: echo 11 `NO ANSWER` | connected after 86 ms, 30 of 30 echoes |
| b | mini, under launchd | same | 50 of 50 echoes | `DIAL FAILED after 30.001s: context deadline exceeded`; handshake initiation every 5 s, no response |
| c | smaug | A on the laptop, A on onyx 10 s later | 11 echoes, then `NO ANSWER` | connected after 116 ms, 25 of 25 echoes |
| d | smaug | A, one Client, two streams | both streams connected (113 ms, 121 ms), 30 echoes in 15 s | |
| e | smaug and mini (launchd) | A to each, two processes, together | 30 of 30 | connected after 1.1 s, 29 of 30 |
| f | mini, under launchd | A, then B 10 s later | 40 of 40 | connected after 113 ms, 25 of 25 |
| g | smaug, relayed | A, A 10 s later | 10 echoes, then `NO ANSWER` | connected after 136 ms, 15 echoes, then `NO ANSWER` at echo 16 |

Logs that matter:

- Case b, smaug. The second client starts at `18:56:10.948`; the first's last echo is
  `18:56:11.046`. The second sends a handshake initiation at `:11.029` and again at `:16.331`
  (5.3 s later), which is answered `:16.333`. The server logs `STREAM 2 read: connection reset by
  peer` at `18:56:18.450`. Its peer line moved from `curaddr` `[2601:...]:54599` to
  `192.168.1.189:57082` at the second client's start: the server follows the newest client.
- Case b, mini from ssh. The first client logs `Retrying handshake because we stopped hearing back
  after 15 seconds` at `18:57:54.564`, then another initiation at `:59.614`; neither is answered.
  The server's `curaddr` stays on the second client (`:56951`) throughout.
- Case b, mini under launchd. The server's own log holds 34 lines `disco: failed to send ping ...
  sendto: no route to host`, for example to `192.168.1.154:65025`; the same server started from ssh
  logged none. Its `curaddr` moved from `192.168.1.189:65025` to the laptop's IPv6 address by
  `19:02:03`, and the second client's initiations (`19:02:02.265`, then every 5 s) got no response.
- Case g. The first client re-handshakes at `19:07:38.772` ("stopped hearing back after 15
  seconds") and gets a response at `:38.800`. The second client's last echo is `19:07:38.677` and
  its next never answers; it re-handshakes at `:53.853` and gets a response at `:53.886`. That the
  two clients take the session from each other each time one gives up waiting is an inference
  from this trace; no later echoes were watched.

**Against a real runner (allmyram, this branch's client, `-verbose`).** The Mac mini, a run of
`sleep 90` from a scratch repository, then `allmyram status --config ~/.config/allmyram-join/client.json --runner gavins-mac-mini -verbose
r-ddaeecc88d8693ba` (an old finished run) from a second process with the same `client.json`:

```text
18:59:20  run's tailcat client up; runner: 'got meow from nodekey:94d0…'
18:59:31  runner: 'node [lNC2/] now using [2601:...:dd30]:49434' (the run's direct path)
18:59:49  status starts; its last verbose line is 'derp-1 connected'; runner: 'got meow from nodekey:94d0…'
19:00:52  run ends (its client's last line)
19:01:01  runner: 'node [lNC2/] now using [2601:...:dd30]:49761' (status's port): direct contact
19:01:02  status prints the run's JSON (73 s)
```

In that window (18:59:15 to 19:01:10) the runner log holds 314 lines, 257 of them `failed to send
ping` or `pong ... sendto: no route to host`, to LAN addresses of the laptop and of a peer at
`192.168.1.3` (smaug's address; the node is not named in the log). `allmyram status --config ... --runner
smaug -verbose r-6d88bed0a6e3d278`, started 25 s into a second `sleep 90` run on the mini with the same key,
answered in 0.1 s (`19:10:27`).

**Established**

- Two tailcat Clients with one node key against one server do not both work: the later one takes
  over the server's single peer and the earlier one gets no answers (cases b, c, g). One host or
  two, direct or relayed, makes no difference.
- Against a server run from an ssh session, on Linux and on macOS, the later client wins. Against a
  server run by launchd on the mini, the earlier client wins and the later one cannot connect.
  The launchd case reproduces the block seen in kata x7b8 (a second client gets no answer while a
  first has traffic flowing) without the allmyram runner. Only the real-runner trial shows the
  second client getting through after the first ended; the spike's second dial gave up at 30 s.
- The cause is not specific to the Mac runner's job handling: the spike server has none.
- One Client carries several streams to one server (d). One key to different servers from different
  processes works (e), as does a second key to one server (f), and `status --runner smaug` during
  the run on the mini.

**Not established**

- Why the launchd server differs, including whether its permission state is what differs (the two
  servers' launch contexts are known; the Local Network setting is not). The one visible difference is the `no route to host` send
  failures to LAN addresses, which suggests macOS's Local Network permission, which an ssh
  session's children have and a launchd job may not; I did not check the setting or test a
  launchd job with the permission granted.
- Why the earlier client stalls (inference, from `wireguard-go`'s behaviour: a peer has one
  current session, so a new handshake from the same key replaces the old session and the server
  encrypts to the new one only). I did not read the vendored wireguard code for this. Tailcat's
  `onMeow` (`tailcat.go`) keeps one entry per client node key, which fits it.
- Behaviour over a path that is not on one LAN, with a NAT in between; every machine here shared
  one LAN, and only case g forced a relay.
- Whether one run of a case is typical. Each case ran once, apart from case b, which ran on three
  servers.
- Why the second client's connect took 5.4 s on smaug and 86 ms on the mini (one initiation was
  not answered, then the 5 s retry was).

**What it implies for the mux (kata x7b8).** Case d shows one process holding the tailcat Client
can hand out several streams, and case e that different runners can each have their own Client
with the one key, so a mux needs one Client per runner address, not one per laptop (a Client is
made for one server address, `tailcat.NewClient(server Addr)`). Because the failure is two Clients
with one key against one server, anything that leaves each key with one Client per runner at a time
(a mux, or a key per process) removes it, and none of it depends on the launchd question.
