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

## How the client reaches a runner

Several client processes run on a laptop at once: a `run` and a `status` for
it, the git helper that sends the snapshot, other agents' runs. A runner
keeps one WireGuard peer for each client key it admits, and the laptop has
one client key, so if each process opened its own tailcat connection to a
runner, the second would take the session from the first. Experiment 38
watched it: the first connection stalled, or, against the Mac runner started
by launchd, the second never connected. That was `status` hanging during a
run.

So the processes do not open their own. One small process, `allmyram tunnel`,
holds a tailcat client for each runner, and each command connects to a Unix
socket the tunnel listens on for that runner. The socket carries the SSH
bytes and nothing else: no framing and no header of ours, which tailcat's
own stream copy passes both ways, so SSH still runs end to end inside each
command, and the tunnel never sees a key or a plaintext byte. Commands start the tunnel when it
is not running, and it leaves when nothing is using it.

The cost is a second process on the laptop, one more copy of every byte,
about 40 MB of memory while it holds a runner's connection, and a shared
fate: when the tunnel goes, every connection through it goes with it. Every command already
survives a dropped connection, since the laptop sleeps and networks change,
and `run` and `attach` reconnect on their own. That is why a changed config
simply restarts the tunnel instead of teaching it to reload.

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
resolved address, refusing private space and the networks of the machine it
runs on (on a Mac, the VM's; see [the Mac runner](../reference/mac-runner.md#inside-the-vm)),
and logs every decision. Every runner that takes Linux jobs checks samples
of this when it starts (on a Mac, each time its VM starts): direct
connections fail, a public site answers through the proxy, the proxy
refuses (403) the runner host's IPv4 default gateway, a tailnet address, `localhost`
and the host's bridge address, and it opens no tunnel to a canary port on
any of the host's interface addresses but loopback and link-local (on a
Mac, also the VM's gateway, which is the Mac). It takes no
Linux jobs until that passes. The evidence is in the [spike experiments](../experiments/index.md),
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

## Jobs with services

Many test suites need a database or an emulator beside them, and a repo
that needs them usually describes them already in Compose. allmyram reads
those files rather than asking for the same services again in a format of
its own. A job is what `docker compose run job COMMAND` would start: the
job's service and everything it depends on. allmyram reads Compose with the
library and version nerdctl compose uses, and where Compose tools differ it
does what nerdctl does ([Principles](principles.md#do-what-nerdctl-does)).
The client does the reading; the runner and the warden see only the
finished job, so a runner never parses a file from a repo. The
[Compose files](../reference/compose.md) reference lists what happens to
each field.

### One pod, one localhost

A job's containers, services and the job's own, share one gVisor pod: one
network namespace, one cgroup, one set of limits. That is what keeps the
sandbox simple, and it costs two things. Two containers can't listen on
the same port, so allmyram refuses services that declare one twice. And
the services share the job's memory and CPUs, so a job with a database
needs `--memory` for both.

Each container sees only its own processes. A service often runs as root,
and if it could see the job's processes it could reach the job's
workspace, pads and artifacts through `/proc/<pid>/root`. SysV IPC stays
shared: gVisor gives every container in a pod one IPC namespace.

Real networking between containers, a pod per
service joined by CNI plugins as nerdctl compose's networks are, is
possible later; nothing here rules it out.

Names still work as in Compose. The warden writes a hosts file for each
run and mounts it at `/etc/hosts` in every container, as the kubelet does,
mapping every service's name and aliases to the pod's loopback. So
`postgres:5432` reaches the Postgres service, and the same Compose file
works under Docker. Every container, services included, goes out through
the runner's proxy, with the pod's own names and addresses in `NO_PROXY`
(and in `no_proxy`, since some clients read only the lowercase spelling),
so a service can fetch what it needs while starting, and a tool that
honours `NO_PROXY` reaches another service, or itself, directly.

### Waiting for services

Compose's `depends_on` with `condition: service_healthy` holds a container
back until a service passes its healthcheck. nerdctl compose ignores the
condition: it has no daemon, so nothing stays around to wait. allmyram's
runner already stays with every run, so it waits, as Docker does; that is
allmyram's largest deliberate difference from nerdctl.

The work is split by what each side may do. A healthcheck runs inside the
service's own container, with its image's programs (`pg_isready` is in the
Postgres image, not the job's), and only something holding containerd's
socket can run a command in another container. So the warden does only
the part it alone can, with two narrow operations: run a service's
declared healthcheck once, in that service's container, and start one more
container of the job. Everything else is the runner's: the timings, the retries, the order, and the record.
The warden's Create starts the containers that wait on nothing; the runner
then checks each awaited service on Docker's timing rules and starts each
container as its dependencies are met, services first and the job's own
container last. Nothing inside the sandbox can start the job's container
early.

The timing follows Docker's rules, including its first check, which comes
one interval after the service starts. A healthcheck that sets only `test`
gets Docker's 30-second interval, and so delays the job by at least 30
seconds;
setting `start_period` and a short `start_interval` lets the job start
soon after a quick service is ready.

The runner answers the client as soon as Create returns, so a run that
waits has an ID, a state and a time limit from the start. While it waits,
it is `WaitingForServices`, and `allmyram status` lists the services still
awaited. A service that exits, or keeps failing its check, ends the run
with a detail naming it, its last check's output and the end of its log.

### Where a container's writes go

A named volume that isn't a pad is per-run storage: the path in the
container's own filesystem, starting with what the image has there, as a
new Docker volume does. That lets a database's data volume stand
unchanged. Those writes must land on disk: a test database or build output
can outgrow what memory can spare, and memory-backed storage would count
against the job's limit. gVisor keeps each container's root filesystem
overlay in a file on the host, which runsc makes and unlinks at once, so
the unprivileged warden never has to remove files a service wrote as its own
user ([experiment 30](../experiments/30-file-backed-overlay.md)). Linux
runners pin that setting in `/etc/allmyram/containerd/runsc.toml`, and point
it at a directory under the runner's data directory, so these files count
against the same free-space floor as workspaces and pads; the Mac VM image
runs runsc on its defaults, which put them on the VM's system disk, beside
containerd's root. Nothing caps one container's file but the floor: a job
that fills the disk is stopped when free space falls under it.

One path is the exception. gVisor mounts a memory-backed tmpfs at `/tmp`
when the image's `/tmp` is empty and the image declares no `VOLUME` there,
so what a job writes under `/tmp` counts against its memory. The job's
container gets `HOME=/tmp` unless the job sets `HOME`, so caches written
under `HOME` are memory too, unless the image's `/tmp` has files or the
image declares `VOLUME /tmp`, when they are on disk.

### What a job left behind

Everything a job writes outside `/workspace` and its pads, in `/tmp` or the
rest of its root filesystem, is lost when its container exits. gVisor frees
the memory behind `/tmp` and deletes the overlay's file as the container ends,
before the warden can look, and nothing outside the sandbox can name files
inside it. So allmyram measures while the job runs, and keeps the peaks.

allmyram keeps `HOME` in `/tmp` and reports what that cost instead of moving
it. Every ten seconds the runner has the warden run a small program, the
probe, inside the job's container (`ExecSync`, as a healthcheck runs). It
reads `statfs` of `/` and `/tmp`, which gVisor answers exactly and at once:
`/tmp` is memory, and counts against the job's limit, and `/` is disk. When
either holds more than 256 MiB and has grown, the probe also walks the tree
to name the largest directories, at most once a minute, because a walk costs
the job's own CPU. Walking is needed for names only. Under gVisor a walk
undercounts small files in `/tmp`, which `statfs` doesn't, so the totals
come from `statfs` and the names from the walk
([experiment 35](../experiments/35-in-sandbox-probe.md)).

It is a sample, not a trace. The runner keeps each peak over the samples,
and a job that writes everything in its last ten seconds, or fills and then
empties `/tmp` between two samples, can be missed. A run's usage, with these
peaks, is written to its record as the run ends, so the client shows it
without waiting for the sandbox to be torn down, and it is lost only if the
runner restarts mid-run. The sink gets the two peaks and never a directory
name, since a name can say what a job is.

Why not a first process of our own that walks at exit? It would change what
every job runs as its first process. Running the probe beside the job leaves
the job's command as written, and costs a file and a brief process the job
can see. The [Linux runner reference](../reference/linux-runner.md#the-probe)
lists both.

## Reaching a server in a job

Some work has no verdict until a person has looked at it: an agent changes a
web app and asks whether it now does what was meant. So a job's command may
be a server, and `allmyram run --serve PORT` names the ports the laptop may
reach. It is still a batch job, with a snapshot, limits and an ending. Each
round of changes is a new run; pads keep its set-up warm.

`allmyram forward` listens on the laptop's loopback only. Each connection made
there is a session over one SSH connection to the runner that `forward` holds,
carried by the same tunnel as other commands. The runner accepts it only from the client key that
submitted the run, for a port the run declared, while the run is going. It
connects to the pod itself, at the address the warden gave when it started
the run. On a Linux runner that is a plain TCP connection. On a Mac the pods
are inside the runner's VM, so the runner reaches them through the SSH
connection Lima keeps to the VM. It first asks there whether anything listens
on the port, since `ssh` does not say when it has connected.

A server never finishes on its own, and a forgotten one holds the owner's
memory, which preemption can't yet take back. So a serving run has an idle
clock beside its time limit, and only use moves it: bytes through a forward,
or the run's owner asking for one. Leaving `forward` attached is not enough.
Asking counts so that waiting out a long set-up keeps the run alive. A run
the clock stops ends as `Idle`, which is neither a failure of the job nor a
cancel. It publishes no pads: what a preview wrote, such as demo data, has
no place in the cache the next test starts from.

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
run, a [serving run](#reaching-a-server-in-a-job) stopped as unused, a run
that failed to start, one whose job's own container never
started (as when it ended while it waited for its services), one whose
sandbox was lost, or one cut off by a runner restart. Whether the job's
container started is what containerd reports to the warden as it stops
the run, so a run that ran out of time just as its job was being started
publishes exactly when the job really did start. When the warden can't
tell (the run's pod was already gone, as after a Stop whose answer was
lost, or containerd could not say within 5 seconds), nothing is published, and each
writable pad says the runner could not confirm the job's container ran. With two
global-pad jobs finishing in turn, the later one wins. A pad that can't be
prepared makes the run fail to start, with the reason, and never runs the job
cold.

Cloning is cheap only on a copy-on-write filesystem: ZFS, btrfs or XFS with
reflinks. Elsewhere the runner copies each pad in full and warns. Pads may use
the disk down to the smaller of 10% of the filesystem and 40 GiB free (the
runner config `pads_free_floor_bytes` overrides this). When free space falls
below that, the runner deletes versions, those over their soft maximum
first, then the least recently used.

## Artifacts

A job that has files to hand back, such as screenshots or a test result
bundle, writes them into the directory named by `ALLMYRAM_ARTIFACTS`. It
is the run's own, beside its workspace and apart from pads, and only the
job's own container gets it; its services do not. A native macOS job finds
it in its command's environment, in the guest.

When the laptop submits a run, it sends a public hybrid age recipient
over the authenticated SSH connection. The runner records that recipient
and the fingerprint of the SSH client key that submitted the run.

When the run ends, however it ended, unless it never started, the
directory is archived with tar, compressed with zstd and encrypted to
that recipient with age. The warden builds the archive,
or for a native macOS guest the Mac does, encrypting the guest's `tar`
stream as it reads it, before the guest is deleted; either way only
ciphertext is written out. The runner moves the archive into its artifacts store and records on the run
the file count, the archive's size and when it expires. Links, special
files and files the warden could not read are left out and counted. Over
1 GiB of file content nothing is kept, and the run records why; no
artifact failure changes the job's result. While the job runs, and until
they are archived, its files are plaintext where it wrote them, as its
workspace is: on a Linux runner's disk, on the disk of a Mac runner's VM,
or in a native job's guest. Once archived they are removed, and the
runner holds only the archive, which it cannot open: the key that opens
it is on the laptop alone. Files a runner or its VM stopped before
archiving or removing stay where they are until its next start deals
with them, and, as with a workspace, files it fails to remove stay too.

Only the laptop that submitted the run can fetch it. The runner serves the
archive to a session whose client key matches the recorded fingerprint and
answers any other laptop exactly as it would for a run with no artifacts.
The laptop decrypts and unpacks it, then confirms, and the runner deletes
it. `allmyram run` and `attach` do this as the run ends, into
`./allmyram-artifacts/RUN` unless `--artifacts-dir` names another
directory; `allmyram artifacts RUN` does it later, for a fetch that was
interrupted or failed. The files land together or not at all, readable by
their owner alone, and never over a directory already there. They are
plaintext on the laptop, so they must not ride along with the next job:
each run's snapshot leaves the artifacts directory out, and a directory
the client makes holds a `.gitignore` that ignores it, for git's sake.

An unfetched archive waits 24 times as long as the run took, at least an
hour and at most a week, counted from when it was stored: a 30-second job
keeps its files an hour, an hour-long job a day. The laptop sends the
artifact key's expiry with the recipient. The runner caps the archive's
lifetime at that date. If a long job finishes after the key expires,
the runner discards the archive and reports why. The job can run to
completion even if the key expires.

The runner deletes a stored archive earlier in two cases. When the data filesystem falls under the
[free-space floor](../reference/linux-runner.md#the-free-space-floor), it
deletes unfetched archives, nearest expiry first, until it is above the
floor again, and stops running jobs only if that was not enough; archives
kept on another filesystem than the one the floor watches are left alone.
When it learns that a client key was revoked, from a laptop's trust
exchange or from the revocations it holds as it starts, it deletes the
archives of that key's runs, and keeps none for its runs that end later:
that laptop can no longer connect to fetch them. Revoking a key does not
make a copy of an archive that has already left the runner unreadable to
whoever holds the old key. Each deletion is recorded on the run, so a
later fetch by the submitting laptop says why the files are gone:
fetched, expired or removed to free disk. An archive a crash left with no
record keeping it is removed at the next start, and none is ever served
half written.

## What the sink sees

The sink is the always-on half of the tracker. Each runner sends it a
heartbeat every 30 seconds, every job's output, a record of how each run
ended, and the log lines from its handling of runs. Proxy decisions stay in
the runner's journal. A heartbeat says how much
memory and CPU the owner left idle, how much of that jobs used, whether the
host was under pressure, and what allmyram itself cost. The memory counted
as idle is what the kernel can free, a share of the ZFS cache above its minimum (half, by default)
and the memory jobs hold that can't be reclaimed, less a reserve for the
owner; [Heartbeat metrics](../reference/linux-runner.md#heartbeat-metrics)
lists every metric. Together they answer
the questions lending a machine raises: is this hurting the owner, and is it
worth it?

The sink dials the runners, never the other way round. In tailcat the side
that dials runs a client node with its own WireGuard engine, and there are
far fewer sinks than runners, so this keeps that cost off every runner.

A runner holds what the sink hasn't confirmed in a small RAM buffer, and
spills to disk when the sink is away or falling behind, so a short outage
loses nothing and no outage slows a job. Spilled telemetry is capped (64 MiB
by default); past the cap the runner drops the oldest and counts what it
dropped. A restart during a long backlog sends part of it again, so the
sink's files can hold a record twice; telemetry is best effort, and allmyram
accepts that. The sink interprets nothing: it appends OTLP JSON lines to hourly files,
which costs almost no memory. Interpreting them happens only while someone
looks, with DuckDB reading the files in place. The tracker's UI isn't built
yet; [How to collect telemetry with a sink](../how-to/collect-telemetry-with-a-sink.md)
shows the DuckDB views that stand in for it.

## How a run ends

Every run ends in a state that says what happened. A vanished runner or a
preempted job is never reported as passed.

A batch job is Starting, then Running, and ends either Exited (the job
finished on its own, or hit its time limit) or Stopped (something ended it
from outside). A job whose container waits for a service's health is
WaitingForServices in between. A run that has ended also carries a reason,
shown on each arrow:

```mermaid
stateDiagram-v2
    direction LR
    [*] --> Starting
    Starting --> Running: pod up
    Starting --> WaitingForServices: pod up, services awaited
    Starting --> Stopped: StartFailed · Cancelled
    WaitingForServices --> Running: job's container started
    WaitingForServices --> Stopped: StartFailed · Cancelled · RunnerRestarted · Error · Idle
    WaitingForServices --> Exited: TimedOut
    Running --> Exited: Completed · Error · OOMKilled
    Running --> Exited: TimedOut (2 h default)
    Running --> Stopped: Cancelled · RunnerRestarted · Idle · Preempted
```

Preempted is designed but not built yet. A runner that vanishes can't record
anything, so the client gives up on it after a while without contact, says
when it last heard from the runner, and says the run may still be running
there, with the command to reattach.

Service jobs are designed but not built yet; a [serving
run](#reaching-a-server-in-a-job), a batch job with an idle clock, is the
first piece of them. A service job will hold a lease for as long as its
requester's session is live:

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
within its own limits. On a Linux host, `allmyram.slice`, which holds every
job, the warden and containerd, has `cpu.idle` and the lowest `io.weight`, so
the owner's processes win the CPU, and the disk where the host uses the BFQ
scheduler or `io.cost`. Each job's slice has `cpu.idle` too, which ranks it
against the other jobs only. On a Mac nothing lowers the VM's priority.
A restarted runner stops any sandbox it has no record of, so nothing runs on
without supervision.
