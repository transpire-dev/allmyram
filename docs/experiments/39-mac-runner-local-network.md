---
search:
  exclude: true
---

## 39. The Mac runner and macOS Local Network privacy

**Result: it is Local Network privacy, as far as can be shown without changing the setting.** A
tailcat server started by launchd as a user agent on the Mac mini (the domain the runner's
LaunchAgent runs in) fails with `EHOSTUNREACH` ("no route to host") every UDP send it starts to an
address on the LAN, IPv4 or the on-link IPv6 prefix; the same binary started from an ssh session
fails none. Sends to the Internet (STUN, DERP) work. In the spike, the sends that reached a client
went to the exact address and port the client's packets came from, which is how a direct path
sometimes forms anyway; the real runner also fails some such replies, for reasons not found. Apple's
TN3179 says launchd agents are not exempt and command-line tools run over ssh are, and the mini's
network-extension configuration holds a rule for the runner's binary (signing identifier `a.out`,
`DenyMulticast` true, `MulticastPreferenceSet` true). The unified log records no denial. Granting
the permission and seeing the failures stop, which only Gavin can do, would settle it.

For the real runner: today 16,142 of its 18,194 log lines were these failures. Contacts from the
laptop were relayed more often than direct, and a short job's connections never left the relay
(29 to 41 ms a round trip in the spike, against 1 to 2 ms direct).

**Learning goal:** kata 9y0v. Experiment 38 (`docs/experiments/38-two-clients-one-tailcat-key.md`
on `wip/client-mux`) found a launchd-started tailcat server on the mini logging `sendto: no route
to host` to LAN addresses where an ssh-started one logged none, and the real runner doing the same.
Which sends fail, does the direct path survive, is the cause macOS's Local Network privacy, and
what would a fix need?

**Method.** The Mac mini: macOS 27.2.1 (26B131), user `gavin` (uid 501) logged in at the console
since 17:32 (`stat -f %Su /dev/console` and `who` both show it). Two interfaces up on one LAN:
`en0` 192.168.1.126 and `en1` 192.168.1.166, both also in the LAN's on-link IPv6 prefix. That
prefix is a global one from the ISP; this record writes it as `2001:db8:0:a660::/64` (the
documentation prefix) everywhere, logs included, and keeps the interface identifiers and ports.
The spike is experiment 38's `spike/tailcat_samekey`, exported with
`git archive origin/wip/client-mux` (`bb2ae20`) into a scratch directory and built there; it was
never checked out. The darwin binary is linker-signed ad hoc with the signing identifier `a.out`, as
every Go binary is, and so is the runner's. Fresh keys, a different one per client host (the
same-key effect of experiment 38 is not what this one measures). Binaries and keys sat in
`/tmp/tcs-lnp-9y0v` on the mini and on smaug, removed afterwards. Clients: the laptop (macOS, from
a terminal, so exempt) and smaug (Linux).

Three ways of starting the server were planned; two ran:

- **A, from ssh**: `nohup ./tcs serve ... &` in an ssh session.
- **B, `launchctl submit` from ssh**: it landed in `gui/501`, the runner's own domain, with the same
  `spawn type = daemon (3)` that `launchctl print` shows for `name.allmyram.runner`. So this is the
  runner's launch context, run as the logged-in user. (`launchctl managername` in the ssh session
  itself prints `Background`, but the submitted job was placed in the Aqua login domain.)
- **C, a plist bootstrapped into `gui/501` from a temporary path**: not run. It is the same domain
  and spawn type as B, and `backgroundtaskmanagementd` logs the runner's plist as a `legacy agent`,
  so a bootstrapped plist may register a Login Items record that cannot be removed without System
  Settings. The real runner is that case, and its log is read below.

Not tried: a job in `user/501` (the Background session), a LaunchDaemon, running as root (both
need `sudo`), and a binary with a signing identifier other than `a.out` (it would probably add a
new entry to the mini's Local Network list, which this experiment must not change).

**What ran** (the tailcat address in `addr.txt` is a secret of the throwaway server; it is not
shown). The sequence as run, written up as a runbook with two shell functions. In the run itself one
`addr.txt` served every case (removed before each server started, and fetched after it appeared),
and the laptop's copy was set to 0600 just after it was written.

```sh
# laptop (macOS arm64), in a scratch directory
mkdir spike-src
git -C ~/Programing/allmyram archive bb2ae20 | tar -x -C spike-src
(cd spike-src && go build -o ../tcs ./spike/tailcat_samekey)       # laptop and mini
(cd spike-src && GOOS=linux GOARCH=amd64 go build -o ../tcs-linux ./spike/tailcat_samekey)
A=$(./tcs genkey kA); B=$(./tcs genkey kB)   # each prints its public key; the files hold the private keys
ALLOW="$A,$B"                                # expanded on the laptop inside the ssh commands below
ssh gavins-mac-mini "bash -c 'mkdir -m 700 /tmp/tcs-lnp-9y0v'"; scp tcs gavins-mac-mini:/tmp/tcs-lnp-9y0v/tcs
ssh smaug "bash -c 'mkdir -m 700 /tmp/tcs-lnp-9y0v'"; scp tcs-linux smaug:/tmp/tcs-lnp-9y0v/tcs
scp kB smaug:/tmp/tcs-lnp-9y0v/kB; ssh smaug chmod 600 /tmp/tcs-lnp-9y0v/kB

# Each case on its own: start one server with its own address file, wait for that file, run the
# dials to the end, then stop that server.
fetch_addr() {   # $1: the case's address file; a secret of the throwaway server, 0600 from the first byte
  ssh gavins-mac-mini "bash -c 'for i in \$(seq 30); do test -s /tmp/tcs-lnp-9y0v/$1 && break; sleep 1; done; test -s /tmp/tcs-lnp-9y0v/$1'" \
    || { echo "server wrote no $1 in 30 s" >&2; return 1; }
  (umask 077; ssh gavins-mac-mini cat /tmp/tcs-lnp-9y0v/$1 > addr.txt) && test -s addr.txt
}
dial_both() {   # laptop and smaug together for 30 s, on the address in addr.txt
  scp addr.txt smaug:/tmp/tcs-lnp-9y0v/addr.txt || return 1
  ssh smaug "bash -c 'cd /tmp/tcs-lnp-9y0v && ./tcs dial -key kB -addr @addr.txt -secs 30 -tag smaug'" &
  ./tcs dial -key kA -addr @addr.txt -secs 30 -tag laptop
  wait
}

# case A, the server from ssh
ssh gavins-mac-mini "bash -c 'cd /tmp/tcs-lnp-9y0v && rm -f addr-A.txt && nohup ./tcs serve -allow $ALLOW -addrfile addr-A.txt > serve-ssh.log 2>&1 < /dev/null &'" \
  && fetch_addr addr-A.txt && dial_both
ssh gavins-mac-mini "bash -c 'pkill -f \"tcs serve -allow\"'"

# case B, the server as a launchd job submitted from ssh
ssh gavins-mac-mini "bash -c 'rm -f /tmp/tcs-lnp-9y0v/addr-B.txt && launchctl submit -l org.spike.lnp9y0v.submit -o /tmp/tcs-lnp-9y0v/serve-submit.log -e /tmp/tcs-lnp-9y0v/serve-submit.log -- /tmp/tcs-lnp-9y0v/tcs serve -allow $ALLOW -addrfile /tmp/tcs-lnp-9y0v/addr-B.txt < /dev/null'" \
  && fetch_addr addr-B.txt && dial_both
ssh gavins-mac-mini launchctl print gui/501/org.spike.lnp9y0v.submit   # domain = gui/501, spawn type = daemon (3)
ssh gavins-mac-mini launchctl remove org.spike.lnp9y0v.submit

# relayed round trip, laptop only, against a fresh server started from ssh
ssh gavins-mac-mini "bash -c 'cd /tmp/tcs-lnp-9y0v && rm -f addr-relay.txt && nohup ./tcs serve -allow $ALLOW -addrfile addr-relay.txt > serve-ssh2.log 2>&1 < /dev/null &'" \
  && fetch_addr addr-relay.txt \
  && TS_DEBUG_ALWAYS_USE_DERP=1 ./tcs dial -key kA -addr @addr.txt -secs 20 -tag relayed
ssh gavins-mac-mini "bash -c 'pkill -f \"tcs serve -allow\"'"
```

**What happened**

| case | server's send failures | laptop | smaug |
| --- | --- | --- | --- |
| A, from ssh | none | direct at once, 30 echoes, 1 to 2 ms | direct at once, 30 echoes, 1 ms (one 9 ms) |
| B, `launchctl submit` | 18 `sendto: no route to host`, all disco pings | direct at once, 30 echoes, 1 to 2 ms | direct at once, 30 echoes, 1 ms |
| relayed (A's server, client forced to DERP) | | connected in 292 ms, 20 echoes, 29 to 41 ms | |

Every failure in B was a disco ping to a LAN candidate of a client; none was a pong:

```text
20:28:59.096 tailcat: magicsock: disco: failed to send ping tx=7f91c61a1d5a padding=0 to 192.168.1.154:54385 [XhVew]: write udp4 0.0.0.0:59896->192.168.1.154:54385: sendto: no route to host
20:28:59.096 tailcat: magicsock: disco: failed to send ping tx=b1ec5edd0e95 padding=0 to [2001:db8:0:a660:4cc:b882:d551:dd30]:54385 [XhVew]: write udp6 [::]:62053->[2001:db8:0:a660:4cc:b882:d551:dd30]:54385: sendto: no route to host
20:28:59.097 tailcat: magicsock: disco: node [XhVew] d:2097b776a5998b4e now using [2001:db8:0:a660:4cc:b882:d551:dd30]:49950 mtu=1360 tx=0ba0a7fcbc67
20:28:59.176 tailcat: magicsock: disco: failed to send ping tx=3928d66c9425 padding=0 to [2001:db8:0:a660:9630:504:41ce:8338]:57932 [l+CAa]: write udp6 [::]:62053->[2001:db8:0:a660:9630:504:41ce:8338]:57932: sendto: no route to host
20:28:59.176 tailcat: magicsock: disco: node [l+CAa] d:134d561f28ae7f0f now using [2001:db8:0:a660:9630:504:41ce:8338]:45249 mtu=1360 tx=2ebd46839f60
```

The pattern: the server's ping to the laptop's address `...:dd30` on port 54385 failed, and its
ping to the same address on port 49950, the port the laptop's packets came from, succeeded and
became the path. The same for smaug (`...:8338`, 57932 failed, 45249 used). Every one of the 18
failures went to an address and port the client had not sent from. Both clients still got a direct
path at 1 ms, because each client's packets reached the server first and the server could answer
them. In all, the B server tried 8 distinct LAN addresses (`192.168.1.154`, seven in
`2001:db8:0:a660::/64`), all failing to the ports clients had not sent from.

Other destinations, under launchd (B):

- **Internet**: `netcheck: [v1] report: udp=true v6=true ... derp=302` and `derp-302 connected`: STUN
  over UDP to public servers and DERP over TCP both worked.
- **Link-local (`fe80::/10`) and ULA (`fc00::/7`)**: the server tried no address of either kind,
  so neither was tested.
- **Receives**: inbound UDP from both clients arrived (the pongs that set `now using`, and the
  WireGuard traffic of 30 echoes each).

**The error.** `sendto` returned errno 65: Go's darwin table (`syscall/zerrors_darwin_arm64.go`)
maps 65 to `"no route to host"`, and the SDK's `sys/errno.h` has `#define EHOSTUNREACH 65`. The
route was there: the same binary started from ssh (A) sent to the same two hosts' addresses with no
error.

**The system's own evidence** (read only, nothing changed)

- **Unified log.** Predicates used, on the mini:
  `log show --start "2026-12-07 20:28:40" --end "2026-12-07 20:29:40" --info --debug --predicate
  'processID == 10709 OR eventMessage CONTAINS "10709" OR eventMessage CONTAINS "tcs-lnp-9y0v" OR
  eventMessage CONTAINS[c] "a.out" OR eventMessage CONTAINS "org.spike"'` (10709 was the B server's
  pid), then the two seconds of the first failures (`--start "2026-12-07 20:28:58" --end
  "2026-12-07 20:29:00"`, all 966 lines, grepped for `necp`, `privacy`, `local network`, `deny`,
  `multicast`, `nehelper` and the process), and `process IN {"nehelper", "nesessionmanager",
  "networkd", "kernel", "tccd"} OR subsystem BEGINSWITH "com.apple.network"` at the server's start.
  They show launchd spawning `tcs[10709]` in `gui/501`, its DNS queries and trust evaluations, and
  no line about a local-network decision for it: the log records no denial, at least at the levels a
  user can read. `tccd` logged nothing about the process in those windows; its state appears
  to live with the network-extension daemons (`nehelper`, the plist below), not in TCC.
- **`nehelper` and the runner.** At the runner's start at 17:32 today the log has
  `nehelper: [com.apple.networkextension:] com.apple.preferences.networkprivacy-CE48AD5B-...:
  Populating the cache with 1 UUID(s) for a.out` and then `1 UUIDs for a.out are already in the
  cache` every few seconds: the network-privacy configuration tracks the runner by signing
  identifier `a.out` and executable UUID. The UUID it cached then, `0F72335F-...`, is not the
  current runner binary's (`F438E44C-...`, `dwarfdump --uuid`), which was installed at 18:12 and
  started at 18:12:59.
- **The rule.** `plutil -p /Library/Preferences/com.apple.networkextension.plist` (world-readable,
  root-owned, last changed 17:54:07 today and unchanged by this experiment) holds one path rule per
  program. The runner's:

  ```text
  "DenyMulticast" => true
  "MulticastPreferenceSet" => true
  "Path" => "/Users/gavin/Library/Application Support/allmyram/bin/allmyram"
  "SigningIdentifier" => "a.out"
  ```

  Programs that have local network access, for example `com.microsoft.VSCode` and
  `com.google.Chrome`, have `DenyMulticast` false and `MulticastPreferenceSet` true; the default
  rule `PathRuleDefaultNonSystemIdentifier` and about 40 apps never asked have `DenyMulticast` true
  and `MulticastPreferenceSet` false. This format is undocumented. My reading is that
  `MulticastPreferenceSet` means a decision is recorded and `DenyMulticast` means denied, so the
  runner is recorded as **denied**, not undetermined. That is an inference. It does not say how the
  decision was made (a "Don't Allow" click on an alert, or the system). No rule exists for the
  spike's path, before or after B, so the spike under launchd fell under either the `a.out` rule
  or the default; both deny.
- **Not readable here**: the System Settings list itself (no screen access to the mini).
  `com.apple.network.local-network` has no `AllowedEthernetLocalNetworkAddresses` or
  `AllowedWiFiLocalNetworkAddresses` in either the user or `/Library/Preferences` domain
  (`defaults read` says the domain does not exist).

**What Apple documents** (TN3179 "Understanding local network privacy", read from
`developer.apple.com/tutorials/data/documentation/technotes/tn3179-understanding-local-network-privacy.json`,
revision of 2026-10-06; quotes are exact)

- What is local: "A local network is an IP network associated with a broadcast-capable network
  interface. ... Traffic to a local network address goes directly; it's not forwarded by a
  router." That covers the on-link global IPv6 prefix as well as `192.168.1.0/24`. Sending a UDP
  unicast needs access; "Receiving an incoming UDP unicast" does not. TN3179 does not mention
  replies; the spike shows a reply to the sender's own address and port getting through.
- Who is exempt on macOS: "Any daemon started by launchd", "Any program running as root",
  "Command-line tools run from Terminal or over SSH, including any child processes they spawn".
  And: "The exception for launchd daemons doesn't apply to launchd agents." The runner is a
  launchd agent.
- Agents: "If you ship a launchd agent that's not installed using SMAppService, make macOS aware of
  the responsible code by setting the AssociatedBundleIdentifiers property in your launchd property
  list." (`man launchd.plist`: the key names "which bundles are associated with this job in the
  System Settings Login Items UI", that is, an app bundle; allmyram has none.)
- Identity: "Local network privacy tracks the identity of your program using its code signature.
  This presents a challenge on macOS, which allows for unsigned code and ad hoc signed code ... sign
  it with an Apple-issued code-signing identity." And it "uses your main executable UUID as part of
  its implementation". The runner is ad hoc, its identifier `a.out` is shared by every Go binary,
  and its UUID changes with every build, so each upgrade is a new program in this sense. Whether a
  grant follows the path across an upgrade is not documented and was not tested.
- Prompts: the alert appears at the first local network operation; macOS "fails to display the local
  network alert when a process with a very short lifespan performs a local network operation". It
  does not say whether an agent with no app gets an alert. The runner's rule is already decided, so
  no alert would come now.
- Granting: "Users configure local network privacy in Settings > Privacy & Security > Local Network
  (System Settings on macOS)." "Device managers aren't able to configure local network privacy using
  MDM." Since macOS 27.2 the list has add (+) and remove (-) buttons. And two system defaults (macOS
  15.5 and later), set with `sudo defaults write com.apple.network.local-network
  AllowedEthernetLocalNetworkAddresses -array "<CIDR>"` (and `AllowedWiFiLocalNetworkAddresses`)
  followed by a restart, make every address in those networks not local for every program.

**The real runner today** (`~/Library/Logs/allmyram/runner.log` on the mini, today's lines from
17:32:47 to 20:22:51, copied and counted on the laptop; the runner was not touched)

| | lines |
| --- | --- |
| all lines | 18,194 |
| `sendto: no route to host` | 16,142 (14,964 pings, 1,178 pongs); no other `sendto` error |
| pings by destination | 11,423 to `2001:db8:0:a660::/64`, 3,541 to `192.168.1.0/24` |
| pongs by destination | 1,053 to `192.168.1.3` (smaug), 83 to smaug's `...:8338`, 42 to the laptop's `192.168.1.189` |
| `now using` (a direct path chosen) | 71: 64 to the laptop's `...:dd30`, 7 to `[y4TzV]` (3 to `192.168.1.3`, 1 to `...:8338`, 3 to `...:cc0e:41bc:ce01:9aa`) |
| `new contact` from the laptop's key `[lNC2/]` | 58 `via=direct`, 93 `via=derp` |
| `new contact` from `[y4TzV]` (a node whose candidates are smaug's addresses) | 4 `via=direct`, 1,092 `via=derp` |

The whole log, since 2026-11-25, has 486,755 failures in 547,739 lines. The runner's direct paths
follow the spike's pattern: at 19:10:24 its ping to the laptop's `...:dd30` port 51607 failed, and
at 19:10:26 it chose `...:dd30` port 58514, a port it had heard from. The pong failures are replies
that did not get through. All 1,178 are on paths the spike did not exercise (IPv4 from smaug, mostly).
One possible cause is the mini's two interfaces on one subnet, where a reply leaves from another
address than the request reached; that is not established.

**One short job, mini against smaug** (`allmyram` built from `origin/wip/cluster-integration` at
`effb0dd` into a scratch directory, a scratch repository with one commit, one client at a time)

```sh
allmyram run --config ~/.config/allmyram-join/client.json --runner gavins-mac-mini -verbose \
  --no-compose --image docker.io/library/hello-world:latest --entrypoint "" -- /hello
```

| runner | wall time | path, from the client's `-verbose` and the runner's log |
| --- | --- | --- |
| mini, VM stopped | 23.0 s | snapshot sent over DERP (20:31:24); the run's connection went direct at 20:31:39, about 14 s in; the VM's start-up self-check passed in the same second, so the wait mixes both |
| mini, VM running | 3.85 s, 3.68 s | relayed throughout: no `now using` on either side; the runner's pings to all of the laptop's candidates failed (for example 2 or 3 per client port to `...:dd30`, `...:a886`, `192.168.1.154`, `192.168.1.189`) |
| smaug | 2.35 s | direct from the first contact (`now using 192.168.1.3:55634`) |

The mini and smaug differ in more than the path (a VM, other hardware), so the 1.3 s gap is not
the relay's cost alone. What the relay costs per round trip is the spike's figure: 29 to 41 ms
against 1 to 2 ms.

**Established**

- Under launchd in `gui/501`, the runner's own context, a tailcat server's UDP sends to LAN
  addresses (RFC 1918 IPv4 and the on-link global IPv6 prefix) fail with `EHOSTUNREACH`. In case B
  all 18 failures were pings to client ports the clients had not sent from. Each client's direct
  path (laptop `...:dd30` port 49950, smaug `...:8338` port 45249) was the address and port that
  client's packets came from, and the server's sends to it worked: the ping that chose it and 30
  echoes. From ssh, the same binary's sends all succeed. Sends to the
  Internet work in both.
- This is the difference TN3179 documents: ssh-started command-line tools are exempt from Local
  Network privacy; launchd agents are not. The mini's network-extension configuration has a rule
  for the runner's path with `DenyMulticast` true and `MulticastPreferenceSet` true. No other cause
  that fits was found (the route exists, the firewall is not involved because the ssh-started
  binary gets through, and only local destinations fail).
- The real runner fails the same way all day: 89 % of today's log lines. Both warm jobs
  stayed on the relay; the cold job's connection went direct after about 14 s.

**Not established**

- That granting Local Network access to the runner stops the failures. This is the test that would
  make the cause certain, and only Gavin can do it (below).
- How the runner's rule came to be "denied" (an alert answered "Don't Allow", or the system), and
  whether the System Settings list shows it, and under what name.
- Whether a grant survives an upgrade. The binary keeps its path, but its UUID and code hash change
  with every build, and its identifier `a.out` is the same for every Go binary.
- When a reply gets through. The spike's two did; the real runner failed 1,178 pongs, which are
  replies to the address and port a ping came from, mostly over IPv4 to smaug.
- Whether this causes experiment 38's reversed same-key behaviour under launchd (the second
  client's handshakes went unanswered). Plausible, since the server can only answer the address a
  packet came from, but not shown.
- The Background session (`user/501`), a LaunchDaemon, and root: not tried.

**What a fix needs from Gavin**

At the mini's screen (or over Screen Sharing):

1. Open System Settings, Privacy & Security, Local Network. Note whether the runner is listed and
   under what name (probably `allmyram`; possibly `a.out`), and whether its switch is off.
2. If it is listed, turn it on. If it is not, try the add (+) button (macOS 27.2;
   TN3179 names it without saying what it accepts) to add
   `/Users/gavin/Library/Application Support/allmyram/bin/allmyram` and turn it on.

Before step 2 and again after it, without restarting the runner, run the same probe from the
laptop, from a scratch git repository holding one committed file, with no other client of
yours running against the mini. The VM must be running, so run the job once first if it has been
idle for 5 minutes. The two logs go outside the repository, so each pass sends the same snapshot:

```sh
L='~/Library/Logs/allmyram/runner.log'
n0=$(ssh gavins-mac-mini "bash -c 'wc -l < $L'")
allmyram run --config ~/.config/allmyram-join/client.json --runner gavins-mac-mini -verbose \
  --no-compose --image docker.io/library/hello-world:latest --entrypoint "" -- /hello 2> ../probe.log
ssh gavins-mac-mini "bash -c 'tail -n +$((n0 + 1)) $L'" > ../runner-during-probe.log
grep -E 'now using|via=' ../probe.log                     # the client's own view of its path
grep -F '[lNC2/]' ../runner-during-probe.log | grep -cE 'no route to host'   # failed sends to the laptop
grep -F '[lNC2/]' ../runner-during-probe.log | grep -E 'now using|via='      # the runner's view
```

`[lNC2/]` is how the runner's log names the node key in `client.json` today; other nodes also
dial the mini (today `[y4TzV]`, a node with smaug's addresses, about every 30 s) and must not be
counted. Before the grant this gave
failures to the laptop and no `now using` on either side (the warm jobs above). Granted, it should
give no `no route to host` for `[lNC2/]` and a `now using` on both sides. If the runner's lines for
the laptop are missing or mixed with another client's run, call the pass inconclusive and repeat
it. If the failures stay, the grant may need a runner restart (`launchctl kickstart -k
gui/501/name.allmyram.runner`, at a time no one is running jobs) and the probe again.

3. Then experiment 38's case b against the real runner: start a run of a minute or more, and
   while it runs, from a second terminal with the same client config,
   `allmyram status --config ~/.config/allmyram-join/client.json --runner gavins-mac-mini -verbose <run id>`
   (flags before the run id). So far it answered only after the run ended. If the reversal came
   from this, it should now answer at once, and the run's own client may then stall instead, as
   experiment 38 found against a server started from ssh (one key, two clients: the later wins).
4. After the next `allmyram install` upgrade, look at the Local Network list again and rerun the
   probe: whether the grant survives decides what install has to do.

**What `allmyram install` would have to do** (options for Gavin to choose between; none built)

- **Tell the owner.** Print the System Settings steps after install, and have the runner say so in
  its log when a LAN send fails with `EHOSTUNREACH` (once, not 16,000 times), rather than refuse to
  run. If a grant does not survive an upgrade, this would be needed at every upgrade.
- **A stable identity.** TN3179 asks for an Apple-issued signing identity. Signing the runner with a
  Developer ID (and an identifier of its own instead of `a.out`) would give the grant something to
  follow across upgrades; it needs an Apple Developer account and signing in the release build.
- **A LaunchDaemon.** "Any daemon started by launchd" is exempt. That needs root to install, goes
  against "nothing runs as root" unless the daemon sets `UserName`, and Lima's `vz` VM under a
  daemon with no login session is untested.
- **The system defaults.** `AllowedEthernetLocalNetworkAddresses` with the LAN's prefixes exempts
  those networks for every program on the Mac, needs `sudo` and a restart, and breaks when the Mac
  changes networks. A setting for an administrator, not something install should do on its own.
- **Accept the relay.** It works today at 30 to 40 ms a round trip, and depends on DERP.

**Left behind:** nothing. The spike's files on the mini and smaug were removed, the submitted job
was removed (`launchctl print` no longer finds it), no plist was written,
`/Library/Preferences/com.apple.networkextension.plist` kept its 17:54:07 timestamp and has no rule
for the spike, and the runner ran throughout as pid 5953.
