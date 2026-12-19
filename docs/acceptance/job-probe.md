---
search:
  exclude: true
---

# What a job left behind: smaug

These runs went from Gavin's laptop (macOS) over tailcat on 2026-12-07 (UTC
2026-12-08), with the client config `~/.config/allmyram-join/client.json`, to
smaug (Debian 13, shared with other sessions throughout). smaug ran the build
of branch `wip/probe-integration` at e1d6eb0f2fdc, version
`v0.1.2-0.20261208004443-e1d6eb0f2fdc`, and the client was built from the same
commit. Every job ran `docker.io/library/debian:stable-slim` unless noted, from
a scratch git repo. kata 7aks asked for this. The probe, the samples and the
lines below are described in
[the Linux runner reference](../reference/linux-runner.md#the-probe).

## Install

The runner had a job running, so the install waited for no `r-*` pod to be
Ready (`crictl pods`) and then ran in one command with the host checksums
taken first.

- `sudo allmyram-warden install` replaced the binaries, restarted
  `allmyram-warden`, `allmyram-runner` and `allmyram-sink`, and the egress
  self-check passed.
- The second `install` said `nothing changed: no unit restarted`; the
  warden's journal shows one start.
- `host-checksums.sh` before and after: identical (70815 lines).
- `/var/lib/allmyram/warden/workspaces/.allmyram-probe` is `-rwxr-xr-x
  allmyram-warden`, 2678944 bytes, written at the warden's start.
- Uninstall was not run.

## Jobs

(a) 600 MiB under `/tmp/.cachedir`, then `sleep 25`:

```
allmyram: run r-1ab934d7acb94868 used 633.0 MiB of memory at its peak and 1.9s of CPU time; /tmp held at most 600.0 MiB in memory, and at most 0 B sat on disk outside /workspace and pads
allmyram: run r-1ab934d7acb94868 held 600.0 MiB in /tmp (memory, counts against --memory), largest /tmp/.cachedir 600.0 MiB; a cache there belongs in a pad (see --pad)
```

`allmyram status` for it shows `"usage":{"memory_peak_bytes":663707648,
"cpu_seconds":1.936685,"discarded":{"tmp_peak_bytes":629145600,
"overlay_peak_bytes":0,"largest":[{"path":"/tmp/.cachedir","bytes":629145600,
"memory":true}]}}`.

(b) 400 MiB written to `/var/tmp/big`, then `sleep 25`:

```
allmyram: run r-14e689737a77acd3 used 28.7 MiB of memory at its peak and 1.2s of CPU time; /tmp held at most 0 B in memory, and at most 400.0 MiB sat on disk outside /workspace and pads
allmyram: run r-14e689737a77acd3 wrote 400.0 MiB to disk outside /workspace and pads, lost when it ends, largest /var 400.0 MiB; a cache there belongs in a pad (see --pad)
```

The walk names the top level of `/`, so the directory is `/var`, not
`/var/tmp/big`.

(c) `sleep 25` and nothing else: one line, no advice.

```
allmyram: run r-73f9159404a04810 used 17.6 MiB of memory at its peak and 100ms of CPU time; /tmp held at most 0 B in memory, and at most 0 B sat on disk outside /workspace and pads
```

The first probe starts at the first status poll that finds the job running,
about a second in. A job that has already exited by then is never probed,
and the figures appear only once a probe has measured the job: `echo hello`
printed only the memory and CPU part (`r-dd1a972178421c1e`).

(d) A shell-less image, `registry.k8s.io/pause:3.9` with `--entrypoint ""
-- /pause` and `--time-limit 25s`: the probe mounted in it ran and reported
totals (`/tmp held at most 0 B in memory, and at most 0 B sat on disk`).
That image writes nothing, so this shows the probe runs without a shell, not
that it measures writes there.

(e) 400 MiB in `/tmp/.cachedir`, then `sleep 300`, with `--time-limit 30s`:
the run was stopped at its time limit and still printed what was sampled
(`/tmp held at most 400.0 MiB`, largest `/tmp/.cachedir 400.0 MiB`).

(f) From `/var/lib/allmyram-sink` with this branch's `deploy/linux/sink.sql`:

```
│ r-f08d8bc90b5af283 │ TimedOut  │   400.0 │         0.0 │
│ r-73f9159404a04810 │ Completed │     0.0 │         0.0 │
│ r-14e689737a77acd3 │ Completed │     0.0 │       400.0 │
│ r-1ab934d7acb94868 │ Completed │   600.0 │         0.0 │
│ r-dd1a972178421c1e │ Completed │    NULL │        NULL │
```

(columns `tmp_peak` and `overlay_peak` in MiB; NULL where nothing was
measured, and for the runs from before the install).

## Not checked here

A Mac runner (the VM path), a `/tmp` that is part of the root filesystem (an
image with files in `/tmp`) on a real host, and a job whose image makes
`/tmp` a volume.
