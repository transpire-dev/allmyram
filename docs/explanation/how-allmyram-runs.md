# How a job runs on your hoard

allmyram runs development jobs on machines you already own and aren't using.
These four drawings follow one job from your laptop to a sandbox and back, show
what keeps it boxed in on each kind of runner, and show how a run ends.

## The hoard

Every machine joins the same way, with a certificate signed by one root key on
your laptop. They talk only over tailcat.

<figure class="diagram" markdown>
<div class="scroll">
--8<-- "docs/diagrams/hoard.svg"
</div>
<div class="key">
<span><span class="swatch fg"></span>jobs and their output</span>
<span><span class="swatch muted"></span>observability only; losing it loses visibility, never jobs</span>
</div>
<figcaption markdown>
**One root key, no control plane.** The client talks straight to whichever
runner has room. The tracker is two ordinary members of the hoard: a sink that
writes everything runners ship, and a UI that runs only while you look.
</figcaption>
</figure>

## One job, end to end

The source goes out as a git snapshot; the output comes back as frames the
client can resume from after a disconnect.

```mermaid
sequenceDiagram
    participant C as client
    participant R as runner
    participant H as warden
    participant K as containerd
    participant P as gVisor pod
    Note over C: snapshot, LFS check
    C->>R: send-pack, submit
    Note over R: repo, workspace, run ID
    R->>H: create run, job
    Note over H: cgroup + pod spec
    H->>K: CRI
    K->>P: start (runsc)
    Note over P: service and job share localhost,<br/>in the job's own cgroup:<br/>memory · cpu.idle · pids
    P-->>R: CRI log: everything the job printed
    R-->>C: attach: frames + offsets
```

**The warden never takes a pod spec from the runner.** It receives a
constrained job description and builds the spec itself: the `runsc` handler,
the job's own cgroup, the egress network, no added capabilities, and one host
mount. If the laptop sleeps, the client reattaches with its offsets, so nothing
prints twice and nothing is lost.

## What keeps a job boxed in

On both platforms the proxy is a job's only way out, and it allows the public
internet only. The mechanism is the same too: a Mac runner keeps a Linux
machine of its own and runs the Linux setup inside it.

<figure class="diagram" markdown>
<div class="scroll">
--8<-- "docs/diagrams/boxed-in.svg"
</div>
<div class="key">
<span><span class="swatch ok"></span>the only way out: <code>HTTP(S)_PROXY</code> to the runner's proxy</span>
<span><span class="swatch no"></span>blocked, shown working in experiment 13</span>
</div>
<figcaption markdown>
**One mechanism, two hosts.** A job gets three layers: no route out, a
firewall that admits only the proxy port, and no pod-to-pod switching; the
firewall held even when a job added its own route. On a Mac the same layers
sit inside the runner's VM. A job's containers share a pod, so services
reach each other on `localhost` on both platforms. The proxy decides on the
resolved address and logs every decision. Every runner checks all of this
when it starts (on a Mac, each time its VM starts) and takes no jobs until
it passes. The evidence is in the [spike experiments](../experiments/index.md),
numbers 13, 16 and 17.
</figcaption>
</figure>

## A Mac runner

A Mac runner keeps one Linux VM of its own, under Lima, and runs the Linux
setup inside it: the same warden, egress rules and gVisor sandboxes, and a
pod network a job's containers share, which Compose jobs need. One VM per
container (`apple/container`) was the first choice and was ruled out:
those VMs could reach the Mac's own services over IPv6 link-local, and the
only host rule that closed it would have affected every such VM on the Mac,
not just allmyram's ([experiment 16](../experiments/16-proxy-redirect-ipv6-macos.md)).
The runner itself stays on the Mac and runs as its owner, with no root and
no change to the Mac's firewall, and its Lima is its own, apart from any
other on the Mac.

A long-lived VM gathers state and holds memory while idle, so the runner
keeps this one cheap to throw away. It boots a pinned Garden Linux image that
holds only the operating system layer; the runner's own binaries reach it
through a shared directory at every boot, and the VM checks them before
anything starts. So an upgrade, or any stop that wasn't a clean shutdown
(a crash can leave a just-pulled image's files empty), just recreates the VM
from the cached image. The VM stops after five minutes with no runs, which
gives all its memory back to the owner.

What a job writes lives on a separate XFS disk that Lima keeps apart from
the VM, so recreating the VM keeps it. A running job's workspace is a copy
on that disk, owned by the job's user, because gVisor refuses a job that
isn't root a directory on the share. [Mac runner](../reference/mac-runner.md)
has the details.

## Scratch pads

A scratch pad is a named cache directory that a runner keeps between jobs: a
Rust `target/`, uv's package cache, Go's module cache. A job names the pads it
wants, and where each appears in its main container, with `--pad NAME:PATH`
and `--global-pad NAME:PATH`. A repo pad (the default) belongs to one repo, and
keeps its latest version per branch, so a branch starts from its own last
build. A global pad is shared by every repo on that runner, for caches that
are the same across projects. Options after the path are `ro`, `fresh` (start
empty) and `max=SIZE` (a soft maximum).

Each job gets its own clone of the pad's latest version, so any number of jobs
can use a pad at once and none sees another's changes. When the job ends, the
runner publishes it as the pad's new latest version, except for a cancelled
run, a run that failed to start, or one cut off by a runner restart. With two
global-pad jobs finishing in turn, the later one wins. A pad that can't be
prepared makes the run fail to start, with the reason, and never runs the job
cold.

Cloning is cheap only on a copy-on-write filesystem: ZFS, btrfs or XFS with
reflinks. Elsewhere the runner copies each pad in full and warns. Pads may use
the disk down to the smaller of 10% of the filesystem and 40 GiB free (the
runner config `pads_free_floor_bytes` overrides this). When free space falls
below that, the runner deletes versions, those over their soft maximum
first, then the least recently used.

## What the sink sees

The sink is the always-on half of the tracker. Each runner sends it a
heartbeat every 30 seconds, every job's output, a record of how each run
ended, and the log lines from its handling of runs. Proxy decisions stay in
the runner's journal. A heartbeat says how much
memory and CPU the owner left idle, how much of that jobs used, whether the
host was under pressure, and what allmyram itself cost. Together they answer
the questions lending a machine raises: is this hurting the owner, and is it
worth it?

The sink dials the runners, never the other way round. In tailcat the side
that dials runs a client node with its own WireGuard engine, and there are
far fewer sinks than runners, so this keeps that cost off every runner.

A runner holds what the sink hasn't confirmed in a small RAM buffer, and
spills to disk when the sink is away or falling behind, so a short outage
loses nothing and no outage slows a job. Spilled telemetry is capped (64 MiB
by default); past the cap the runner drops the oldest and counts what it
dropped. The sink interprets nothing: it appends OTLP JSON lines to hourly files,
which costs almost no memory. Interpreting them happens only while someone
looks, with DuckDB reading the files in place. The tracker's UI isn't built
yet; [How to collect telemetry with a sink](../how-to/collect-telemetry-with-a-sink.md)
shows the DuckDB views that stand in for it.

## How a run ends

Every run ends in a state that says what happened. A vanished runner or a
preempted job is never reported as passed.

A batch job is Starting, then Running, and ends either Exited (the job
finished on its own, or hit its time limit) or Stopped (something ended it
from outside). A run that has ended also carries a reason, shown on each
arrow:

```mermaid
stateDiagram-v2
    direction LR
    [*] --> Starting
    Starting --> Running: pod up
    Starting --> Stopped: StartFailed · Cancelled
    Running --> Exited: Completed · Error · OOMKilled
    Running --> Exited: TimedOut (2 h default)
    Running --> Stopped: Cancelled · RunnerRestarted · Preempted
```

Preempted is designed but not built yet. A runner that vanishes can't record
anything, so the client gives up on it after a while without contact, says
when it last heard from the runner, and says the run may still be running
there, with the command to reattach.

Service jobs are designed but not built yet. A service job will hold a lease
for as long as its requester's session is live:

```mermaid
stateDiagram-v2
    direction LR
    Lease: Lease held, session live
    Grace: Grace window, 15 min
    Gone: Stopped
    [*] --> Lease
    Lease --> Grace: session drops
    Grace --> Lease: session returns
    Grace --> Gone: no return
    Lease --> Gone: cancelled by the requester, or preempted
```

**Runners are opportunistic.** Jobs take every idle core at idle priority and
admit against the memory that's free now; when you need the machine back, the
newest jobs are preempted and reported as such. Memory admission and
preemption aren't built yet: today a runner takes every job it's sent, each
within its own limits. A restarted runner stops any sandbox it has no record
of, so nothing runs on without supervision.
