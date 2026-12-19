---
search:
  exclude: true
---

## 34. What a job wrote to its own filesystem and threw away

**Result: the number exists on the host only for the root overlay, only while the job's container is
running, and the case that prompted the question was not in it.** A job's `/tmp` (and so its default
`HOME`) is a gVisor tmpfs held in the sandbox's memory, so the 1.3 GB under `/tmp/.rustup` never reached
the root overlay's file; that is why `crictl stats` showed 21.5 kB. Everything outside the workspace and
pads, whether in the overlay or in `/tmp`, disappears the moment the job's main container exits, before
the warden sees the exit. The cheap host-side figure (CRI's writable-layer size) covers the overlay
only and is up to about 10 s old. An exact total for both, and any directory names, take a statfs or a
walk inside the sandbox while the job still runs.

**Learning goal:** issue 7aks asks how the runner or warden can learn, at the end of a run, how many
bytes a job wrote to its own discarded filesystem and which directories are largest. This experiment
asks: where do those writes land (disk or memory) for a job shaped as the warden shapes it; what do the
CRI, containerd, gVisor and the host expose, at what cost and with what privilege; and when does the
figure stop being available.

**Method:** `spike/discarded_writes_pod.py` makes pods named `exp34-*` through `crictl` against
allmyram's containerd on smaug (Debian 13, kernel 6.12.118, containerd 2.4.2, runsc
`release-20261116.0`, 12 CPUs, 27 GiB shared with other agents' real jobs, `/var/lib/allmyram` on ZFS
with `compression=on`). Each pod is shaped as `internal/warden/podspec.go` shapes a job's main
container: handler `runsc`, pod-mode network, pid and ipc namespaces, `cgroup_parent`
`allmyram-jobs.slice`, all capabilities dropped, `no_new_privs`, uid and gid 986 (as experiment 33),
`HOME=/tmp`, the proxy variables, and container limits of 2 GiB and 2 CPUs. The image is
`docker.io/library/alpine:3.22`, whose `/tmp` is empty (busybox gives `dd`, `df`, `du`, `split`).
Writers go in through `crictl exec`. The probes are all things the unprivileged warden (user
`allmyram-warden`, in the group that owns containerd's socket) or a developer in that group could do,
except where a section says "needs root":

- `crictl stats -o json --id <container>`: CRI's writable-layer figure.
- The pod's cgroup, `/sys/fs/cgroup/allmyram.slice/allmyram-jobs.slice/cri-containerd-<pod id>.scope`,
  world-readable: `memory.stat` (`anon`, `file`, `shmem`).
- `df -B1 --output=used /var/lib/allmyram` on the host: the ZFS dataset's used bytes, as an independent
  check of what reached the disk. Other agents' jobs write there too, so each figure is a difference
  taken seconds apart, and noise of tens of MiB is possible.
- Inside the sandbox: `df`, `du`.

No predictions were written down before the run. Mac runner VM: not used, see "Not run".

### A. Where the writes land, and what `crictl stats` shows

One pod, `sleep infinity`, 2026-12-05. `crictl disk` is `writableLayer.usedBytes`; `crictl stats` reports
a timestamp with each sample.

| Step | `crictl disk` | Pod cgroup `memory.stat` | Host ZFS used |
|---|---|---|---|
| Baseline | 14,336 B, 4 inodes | shmem 0.5 MiB, anon 13 MiB | |
| 300 MiB of `/dev/urandom` into `/tmp/big` | still 14,336 B in the samples 0 s and 12 s later | shmem 315,224,064 B (+300 MiB) | unchanged |
| Then 300 MiB into `/var/tmp/big` (root overlay) | 14,336 B at once (the sample was stale); 314,784,768 B in the next fresh sample, 10 to 20 s later | shmem unchanged | +314,834,944 B |
| `rm /var/tmp/big`, 22 s later | 315,430,912 B back to 663,552 B | | back to within 0.8 MB |
| Pod removed | | | the 300 MiB returned (-314,834,944 B) |

Inside the sandbox, `/proc/mounts` shows `none / overlay` and `none /tmp tmpfs rw,mode=01777`; `df /tmp`
reports 14,313,964 KiB, about half the host's memory (tmpfs's default size); `df /` reports 9,007,199,254,740,988
KiB (8 EiB) and no limit.

- **`/tmp` is memory, the root overlay is disk.** The 300 MiB in `/tmp` appeared as `shmem` in the pod's
  cgroup and nowhere else. The 300 MiB in `/var/tmp` appeared on the ZFS dataset and in CRI's figure.
  `/tmp` is memory because gVisor mounts its own tmpfs on `/tmp` when the container's `/tmp` is empty
  and nothing is mounted there. From the pinned release's `runsc/boot/vfs.go`, `mountTmp`: it skips the
  tmpfs if the spec has an explicit `/tmp` mount, and skips it with the log line `Skipping internal tmpfs
  mount for "/tmp" because it's not empty` if the directory has any entry. So an image that ships files
  in `/tmp` gets a disk-backed `/tmp`; that case was not run (no image here has one).
- **The sibling experiment's two numbers are both right.** [Experiment 33](33-building-an-image-under-gvisor.md) found `/tmp` memory-backed and
  `/home/user` file-backed in one pod: that is this split. An ordinary job's `/tmp`, where `HOME` points,
  counts against the job's memory limit and not the runner's disk. Its root filesystem outside `/tmp`
  counts against the disk holding containerd's root (smaug: `/var/lib/allmyram`).
- **Why the real job showed 21.5 kB.** `crictl stats` takes `writableLayer` from the CRI's cached
  snapshot usage (containerd 2.4.2 `internal/cri/server/container_stats_list.go`, `linuxContainerMetrics`).
  A background syncer (`internal/cri/server/images/snapshots.go`) calls the overlayfs snapshotter's
  `Usage` on every active snapshot each `stats_collect_period` (default 10, seconds,
  `internal/cri/config/config_unix.go`). `Usage` walks the snapshot's upper directory and sums
  `st_blocks * 512` (`plugins/snapshots/overlay/overlay.go`, continuity's `fs.DiskUsage`). For a gVisor
  container the upper directory holds the `.gvisor.filestore.<sandbox id>` file (experiment 30), so
  everything the job wrote to the root overlay is in that sum; 21.5 kB is what an untouched overlay costs
  (14,336 B for mine). The 1.3 GB under `/tmp/.rustup` was in the sentry's tmpfs, which the snapshotter
  cannot see. On the real job's pod cgroup (read only, `r-aab9054b23eaf87f`, which I did not exec into)
  `memory.stat` showed `shmem` 4,669,820,928 B and `file` 7,615,246,336 B, and `crictl stats` showed its
  main container at 2.6 GB of memory with 21.5 kB of disk: consistent with this, not a measurement of
  that job's `/tmp`.
- **CRI's figure lags by up to a stats period and is a current value, not a peak.** Samples were stamped
  10.00 s apart; the figure after a write took one to two periods to show, and after the `rm` it fell
  back (gVisor punches the freed pages out of the file).

### B. When the figure goes away

A pod whose main container writes 300 MiB to `/var/tmp` and 200 MiB to `/tmp`, then sleeps 30 s and exits.
The pod stays up, as a job's pod does until its Stop.

| Moment | `crictl disk` | Pod cgroup | ZFS used (change from before the pod) |
|---|---|---|---|
| 15 s, running | 314,785,792 B | shmem 210,288,640 B | +314,703,872 B |
| 45 s, exited 15 s ago | 13,312 B | shmem 393,216 B | 0 |
| 60 s | 13,312 B | shmem 393,216 B | 0 |
| after `crictl stopp`, after `crictl rmp` | 13,312 B | cgroup gone | 0 |

The same with a second container (`svc`, `sleep infinity`) running in the pod, as a job's service would:
after the main container exited its writable layer read 14,336 B, the pod cgroup's `shmem` 589,824 B,
and `crictl exec <main> ...` failed with `container is in CONTAINER_EXITED state`.

**Both the overlay's file and the tmpfs's memory are freed when the main container exits**, not at the
pod's removal, so nothing at the warden's Status-after-exit or Stop can read them. The warden's Stop
removes pods first and reads the slice's cgroup afterwards; that order is fine for `memory.peak`, which the
slice keeps, and useless for these. Whatever the run reports must be sampled while the job runs. The
runner already polls Status once a second and keeps a peak per run (`internal/runner/usage.go`,
`usageBook.polled`), which is the shape that fits.

### C. The candidates

**1. The overlay's backing file on the host.** On smaug the file would be at
`/var/lib/allmyram/containerd/io.containerd.snapshotter.v1.overlayfs/snapshots/<n>/fs/.gvisor.filestore.<sandbox id>`
(experiment 30 saw this path in the Mac VM; here I could only see its effect on ZFS). That directory is
`drwx------ root`, one level above is `drwx--x--x`: the warden cannot stat it, and cannot find which
snapshot number is the job's. Needs root: not available to the warden and not worth widening, because
containerd does the same stat and offers the result (candidate 4). Total: yes for the overlay, no for
`/tmp`. Per directory: no, it is one opaque file of data pages. The file is deleted when the main
container exits (section B).

**2. What runsc reports.** From the source of `release-20261116.0`:
- `runsc events --stats` (and so the shim's `Stats`, which containerd and CRI call): `runsc/boot/events.go`
  fills pids, network, cgroup memory (`memory.current`) and CPU. No filesystem figure.
- `runsc usage --full <container id>` (`runsc/cmd/usage.go`): memory by kind, with `Tmpfs`, `PageCache`,
  `Anonymous`, `Mapped`, `System`, `Total`. `Tmpfs` is the memory held by the sentry's tmpfs mounts,
  which is `/tmp`. The overlay's file is *not* counted: `createPrivateMemoryFile` (`runsc/boot/vfs.go`)
  sets `DisableMemoryAccounting: true` for the filestore. So `usage --full` would name the memory half
  exactly, and its `Tmpfs` also holds `/dev/shm` and any other tmpfs, which the job's own processes
  fill too. It reads the sandbox's state under `--root=/run/allmyram/containerd/runsc/k8s.io`
  (root-only) and talks to the sandbox's control socket. **Needs root; not run.** The command for
  Gavin is under "Commands for Gavin".
- The metric server (`runsc-metric-server` is in the install's `gvisor-bin`): the metric names the
  sentry registers (`grep NewUint64Metric`) are file opens, reads and waits, memory events, and
  `/unimplemented_syscalls`; none is a filesystem or tmpfs size.
- Sandbox cgroup `memory.stat`, readable by the warden today. `shmem` is *all* of the sentry's memory
  file, including the job's heap: with 300 MiB already in `/tmp`, a 200 MB buffer held in memory by `dd` took `shmem`
  from 315,224,064 B to 525,176,832 B. So `shmem` is an upper bound on the `/tmp` bytes, not a
  measure. The job's `memory.peak`, which allmyram already reports, includes `/tmp` and cannot be split.

**3. Asking the sandbox from inside.** `statfs` is exact and constant-time; a walk names directories.
- `df` inside the sandbox: `/` reported `Used` equal to the overlay's pages (`statFS` in gVisor's overlay
  and tmpfs implementations: blocks used = pages the tmpfs allocated), and `/tmp` its own tmpfs's pages.
  300 MiB in `/var/tmp` read 307,200 KiB on `/`; 200 MiB in `/tmp` read 204,800 KiB on `/tmp`; 20,000
  files of 4,001 B read 80,000 KiB. Files below a page cost a whole 4 KiB page: 100,000 files of 1 KiB
  read 390,628 KiB on `/` against 97,657 KiB from `du` (apparent size). Round trip through `crictl exec`:
  0.1 s.
- `du` over 100,000 files of 1 KiB: 0.77 s on the overlay, 0.52 s on tmpfs (busybox, uid 986, the
  sandbox's own metadata in memory), 1.4 s over a host directory mounted at `/tmp`. `du -k -d1` for the
  top-level split: 0.6 s. Creating those 100,000 files took 6.0 s on the overlay, 3.4 s on tmpfs and
  10 s on the host mount, so a walk is cheap next to the work that made the files. A walk costs time
  proportional to the file count; 100,000 is one rustup plus a toolchain's registry.
- This needs a binary in the container. The job's image may have no `df` or `du`, so the warden would
  mount a small static program read-only, as it already mounts the hosts file (experiment 27). I ran
  the idea with a copy of alpine's `busybox` (not checked whether it is static; alpine supplies musl)
  mounted read-only at `/probe` from my home directory: `crictl exec <main> /probe/busybox df ...` and
  `du` worked as uid 986 while the main container ran. That is a mounted host binary run through
  `exec`, not a probe program of our own: no such program exists or was written. It must run before the main container exits (section B), and the
  job sees the exec as a process in its pid namespace for as long as it runs.
- Privilege: none beyond what `ExecSync` already needs (the warden's healthcheck uses it).

**4. containerd's snapshotter usage, through the CRI.** That is the `crictl stats` figure of section A.
- Total: for the overlay only, `st_blocks * 512` of the filestore, so apparent bytes on a host that
  doesn't compress. On smaug's ZFS with `compression=on` (ratio 2.06 for the dataset) it under-reports
  compressible data badly: 20,000 files of 4,001 `x` bytes (80,000 KiB inside) read 522,240 B in CRI
  and moved ZFS by 917,504 B. Incompressible data tracks within a few per cent: 300 MiB random read
  314,784,768 B (+0.07%). Page padding compresses too: 100,000 files of 1 KiB read 89,946,112 B in CRI
  against 97.6 MiB of file data and 390,628 KiB of pages inside.
- Per directory: no. The CRI field also holds an inode count: 4, whatever was written, because the
  upper directory holds one file.
- Cost: `crictl stats --id` took 0.03 s, three runs. The syncer walks every active snapshot's upper
  directory each period, which for gVisor containers is a handful of directory entries, whatever the job
  wrote. Lag: one `stats_collect_period`, 10 s by default, from `[plugins.'io.containerd.cri.v1.images']`
  (`stats_collect_period`, an integer in seconds, so 1 is the shortest); I did not change it.
- Privilege: CRI `ContainerStats` on the socket the warden already holds. `internal/cri` has no
  `ContainerStats` call today.
- A job that deletes what it wrote shows the *current* bytes (the file shrinks), so the warden has to
  keep the maximum over its polls.

**5. A host directory under the warden's control for `HOME` (found while looking; not in the brief).**
If `/tmp` were a per-run host directory mounted into the job, as the workspace and pads are, the warden
could measure it on the host. The writes then count against a disk the free-space floor can see (kata xtb5)
and no longer against the job's memory. Measured with my own directory mounted at `/tmp` of a pod:
300 MiB and 100,000 small files written inside; `du -sk` on the host 0.19 s for 783,360 KiB; `du -k -d1`
names the directories at once; the files are owned by uid 986 and world-readable, so my user could read
them. The costs are real: creating the 100,000 files took 10 s, against 3.4 s on tmpfs; in-sandbox `du`
was 1.4 s against 0.5 s. This changes what `/tmp` is for every job and is a design call, not a
measurement mechanism; I did not try it under the warden's own mount code, and my own user could not delete the files
the job made there (owned by uid 986); I removed them with `rm` from inside a sandbox as uid 986. How
the warden would clean such a directory was not examined. It is listed for Gavin to weigh, not recommended.

### Comparison

| Candidate | Total | Per directory | Cost at run end | Privilege | Mac VM |
|---|---|---|---|---|---|
| 1. filestore on the host | overlay only | no | none: the file is gone at exit | root, and the snapshot path is unknown | same file layout (experiment 30); not run |
| 2. `runsc usage --full` | `/tmp` and other tmpfs only | no | gone at exit | root | not run |
| 2. cgroup `shmem` | upper bound for `/tmp` plus heap | no | readable at exit but already freed | none (today) | cgroup the same |
| 3. `df`, `du` in the sandbox | exact, both | `du` yes | 0.1 s (`df`), 0.5 to 1 s (`du`, 100,000 files), while the job runs | `ExecSync`, plus a mounted binary | not run |
| 4. CRI writable layer | overlay only, host-dependent | no | 0.03 s; up to 10 s stale; gone at exit | the warden's CRI socket | not run |
| 5. host-backed `/tmp` | exact for `/tmp` only; the overlay still needs 3 or 4 | yes, for `/tmp`, on the host | `du` on the host, 0.19 s | the warden's own | not run |

### What we learned

- The root overlay is on the disk, `/tmp` is in memory, and the user's `/tmp/.rustup` case lives in the
  second. A report that reads only the CRI's writable layer would have said "0 bytes" for that job.
- Nothing about a job's discarded files survives its main container's exit. The report has to be sampled
  during the run. The 1 s Status poll is fine for that; the cheap figures change at most once a stats
  period.
- The cheap host-side figure (candidate 4) needs no new privilege and can be trusted for incompressible
  data on a host that doesn't compress. It cannot say anything about `/tmp` and it lags.
- The exact figures, and the directory names, come from inside the sandbox: `statfs` on `/` and `/tmp`
  costs a 0.1 s exec, a walk under a second for 100,000 files.

### What it changes: recommended mechanism

Sample during the run, in the warden's Status, and keep the peak in the runner beside `memory.peak`:

1. Every Status poll, read CRI `ContainerStats` of the main container for `writable_layer.used_bytes`
   (0.03 s, no privilege change) and the cgroup's `memory.current`; both are already or nearly in hand.
2. When either is large (a threshold such as 256 MiB is a guess for Gavin to set) and the last probe is
   more than about 15 s old, run one probe in the main container through `ExecSync`: `statfs` on `/`,
   `/tmp` and any other tmpfs, then a bounded walk (depth 2, top few directories by size, a cap on files
   or time). The probe is a small static program the warden mounts read-only into the job's container,
   not a wrapper around the job's command: the job's command line and pid 1 stay as the user wrote them.
3. The runner keeps the largest probe result and CRI figure per run and puts them in the end report,
   next to the memory peak, so the client can say "this job wrote 1.3 GB to `/tmp` (memory) and 80 MB to
   the root filesystem (disk); the largest directories were ...".

If Gavin would rather not run probes, steps 1 alone gives the overlay's figure for free and cannot give
`/tmp`'s; the report would then name `memory.peak` as the only hint for `/tmp`. Candidate 5 is the
alternative that makes both measurable from outside the sandbox at the price of the `/tmp` semantics.

**For Gavin:** a job that writes everything in its last seconds, or runs shorter than a poll, is
invisible to any sampled figure; and a job's `/tmp` is memory counted against its limit, so a 1.3 GB
cache there is also 1.3 GB of the run's memory (xtb5's floor covers the overlay's disk side only
through allmyram's data directory).

### Commands for Gavin (needs root; not run)

- The memory half, exact: with a pod holding data in `/tmp` and `/var/tmp`
  (`python3 spike/discarded_writes_pod.py up x --sh 'dd if=/dev/urandom of=/tmp/a bs=1M count=200; dd if=/dev/urandom of=/var/tmp/b bs=1M count=300; sleep 600'`
  on smaug), find the container id with `crictl ps` and run
  `sudo /var/lib/allmyram/bin/2c627f96dd4b/runsc --root=/run/allmyram/containerd/runsc/k8s.io usage --full <container id>`
  and the same with `events --stats`. Expected from the source: `Tmpfs` near 200 MiB and not 500 MiB.
  The binary path is the install's, from `systemctl cat allmyram-containerd`; `--root` is the value
  runsc's own processes run with (`ps`).
- The file itself: `sudo ls -ls /var/lib/allmyram/containerd/io.containerd.snapshotter.v1.overlayfs/snapshots/*/fs/.gvisor.filestore.*`
  while that pod runs, to see the allocated blocks the CRI's figure is made of.

### Not run, and unknown

- **The Mac runner's VM.** The warden, containerd, runsc and the CRI figure are the same stack there, so
  candidates 3 and 4 should work; nothing was run on the Mac mini or in the VM (brief). The VM's disk is
  ext4 or XFS, so the compression under-reporting seen on smaug's ZFS should not occur; not checked.
- **Candidate 2 (`runsc usage --full`, `events`) and candidate 1 as root.**
- **An image whose `/tmp` is not empty** (disk-backed `/tmp`): from the source only.
- **A probe program of our own**, its `exec` as the job's uid in a real job image with no `df`, and
  any effect of the probe on a job's process list or CPU cap; only a mounted busybox was tried.
- **The effect of a shorter `stats_collect_period`** on containerd's cost (one active snapshot per pod).
- **Whether the main container exit frees the file and memory identically in a pod with the job's own
  services** (a `sleep` sidecar was tried; Postgres and the emulator were not).
- **Why `docker.io/library/debian:trixie-slim` would not start here.** `crictl images` lists it and
  `crictl pull` says it is up to date, yet `CreateContainer` answers `failed to resolve image ...: not
  found` (every time, tag or image id). Alpine started. Not investigated; it is why the experiment used
  alpine, and the warden's own start path may differ (it calls `EnsureImage`).
- **A job's file count above 100,000, and `du`-style per-directory output size** for a real tree.

### Cleanup

Pods `exp34-a` to `exp34-e` and `exp34-p` and their containers were removed with
`spike/discarded_writes_pod.py` (`cleanup` lists none left); `crictl pods`, `crictl ps -a` and
`crictl images` have no entry containing `exp34`, and `crictl images -q` is identical (13 images) to the
list taken before the first pod. The image `alpine:3.22` was already on the host and was not removed; a
pull of `debian:trixie-slim` found it up to date. My scratch directories on smaug (`~/exp34`) were
removed. The other pods on the host were not touched; `crictl stats` and `inspect`-style reads of them
(and the cgroup files of one) were the only access.
