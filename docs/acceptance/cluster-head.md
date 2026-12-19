---
search:
  exclude: true
---

# The head of `wip/cluster-integration` on smaug and onyx

These runs went from Gavin's laptop (macOS) over tailcat on 2026-12-07 (UTC
2026-12-08), with the client config `~/.config/allmyram-join/client.json`, to
smaug (Debian 13, ZFS) and onyx (Bazzite, btrfs). Nothing else used either
host. The record is separate from [A job's environment](job-environment.md)
because most of what it covers (the host-tools check, the `/tmp` rule for an
image's `VOLUME`, telemetry after an upgrade, the test recipes) is not about
what a job sees.

Both hosts ran `v0.1.2-0.20261208031953-1b19cfbe6d95` (1b19cfb) before. Both
run `v0.1.2-0.20261208055246-82bbd9bdc67f` now, built from 82bbd9b, the head
of `origin/wip/cluster-integration`, in a clean worktree with `just
build-linux`; the client is the same commit, built with `go build
./cmd/allmyram`. Since 1b19cfb the branch gained: `/tmp` counts as memory only
when it is a tmpfs; the host-tools check at install and at runner start, with
`PATH` in the runner's unit; telemetry retrying its buffer; certificate
renewal from the runner commands; Mac image-cache pruning; `just test-hoard`;
and test-only changes. None of that had run on an installed runner before.

To put the old build back: rebuild 1b19cfb (`git worktree add` of it and
`just build-linux`), copy the two binaries to `~/allmyram-plan/` on the
host, check there that both `~/allmyram-plan/allmyram version` and
`~/allmyram-plan/allmyram-warden version` say `1b19cfbe6d95` (they are Linux
binaries, so not on the laptop), and only then run `sudo
~/allmyram-plan/allmyram-warden install` (the only sudo grant that installs). The old binaries are not kept on the hosts any more. For the
record, the originals had sha256 `7de9267c...` (`allmyram`) and `1c135c61...`
(`allmyram-warden`); `build-linux` has no `-trimpath` for them, so a rebuild
in another checkout may differ in bytes.

## Install

The sudo grant on both hosts is `NOPASSWD` for
`~/allmyram-plan/allmyram-warden`, `crictl` and `host-checksums.sh` there,
`/usr/local/bin/allmyram-warden`, read-only `systemctl` verbs,
`systemctl start|stop|restart allmyram-*` and `journalctl` (onyx adds
`ausearch`, `nft list` and a spike script). Everything else needs a password.
The two binaries were copied to `~/allmyram-plan/` on each host and run from
there; no `r-*` pod was running; no flags.

smaug: `sudo ~/allmyram-plan/allmyram-warden install`

```
wrote /etc/systemd/system/allmyram-runner.service
allmyram-sink runs /usr/local/bin/allmyram too, which changed since it started: restarting it
restarted: allmyram-warden allmyram-runner allmyram-sink
... egress self-check: ten checks, all ✓
allmyram v0.1.2-0.20261208055246-82bbd9bdc67f
egress self-check: passed
```

(The sink service runs the same binary, so it restarted too. Its own
installation was not touched.)

- `allmyram version` shows `82bbd9bdc67f...`, `commit 82bbd9bd...`.
- `systemctl cat allmyram-runner` has `Environment=PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin`
  (it had no `PATH` line before).
- The runner's journal has no `host tools:` line.
- The second install said `nothing changed: no unit restarted`; the warden's
  journal has one start (21:54:37) of the new build.
- `host-checksums.sh` before and after the two installs: identical (70815 lines).
- `install.json` is unchanged (`runner.name` smaug, `gpu` auto, and the sink).

onyx: the same. `restarted: allmyram-warden allmyram-runner`, `allmyram-containerd
runs as system_u:system_r:container_runtime_t:s0`, self-check passed, the unit
has the same `PATH` line, no `host tools:` line, the second install changed
nothing, one warden start (21:55:21), and `host-checksums.sh` was identical
(6 lines). `install.json` kept `"gpu": "auto"` (install ran without `--gpu`).

No WARN or ERROR line, and no `host tools` line, is in either host's runner or
warden journal over the 40 minutes that followed, which include every run and
suite below.

## Smoke

A `debian:stable-slim` job running `echo hello from RUNNER` printed it on both
(smaug `r-6e2e6748fd466624`, onyx `r-772ce4aa8f215614`).

The all-together job (a `python:3.13` job on a detached repo with an uncommitted
change: a server on `0.0.0.0`, a 300 MiB write to `/tmp`, `sleep 25`):

```
git status: []
git diff: clean
user: allmyram-job
curl 0.0.0.0: 200
done
```

with, on smaug, `allmyram: run r-b09554f72ab2e61f used 399.3 MiB of memory at its peak and 5.2s of CPU time; /tmp held at most 300.0 MiB in memory, and at most 0 B sat on disk outside /workspace and pads` and `held 300.0 MiB in /tmp (memory, counts against --memory); a cache there belongs in a pad (see --pad)`; and on onyx `r-0f9ce24745fa2de4`, 402.8 MiB peak, the same `/tmp` lines.

## `/tmp` and an image's `VOLUME`

`docker.io/yurak/spring` (an Alpine image; its config's `Volumes` is `/tmp`;
found by reading Docker Hub's registry API with `curl`, with no Docker
daemon, over about 800 public images, of which four user images declared
`/tmp` and no official image did) mounts `/tmp` from the host through gVisor's
gofer (`none /tmp 9p ...`, `df` shows the host's 2.7T). The same job on that
image and on `alpine:3.22`: `dd` 400 MiB into `/tmp/big`, `sleep 25`.

smaug, `yurak/spring` (`r-14ecf56dc9adf8bb`), no second line and no warning:

```
allmyram: run r-14ecf56dc9adf8bb used 18.2 MiB of memory at its peak and 300ms of CPU time; /tmp held at most 0 B in memory, and at most 0 B sat on disk outside /workspace and pads
```

smaug, `alpine:3.22` (`r-fe5710e6f61158fc`), where `/tmp` is memory:

```
allmyram: run r-fe5710e6f61158fc used 422.2 MiB of memory at its peak and 600ms of CPU time; /tmp held at most 400.0 MiB in memory, and at most 0 B sat on disk outside /workspace and pads
allmyram: run r-fe5710e6f61158fc held 400.0 MiB in /tmp (memory, counts against --memory); a cache there belongs in a pad (see --pad)
```

onyx (15 s sleep): `yurak/spring` printed `used 421.4 MiB of memory ... /tmp held at most 0 B in memory`
(no warning; the same twice, `r-c04e574d48ac8839`, `r-fcf7a7c226677bae`); `alpine` `used 427.4
MiB ... /tmp held at most 400.0 MiB in memory` and the warning.

The `VOLUME` job's memory peak differs between hosts: 18.2 MiB on smaug and
421.4 MiB on onyx (twice), with `/tmp` reported as 0 B in memory both times.
The probe counts only the `/tmp` tmpfs and the root overlay, and a `VOLUME`
is a separate mount, so a write to it appears in neither figure, as the
[Linux runner reference](../reference/linux-runner.md) says. onyx's
`/var/lib/allmyram` is btrfs and smaug's is ZFS. This run did not measure what
the 421 MiB is. Page cache of the volume's file charged to the pod's cgroup on
btrfs and not on ZFS would fit it, and the Mac mini's 455 MiB for a 400 MiB
disk write in [A job's environment](job-environment.md), but that is a guess.
If it is so, a job writing to a `VOLUME` can use `--memory` on some hosts
while the line says `/tmp` held nothing in memory.

The sink has these runs: `run_ends` shows `tmp_peak` 419430400 for the two
alpine runs and 0 (smaug) for the `VOLUME` run.

## `status` of a running job

On smaug, a 600 MiB `/tmp` job with `sleep 90` (`r-f70b5c74ee9db9c6`),
`allmyram status` about 20 s in answered in 0.135 s:

```
{"run_id":"r-f70b5c74ee9db9c6","state":"Running","exit_code":0,"reason":"","created":"2026-12-08T06:04:22.926837717Z","usage":{"memory_peak_bytes":653021184,"cpu_seconds":0.723122,"discarded":{"tmp_peak_bytes":629145600,"overlay_peak_bytes":0}}}
```

After the run the same call gave `state: Exited` with `memory_peak_bytes`
654303232 and the same `/tmp` peak. There is no `largest` list: the file was
written straight into `/tmp` (`/tmp/big`), so there was no directory to name.
Not repeated on onyx.

## Telemetry

Read as in [Metrics and the sink](metrics-and-sink.md#reading-the-data), on
smaug as a member of `allmyram-sink`, read-only, with `deploy/linux/sink.sql`:
`from runners` at 22:06 showed smaug's last heartbeat 1 s before with `uptime_s`
720 (the restart at 21:54), onyx's 17 s before with 660, the Mac mini's 7 s
before, and the stale `bazzite` row from 2026-12-04. `run_ends` has a row for
every run above, with `reason Completed`, `memory_peak`, `tmp_peak` and
`overlay_peak`; for example `r-f70b5c74ee9db9c6` has `memory_peak` 654303232 and `tmp_peak`
629145600. The sink's service was restarted by the install (above); its data
kept arriving.

## `just test-hoard smaug`

`ALLMYRAM_CLIENT` the built client and `ALLMYRAM_CONFIG` the join config: exit
0 in 1 min 32 s, 40 packages `ok`, no `FAIL`. The job's own line: `used 1.3 GiB
of memory at its peak and 2m39.7s of CPU time; /tmp held at most 628.0 KiB in
memory`.

## Suites

On the head (82bbd9b), all with exit 0 and no `FAIL`:

- `just test`, `just vet`, `just license-check`, `just docs-build`.
- `just test-linux-unit smaug` for `./internal/warden`, `./internal/runner`,
  `./internal/probe`, `./internal/snapshot`, `./internal/hostinstall` and
  `./internal/preflight`.
- `just test-linux smaug ./internal/warden allmyram-warden` and
  `just test-linux smaug ./internal/runner allmyram-runner`. The runner's run
  skipped two subtests, `TestJobThatChangesItsWorkspaceStillEnds/chgrp` and
  `TestJobThatChangesItsPadStillEnds/chgrp`: "this user is in only one group,
  so a job's chgrp can't be imitated" (the test user was `allmyram-runner`;
  its groups were not listed).

## Not verified

- The host-tools refusal on an installed runner (kata ay7n's steps): a
  stand-in `git` first on the runner's `PATH` needs a file in
  `/usr/local/bin`, which is `root:staff` and not writable by Gavin's user on
  smaug (on onyx `/usr/local` links to `/var/usrlocal`, and its `bin` is
  `root:root` 0755); the sudo grant has no command to write it. Install's
  refusal and the runner's wait, exit and systemd restart were not run; only the
  unit tests and the healthy path (no `host tools:` line, install passes)
  were.
- The `.git` limit with the two-figure message on a real run: the runner's
  `runner.json` is `root:allmyram-runner 0640`, so `max_workspace_bytes` was
  not read (the default is 8 GiB), and no limit can be set without changing
  the host's configuration. Tests only.
- `status` of a running job on onyx; the `VOLUME /tmp` image on a host with a
  different gVisor filesystem than the two here.
- The cause of the memory peak of a `VOLUME /tmp` job on onyx.
- Telemetry retrying its buffer (no sink outage was made), certificate renewal
  from the runner commands, Mac image-cache pruning, and the Mac mini: none was
  run. The Mac mini was not touched.
- `just test-gpu onyx` (known to fail, kata 64my) was not run.
