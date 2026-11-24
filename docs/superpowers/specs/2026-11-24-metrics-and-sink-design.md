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
  that can shrink, plus our jobs' memory that `MemAvailable` left out,
  minus the owner's reserve, and never more than `MemTotal` minus the
  reserve.
  - *The ZFS cache:* ZFS never shrinks its cache below its floor, so only
    `size − c_min` (both in `/proc/spl/kstat/zfs/arcstats`) can be given
    up. The 50% is runner config. Gavin: giving away the whole cache costs
    the owner disk speed; 50% is a starting point to adjust once smaug's
    numbers show how it behaves.
  - *Our jobs:* `MemAvailable` already counts reclaimable page cache,
    including the cache our jobs fill, so adding the jobs' whole
    `memory.current` would count that cache twice and let admission
    overcommit. Add only what can't be reclaimed: `anon`, `shmem`,
    `kernel` and `sock` from `memory.stat`, read once from the parent
    cgroup that holds every job cgroup (the kernel sums it).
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
- the runner's own memory as the OS sees it (RSS on Linux,
  `ri_phys_footprint` on a Mac), not Go's `runtime/metrics` total, which
  counts memory Go has mapped but already handed back. The shipper runs
  inside the runner process, so this includes it;
- on Linux, the warden's memory: `memory.current` of its systemd service's
  cgroup, read by the runner directly, with no call to the warden. On a
  Mac the warden is inside the VM and the VM's footprint covers it;
- the shipper's state: bytes buffered in RAM, bytes spilled to disk, the
  age of the oldest unconfirmed record, and records dropped at the spill
  cap;
- on a Mac: whether the VM is running, its host footprint, and its
  overhead: the footprint minus the memory of the jobs inside it. The raw
  footprint includes the jobs, so on its own it would make a 6 GiB job look
  like allmyram's own cost;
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

The runner keeps the latest values from each poll. A run that exits keeps
the values from its last poll. A cancelled or timed-out run ends through the
warden's `Stop`, which removes the cgroup straight after the pod
(`internal/warden/server.go`, `doStop`), so `StopResponse` gains the same
fields, read between removing the pod and removing the cgroup. The warden
gains a few file reads and no new operation. On a Mac the warden runs inside
the VM, and the runner already reaches it there, so per-job numbers work the
same way.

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
  what the Mac pays for the VM and everything in it; the heartbeat also
  reports it net of the jobs inside.

`host_statistics` and `proc_pid_rusage` are not in `x/sys/unix`. We call
them through `github.com/ebitengine/purego`, which loads libSystem functions
without cgo (Gavin approved it). gopsutil v4.26.10 makes both calls the same
way (`internal/common/common_darwin.go`) and is the reference; we don't
depend on gopsutil, which doesn't expose the footprint and is a large
cross-platform package for two calls. `host_statistics` takes the port from
`mach_host_self()`, and each call to that hands out a new port right, so the
runner gets it once and keeps it; calling it every heartbeat would leak a
right every 30 seconds.

The runner must find **its own** VM's process, never match by name, because
the owner may run other Virtualization.framework VMs. Its parent PID doesn't
help: launchd starts Virtualization's XPC services, so on this Mac both
running `com.apple.Virtualization.VirtualMachine` processes have parent PID
1 (see "Left open").

## Shipping

The design's shipper reads the runner's log files in small batches. This
changes it for telemetry: records go straight from RAM while the sink keeps
up, and touch disk only when it falls behind.

- **Job output** is already on disk: containerd writes each job's CRI log
  file whether we ship it or not. The shipper keeps a read position in that
  file and advances it as the sink confirms. On a good network it stays
  just behind the newest line, which is still in the page cache. The
  shipper keeps the positions in its own state file, written every few
  seconds and when a run ends, not in the run's record, which the runner
  fsyncs on every change under the run's lock. A restarted runner resumes
  from the last saved position and resends a few lines at most. A log file
  that has gone means that run's output is skipped and its position
  dropped.
- **Metrics and the runner's own logs** share one bounded RAM buffer.
  - *RAM mode:* records append to the buffer and go to the sink in batches;
    a record leaves the buffer when the sink confirms it.
  - *Spill:* when the buffer passes a threshold (*my call:* 1 MiB, or a
    record unconfirmed 30 seconds after it was first sent, which on a LAN
    means the link is badly behind), the buffer is written to a spill file,
    and every new record goes to the spill too, so records stay in order.
  - *Two spill files:* new records go to one while the shipper drains the
    other. When the draining file is fully confirmed it is deleted and the
    two swap. With one file, a steady trickle of heartbeats onto its end
    could keep the drain from ever reaching the end and deleting it.
  - *Drain:* when both spill files are empty, the shipper returns to RAM
    mode.
  - *Cap:* the spill files together hold at most 64 MiB (*my call*, runner
    config). Past that the oldest records are dropped and counted, and the
    count goes in the next heartbeat. A sink that is gone for days costs the
    owner 64 MiB of disk, never more. Job output needs no cap: it is
    containerd's file, kept as long as the run's logs are.
- The sink's confirmations drive the spill: a growing buffer is the signal
  that the link can't keep up. They are not there to prevent loss; a crash
  loses what is in RAM (see the principle above).
- Records are OTLP, built from `go.opentelemetry.io/proto/otlp`'s generated
  types, not the OpenTelemetry SDK: a few gauges sampled every 30 seconds
  need no aggregation pipeline, and building the messages directly keeps
  memory flat.

### On the wire

OTLP over HTTP, as the [OTLP specification](https://opentelemetry.io/docs/specs/otlp/)
(1.11.1) defines it, over tailcat:

- **h2c:** HTTP/2 without TLS, since tailcat already encrypts. The OTLP
  specification allows HTTP/2. Go's standard library has it
  (`Protocols.SetUnencryptedHTTP2`, Go 1.24 and later), and every Go binary
  using `net/http` already contains the HTTP/2 code, so it costs no binary
  size. One connection carries logs and metrics side by side, so a
  heartbeat never waits behind a large log batch, and `SendPingTimeout`
  notices a dead tailcat path, which is a reason to spill. The sink caps
  its per-connection buffers through `http.HTTP2Config`
  (`MaxReceiveBufferPerConnection` and friends).
- **Binary protobuf bodies** (`application/x-protobuf`). Job output makes
  logs most of the volume, and OTLP's JSON encoding wraps every line in
  repeated field names and escapes control characters (a terminal colour
  code becomes six bytes). Protobuf keeps the wire small whatever a job
  prints.
- **One endpoint per kind,** as OTLP defines them: `/v1/logs` and
  `/v1/metrics`. An OTLP request carries one kind only. Job output is logs,
  with the run ID as an attribute. The shipper's buffer holds tagged
  records and each batch takes one kind; order between logs and metrics
  doesn't matter, since every record carries its own timestamp.
- **Confirmation is the `200`.** The sink replies only after it has
  appended the batch. 429, 502, 503 and 504 mean "later" (honouring
  `Retry-After`); any other error means the batch is malformed or too big,
  and the shipper logs it and drops it.
- **Authentication is tailcat's, not SSH's.** Shipping bounded telemetry is
  nowhere near running code, and tailcat (the pre-shared key in the sink's
  address, the server's key, the client's node key) is already mutual
  WireGuard authentication, so there is no TLS and no SSH certificate on
  this path. Runners reach only the sink address in their owner-signed
  record. The sink accepts a request only when its peer's node key
  (`Server.PeerEnv`'s `TAILCAT_PEER_KEY`) is in its current runner list.
  That check is in the handler, not only in tailcat, for two reasons:
  tailcat can add an allowed key at run time but not remove one, so
  dropping a runner would otherwise need a restart; and a tailcat server
  with no allowed keys yet admits every client, so a sink with an empty
  runner list must refuse everyone itself.

## The sink

`allmyram sink --dir <path>` is a mode of the same binary. It accepts what
runners ship, converts each batch from protobuf to OTLP's JSON encoding, and
appends it as lines to time-rotated files in that directory: logs and
metrics in separate files (`logs-*.jsonl`, `metrics-*.jsonl`), since they
have different shapes and DuckDB queries one shape more simply than a mix.
Batches are small and bounded, so the conversion costs the sink CPU, not
memory. It does nothing else. It is always on, on a machine such as smaug.

- **Bounded requests:** the sink reads at most a fixed size per batch
  (*my call:* 4 MiB) and answers larger ones with `413`, as OTLP
  specifies.
- **Bounded disk:** files older than the retention period (the design's
  "30 days, say") are deleted, and so are the oldest files once the
  directory passes a size budget (`--max-bytes`), so an unattended sink
  can't fill its machine's disk.
- **OTLP's JSON** differs from Go's standard protobuf JSON: enums are
  integers and trace and span IDs are hex, not base64. Tests check the
  sink's output against the OTLP specification's rules.

### Joining the hoard

The sink is **its own role** (Gavin), joining through join by invite
(`wip/bootstrap-design`) like a runner does. The session building that
branch confirmed none of this conflicts with what's built, and has it noted
for after that work. The sink needs:

1. **A sink kind in `invite` and `join`.** It gets a host certificate with
   its name, as a runner does, carrying its role. The role check is
   mandatory and exclusive on both sides: a sink's certificate never passes
   as a runner's, nor a runner's as a sink's. Today `CheckHostCert` checks
   the name and the pinned host key, so a mix-up would need the same key
   pinned in both roles, but an explicit role is cheap and removes the
   question. Marking runner certificates changes the host-certificate
   format join by invite is about to ship; it is cheapest before that
   merges and smaug rejoins, since afterwards every runner must renew or
   rejoin. Whether to add it there now is Gavin's call, raised by that
   branch.
2. **The sink runs `sshsrv` for the laptop,** like a runner, and nobody
   else uses it. Over it the laptop renews the sink's 30-day host
   certificate (automatically, as for runners, or with `allmyram renew`),
   syncs revocations, and pushes the runner list (below). Without renewal
   the sink's certificate would lapse on day 30.
3. **An owner-signed "where the sink is" record:** the time it was signed
   (unix seconds) and the sink's tailcat address, or no address to mean "no
   sink": stop shipping
   and delete the spill files. Runners need nothing else, since tailcat
   authenticates the sink. The laptop signs it once when the sink joins,
   moves or is retired (one Touch ID prompt), keeps it, and hands it to each
   runner when it connects and at the runner's join, with no further
   prompts. A runner keeps only a record signed later than the one it has,
   in its state directory beside the host certificate and revocations. The
   signing time orders records, not a counter kept on the laptop: restoring
   `~/.config/allmyram` from a backup moves a counter backwards, after which
   the laptop either signs records runners refuse or reuses a number for a
   different address. The clock doesn't go back on a restore. (Join by
   invite hit the same problem with revocations.)
   Root-owned `/etc/allmyram/trust.json` is untouched. The trust sync in
   `internal/sshsrv/trust.go` carries only revocations today, so this needs
   a new signed statement with its own domain tag in
   `internal/trust/signed.go`, a way to deliver it, and a file and loader
   for it on the runner.
4. **The runner list on the sink:** each runner's name and tailcat node key,
   which the laptop already holds for every runner it joined (a runner's
   address embeds its permanent node key). The laptop pushes the whole list
   over the sink's `sshsrv` whenever it changes: a runner joins or is
   removed. The sink applies it at once: new keys go to
   `AddAllowedClient`, and removed ones fail the handler's check on their
   next request.
5. **Runners dial out to the sink.** It is the first connection a runner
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
- **Finding our VM's process** among others on the Mac. Parent PID doesn't
  work (launchd is the parent). Something Lima records, or the process's
  open files or arguments naming our instance, may. Not yet checked. Plan
  2 owns this.
- **Per-job memory pressure** (`memory.pressure` in the job's cgroup): cheap
  to add to `Status` if it turns out to be useful.
- **Splitting host CPU** into the owner's share and ours.
