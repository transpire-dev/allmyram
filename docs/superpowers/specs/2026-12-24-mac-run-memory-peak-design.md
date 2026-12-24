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
- Live figures while the run is in flight. The peak arrives when the run
  ends or is stopped.

## Anti-goals

- A figure that reads as precise. The docs say it is sampled and summed.
- A sampler that can keep a run from ending, or that the job can stop by
  ending its own process group.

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

**In the guest.** `runScript` (`internal/tartvm/guest_darwin.go`) lists the
guest's process IDs just before it starts the job. A sampler loop, started
by the script outside the job's process group and with its output closed,
then every 2 seconds sums the resident memory of every process not on that
list, leaving out itself and the script's own shell, and keeps the largest
sum in `$dir/memory.peak`, written by rename. The script ends the sampler
when the job's command returns. A job that ends before the first sample
gets one sample taken at start, so a started job always has a figure.

**In the runner.** Where the backend reads `$dir/status` it also reads
`$dir/memory.peak`, and puts it in the run's final `warden.Usage.MemoryPeak`.
`Stop` reads it too, so a cancelled or timed-out run keeps its figure. A
missing or unreadable file leaves the peak at 0 and the run otherwise
unchanged: the figure never fails a run.

**Showing no measurement.** `fillFigures` (`internal/hoard/runs.go`) sets
`PeakMemoryBytes` only when the end record's peak is above 0. A job that
ran cannot have held 0 bytes, on either platform, so 0 only ever means not
measured. `allmyram runs` and Hoard already show `-` for a run without the
figure. Native runs recorded before this change then show `-` too.

**Docs.** The Mac runner reference and the `runs` MEMORY entry in the CLI
reference say what a native run's figure is: sampled every 2 seconds, summed
resident memory of processes that began after the job, macOS itself left
out. The sink-queries `usage` note and the changelog follow.

## Limits to state in the docs

- A spike shorter than the sampling interval can be missed.
- Shared pages are counted once per process.
- A system daemon that starts during the run is counted.
- A process ID reused during the run for a process on the starting list
  would be left out. Unlikely within one short run.

## Left to the builder

- How the sampler is written in the script (`ps` and `awk` are in the
  guest), as long as it holds no descriptor of the job's output.
- Whether the peak is read in the same guest call as the status or its own.
- Test shape. The script's sampling can be exercised on a developer Mac
  without a VM; the end-to-end check is `just app-e2e-fast` on the Mac mini
  showing a MEMORY near the 1.3 GiB measured above.

## Found on the way, not part of this change

A native job that leaves a background process holding its output open keeps
the run "started" after its command exits, until the time limit. Seen with
the sampling spike; recorded on kata `9e73`.
