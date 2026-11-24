# Metrics and the sink

## Intent

Runners lend their idle memory and CPU to jobs. We want to know whether that
hurts the machine's owner, whether it's worth it, and how much of the idle
capacity we actually put to work. This design says what each runner
measures, where the numbers come from on Linux and on a Mac, how they reach
the tracker's sink, and how the sink joins the hoard.

It refines the tracker section of the [design](2026-11-22-allmyram-design.md)
and assumes the macOS runner of Plan 2 (`wip/plan-2-macos-runner`): the
runner runs natively on the Mac and owns one Lima VM in which containerd,
gVisor and the warden run.

## Goals

- Answer, per runner and across the hoard:
  - Is the runner alive?
  - Is allmyram hurting the owner? (host memory pressure, CPU use)
  - How many jobs ran in the last N hours, and how did they end?
  - What did each job cost? (peak memory against its limit, GiB-minutes,
    core-minutes)
  - What does allmyram itself cost? (runner, warden, shipper, the Mac's VM)
  - How much of the hoardable memory and idle CPU did we use?
- Keep the shipper under about 10 MiB, as the design already requires.
- Build without cgo on both platforms.
- A sink that is one command to run and joins the hoard like any other
  member.

## Non-goals

- Durable or guaranteed delivery. See the principle below.
- GPU metrics. They come with GPU jobs leaving beta.
- Tailcat path quality (direct or relayed). Tailscale's `clientmetric`
  counters are already in our binaries and could supply it later.
- Admission refusals and preemption counts. They come with admission and
  preemption, which aren't built.
- The tracker UI.

## Principle: anything can be interrupted

Gavin: "since any job can be interrupted anyway, nothing in our design has to
care. If you need production workloads go find another system." Every job
can be preempted, timed out or orphaned by a runner going away, so nothing in
allmyram promises durability or delivery. We try hard to report every
failure; when even that fails, the answer is "unknown" or "gone", never a
false "passed". This design adds the principle to
[Principles](../../explanation/principles.md).

Here it means a runner that crashes loses whatever telemetry it held in RAM
and hadn't yet had confirmed. That is accepted, not defended against.

## What a runner measures

### Hoardable

**Hoardable memory** is the memory the owner isn't using: what is free now,
plus what our jobs are using, minus the owner's reserve. Memory the owner's
own programs and services use never counts.

- **Linux:** `MemAvailable` from `/proc/meminfo`, plus 50% of the ZFS cache
  (`size` in `/proc/spl/kstat/zfs/arcstats`) where there is one, plus our
  job cgroups' `memory.current`, minus the owner's reserve. The 50% is
  runner config. Gavin: giving away the whole cache costs the owner disk
  speed; 50% is a starting point to adjust once smaug's numbers show how it
  behaves.
- **Mac:** to be defined together with admission on a Mac (see "Left open").
  The memory parts are available as sysctls (below).
- **Admission starts from the same number.** A runner admits a job when
  hoardable memory, minus the limits of the jobs it is already running,
  covers the new job. This replaces the design's "On smaug, ZFS's cache
  counts as available": with two definitions, the headline would claim
  memory that admission would never lend, or the reverse.

**Idle CPU** is likewise the cores the owner isn't using: cores idle now
plus the cores our jobs are using.

### The heartbeat

The runner sends one heartbeat every 30 seconds (*my call*, runner config):
one OTLP metrics message whose gauges share a timestamp, so the design's
"heartbeats as just another metric" holds. Each carries:

- runner version, uptime and platform;
- host memory pressure, hoardable memory, and host CPU use;
- **hoardable GiB-minutes and idle core-minutes** since the last heartbeat:
  each sample times the time since the previous one, summed;
- the runner's and warden's own memory (Go's `runtime/metrics`). The
  shipper runs inside the runner process, so the runner's figure includes
  it;
- the shipper's state: bytes buffered in RAM, bytes spilled to disk, and the
  age of the oldest unconfirmed record;
- on a Mac: the VM's host footprint, and whether the VM is running;
- the runs in progress: each run's current memory and CPU time, as gauges
  labeled with its run ID.

The heartbeat is also how the tracker knows the runner is alive. Only time
the runner is up and awake counts toward hoardable GiB-minutes: a sleeping
Mac mini lent nothing, and wasn't idle either.

### The run-end record

When a run ends the runner sends one record:

- run ID, how it ended (exited, preempted, timed out, cancelled, runner
  restarted, gone) and the exit code;
- start and end times;
- peak memory and the job's memory limit;
- **used GiB-minutes:** the job's memory, sampled on every status poll,
  times the time since the previous poll, summed;
- **reserved GiB-minutes:** the memory limit times the run's wall-clock
  time;
- **core-minutes:** the job's total CPU time.

"How many jobs ran in N hours" is a count of these records over the window,
broken down by runner or outcome as wanted. The gap between used and
reserved GiB-minutes shows whether job limits are sized well.

### The headline

**Used GiB-hours ÷ hoardable GiB-hours**, per runner and across the hoard:
of the memory that sat idle, how much we put to work. Reserved ÷ hoardable
says how full we kept the machine. Core-hours work the same way against idle
core-hours. Expect the ratio to be low at first: a home server idles most
of the day and jobs come in bursts, so the number mostly measures how much
work there was to give it.

## Where the numbers come from

Metrics are read at the outermost layer the owner pays for, and below it
where that adds detail.

### Per job, on both platforms

The job's cgroup is the boundary. The warden passes it as the pod's
`cgroup_parent`, so gVisor's Sentry and gofer run inside it, and its numbers
include the sandbox's own cost (#7 put the sandbox in the job's cgroup; #8
measured about 20 MiB per pod).

The runner already polls the warden's `Status` for each running job every
second, and `Status` already returns the cgroup's `memory.peak`, which the
runner currently ignores. `Status` gains two fields, read by
`internal/cgroup`:

- `memory.current`, for used GiB-minutes;
- `usage_usec` from `cpu.stat`, for core-minutes.

The runner keeps the latest values from each poll, and reads them one last
time before the cgroup is removed. The warden gains a few file reads and no
new operation. On a Mac the warden runs inside the VM, and the runner
already reaches it there for `Status`, so per-job numbers work the same way.

The cgroup counts page cache, so a job that writes many files peaks higher
than its processes alone would.

### The host, on Linux

Plain files, read by the runner with no new dependency:

- pressure: `/proc/pressure/memory` and `/proc/pressure/cpu` (PSI);
- memory: `/proc/meminfo`, and `/proc/spl/kstat/zfs/arcstats` on ZFS hosts;
- CPU: `/proc/stat`.

### The host and the VM, on a Mac

The runner runs natively on the Mac, so it reads the Mac's own numbers. The
macOS build is `CGO_ENABLED=0`.

- **Pressure:** the sysctl `kern.memorystatus_vm_pressure_level`, through
  `golang.org/x/sys/unix`. It reads 1, 2 or 4 for normal, warn and critical,
  the values of `DISPATCH_MEMORYPRESSURE_*` in the SDK's
  `dispatch/source.h`. The sysctl isn't in the public headers; we checked
  it by reading 2 while Activity Monitor's pressure graph was yellow.
  Preemption uses the same reader.
- **Memory:** sysctls `hw.memsize`, `hw.pagesize`, `vm.page_free_count`,
  `vm.page_speculative_count`, `vm.page_pageable_internal_count`,
  `vm.page_pageable_external_count`, `vm.page_wired_count`, and
  `kern.memorystatus_level` (percentage free; it matched `memory_pressure
  -Q` within two points).
- **CPU:** the Mach call `host_statistics(HOST_CPU_LOAD_INFO)`.
- **The VM's host footprint:** `ri_phys_footprint` from `proc_pid_rusage`
  for the VM's `com.apple.Virtualization.VirtualMachine` process: the number
  experiment #17 read with the `footprint` command (791 MB idle, 2865 MB
  during a 2 GiB job and still 2865 MB 60 s after it). That the two report
  the same number is likely but untested; check it when building. It is
  the most direct measure of what allmyram costs a Mac.

`host_statistics` and `proc_pid_rusage` are not in `x/sys/unix`. We call
them through `github.com/ebitengine/purego`, which loads libSystem functions
without cgo (Gavin approved it). gopsutil v4.26.10 makes both calls the same
way (`internal/common/common_darwin.go`) and is the reference; we don't
depend on gopsutil, which doesn't expose the footprint and is a large
cross-platform package for two calls.

The runner must find **its own** VM's process, never match by name, because
the owner may run other Virtualization.framework VMs (see "Left open").

## Shipping

The design's shipper reads the runner's log files in small batches. This
changes it for telemetry: records go straight from RAM while the sink keeps
up, and touch disk only when it falls behind.

- **Job output** is already on disk: containerd writes each job's CRI log
  file whether we ship it or not. The shipper keeps a read position in that
  file and advances it as the sink confirms, saving it in the run's record
  so a restarted runner resumes there. On a good network it stays just
  behind the newest line, which is still in the page cache.
- **Metrics and the runner's own logs** share one bounded RAM buffer.
  - *RAM mode:* records append to the buffer and go to the sink in batches;
    a record leaves the buffer when the sink confirms it.
  - *Spill:* when the buffer passes a threshold (*my call:* 1 MiB, or a
    record unconfirmed 30 seconds after it was first sent, which on a LAN
    means the link is badly behind), the buffer is written to a file, and
    every new record goes to that file too, so records stay in order.
  - *Drain:* the shipper sends from the file in bounded batches. When the
    file is fully confirmed it is deleted and the shipper returns to RAM
    mode.
- The sink's confirmations drive the spill: a growing buffer is the signal
  that the link can't keep up. They are not there to prevent loss; a crash
  loses what is in RAM (see the principle above).
- Records are OTLP, built from `go.opentelemetry.io/proto/otlp`'s generated
  types, not the OpenTelemetry SDK: a few gauges sampled every 30 seconds
  need no aggregation pipeline, and building the messages directly keeps
  memory flat.

## The sink

`allmyram sink --dir <path>` is a mode of the same binary. It accepts what
runners ship and appends it to time-rotated files of OTLP JSON lines in that
directory, as the design describes. It does nothing else. It is always on,
on a machine such as smaug.

### Joining the hoard

The sink is **its own role** (Gavin), joining through join by invite
(`wip/bootstrap-design`) like a runner does. The session building that
branch confirmed none of this conflicts with what's built, and has it noted
for after that work. The sink needs:

1. **A sink kind in `invite` and `join`.** It gets a host certificate with
   its name, as a runner does, marked as a sink. A sink never runs jobs and
   a runner never accepts telemetry.
2. **An owner-signed "where the sink is" record** (the sink's tailcat address
   and host key), pushed from the laptop to each runner over SSH and stored
   in the runner's state directory, beside the host certificate and
   revocations, whose trust files are all owner-signed. Root-owned
   `/etc/allmyram/trust.json` is untouched. The trust sync in
   `internal/sshsrv/trust.go` carries only revocations today, so this needs
   a new signed statement with its own domain tag in
   `internal/trust/signed.go`, a command or message to deliver it, and a
   file and loader for it on the runner.
3. **The sink learns which runners to accept:** their tailcat node keys and
   host keys, which the laptop already holds for every runner it joined (a
   runner's address embeds its permanent node key). The sink checks a
   runner's host key against the owner chain.
4. **Runners dial out to the sink.** It is the first connection a runner
   makes to another member. It doesn't widen the runner's inbound allow
   list, which only a join can change.

## Changes to other documents

- **[Principles](../../explanation/principles.md):** add "Anything can be
  interrupted", and change the "Spend the memory on jobs" bullet about the
  shipper to describe the RAM buffer that spills to disk.
- **[Design](2026-11-22-allmyram-design.md), tracker section:** the shipper
  holds a bounded RAM buffer and spills to files past it; metrics are the
  ones listed here; the sink is its own role. Memory admission: "ZFS's
  cache counts as available" becomes the hoardable rule above. These edits
  wait for Plan 2's changes to the same file to merge, to avoid a conflict.
- **Plan 2's to fix:** the design's admission overhead of "~300 MB per
  macOS VM" predates the Lima VM; #17 measured 791 MB idle.

## Left open

- **Hoardable memory on a Mac,** decided together with Mac admission: which
  of the page counts (free, speculative, file-backed) count, and whether
  compressed or swapped memory changes the answer.
- **Finding our VM's process** among others on the Mac: by parent PID from
  the `limactl` the runner started, or from a record Lima keeps. Not yet
  checked. Plan 2 owns this.
- **Per-job memory pressure** (`memory.pressure` in the job's cgroup): cheap
  to add to `Status` if it turns out to be useful.
- **Splitting host CPU** into the owner's share and ours.
- **The sink's protocol on the wire:** OTLP over HTTP or gRPC, on a tailcat
  connection, and how the sink confirms receipt.
