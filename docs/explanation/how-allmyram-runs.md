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
    participant H as helper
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

**The helper never takes a pod spec from the runner.** It receives a
constrained job description and builds the spec itself: the `runsc` handler,
the job's own cgroup, the egress network, no added capabilities, and one host
mount. If the laptop sleeps, the client reattaches with its offsets, so nothing
prints twice and nothing is lost.

## What keeps a job boxed in

On both platforms the proxy is a job's only way out, and it allows the public
internet only. The mechanisms differ, and so does how a job finds its services.

<figure class="diagram" markdown>
<div class="scroll">
--8<-- "docs/diagrams/boxed-in.svg"
</div>
<div class="key">
<span><span class="swatch ok"></span>the only way out: <code>HTTP(S)_PROXY</code> to the runner's proxy</span>
<span><span class="swatch no"></span>blocked, shown working in experiments 13 and 14</span>
</div>
<figcaption markdown>
**Two mechanisms, one rule.** Linux stacks three layers: no route out, a
firewall that admits only the proxy port, and no pod-to-pod switching; the
firewall held even when a job added its own route. On macOS a host-only network
stops everything past the Mac, and a `pf` anchor stops the Mac's own services,
which were reachable without it. The proxy decides on the resolved address and
logs every decision. Every runner checks all of this when it starts and takes
no jobs until it passes. The evidence is in the
[spike experiments](../experiments.md), numbers 13 and 14.
</figcaption>
</figure>

## How a run ends

Every run ends in a state that says what happened. A vanished runner or a
preempted job is never reported as passed.

A batch job:

```mermaid
stateDiagram-v2
    direction LR
    [*] --> Starting
    Starting --> Running: pod up
    Running --> Exited
    Running --> TimedOut
    Running --> Cancelled
    Running --> Preempted
    Running --> Stopped
    Exited: Exited (Completed · Error · OOMKilled)
    TimedOut: TimedOut (time limit, 2 h default)
    Cancelled: Cancelled (by you)
    Preempted: Preempted (by memory)
    Stopped: Stopped (runner restarted)
```

A service job:

```mermaid
stateDiagram-v2
    direction LR
    Lease: Lease held, session live
    Grace: Grace window, 15 min
    Gone: Stops itself
    [*] --> Lease
    Lease --> Grace: session drops
    Grace --> Lease: session returns
    Grace --> Gone: no return
```

**Runners are opportunistic.** Jobs take every idle core at idle priority and
admit against the memory that's free now; when you need the machine back, the
newest jobs are preempted and reported as such. A restarted runner stops any
sandbox it has no record of, so nothing runs on without supervision.
