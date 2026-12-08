# A job's proxy variables, accounts, workspace repository and probe: smaug

These runs went from Gavin's laptop (macOS) over tailcat on 2026-12-07 (UTC
2026-12-08), with the client config `~/.config/allmyram-join/client.json`, to
smaug (Debian 13, shared with other sessions throughout). smaug ran
`v0.1.2-0.20261208011338-1deaaab81460`, built from the head of
`wip/cluster-integration` (1deaaab), which merges five pieces of work: the job
probe (kata 7aks), both spellings of the proxy variables and `NO_PROXY`'s extra
addresses (k42d, waxm), the job's passwd and group entries (f0az), the
workspace's git repository (jmyt) and experiment 37. The client was built from
the same commit. Earlier records cover the probe alone
([What a job left behind](job-probe.md)).

## Install

The install waited until no `r-*` pod was Ready on smaug.

- `sudo allmyram-warden install` restarted the units; the egress self-check
  passed.
- The second `install` said `nothing changed: no unit restarted`, and the
  warden's journal shows one start (17:16:49) of this build.
- `host-checksums.sh` before and after: identical (70815 lines).
- Uninstall, join and invite were not run.

## The probe still works

The same three jobs as the probe's record, run together (debian:stable-slim):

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
NO_PROXY=localhost,127.0.0.1,::1,[::1],0.0.0.0,::,[::],r-0002bd7c18ced63d
http_proxy=http://10.78.0.1:3128
https_proxy=http://10.78.0.1:3128
no_proxy=localhost,127.0.0.1,::1,[::1],0.0.0.0,::,[::],r-0002bd7c18ced63d
```

Six variables, each lowercase equal to its uppercase.

A `python:3.13` job started `python3 -m http.server 8000 --bind ::` in the
background. Without any exports, curl got 200 from all three, and after
`pip install httplib2 pysocks` (through the proxy) httplib2 got 200 from the
first two:

```
http://0.0.0.0:8000/ 200
http://[::]:8000/ 200
http://[::1]:8000/ 200
http://0.0.0.0:8000/ 200      (httplib2)
http://[::]:8000/ 200         (httplib2)
```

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
(run `r-503175b8592b123a`). The runner's journal has no line for that run
beyond its submission, and none with `not-global`. A first attempt without
`depends_on` got 502 from the proxy for every try: the service was never
selected, so its name was not in `NO_PROXY` and the proxy could not resolve
it. That is how Compose selects services (a job's `depends_on` pulls them
in), not a fault.

## Accounts

`buildpack-deps:bookworm`, running `id -un; id -gn; python3 -c "import
getpass;print(getpass.getuser())"; ssh-keygen -t ed25519 -N "" -f /tmp/k &&
echo ok; grep allmyram-job /etc/passwd /etc/group`, then trying to write
`/etc/passwd`:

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

A throwaway repo of four commits on `main` plus `topic`, one more commit on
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

One `python:3.13` job on the detached repo, with a local server on `0.0.0.0`,
a 300 MiB write to `/tmp` and `sleep 25`:

```
git status: []
git diff: clean
user: allmyram-job
curl 0.0.0.0: 200
done
allmyram: run r-c618d9e40ee3731b used 392.7 MiB of memory at its peak and 5.3s of CPU time; /tmp held at most 300.0 MiB in memory, and at most 0 B sat on disk outside /workspace and pads
allmyram: run r-c618d9e40ee3731b held 300.0 MiB in /tmp (memory, counts against --memory), largest /tmp/.cachedir 300.0 MiB; a cache there belongs in a pad (see --pad)
```

## Not verified

- A Mac runner (the Lima VM), for any of the five pieces.
- An image whose `/etc/passwd` already names the runner's uid (here 986):
  none that is pullable from an allowed registry is known, and one cannot be
  pushed. The unit and integration tests cover it, not a real run here.
- Node's `fetch` and Go against the extra `NO_PROXY` addresses, and
  `pysocks` itself (it was installed, not used).
- The sink, which this record did not query.
- One run of the acceptance's own failed attempt: a `pause` job could not
  reach smaug for a moment (`connect over tailcat: context deadline
  exceeded`) and was rerun.
