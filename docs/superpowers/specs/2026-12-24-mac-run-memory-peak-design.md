---
search:
  exclude: true
---

# A memory peak for a native macOS run

## Intent

A native macOS run records `memory_peak_bytes: 0`, and `allmyram runs` and
Hoard show `0 B`. Nothing in `internal/tartvm` measures the job, so the
figure is a wrong answer rather than a missing one. Gavin wants to know what
a job's processes used, even though a native job always gets the whole VM
(6 GiB) and cannot ask for less.

## Goals

- A native macOS run that started reports the peak memory of the processes
  the job caused, sampled inside the guest.
- A run with no measurement shows `-`, never `0 B`.

## Non-goals

- CPU use of a native run. `core_minutes` stays 0 for now.
- The VM's footprint on the host (kata `1ewf`).
- Enforcing anything with the figure. It is a report.

## Anti-goals

- A figure that reads as precise. The docs say it is sampled and summed.
- A second sampler beside the runner's own. The runner already polls each
  run's status every second and keeps its peak, used GiB-minutes and live
  gauges from the answers (`internal/runner/usage.go`).
- Anything left running in the guest that could keep a run from ending.

## What was measured

`app-e2e-fast` on `gavins-mac-mini`, 2026-12-24, sampled every 2 seconds
inside the guest (`spike/mac_job_memory_sample.sh`, analysed with
`spike/mac_job_memory_report.py`):

| Measure | At job start | Peak |
|---|---|---|
| The job's process group, summed resident memory | 0.01 GiB | 0.17 GiB |
| Processes that began after the job did, summed resident memory | 0 | 1.31 GiB |
| Whole guest in use (active, wired, compressed) | 3.51 GiB | 3.77 GiB |
| The VM process on the host, resident (an earlier run) | none | 5.24 GiB |

## Approaches

1. **The job's process group.** Closest to a Linux run's cgroup peak in
   meaning, and the smallest change. It missed the app under test and the
   XCUITest runner, which launchd starts outside the group, and reported
   0.17 GiB for a suite whose VM held 5 GiB.
2. **Processes that began after the job did.** Sums resident memory over
   every process absent from a list taken just before the job starts. It
   catches what launchd starts for the job. It also counts system daemons
   that happen to start late, and resident memory counts shared pages once
   per process, so it overstates somewhat.
3. **The whole guest's memory in use.** Cannot miss a process, and says how
   close the job came to the VM's 6 GiB. It includes macOS itself (3.5 GiB),
   so it says little about the job.

**Chosen: 2.** Gavin asked for what the processes used. The group sum is
that in name but not in fact on a Mac, where a job's work is routinely done
by processes launchd starts. Approach 2 is the process figure that includes
them.

## Design

**How usage is gathered today.** The runner asks its backend for each run's
status every second and feeds the answer's `warden.Usage` to its usage
book. On Linux the warden answers from the job's cgroup; Lima passes the
call to the warden in its VM. `tartvm.Backend.Status` answers with no usage,
which is the whole cause of `0 B`. This design makes it answer.

**In the guest.** `runScript` (`internal/tartvm/guest_darwin.go`) writes the
guest's process IDs to `$dir/before.pids` just before it starts the job.
Nothing else changes there, and nothing is left running.

**In the backend.** While a native job is in flight, `Status` makes one call
into the guest that sums the resident memory of every process not in
`before.pids`, leaving out the processes of the call itself. It reports the
sum as `MemoryCurrent` and the largest sum so far as `MemoryPeak`. The run's
final status and `Stop` carry the same peak, so a cancelled or timed-out
run keeps its figure. Measured on `gavins-mac-mini` during a run: such a
call takes about 20 ms, so every poll can make one.

A call that fails or outlasts the poll is a missing sample: `Status`
answers with the last figures and the run is otherwise unchanged. Before
the job starts there is no list, and the figures stay 0. The backend's lock
is not held across the call.

**What comes with it.** Because the figures arrive through the existing
poll, a native run also gets used GiB-minutes and the live per-run memory
gauge, with no further code.

**Showing no measurement.** `fillFigures` (`internal/hoard/runs.go`) sets
`PeakMemoryBytes` only when the end record's peak is above 0. A job that
ran cannot have held 0 bytes, on either platform, so 0 only ever means not
measured. `allmyram runs` and Hoard already show `-` for a run without the
figure. Native runs recorded before this change then show `-` too, as does
a native job that ends before its first poll.

**Docs.** The Mac runner reference and the `runs` MEMORY entry in the CLI
reference say what a native run's figure is: sampled each second, summed
resident memory of processes that began after the job, macOS itself left
out. The sink-queries `usage` note and the changelog follow.

## Changed while building

Review found that a guest call inside `Status` sits on the path that decides
when a run ends: a slow call could shift a time-limit or cancel decision. So
the backend samples on its own one-second loop, in the runner process, while
the job runs, and `Status` answers from the figures it has kept. Sampling
ends before artifacts are collected. Nothing runs in the guest between
samples, and the runner's poll still carries the figures, so the rest of
this design stands. Each sample keeps at most 32 bytes of the guest's
answer. A live figure of 0 is also shown as no figure.

## Limits to state in the docs

- A spike between two polls can be missed, and a job shorter than a poll
  may have no figure.
- Shared pages are counted once per process.
- A system daemon that starts during the run is counted.
- A process ID reused during the run for a process on the starting list
  would be left out. Unlikely within one short run.

## Left to the builder

- How the guest call sums and excludes itself (`ps` and `awk` are in the
  guest).
- Test shape. The summing script can be exercised on a developer Mac
  without a VM; the end-to-end check is `just app-e2e-fast` on the Mac mini
  showing a MEMORY near the 1.3 GiB measured above.

## Found on the way, not part of this change

A native job that leaves a background process holding its output open keeps
the run "started" after its command exits, until the time limit. Seen with
the sampling spike; recorded on kata `9e73`.
