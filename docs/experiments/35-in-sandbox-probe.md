---
search:
  exclude: true
---

## 35. A probe program that walks a job's discarded filesystem from inside

**Result: works, and cheap enough to run on every poll.** `allmyram-probe`, a static Go program of
the standard library alone (2.7 MB stripped), runs in a job-shaped gVisor pod as the job's uid with no
capabilities, adds 3 ms to a bare `crictl exec`, walks 100,000 files in 0.7 to 0.9 s (15 to 20% slower
than busybox `du`), and holds about 28 MB of memory whether the tree has 100,000 or 1,000,000 entries.
Mount boundaries are detected by comparing `st_dev` with the root's, which gVisor makes work: `/tmp`,
`/proc`, `/sys`, `/dev`, a host-mounted workspace and a host-mounted pad each have a device number of
their own, so none is counted under `/`. One result changes the report: under gVisor a tmpfs file's
`st_blocks` is its size rounded to 512 bytes, not the 4 KiB page it occupies, so a walk undercounts
files smaller than a page against `statfs`, which is exact (by 4x for the 1 KiB files tested). The report should quote `statfs` for the
total and the walk for names.

**Learning goal:** [experiment 34](34-what-a-job-wrote-and-threw-away.md) found that a job's
`/tmp` is memory and its root overlay is disk, that both are freed when the main container exits, and
that only a `statfs` or a walk inside the sandbox sees both and can name directories. Issue 7aks
decided on a probe program of our own for that, so it can do what a stock tool would not (a walk capped
in time and entries) and become the place for later in-container measurements. This experiment asks:
does such a program run in a job-shaped pod; what does it cost to start and to walk, and how much
memory does it hold; how does it tell its root's own files from other mounts under gVisor; how close
are its sizes to the known data; and do its caps cut a walk short as they should.

**Method:** the program is `cmd/allmyram-probe` (a thin wrapper) over `internal/probe`. Its unit tests
use real temporary trees (hard links, an unreadable directory, a 150-level tree, the caps, mount
points) and ran on the Mac and on smaug as an unprivileged user. The gVisor runs are on smaug (Debian
13, 12 CPUs, containerd 2.4.2, runsc `release-20261116.0`, shared with another agent's live jobs), in
pods named `exp35-*` made by `spike/probe_pod.py` (experiment 34's pod driver with the prefix changed,
`--image-command` and `--argv` added). Each pod is shaped as `internal/warden/podspec.go` shapes a
job's main container: handler `runsc`, pod-mode namespaces, all capabilities dropped, `no_new_privs`,
uid and gid 986, `HOME=/tmp`, 2 GiB and 2 CPUs (3 GiB for the million-file tree). The probe, cross-built
with `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w'`, was mounted read-only
as a single file at `/allmyram-probe`, and run with `crictl exec`, so as a process in the job's pid
namespace. Two host directories played a workspace (20 MB) and a pad (50 MB). Wall times for `exec`
come from `spike/probe_exec_time.py`: `sudo`, `crictl`, the shim, the sandbox's exec and the process,
30 runs each. Walk times are the probe's own `elapsed_ms`, and the `du` times are the wall clock of
`crictl exec du -sk`, which includes about 40 ms of `exec`.

### The program

```
allmyram-probe walk [flags] [ROOT...]    default roots: / and /tmp
allmyram-probe help
  -max-time duration     stop each root's walk after this long (default 5s; 0 for no limit)
  -max-entries uint      stop each root's walk after this many entries (default 2000000; 0 for none)
  -top int               how many largest directories to name per root (default 10)
  -depth int             cut the tree into pieces this many levels below the root (default 1)
```

Flags go before the roots. Output is one JSON object on stdout; usage mistakes and unreadable roots
are on stderr. Exit 0 for a complete or truncated walk, with or without unreadable entries; 1 when a
root could not be measured (the JSON still reports the others); 2 for a usage mistake. A real run on a
pod holding a 100 MiB file in `/tmp` with three more names (one in `/tmp/other`) and another 100 MiB file in `/var/tmp` with one more:

```json
{"roots":[{"path":"/tmp","filesystem":{"total_bytes":14657499136,"used_bytes":104857600,"free_bytes":14552641536,"available_bytes":14552641536},"walk":{"allocated_bytes":104857600,"entries":6,"errors":0,"truncated":false,"mounts_skipped":0,"largest":[{"path":"/tmp/other","allocated_bytes":0,"entries":2}],"elapsed_ms":0.401}},{"path":"/var/tmp","filesystem":{"total_bytes":9223372036854771712,"used_bytes":104857600,"free_bytes":9223372036854771712,"available_bytes":9223372036854771712},"walk":{"allocated_bytes":104857600,"entries":3,"errors":0,"truncated":false,"mounts_skipped":0,"largest":null,"elapsed_ms":0.236}}],"probe_peak_rss_bytes":14110720}
```

That run used `-depth 2`; the pieces are explained next. When a cap stops a walk the root's `walk` has `"truncated":true` and
`"truncated_by":"time"` or `"entries"`, and every figure for it is a lower bound.

**Which directories are named.** The tree is cut into pieces and the biggest are listed. With `-depth 1`
(the default) a piece is a directory directly under the root with everything below it, so on `/tmp`
the report names `/tmp/.rustup` and not `/tmp` (which is the whole walk) or `/tmp/.rustup/toolchains/stable/lib`
(one leaf of it). With `-depth 2` a directory above the cut counts only the files directly in it and
the pieces below name the rest, so pieces never overlap and a directory holding 100,000 files and no
subdirectories is still named. Files directly in the root belong to no piece. When a file is hard-linked
into two pieces it counts toward the first one the walk reaches, as `du` does. The rule keeps its
memory bounded by a limit on named directories (50,000, not a flag): past it, the totals stay exact
and `largest_incomplete` is set.

**Memory.** The walk keeps a stack of directories still to read, the totals for named directories, and
a table of hard-linked inodes (at most 1,048,576; past it `hard_links_incomplete` is set and linked
data may count more than once). Names are read 1,024 at a time. Nothing grows with the number of
files. The probe reports its own resident memory in `probe_peak_rss_bytes`: `VmHWM` where
`/proc/self/status` has it, and `VmRSS` under gVisor, which has no `VmHWM`. `VmRSS` is the size at the
end, not a peak, though a Go program keeps its heap, so the two are close.

### Results under gVisor

**Mount boundaries.** `stat -c %d` in the pod: `/` and `/var/tmp` 40, `/tmp` 64, `/pad` 44,
`/workspace` 52, `/proc` 46, `/sys` 41, `/dev` 42, `/dev/shm` 24. `/var/tmp` is in the root overlay and
shares its number. A walk of `/` skipped exactly `/tmp`, `/sys`, `/proc`, `/dev`, `/workspace` and `/pad`
(`mounts_skipped` 6, with their paths listed in `mounts_skipped_paths`, up to 32), and neither the 70 MB
of host files nor the 417 MB in `/tmp` was in its 428,244,992 bytes (`/var/tmp`'s 417 MB, the image's files and the mounted probe). `/proc/mounts` lists these as `9p`
(the workspace, pad and probe file), `tmpfs`, `proc` and `sysfs`, so the check does not depend on the
filesystem type. A directory whose device number differs from the root's is skipped. Only directories are
compared, and that is deliberate. A first version compared every entry, and in a fresh alpine pod it
treated 428 entries as mounts, among them `/lib/libc.musl-x86_64.so.1` and `/etc/alpine-release`:
under gVisor a file from the image's read-only layer reports a device number other than the one
its directory (and `/`) report, so only directories are a reliable test. The cost is that a file
mounted over a path (the probe at `/allmyram-probe`, `/etc/hosts`, `/etc/resolv.conf`) is not
recognised and its size is in the walk's total for `/`; the probe's 2.7 MB is one such file.
Not tested: two host directories that gVisor would give one device number, and the Mac VM's mounts.

**Start-up.** `crictl exec` of alpine's `/bin/true`: median 36 ms (min 35, max 38; a second run 37 and
39). Of `allmyram-probe walk /tmp` on an empty `/tmp`: median 39 ms (37 to 41; a second run 39,
37 to 42). So the probe costs about 3 ms over the cheapest process. In the Spanner emulator image,
with its server running (no `/bin/true` there): median 50 ms (45 to 103).

**A tree of known data.** `/tmp` (tmpfs) and `/var/tmp` (root overlay) each held a 300 MiB file of
random bytes and 100,000 files of 1,024 random bytes (`split -b 1024`), as uid 986:

| What | `/tmp` | `/var/tmp` |
|---|---|---|
| Probe `allocated_bytes` | 416,972,800 | 416,972,800 |
| Expected from file sizes (314,572,800 + 102,400,000) | 416,972,800 | 416,972,800 |
| `du -sk` (busybox) | 407,200 KiB (416,972,800 B) | 407,200 KiB |
| `statfs` `used_bytes` | 724,172,800 | 724,172,800 |
| Expected pages (314,572,800 + 100,000 x 4,096) | 724,172,800 | 724,172,800 |
| Probe walk time, three runs | 728, 770, 756 ms | 895, 911, 901 ms |
| `du -sk` wall time, three runs | 0.6, 0.7, 0.7 s | 0.8, 0.8, 0.8 s |
| Entries | 100,003 | 100,003 |

(`statfs` on `/` read the same 724,172,800 because the overlay's used figure is the pages written to
it: the 300 MiB and 100,000 files in `/var/tmp`; `/tmp` is a separate tmpfs with the same data.)
`st_blocks` gives each 1 KiB file 1,024 bytes where the sandbox holds a 4 KiB page, so the walk and
`du` agree with each other and are 307 MB below `statfs`, the figure experiment 34 matched to the
sandbox's memory and the disk. Page rounding would make the walk match here but not on a host
filesystem, where `st_blocks` is the allocation; the probe does not round. A walk of `/` over the same
pod took 896 ms for 100,521 entries (428,244,992 bytes: the 417 MB of `/var/tmp` plus the image's
files, which sit in the read-only layer and are not discarded writes), with one error, `/root`
(mode 700, root's). `largest` named `/var` (416,980,992) first and `/usr` (6,610,432) second.

**Hard links.** A 100 MiB file with three more names, one in another directory, counted
104,857,600 bytes once, the same as `statfs` and `du`. The directory holding the later link reports
0 bytes, because the file counted toward the first piece to reach it.

**Memory and large trees.** 1,000,000 empty files in 100 directories on the overlay: a full walk
(no caps) took 7.74, 7.11 and 7.32 s and reported 1,000,102 entries with `probe_peak_rss_bytes` of
27.8, 23.4 and 28.9 MB. The 100,000-file walk reported 28.5 MB. With the default caps the same walk
stopped at 5,000.07 ms with 679,266 entries and `"truncated_by":"time"`, exit 0. Entries per second
under gVisor are about 136,000 here, so the 5 s default binds long before the 2,000,000 entries one.

**The caps.** On `/var/tmp` (about 100,000 entries): `-max-entries 50000` stopped at 50,000 entries
in 411 ms, truncated by entries, with `/var/tmp/small` at 49,998 entries and 51 MB where the full figure
is 100,001 and 102 MB: the partial figures are real lower bounds. `-max-time 100ms` stopped at
100.078 ms with 9,296 entries, truncated by time. The walk is depth-first, so a truncated walk has
covered whole subtrees rather than a little of each, and the largest directory in a truncated report
may not be the largest on disk.

**An image with no shell.** Running `/bin/sh -c true` as the main command in the Spanner emulator
image (`gcr.io/cloud-spanner-emulator/emulator:1.5.56`, already on smaug) failed with `failed to load
/bin/sh: no such file or directory`. The probe, mounted into a pod of that image and run with
`crictl exec` while the emulator ran, walked `/tmp` correctly as uid 986 (median 50 ms; 16.7 MB
resident). The same image has Debian's glibc, so this shows no shell and not no libc. Pods of
`registry.k8s.io/pause` (3.9 and 3.10) and `gcr.io/distroless/static:nonroot`, the two images I
expected to have neither, never started: `crictl create` answered `failed to resolve image
"...": not found` right after `crictl pull` had listed them in `crictl images`, the same failure experiment 34
saw with `debian:trixie-slim`. The images that created containers were `alpine` (3.20, 3.22), `python:3.13-alpine`
and the emulator image. I could not find the cause without root
and did not look further. That the probe needs no libc comes from `file` (statically linked) and from
`CGO_ENABLED=0`, not from a run in a libc-free root.

### What the integration will need

- A fixed mount path in the main container, read-only, one file, as the hosts file is mounted
  (`internal/warden/podspec.go`). `/allmyram-probe` worked on every image tried; the final path is a
  decision. The host file must be readable and executable by the job's uid (986 here) and sit outside
  any directory the uid cannot enter; mine was under `/home/gavin` and was mode 755.
- A build and a place on each host. The warden carries its payload from `just build-linux`, the Mac
  VM image from `just build-darwin` (`deploy/payload/linux-arm64`), and `internal/hostinstall` writes
  files to the host: the probe must be built for linux/amd64 and linux/arm64, put in each, installed
  where containerd's bind mount can read it, and removed by uninstall. None of it is done.
- A call in the warden through `ExecSync` (`internal/cri/client.go`) with a timeout above the probe's
  `-max-time` plus start-up, run only while the main container is running (it fails with
  `container is in CONTAINER_EXITED state` after, experiment 34).
- Sampling policy: thresholds from CRI's writable-layer figure and the pod's memory; no more than one
  probe at a time; an interval. A probe costs 40 ms to start and up to `-max-time` of one core of the
  job's CPU quota, and appears in the job's process list while it runs.
- What to quote: `filesystem.used_bytes` as the total for `/` and `/tmp` (exact, constant time) and
  `largest` for names, and the peak of each over the run, since the figures fall when the job deletes files.
- Mac VM: not run. The same warden, containerd and runsc stack should behave alike; `st_dev` per mount
  on that VM's disk and mounts was not checked.
- A version check between the warden and the probe binary is not built; the probe has no `version`
  subcommand yet.

### Not run, and unknown

- **The Mac runner's VM, onyx and a real job** (brief): none used; the probe never ran under the warden.
- **A libc-free image.** See above.
- **Faster walks.** Each entry is an `lstat` of its full path. `openat`-relative stats (`syscall.Fstatat`,
  Linux only) might close the 15 to 20% gap to busybox `du`, and would be a Linux-only file; not tried.
- **Trees deeper than `PATH_MAX`.** A path beyond 4,096 bytes fails its `lstat` and is counted as an
  error. The unit test uses 150 levels. Not run under gVisor.
- **ZFS compression and the host's disk.** The walk reports allocated sizes inside the sandbox; what
  the overlay file costs the host (experiment 34: compressible data costs less) was not compared.
- **The probe's effect on the job's process list or its processes' signals**: it ran as a visible
  process for under a second. Not examined.
- **Time cap overrun.** The clock is read before each name and each directory, so a stall inside one
  `getdents` or `lstat` on a slow mount is not interrupted. Not provoked.

### Cleanup

Pods `exp35-a`, `-b`, `-e`, `-h` (and `-c`, `-o`, `-t`, which failed or were one-shots) are removed
with their containers; `crictl pods` and `ps -a` now list only another agent's `r-` pod. The images I
pulled (`registry.k8s.io/pause:3.9` and `3.10`, `gcr.io/distroless/static:nonroot`) are removed with
`crictl rmi`; `crictl images` lists the 13 images present at the start. `~/exp35` on smaug (the probe
binary, scripts and the 70 MB of test data) is removed. `/tmp/gvisor.log`, owned by root and written by
runsc, was there when I looked and is not mine.
