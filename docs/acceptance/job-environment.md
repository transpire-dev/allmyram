---
search:
  exclude: true
---

# A job's proxy variables, accounts, workspace repository and probe: smaug and the Mac mini

These runs went from Gavin's laptop (macOS) over tailcat on 2026-12-07 (UTC
2026-12-08), with the client config `~/.config/allmyram-join/client.json`, to
smaug (Debian 13, shared with other sessions throughout). The Linux runs were
made twice. The first, on `v0.1.2-0.20261208011338-1deaaab81460` (1deaaab),
had `NO_PROXY` entries in brackets, `[::1]` and `[::]`; transpire's set-up
then found that they crash every `httpx` client (`httpx.InvalidURL: Invalid
port: ':1]'`). The entries were removed, and the proxy steps were rerun on
the build then on smaug, `v0.1.2-0.20261208020729-ba2f781b74c6` (smaug and onyx were upgraded later: see the onyx section), built from
the head of `wip/cluster-integration` (ba2f781). On smaug the install checks
ran on both builds; the probe, the accounts and the workspace repository
had their own checks on 1deaaab only, and each of those sections says so;
the suites, the proxy steps and the all-together job, which uses all three
again, were rerun on ba2f781. The branch merges five pieces of
work: the job
probe (kata 7aks), both spellings of the proxy variables and `NO_PROXY`'s extra
addresses (k42d, waxm), the job's passwd and group entries (f0az), the
workspace's git repository (jmyt) and experiment 37. The client was built from
the same commit. Earlier records cover the probe alone
([What a job left behind](job-probe.md)).

## Install

Of 1deaaab. The install waited until no `r-*` pod was Ready on smaug.

- `sudo allmyram-warden install` restarted the units; the egress self-check
  passed.
- The second `install` said `nothing changed: no unit restarted`, and the
  warden's journal shows one start (17:16:49) of this build.
- `host-checksums.sh` before and after: identical (70815 lines).
- Uninstall, join and invite were not run.

For ba2f781 the three Linux suites passed on smaug first: the warden's unit
tests (`just test-linux-unit smaug ./internal/warden`), and the integration
tests of `./internal/warden` and `./internal/runner`. The install then waited
for no `r-*` pod, the egress self-check passed, the second `install` said
`nothing changed: no unit restarted`, the warden's journal showed one start,
and `host-checksums.sh` before and after was identical (70815 lines).

## The probe still works

On 1deaaab, the same three jobs as the probe's record, run together (debian:stable-slim):

```
(a) allmyram: run r-181b10e04214d182 used 631.5 MiB of memory at its peak and 1.9s of CPU time; /tmp held at most 600.0 MiB in memory, and at most 0 B sat on disk outside /workspace and pads
    allmyram: run r-181b10e04214d182 held 600.0 MiB in /tmp (memory, counts against --memory), largest /tmp/.cachedir 600.0 MiB; a cache there belongs in a pad (see --pad)
(b) allmyram: run r-673e04573c85ef42 used 30.4 MiB of memory at its peak and 1.2s of CPU time; /tmp held at most 0 B in memory, and at most 400.0 MiB sat on disk outside /workspace and pads
    allmyram: run r-673e04573c85ef42 wrote 400.0 MiB to disk outside /workspace and pads, lost when it ends, largest /var 400.0 MiB; a cache there belongs in a pad (see --pad)
(c) allmyram: run r-54658ec0321870f9 used 18.0 MiB of memory at its peak and 200ms of CPU time; /tmp held at most 0 B in memory, and at most 0 B sat on disk outside /workspace and pads
```

## Proxy variables

A bare `buildpack-deps:bookworm` job running `env | grep -i proxy | sort`:

```
HTTPS_PROXY=http://10.78.0.1:3128
HTTP_PROXY=http://10.78.0.1:3128
NO_PROXY=localhost,127.0.0.1,::1,0.0.0.0,::,r-6819a51c4f9091b7
http_proxy=http://10.78.0.1:3128
https_proxy=http://10.78.0.1:3128
no_proxy=localhost,127.0.0.1,::1,0.0.0.0,::,r-6819a51c4f9091b7
```

Six variables, each lowercase equal to its uppercase, and no bracketed entry.
(On 1deaaab the value began `localhost,127.0.0.1,::1,[::1],0.0.0.0,::,[::]`.)

A `python:3.13` job started `python3 -m http.server 8000 --bind ::` in the
background, ran `pip install httpx==0.28.1 requests httplib2 pysocks aiohttp`
through the proxy, and exported nothing. curl matches the bare forms:

```
curl http://127.0.0.1:8000/ 200
curl http://0.0.0.0:8000/ 200
curl http://[::]:8000/ 200
curl http://[::1]:8000/ 200
httpx.Client() constructed
```

Each Python client fetched the local server at both addresses (run
`r-129156c4384f98f4`):

```
urllib   http://127.0.0.1:8000/ 200      urllib   http://0.0.0.0:8000/ 200
requests http://127.0.0.1:8000/ 200      requests http://0.0.0.0:8000/ 200
httplib2 http://127.0.0.1:8000/ 200      httplib2 http://0.0.0.0:8000/ 200
httpx    http://127.0.0.1:8000/ 200      httpx    http://0.0.0.0:8000/ 200
aiohttp  http://127.0.0.1:8000/ 200      aiohttp  http://0.0.0.0:8000/ 200
```

`urllib` does not match `::1` in `NO_PROXY` for a bracketed URL, so it sends
`http://[::1]:8000/` to the proxy, which refuses it, as the Compose reference
says:

```
urllib   http://[::1]:8000/ ERROR HTTPError HTTP Error 403: Forbidden
```

The runner's journal has `"host":"::1","port":8000,"decision":"deny","rule":"not-global:::1"`
for that run, and no other `not-global` line.

The Spanner emulator with its stock command, as a Compose pair in a scratch
repo:

```yaml
services:
  job:
    image: docker.io/library/buildpack-deps:bookworm
    depends_on: [spanner-emulator]
  spanner-emulator:
    image: gcr.io/cloud-spanner-emulator/emulator:1.5.56
```

The job curled `http://spanner-emulator:9020/v1/projects/p/instanceConfigs`:
`000` on the first try, `200` on the second, with the body
`{"instanceConfigs":[{"name":"projects/p/instanceConfigs/emulator-config",...}]}`
(run `r-d2185b2c93166fba`; the same on 1deaaab). The runner's journal has no
`not-global` line for it. A first attempt on 1deaaab without `depends_on` got
502 from the proxy for every try: the service was never selected, so its name
was not in `NO_PROXY` and the proxy could not resolve it. That is how Compose
selects services (a job's `depends_on` pulls them in), not a fault.

## Accounts

On 1deaaab, `buildpack-deps:bookworm`, running `id -un; id -gn; python3 -c "import
getpass;print(getpass.getuser())"; ssh-keygen -t ed25519 -N "" -f /tmp/k &&
echo ok; grep allmyram-job /etc/passwd /etc/group`, then trying to write
`/etc/passwd` (grep's `/etc/passwd:` and `/etc/group:` prefixes are left
out here):

```
allmyram-job
allmyram-job
allmyram-job
ok
allmyram-job:x:986:985:allmyram job:/tmp:/bin/sh
allmyram-job:x:985:
touch: cannot touch '/etc/passwd': Permission denied
sh: 1: cannot create /etc/passwd: Permission denied
```

`docker.io/library/hello-world:latest` (a `scratch` image) with `--entrypoint
"" -- /hello` printed its greeting ("Hello from Docker! This message shows
that your installation appears to be working correctly.").

While a `registry.k8s.io/pause:3.9` run (a `scratch`-style image, 45 s time
limit) was running, the warden's workspace root could not be listed (mode
0711), but the files could be read by name:

```
-rw-r--r-- allmyram-warden 49 /var/lib/allmyram/warden/workspaces/r-bcb832e04f9a54d3.passwd
-rw-r--r-- allmyram-warden 20 /var/lib/allmyram/warden/workspaces/r-bcb832e04f9a54d3.group
allmyram-job:x:986:985:allmyram job:/tmp:/bin/sh
```

After the run ended, the passwd file was gone. The warden's journal since the
first install of the earlier build (16:53) has no WARN or ERROR line, so no
"no probe" or "could not read" warning for any of these runs.

## The workspace repository

On 1deaaab, a throwaway repo of four commits on `main` plus `topic`, one more commit on
`topic`, and an uncommitted change to `f1`. The job ran in
`docker.io/alpine/git:latest` with `--entrypoint ""`:

```
(empty git status --porcelain)
clean
/workspace
branch: [topic]
1                       (git log --oneline | wc -l)
f1: 1 changed           (the uncommitted change is in the job's files)
```

On a detached HEAD, with an uncommitted change to `f2`:

```
clean
/workspace
branch: []
1
f2: 2 detached change
```

## All together

One `python:3.13` job on the detached repo (rerun on ba2f781), with a local
server on `0.0.0.0`, a 300 MiB write to `/tmp` and `sleep 25`:

```
git status: []
git diff: clean
user: allmyram-job
curl 0.0.0.0: 200
done
allmyram: run r-ddb952f00a1ca417 used 392.6 MiB of memory at its peak and 5.6s of CPU time; /tmp held at most 300.0 MiB in memory, and at most 0 B sat on disk outside /workspace and pads
allmyram: run r-ddb952f00a1ca417 held 300.0 MiB in /tmp (memory, counts against --memory), largest /tmp/.cachedir 300.0 MiB; a cache there belongs in a pad (see --pad)
```

## onyx, and a second look at smaug

Gavin's Bazzite desktop (onyx: 16 cores, 62 GiB, an NVIDIA RTX 3080) ran
`v0.1.2-0.20261206051134-69f4887efe1e`. Its sudo grant names
`~/allmyram-plan/allmyram-warden`, `crictl` and `host-checksums.sh`, as on
smaug, so the install ran the same way. `install.json` there records
`{"runner":{"name":"onyx","gpu":"auto"},"auto_update":false}`; a rerun keeps
`--gpu`'s stored value when the flag is not given, so install was run without
it, and the file was the same afterwards. No `r-*` pod was running.

Both hosts were then installed with
`v0.1.2-0.20261208031953-1b19cfbe6d95` (1b19cfb, a clean tree): the self-check
passed on each, the second `install` said `nothing changed: no unit
restarted`, and `host-checksums.sh` before and after was identical (6 lines
on onyx, 70815 on smaug). (An install of e800729, `v0.1.2-0.20261208025341-e8007294ff45`,
came first, and the build was then replaced for the change below.) The
warden's journal on onyx has no WARN or ERROR line since.

The all-together job on onyx (client from the same commit):

```
git status: []
git diff: clean
user: allmyram-job
curl 0.0.0.0: 200
done
allmyram: run r-22da65922823333d used 382.5 MiB of memory at its peak and 3.4s of CPU time; /tmp held at most 300.0 MiB in memory, and at most 0 B sat on disk outside /workspace and pads
allmyram: run r-22da65922823333d held 300.0 MiB in /tmp (memory, counts against --memory), largest /tmp/.cachedir 300.0 MiB; a cache there belongs in a pad (see --pad)
```

The `.git` limit on an installed build (smaug): `max_workspace_bytes` is
8 GiB and `max_workspace_entries` 500000 unless `runner.json` sets them
(`runner.json` is `root:allmyram-runner 0640`, so the effective values were
not read). Both are too large to exceed cheaply with a real repository, so no
refused run was made; the limit is covered by the runner's tests. A normal run
on the new build still works (`echo normal run` printed it and the usual
usage line).

`status` during a run (smaug). On e800729 a run's `status` answered at once
(0.17 s) but had no `usage` object while the run was Running: the runner took
it from the run's record, which holds usage only once the run has ended, though
the figures were already being sampled. It now returns the usage book's latest
figures for a run that has not ended. On 1b19cfb, with a 600 MiB `/tmp` job
and a 90 s sleep, `status` 45 s in answered in 0.14 s:

```
{"run_id":"r-8f3dd53bc8927adb","state":"Running","exit_code":0,"reason":"","created":"2026-12-08T03:21:14.932616059Z","usage":{"memory_peak_bytes":662454272,"cpu_seconds":1.82678,"discarded":{"tmp_peak_bytes":629145600,"overlay_peak_bytes":0,"largest":[{"path":"/tmp/.cachedir","bytes":629145600,"memory":true}]}}}
```

After the run ended, `status` showed the final figures (`memory_peak_bytes`
666136576, `cpu_seconds` 2.2747, the same `/tmp` peak and directory).

## Mac mini

The same five pieces on Gavin's Mac mini (`gavins-mac-mini`, macOS 27.2.1,
Apple silicon), where jobs run in the Lima VM. The mini ran
`v0.1.2-0.20261206051134-69f4887efe1e` before and ran
`v0.1.2-0.20261208012552-3c7e7b68086d` after, built with `just build-darwin`
from the head of `wip/cluster-integration` (3c7e7b6) with a clean tree. The
client was that same binary. That build still set the bracketed `NO_PROXY`
entries (above), so the proxy steps were rerun after the mini was upgraded
again, to `v0.1.2-0.20261208021211-2689fa5812bc` (2689fa5, which drops them;
[Proxy variables, rerun](#proxy-variables-rerun)). The runs below are on the
first build unless that section says otherwise. Each image has an arm64 variant, as the VM is
linux/arm64.

### Install

The mini was upgraded as in [Add a Mac runner](../how-to/add-a-mac-runner.md#upgrade-a-mac-runner),
from a directory of its own: the binary was copied to
`~/allmyram-install/allmyram` over `scp`, and `./allmyram install` ran there
with no flags (17:34, UTC 01:34).

- It stopped the agent, the runner log says `limavm: VM is broken or out of
  date, recreating it`, and the egress self-check passed (ten lines, each
  checked); the summary ended `allmyram v0.1.2-0.20261208012552-3c7e7b68086d`.
- `~/Library/Application Support/allmyram/bin/allmyram version` printed that
  version, and the LaunchAgent `name.allmyram.runner` was `state = running`.
- In the VM (`limactl shell allmyram`, with the runner's Lima home) both
  `allmyram-warden` and `allmyram-proxy` were active, the warden's journal
  starts `allmyram-warden starting version=v0.1.2-0.20261208012552-3c7e7b68086d`
  and the probe was there, written at the warden's start:

```
-rwxr-xr-x 1 allmyram-warden allmyram-warden 2621600 Dec  7 17:34 /var/lib/allmyram/warden/workspaces/.allmyram-probe
```

- The VM's own `allmyram-job` entry is unchanged by the runs: one line in
  `/etc/passwd` and `/etc/group`, uid and gid 882,
  `allmyram-job:x:882:882:allmyram jobs:/nonexistent:/usr/sbin/nologin`.
- The warden's journal has no WARN or ERROR since the install. The runner log
  has the known `telemetry: cannot read the host` warning (kata 1ewf).

### The probe

The same three jobs as on smaug (debian:stable-slim), run one at a time:

```
(a) allmyram: run r-b4b7a1ce5e606bb0 used 646.5 MiB of memory at its peak and 500ms of CPU time; /tmp held at most 600.0 MiB in memory, and at most 0 B sat on disk outside /workspace and pads
    allmyram: run r-b4b7a1ce5e606bb0 held 600.0 MiB in /tmp (memory, counts against --memory), largest /tmp/.cachedir 600.0 MiB; a cache there belongs in a pad (see --pad)
(b) allmyram: run r-9e71672759fc2096 used 455.1 MiB of memory at its peak and 300ms of CPU time; /tmp held at most 0 B in memory, and at most 400.0 MiB sat on disk outside /workspace and pads
    allmyram: run r-9e71672759fc2096 wrote 400.0 MiB to disk outside /workspace and pads, lost when it ends, largest /var 400.0 MiB; a cache there belongs in a pad (see --pad)
(c) allmyram: run r-ad1ba56c69b3c192 used 30.5 MiB of memory at its peak and 100ms of CPU time; /tmp held at most 0 B in memory, and at most 0 B sat on disk outside /workspace and pads
```

`allmyram status` for (a), read after the run, shows `"usage":{"memory_peak_bytes":677871616,"cpu_seconds":0.473114,"discarded":{"tmp_peak_bytes":629145600,"overlay_peak_bytes":0,"largest":[{"path":"/tmp/.cachedir","bytes":629145600,"memory":true}]}}`,
and for (b) `"overlay_peak_bytes":419430400` with largest `/var`.
(b)'s memory peak was 455.1 MiB here, where smaug's was 30.4 MiB; this run
did not look into why.

### Proxy variables

The bare `buildpack-deps:bookworm` job printed all six, as on smaug:

```
HTTPS_PROXY=http://10.78.0.1:3128
HTTP_PROXY=http://10.78.0.1:3128
NO_PROXY=localhost,127.0.0.1,::1,[::1],0.0.0.0,::,[::],r-fd4b04c11f0bef66
http_proxy=http://10.78.0.1:3128
https_proxy=http://10.78.0.1:3128
no_proxy=localhost,127.0.0.1,::1,[::1],0.0.0.0,::,[::],r-fd4b04c11f0bef66
```

The `python:3.13` job serving on `::`, with curl and no exports:

```
http://0.0.0.0:8000/ 200
http://[::]:8000/ 200
http://[::1]:8000/ 200
```

### Proxy variables, rerun

`./allmyram install` from `~/allmyram-install` again, with no flags (the
runner log's start line for it is 18:13:00 PST): egress self-check passed, `allmyram version` on the mini and the
install summary printed `v0.1.2-0.20261208021211-2689fa5812bc`, the
LaunchAgent was running, `allmyram-warden` and `allmyram-proxy` were active in
the VM. The client was built from the same commit.

The bare `buildpack-deps:bookworm` job:

```
HTTPS_PROXY=http://10.78.0.1:3128
HTTP_PROXY=http://10.78.0.1:3128
NO_PROXY=localhost,127.0.0.1,::1,0.0.0.0,::,r-b80d4f9589efb78e
http_proxy=http://10.78.0.1:3128
https_proxy=http://10.78.0.1:3128
no_proxy=localhost,127.0.0.1,::1,0.0.0.0,::,r-b80d4f9589efb78e
```

A `python:3.13` job (run `r-87efb6a066dd56ef`) ran `pip install httpx==0.28.1
requests` through the proxy, constructed `httpx.Client()`, served on `::`
and fetched it, exporting nothing:

```
curl http://127.0.0.1:8000/ 200
curl http://0.0.0.0:8000/ 200
curl http://[::]:8000/ 200
curl http://[::1]:8000/ 200
httpx.Client() constructed
httpx    http://127.0.0.1:8000/ 200
requests http://127.0.0.1:8000/ 200
urllib   http://127.0.0.1:8000/ 200
httpx    http://0.0.0.0:8000/ 200
requests http://0.0.0.0:8000/ 200
urllib   http://0.0.0.0:8000/ 200
urllib   http://[::1]:8000/ ERROR HTTPError HTTP Error 403: Forbidden
```

As on smaug, `urllib` sends the bracketed URL to the proxy, which refuses
it. The all-together job (below) ran again on this build, run
`r-b0674c9cb13c5082`: `git status: []`, `git diff: clean`, `user:
allmyram-job`, `curl 0.0.0.0: 200`, `done`, `used 657.0 MiB of memory at its
peak ... /tmp held at most 300.0 MiB in memory`.

### Accounts

`buildpack-deps:bookworm` printed `allmyram-job` for `id -un`, `id -gn` and
`getpass.getuser()`, `ssh-keygen` made a key (`ok`), and

```
/etc/passwd:allmyram-job:x:882:882:allmyram job:/tmp:/bin/sh
/etc/group:allmyram-job:x:882:
touch: cannot touch '/etc/passwd': Permission denied
sh: 1: cannot create /etc/passwd: Permission denied
```

The job ran as uid 882, the VM's `allmyram-job` user. The name came from the
warden's entry in the job's own copy of the files (home `/tmp`, shell
`/bin/sh`); the VM's `/etc/passwd` entry, which has another home and shell,
was not touched. `hello-world` with `--entrypoint "" -- /hello` printed
its greeting (the arm64v8 build).

### The workspace repository

A repo of five commits on `main`, a `topic` branch with two more, an
executable `run.sh`, a symlink `link` to `f1`, a mode 0600 `private` and an
uncommitted change to `f1`, run in `alpine/git` with `--entrypoint ""`. The
job's output (the script's lines in order):

```
status: []
diff: clean
/workspace
branch: [topic]
commits: 1
1 changed             (cat f1: the uncommitted change)
-rwxr-xr-x run.sh     (executable bit kept)
lrwxrwxrwx link -> f1 (symlink kept)
-rw-r--r-- private    (0600 became 0644: git records only 644 and 755)
allmyram-job
```

On a detached HEAD, with an uncommitted change to `f2`: status empty, diff
clean, `branch: []`, one commit, and `cat f2` printed `2 detached change`.

For speed, a 6000-file repo's first `git status` in the job took 0.23 s and
the second 0.04 s (busybox `time`), and printed nothing.

### All together

One `python:3.13` job on the detached repo, with a local server on
`0.0.0.0`, a 300 MiB write to `/tmp` and `sleep 25`:

```
git status: []
git diff: clean
user: allmyram-job
curl 0.0.0.0: 200
done
allmyram: run r-5cad7f54469d792e used 655.4 MiB of memory at its peak and 2s of CPU time; /tmp held at most 300.0 MiB in memory, and at most 0 B sat on disk outside /workspace and pads
allmyram: run r-5cad7f54469d792e held 300.0 MiB in /tmp (memory, counts against --memory); a cache there belongs in a pad (see --pad)
```

That job's `curl 0.0.0.0` shows local reachability only; the proxy variables
were checked in the standalone job above.

### Client connections

Two clients at once on the same client config did not work well. Three
runs started together at about 17:35 gave, on stderr:

```
allmyram: lost the connection to runner "gavins-mac-mini": wait: remote command exited without exit status or exit signal; reconnecting
allmyram run: sending the snapshot to runner "gavins-mac-mini" was interrupted (exit status 128), so nothing was submitted; rerun to try again. git said:
allmyram git-ssh: lost the connection to runner "gavins-mac-mini" during the handshake: ssh: handshake failed: read tcp [fd7a:115c:a1e0:94d0:b6fd:6055:b3cd:f331]:62805->[fd7a:115c:a1e0:43f3:a975:f4d7:c4c0:e13]:22: i/o timeout
allmyram: lost the connection to runner "gavins-mac-mini" during the handshake: ssh: handshake failed: read tcp [fd7a:115c:a1e0:94d0:b6fd:6055:b3cd:f331]:41115: connection reset by peer; reconnecting
```

One of the three did not submit and was rerun; the other two finished. And a
`status` started while another client's run was going waited until that run
ended: 94 s and 62 s in two tries (with `-verbose`, a 40 s `timeout` ended it
after the tailcat lines up to `derp-1 connected`, before any answer). So the
status during a run could not be read from a second client; the figures above
come from the status after each run.

The mini's second build, with no other client running, gave no connect
errors in any run. One more try at the status during a run: a 600 MiB `/tmp`
job with `sleep 60` (`r-ddaeecc88d8693ba`) started at 18:15:32, and `allmyram
status -verbose` for it, started from a second terminal at 18:16:02, printed
the tailcat lines and answered at 18:17:00, 58 s later, after the run
finished (18:16:52). The answer was the post-run one (`state Exited`, with
usage). With `-verbose` the new contact with the runner (`peer=[Q/Opd] ...
via=direct`) shows at about 55 s. So the status during a run still blocks
until the run ends; the cause was not investigated.

## Not verified

- On the Mac mini: the status of a run while it was running (no try returned a live status: two on 3c7e7b6 and one on 2689fa5
  answered only after the run ended, and a verbose try on 3c7e7b6 was ended by
  its 40 s timeout with no answer; above); the Spanner emulator
  pair; an image whose `/etc/passwd` names uid 882; Node's `fetch` and Go.
- On the Mac mini, the probe, passwd and workspace-repository steps were run
  on 3c7e7b6 only; on 2689fa5 only the proxy steps, the all-together job and
  one more status-during-a-run try (a 600 MiB `/tmp` job) were run. (The first Mac runs had the bracketed `NO_PROXY` entries; the
  rerun without them is above.)
- An image whose `/etc/passwd` already names the runner's uid (here 986):
  none that is pullable from an allowed registry is known, and one cannot be
  pushed. Unit tests and the warden's fake-CRI server test
  (`TestCreateKeepsAnImagePasswdThatNamesTheUID`) cover keeping that entry;
  no real container did, here or on the Mac.
- Node's `fetch` and Go against the `NO_PROXY` addresses (without the
  bracketed forms, Node's `fetch` is expected to send `[::1]` to the proxy),
  and `pysocks` itself (it was installed, not used).
- On smaug, the probe, passwd and workspace-repository steps were run on
  1deaaab only; on ba2f781 only the suites, the install checks, the proxy
  steps and the all-together job were run.
- The sink, which this record did not query.
- One run of the acceptance's own failed attempt: a `pause` job could not
  reach smaug for a moment (`connect over tailcat: context deadline
  exceeded`) and was rerun.
