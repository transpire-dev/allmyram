---
search:
  exclude: true
---

# Host metrics on a Mac runner

## Intent

A Mac runner's heartbeats carry no host numbers. `internal/hostmetrics`
reads Linux only; on macOS `Read` returns `errors.ErrUnsupported`
(`read_other.go`), the runner logs `telemetry: cannot read the host;
heartbeats go without host metrics` once, and sends heartbeats marked
`NoHost`. `allmyram hoard` and Hoard then show a Mac runner with HOARDABLE
and TOTAL blank, and the sink has no record of how much a Mac could lend or
how busy it was.

This design gives a Mac runner the host's own numbers: memory, pressure and
CPU. It builds the first part of "The host and the VM, on a Mac" in the
[metrics design](2026-11-24-metrics-and-sink-design.md) and settles the
first of that design's two open questions.

## Goals

- A Mac runner's heartbeat carries total memory, hoardable memory, memory
  available for jobs, idle cores, and the Mac's memory pressure level.
- The blank HOARDABLE and TOTAL columns fill in for Mac runners, with no
  change to the client, the sink or Hoard beyond showing the pressure level.
- The macOS build stays `CGO_ENABLED=0`.

## Non-goals

- The VM's host footprint (`ri_phys_footprint`) and the VM's overhead net of
  jobs. Finding the runner's own VM process among other VMs is still open,
  and is its own change.
- Admission on a Mac. Hoardable memory is reported; nothing new refuses or
  stops a job because of it.
- Per-job figures, which already flow from inside the VM.

## Anti-goals

- A hoardable figure that reads high on a Mac that is struggling. The
  machine's owner comes first, so the measure errs towards lending less.

## Approaches

Two measures of "available memory" were considered. They were read on
Gavin's laptop on 2026-12-24 while it was at pressure level 2 (warn), which
Gavin confirmed matched how the machine felt:

| Measure | Read |
|---|---|
| free + speculative + file-backed pages, times the page size | about 4.9 GiB |
| `kern.memorystatus_level` (44 %) of `hw.memsize` (32 GiB) | about 14 GiB |

1. **The page-count sum** (chosen). It counts memory macOS can hand over
   without compressing or swapping anything, which is what Linux's
   `MemAvailable` means, so `Hoardable` and `AvailableForJobs` keep one
   meaning on both platforms. On a Mac at warn it reads low, as it should.
2. **macOS's own figure.** It counts memory the system would have to
   compress or swap to free. It read 14 GiB on a machine already at warn,
   which is the confident wrong answer the anti-goal rules out.

Claude recommended the page-count sum; Gavin has not yet said otherwise.
The choice is one function, so changing it later is small.

For CPU there is one way without cgo: the Mach call
`host_statistics(HOST_CPU_LOAD_INFO)` through
`github.com/ebitengine/purego`, as the metrics design decided and Gavin
approved then. macOS has no sysctl for cumulative CPU ticks.

## Design

`internal/hostmetrics` gains `read_darwin.go`; `read_other.go` narrows to
systems that are neither Linux nor macOS.

`Read` on macOS fills a `Sample` with:

- `MemTotal`: `hw.memsize`.
- `MemAvailable`: `(vm.page_free_count + vm.page_speculative_count +
  vm.page_pageable_external_count) * hw.pagesize`.
- `Cores`: the number of logical CPUs.
- `CPUIdle`, `CPUTotal`: the idle ticks and the sum of all ticks from
  `host_statistics`. The port from `mach_host_self()` is fetched once and
  kept, since each call hands out a new port right.
- `SelfRSS`: the runner's own `ri_phys_footprint` from `proc_pid_rusage`
  on its own PID, which needs no search for a process.
- `PressureLevel`: a new field, `kern.memorystatus_vm_pressure_level`
  mapped to normal, warn or critical (1, 2, 4). Linux leaves it unset.

The ZFS, jobs-cgroup and warden-cgroup fields stay zero: they have no
meaning on a Mac. With `JobsUnreclaimable` zero, `AvailableForJobs`
reserves the whole of every running job's memory limit, which is the
existing rule for a host with no jobs cgroup.

The sysctls go through `golang.org/x/sys/unix`. A sysctl or Mach call that
fails makes `Read` return the error, and the runner sends a `NoHost`
heartbeat as it does today.

The heartbeat gains the pressure level as its own metric, beside the
Linux pressure percentages, which a Mac leaves out. `allmyram hoard`
shows a Mac runner at warn or critical in the place it shows a Linux
runner's memory pressure. The sink stores the new metric as it stores the
others.

Linux's pressure is a percentage of time stalled and the Mac's is a level;
they are not converted into each other.

## Checks when building

- `IdleCores` on a Mac at rest reads near the core count, and near zero
  under `yes` on every core.
- `MemAvailable` moves the right way when a large file is read (up) and
  when a process takes anonymous memory (down).
- Time asleep is not counted into hoardable GiB-minutes: Go's monotonic
  clock on macOS does not advance while the Mac sleeps, which the
  heartbeat already relies on for Linux suspend. Confirm it with a sleep.
- The runner holds one Mach host port however long it runs.

## Left to the builder

- The names of the new field, metric and column text, following the
  existing ones.
- How the reader is tested: the arithmetic and the level mapping are pure
  functions to unit test; the system calls are exercised by a test that
  runs on macOS and checks the readings are plausible.
