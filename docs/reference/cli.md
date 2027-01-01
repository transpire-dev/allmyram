# Command line

`allmyram` is one binary for the laptop, the runner and the sink.
`allmyram <command> -h` prints each command's own help. The laptop's
commands read `~/.config/allmyram/client.json` unless `--config` names
another file.

When a laptop message tells you to run another command, for instance
`allmyram renew NAME`, it names `--config PATH` as well if you ran with a
config other than the default, so you can paste the command as printed. The
flag goes before any operands: `allmyram renew --config PATH NAME`. A
message printed on a runner, such as the one that says to run
`allmyram invite` on the laptop, cannot know the laptop's config, so add
`--config` yourself if you use one.

## Commands

### On the laptop

| Command | Does |
|---|---|
| `run` | runs a command on a runner against a snapshot of this working tree |
| `attach RUN` | follows a run's output from its start until it ends |
| `status RUN` | prints a run's state as JSON |
| `cancel RUN` | stops a run |
| `forward RUN PORT` | carries connections from a port on this laptop to a port a run serves (see [`allmyram forward`](#allmyram-forward)) |
| `artifacts RUN` | fetches a run's artifacts when `run` or `attach` did not (see [`allmyram artifacts`](#allmyram-artifacts)) |
| `runs` | lists the runs this laptop submitted, with what the sink knows of them (see [`allmyram runs`](#allmyram-runs)) |
| `archive DIR` | saves run history or sink telemetry for offline queries (see [`allmyram archive`](#allmyram-archive)) |
| `hoard` | shows the health of every runner, the sink and this laptop's keys (see [`allmyram hoard`](#allmyram-hoard)) |
| `watch` | prints the hoard as it changes, one JSON event a line, until interrupted (see [`allmyram watch`](#allmyram-watch)) |
| `serve` | answers the hoard's questions over HTTP on loopback, for the Mac app; a viewer starts it (see [`allmyram serve`](#allmyram-serve)) |
| `init` | sets up the laptop from the owner key: Hoard's, or one in an ssh-agent (see [`allmyram init`](#allmyram-init)) |
| `setup-state` | prints, as JSON, whether this laptop is set up; Hoard reads it (see [`allmyram setup-state`](setup-state.md)) |
| `invite` | invites a runner, or with `--sink` the sink, and approves its join |
| `info` | prints this `allmyram`'s version, the keys, certificates, runners, sink and revocations; never prompts |
| `renew-day-key` | gets a new day key now (the owner key may ask you to approve) |
| `renew NAME` | sends a runner or the sink a new host certificate now, also after it expired |
| `revoke KEY` | revokes a client key on every runner and the sink |
| `rotate-client-key` | replaces this laptop's client key and revokes the old one on every runner and the sink |
| `remove NAME` | drops a runner or the sink from `client.json` |
| `sync-sink` | sends the sink the runner list and revocations, and renews its certificate when under 10 days are left |
| `sink-query NAME` | runs one of the sink's named queries and prints its rows (see [`allmyram sink-query`](#allmyram-sink-query)) |
| `client-key` | prints this laptop's tailcat node key, creating it (mode 0600) the first time |
| `tunnel` | the process every command above reaches a runner through; started by them, never by hand (see [the tunnel](#the-tunnel)) |

`run`, `attach`, `status`, `cancel` and `forward` take `--runner NAME`, the
runner's name in `client.json`. `artifacts` takes it too, and without it finds the
runner in this laptop's [ledger](#allmyram-runs). `attach` takes
`--artifacts-dir DIR`, as `run` does. They, `invite` and `join` take
`--verbose`, which shows tailcat's connection log: `invite` and `join`
print it to stderr; `run`, `attach`, `status`, `cancel`, `forward` and
`artifacts` print the path of the tunnel's log (see [the tunnel](#the-tunnel)), which
holds it.

### On a runner or the sink

| Command | Does |
|---|---|
| `runner` | the runner service; reads `--config`, default `/etc/allmyram/runner.json`; a Mac's LaunchAgent points it at the state directory's |
| `join` | joins a Linux runner from an invite (`allmyram-warden install --join` runs it), or with `--sink` a Linux sink (`allmyram-warden install --role sink --join` runs it) |
| `sink` | the sink service |
| `install` | installs, joins or upgrades a Mac runner, or with `--role sink` a Mac sink, as the Mac's owner; macOS only (see [Mac runner](mac-runner.md#allmyram-install) and [Add the sink on a Mac](../how-to/collect-telemetry-with-a-sink.md#add-the-sink-on-a-mac)) |
| `proxy` | the egress proxy alone, inside the Mac runner's VM: `--listen ADDR` (no wildcard); `--pods DIR`, a file per pod IP naming its run; and `--host-networks FILE`, the Mac's networks, one prefix per line, refused as the proxy's own and read for every request, which is refused while the file can't be read |
| `fetch` | downloads one file over HTTPS as an unprivileged user; the installer runs it for gVisor, so no network-facing code runs as root |
| `git-ssh` | git's ssh during `run`; not for direct use |

### On any machine

| Command | Does |
|---|---|
| `--version` | prints this binary's version (see [`allmyram --version`](#allmyram-version)) |
| `link-cli` | makes `~/.local/bin/allmyram` a link to this binary (see [`allmyram link-cli`](link-cli.md)) |
| `link-skill` | installs the `using-allmyram` skill for coding agents, which this binary carries, into `~/.claude/skills` and `~/.agents/skills` (see [`allmyram link-skill`](link-skill.md)) |

## `allmyram --version`

```
allmyram --version
allmyram-warden --version
```

`--version` takes no arguments. It prints the version, the commit and the Go
version, one per line, and exits 0. A release binary prints:

```
allmyram vX.Y.Z
commit 7e5ca91a5a39e97f1409664e4dc96ccd1c5cfe4d
go1.27.4
```

The first line is the program's name and the version Go recorded when it
built the binary: the release tag, such as `vX.Y.Z`, for a release or for
a build from a clean checkout at that tag; otherwise a pseudo-version
naming the commit, ending in `+dirty` when the checkout had changes. A
build with no version recorded shows `(devel)`. The second line is the
commit it was built from, followed by ` (modified)` when the checkout had
changes; it is missing when the build recorded no commit, as with
`go install`. The last line is the Go version that built it.

## `allmyram fetch`

```
allmyram fetch --url URL --out FILE --max-bytes N
```

The installer runs it as `allmyram-fetch`; it needs no root and isn't meant
for direct use. It downloads `URL`, which must be `https://`, and writes
`FILE` (0644) only after a 200 response whose whole body fits in
`--max-bytes`. It goes
through a temporary file in `FILE`'s directory, so a failed download leaves
nothing, and it refuses a redirect that leaves HTTPS or a tenth redirect.
It gives up if connecting takes over 60 seconds or the transfer over 10
minutes. It checks no checksum: the installer checks gVisor's on a copy that
only root can touch. All three flags are required; it exits 0 on success, 1
when the download fails, and 2 on a usage error.

## `allmyram-warden`

A second binary, for a Linux host, that also serves the warden
(`allmyram-warden -config FILE`, which `allmyram-warden.service` runs). Its
two subcommands run as root and are what installs and removes allmyram on
a host. [Linux runner](linux-runner.md#allmyram-warden-install) has the
details and the files they touch. The binary must sit beside `allmyram` when
it installs, since it copies `allmyram` into `/usr/local/bin`.

| Command | Does |
|---|---|
| `install` | installs a runner (the default) or a sink, joins it, and starts it |
| `uninstall` | removes what install added; `--purge` also removes settings, keys, data and users |
| `--version` | prints this binary's version (see [`allmyram --version`](#allmyram-version)) |

| Exit | Meaning |
|---|---|
| 0 | `install`: the runner's egress self-check passed, or the sink is joined and running. `uninstall`: done, or nothing installed |
| 1 | the command failed |
| 2 | a usage error, or `install` finished but the host hasn't joined yet |

## `allmyram run`

```
allmyram run --runner NAME [flags] -- COMMAND [ARG...]
```

By default the job comes from the repo’s Compose files when it has them: the job
service (`job` unless `--service` names another) runs COMMAND, with every
service it depends on beside it. [Compose files](compose.md) says how the
files are found and what each field does.

| Flag | Default | Meaning |
|---|---|---|
| `--target macos` | Linux container | run an offline command in a fresh [macOS guest](mac-runner.md#native-macos-jobs) on an opted-in Mac, ignoring Compose. Accepts a time limit but no container flags |
| `--image` | the Compose job service's | container image to run COMMAND in; required for Linux without a Compose job service |
| `--runner` | required unless `--dry-run` | the runner, by its name in `client.json` |
| `--cpus` | `4` | CPU limit in CPUs; fractions allowed, from 0.01 to 100000 |
| `--memory` | `4G` | memory limit: bytes, or a number with K, M, G or T (powers of 1024); at most 1 PiB |
| `--pids` | `4096` | limit on the host tasks in the job's cgroup (`pids.max`); under gVisor those are the sandbox's own threads, not the job's processes one for one. At most 4194304, the Linux kernel's own maximum |
| `--time-limit` | the runner's, normally `2h` | stop the job after this long |
| `--workdir` | the job service's `working_dir`, else the repo's top level | directory to run COMMAND in, relative to the top level |
| `--entrypoint EXE` | the job service's `entrypoint`, else the image's | the executable to run COMMAND through, as `nerdctl run --entrypoint`; `""` runs COMMAND directly |
| `--env K=V` | | set in the job's environment, over the job service's; repeatable |
| `--pad NAME:PATH[:OPTION...]` | | a scratch pad of this repo; repeatable. Naming a Compose pad replaces its path and the options given |
| `--global-pad NAME:PATH[:OPTION...]` | | a scratch pad shared by every repo on the runner; repeatable |
| `--gpu` | | ask for the runner's GPU (beta) |
| `--compose-file FILE` | found by searching | a Compose file to read instead of searching; relative to the current directory; repeatable, merged in order |
| `--no-compose` | | ignore the repo's Compose files; not with `--compose-file` or `--service` |
| `--service NAME` | `job` | the Compose service to run COMMAND in |
| `--serve PORT` | | a TCP port the job serves, which [`forward`](#allmyram-forward) may then reach; repeatable, at most 8, from 1 to 65535, none twice; not with `--target macos` (see [Serving runs](#serving-runs)) |
| `--idle DURATION` | `30m` | with `--serve` only: stop the run once nothing has used a forward for this long; at least `1m` |
| `--dry-run` | | print the job as JSON on stdout and exit, without contacting a runner; with `--serve`, an object holding `job` and `serve` |
| `--detach` | | exit 0 once the runner has accepted the run, with the run ID alone on stdout, and leave the run going (see [Detached runs](#detached-runs)); not with `--dry-run` or `--artifacts-dir` |
| `--artifacts-dir DIR` | `./allmyram-artifacts` | where the job's artifacts are fetched to when it ends, as `DIR/RUN`; a relative DIR is from the current directory. The snapshot leaves DIR out, so it may not be the repo's top level or hold it |

COMMAND runs through the job's entrypoint, as `nerdctl run` does:
`--entrypoint` when given, else the job service's `entrypoint` when Compose
sets one (none when it is `[]` or `""`), and otherwise the image's.
`--entrypoint EXE` runs COMMAND as EXE's arguments, and `--entrypoint ""`
runs COMMAND with no entrypoint at all.
`--cpus`, `--memory`, `--pids`, `--time-limit` and `--gpu` cover every
container of the job together. The runner and the warden check the limits
too, whatever the client sent, and refuse a job outside them.

A job takes at most 8 pads. Pad options:

| Option | Meaning |
|---|---|
| `ro` | mount the pad read-only and never publish it |
| `fresh` | start the pad empty; not with `ro` |
| `max=SIZE` | soft size limit, such as `2G`; a pad over it is reported and cleaned up first |

### Serving runs

A run with `--serve` is a job whose command, or one of whose services, is a
server. It differs from any other run in two ways: the laptop that
submitted it may [forward](#allmyram-forward) to the ports it declared, and
it has an idle clock. The server must listen on `0.0.0.0`, not only on
`127.0.0.1`.

The idle clock starts once the runner has created the run's sandbox, which
is normally when it answers the submit, so it covers any wait for services.
A run is stopped, with reason `Idle` and detail `nothing used a forward for
30m` (naming its idle length), when this long has passed with neither:

- bytes moving, either way, on a forwarded connection; nor
- the laptop that submitted the run asking for a forward to a declared
  port, whether or not it connected. Each connection `forward` accepts asks
  for one, as does each try while it waits for the port.

A `forward` that carries nothing does not keep its run alive. The time limit
applies as to any run. A run stopped as `Idle` publishes none of its pads.

A runner too old to know
`--serve` refuses the submit, and `run` says to upgrade it.

### Detached runs

With `--detach`, `run` sends the snapshot, submits the job, records the
submit and the run ID in the ledger, asks the runner whether the run failed
to start, prints the run ID alone on stdout and exits 0. The runner normally
answers the submit once it has created the run's sandbox (a submit retried
after a lost reply may find the run still starting), so the job's command
may still be waiting for its services, and may yet fail to start; `status`
and `attach` then say so. The runner needs
nothing more from the client. Before the run ID is printed, Ctrl-C or
SIGTERM cancels the run and exits as an interrupted attached `run` does
(see [Exit codes](#exit-codes)); after it,
a signal to the client reaches no run. stdout never carries anything but
the run ID, even when such a cancel finds the job already finished: its
output is left for `attach`. Besides the warnings any `run` prints, stderr
gets this line:

```
allmyram: run RUN goes on without this client; follow it with: allmyram attach --runner NAME RUN
```

A refused or failed submit exits as `run` does (see [Exit codes](#exit-codes)),
and so does a run that has already failed to start, with 125 and nothing on
stdout. If the run ID cannot be written to stdout, `run` exits 125 and
names the run, which goes on, on stderr.
What an attached `run` does after the submit is left to later commands:

| Attached `run` | After `--detach` |
|---|---|
| prints the job's output | `attach` prints it from the start |
| exits with the job's exit status | `attach` exits with it; `status` shows it in `exit_code` |
| fetches the artifacts | `attach` (with its `--artifacts-dir`) or `artifacts` (with `--dir`) |
| records how the run ended in the ledger | `attach` records it; with a sink, `runs` and Hoard record the sink's ending |
| prints usage and pad warnings | `attach` prints them |

`status` shows how a run ended but records nothing in the ledger. Without
a sink, a detached run that is never attached stays `started` in `runs`.

### What `run` prints when the job ends

When the runner measured the run, `run` prints this to stderr before any
message about how the run ended, whatever its exit status:

```
allmyram: run RUN used MEM of memory at its peak and CPU of CPU time; /tmp held at most TMP in memory, and at most DISK sat on disk outside /workspace and pads
```

- `MEM` is the most memory the job's cgroup held. It includes `/tmp`. For
  a native macOS run it is a sampled sum over the guest's processes, as the
  [Mac runner reference](mac-runner.md#native-macos-jobs) says.
- `CPU` is the CPU time the job's cgroup used.
- `TMP` is the most `/tmp` held, when it is a memory filesystem of its own,
  which it is unless the image declares `VOLUME /tmp` or has files in its
  `/tmp`. A `VOLUME` is in neither figure, whatever the image has there;
  otherwise a `/tmp` with files in it is part of the root filesystem and
  counts under `DISK`.
- `DISK` is the most the job had written to its root filesystem, outside
  `/workspace` and the pads, counted as the sandbox holds it, in whole pages.

Without the measurement, as from a runner that doesn't make it, the line
is left out; a run measured only by its cgroup ends the line after `CPU`.
A `MEM` or `CPU` of 0 was not measured and is left out with its words: a
native macOS run, which measures no CPU, ends the line after `at its peak`.
`TMP` and `DISK` print even at `0 B`; a `TMP` of `0 B` can also mean `/tmp`
is not a memory filesystem of its own, as above.
When `TMP` or `DISK` is over 256 MiB there is one more line for each:

```
allmyram: run RUN held TMP in /tmp (memory, counts against --memory), largest PATH SIZE; a cache there belongs in a pad (see --pad)
allmyram: run RUN wrote DISK to disk outside /workspace and pads, lost when it ends, largest PATH SIZE; a cache there belongs in a pad (see --pad)
```

`, largest PATH SIZE` is the biggest directory the runner's walk found there
(`at least SIZE` when the walk stopped early); it is left out when the walk
found none.

When the job left files in `$ALLMYRAM_ARTIFACTS` and the runner kept them
for this laptop, `run` then fetches them, decrypts them and unpacks them
into `--artifacts-dir`/RUN, and prints one of these (`attach` does the
same, with its own `--artifacts-dir`):

```
allmyram: run RUN's artifacts (N files, SIZE) are in DIR/RUN
allmyram: run RUN's artifacts were not kept: REASON
allmyram: run RUN's artifacts are still being archived; fetch them with: allmyram artifacts --runner NAME RUN
allmyram: could not fetch run RUN's artifacts: ERROR; fetch them until TIME with: allmyram artifacts --runner NAME RUN
```

- After the first, `allmyram: N entries were left out (links, special
  files or unreadable)` says how many the runner left out of the archive,
  and `allmyram: warning:` says when the runner could not be told of the
  fetch; it then keeps its copy until it expires.
- `REASON` is the runner's, such as `artifacts over 1 GiB, not kept`.
- `TIME` is when the runner deletes them unfetched, in local time. When
  they are gone from the runner (fetched already, expired, removed to free
  its disk or because the key was revoked), the line ends with why and
  offers no command.

None of these changes `run`'s exit status. A run whose job left no files
prints nothing of them, and a laptop that did not submit the run is told
nothing of them. `DIR/RUN` is never overwritten: when it is already there,
the fetch fails, naming it, and the runner keeps its copy. The files arrive
together or not at all, and `DIR/RUN` is mode 0700, whatever `DIR` allows.
A `DIR` that the client makes gets a `.gitignore` that ignores everything
in it, as does `./allmyram-artifacts` whenever it lacks one; a directory you
named that is already there is left as it is. Either way the next run's
snapshot leaves `DIR` out, tracked files and all, when it is inside the
working tree.

### The job's `/workspace`

The job's main container has the snapshot's files at `/workspace`, owned by
the job's user, and a git repository there:

| Git sees | Value |
|---|---|
| `HEAD` | the snapshot commit: a commit made by `allmyram run` (author `allmyram <allmyram@localhost>`, message `allmyram run`) whose tree is the working tree as sent |
| history | none. The repository is shallow at the snapshot: `git log` shows one commit, and `git cat-file -p HEAD` still names the commit your `HEAD` was at as its parent, which is not in the repository |
| branch | the branch your working tree is on; a detached `HEAD` when it was detached, or its name is not a valid branch name |
| index | the snapshot's tree; `git status` is clean until the job changes something |
| objects | the snapshot commit's own, copied; no other snapshot's and no link to the runner's repository store |
| remotes, tags, hooks, stash | none |
| reflog | empty when the job starts |
| object format | the runner's, which follows your repository's (SHA-1 or SHA-256) |

The repository costs the runner a depth-1 fetch before the job starts, and
disk space for the snapshot's objects, compressed. Every regular file under
`.git` (the objects, the index and the rest) counts against the runner's `max_workspace_bytes`,
and its entries against `max_workspace_entries`, with the snapshot's files. A snapshot over either is refused; the byte refusal found after the
fetch says how much of the size is files and how much is `.git`. Measured, the objects
were 7.9 MiB for a 35 MiB tree of 3,145 files, in 0.4 s on one Linux host, and up to the snapshot's own size
for files that don't compress. The first git command that checks the working
tree, such as `git status`, reads every file once to find it clean (0.12 s for
that tree).

A snapshot holding a path named `.git`, at any depth, is refused. Git does
not store such a path, so only a hand-built repository has one. Scratch pads
cannot be mounted at or under `/workspace`, so none appears in `git status`.
The `.git` directory is there for every job; an image without git need not
have it, and a command that scans or packages `/workspace` sees `.git`.

## Exit codes

`run` and `attach` exit with the job's exit status, except (`run --detach`
exits 0 once the runner has accepted the run):

| Code | Meaning |
|---|---|
| 122 | the runner stopped a [serving run](#serving-runs) because nothing used a forward for its idle length |
| 123 | the runner stopped the job because its disk was nearly full |
| 124 | the job hit its time limit |
| 125 | allmyram itself failed (a usage error or refused Compose file included), or the job never started (a service that never became healthy included) or lost its sandbox |
| 126 | the runner restarted under the job, stayed unreachable for 10 minutes, or could not confirm a cancel |
| 130 | the run was cancelled |

A runner whose disk is nearly full refuses a new run: `allmyram: runner "smaug": the runner's disk is nearly full (...); try again when space has been freed`, with exit 125 after the client's retries. See [the free-space floor](linux-runner.md#the-free-space-floor). A finished run whose output the runner deleted to get back above that floor exits as above, by how the run ended; `attach` prints none of its output and warns `allmyram: warning: runner "smaug" deleted run RUN's output to free disk space`.

`git-ssh` exits with the remote command's status, or 255, as ssh does.
[`forward`](#allmyram-forward) has its own. The
other commands exit 0 on success, 1 when the operation failed, and 2 on a
usage error. `cancel` exits 1 when the run has ended but its sandbox isn't
stopped yet; a run whose job is stopped and whose artifacts are being
archived counts as stopped.

## `allmyram status` output

A JSON object:

| Field | Meaning |
|---|---|
| `run_id` | the run |
| `state` | `Starting`, `WaitingForServices`, `Running`, `Exited` or `Stopped`; `WaitingForServices` means the job's container waits for services to pass their healthchecks |
| `exit_code` | the job's exit code |
| `reason` | why the run ended: `Completed`, `Error`, `OOMKilled`, `TimedOut`, `DiskFull`, `Idle`, `StartFailed`, `Cancelled` or `RunnerRestarted`; `DiskFull` means the runner stopped the run because its disk was nearly full, and `Idle` that it stopped a [serving run](#serving-runs) nothing had used |
| `detail` | why a run failed to start; for a service, its name, the last check's output and the end of its log. For an `Idle` run, `nothing used a forward for 30m` (naming its idle length) |
| `waiting_for` | while `WaitingForServices`, the services whose health a container not yet started still waits on |
| `created`, `finished` | times |
| `teardown_pending` | the run ended but its sandbox isn't stopped yet |
| `pads` | what became of each scratch pad |
| `usage` | what the run used; see below. Absent for a run nothing was measured for, as one an older runner finished |
| `artifacts` | what became of the run's artifacts; see below. Shown only to the laptop that submitted the run. Absent while the runner has recorded nothing of them, as for a run whose job wrote none; when it recorded that none were kept, `not_kept` says why |
| `serve` | for a [serving run](#serving-runs), `ports` and `idle`, the idle length as a Go duration string such as `30m0s`. Absent for other runs |
| `idle_stop_at` | when a serving run will be stopped if nothing uses a forward before then, in UTC. Absent once the run has ended, before its idle clock starts, and for other runs |

`usage`, in all once the run has ended, and for a run that is still going the figures so far (the memory peak and CPU time the runner last read, and the peaks of its probes; absent until the runner has read the first):

| Field | Meaning |
|---|---|
| `memory_peak_bytes` | the most memory the job's cgroup held, `/tmp` included; for a native macOS run, the largest [sampled sum](mac-runner.md#native-macos-jobs) |
| `cpu_seconds` | CPU time the job's cgroup used; 0 for a native macOS run, which measures no CPU |
| `discarded` | what the job left behind; absent when no measurement worked |
| `discarded.tmp_peak_bytes` | the most `/tmp` held in memory; 0 when `/tmp` is part of the root filesystem or a `VOLUME` |
| `discarded.overlay_peak_bytes` | the most the job had written to its root filesystem, outside `/workspace` and pads: disk |
| `discarded.largest` | up to 10 directories, biggest first, from the walk nearest each peak: `path`, `bytes`, and `memory` true for `/tmp`'s. Present only when a walk ran, which needs `tmp_peak_bytes` or `overlay_peak_bytes` over 256 MiB |
| `discarded.largest_truncated` | a walk stopped at a cap or could not keep every directory, so `largest` is a lower bound |

`artifacts`:

| Field | Meaning |
|---|---|
| `files` | how many files the archive holds |
| `bytes` | the encrypted archive's size |
| `skipped` | entries left out: links, special files, and files the runner could not read |
| `expires` | when the runner deletes the archive unfetched |
| `not_kept` | why none were kept, such as `artifacts over 1 GiB, not kept` |
| `gone` | why the archive is no longer on the runner: `fetched`, `expired`, `disk` (removed to free disk), `revoked` (its key was revoked) or `missing` |
| `gone_at` | when it went |

Both peaks are the largest of samples taken while the job ran, not of every
moment. The [Linux runner reference](linux-runner.md#the-probe) says how
they are measured.

## `allmyram forward`

```
allmyram forward [--config PATH] --runner NAME [--local PORT] [--verbose] RUN PORT
```

Listens on `127.0.0.1` and `::1`, on the same port, and carries each
connection made there to port PORT of the [serving run](#serving-runs) RUN,
until the run ends or it is interrupted. On a machine with no IPv6 loopback it
listens on `127.0.0.1` alone. A port is taken when another program has either
address; without `--local` it tries up to 10 free ports. Only the laptop that submitted the run may forward to it, and
only to a port the run declared with `--serve`.

| Flag | Default | Meaning |
|---|---|---|
| `--runner NAME` | required | the runner, by its name in `client.json` |
| `--local PORT` | `0`, a free port | the port to listen on |
| `--config` | `~/.config/allmyram/client.json` | the client config |
| `--verbose` | | as for `run` |

It prints `http://localhost:PORT`, alone on stdout, once, when the run's port
has accepted a connection. Until then it tries every 2 seconds, and prints
what the runner is waiting for on stderr, each time that changes, prefixed
`allmyram forward: `, such as:

```
allmyram forward: waiting for services
allmyram forward: nothing is listening on port 8000; a server must listen on 0.0.0.0, not 127.0.0.1
```

It keeps one connection to the runner, with a session over it for each local
connection. If that connection is lost it reconnects, and local connections
accepted meanwhile wait up to 10 seconds, then are reset. A local connection
that finds the port not ready is reset. The runner carries at most 64 connections
to a run at once. After the URL is printed, a connection the runner refuses
for another reason, such as one past the 64, is reset, with
`allmyram forward: closed a connection: REASON` on stderr. So is an open one
whose connection to the run breaks, with the reason
`the connection to port PORT of run RUN broke`.

An open local connection ends cleanly only when the runner reports that the
run's server ended the stream. When the stream is cut short, because the
runner was lost, the run ended, the runner's connection to the pod broke or
`forward` stopped, the local connection is reset. A Mac runner cannot see every
break: a connection that the server resets, or that is lost with the runner's
SSH connection to its VM, reaches it as a normal end of stream, and the local
connection ends cleanly.

While it cannot reach the runner it says why, once for each outage, in a line
starting `allmyram forward: ` and ending `; reconnecting`. After 10 minutes
without contact it gives up:

```
allmyram forward: gave up on runner "NAME" after 10m0s without contact (...); run RUN may still be running there
```

After printing the URL, it asks for the run's status every 5 seconds and
whenever a session fails. When the run has ended it prints how, closes the
port and exits:

```
allmyram forward: run RUN ended: Idle (nothing used a forward for 30m)
```

Ctrl-C or SIGTERM closes the port and leaves the run going.

| Exit | Meaning |
|---|---|
| 0 | interrupted by Ctrl-C or SIGTERM |
| 1 | the client config cannot be loaded; it cannot listen, as when the `--local` port is taken or no free port is found; before the URL, the runner refused the forward for a reason other than the port not being ready or the run having ended, such as an unknown run, a run that is not this laptop's or does not serve PORT, too many forwards, or `could not connect to port N of run RUN (details in the runner's log)`; after the URL, the runner refused the status request twice running; or the connection to the runner failed in a way retrying cannot mend |
| 2 | a usage error, a PORT outside 1 to 65535 or a `--local` outside 0 to 65535 included |
| 126 | the runner stayed unreachable for 10 minutes |
| as `attach` | the run has ended, before or after the URL was printed: 122, 124, 130, the job's own exit status and so on (see [Exit codes](#exit-codes)) |

## `allmyram artifacts`

```
allmyram artifacts [--runner NAME] [--dir DIR] RUN
```

Fetches a run's artifacts, the files its job left in `$ALLMYRAM_ARTIFACTS`,
when `run` or `attach` did not: it was interrupted, the fetch failed, or the
artifacts were still being archived. It decrypts and unpacks them into
`DIR/RUN`, prints `run RUN's artifacts (N files, SIZE) are in DIR/RUN` on
stdout, and tells the runner, which then deletes its copy. Only the laptop
that submitted the run can fetch them, until they expire: 24 times the
run's duration, at least an hour and at most a week, from when the runner
stored them. The artifact key's expiry can shorten this window. If the
key has expired when the archive is made, the runner reports
`artifact decryption key expired` and discards the archive. The job
keeps its exit status. The destination is handled as for
[`run`](#what-run-prints-when-the-job-ends): never overwritten, mode 0700,
and a `.gitignore` in a `DIR` the client makes.

The laptop stores up to three hybrid age private keys in
`artifact-keys.json` beside `client.json` (mode 0600). The first submission
creates a key. Once it is seven days old, the next submission creates
another. Each key can decrypt archives for 21 days from creation,
independent of day key renewal. The client drops expired keys when it
next opens the file to submit a run or decrypt an archive. On an idle
laptop the file stays on disk. Anyone with a copy of a key can still
decrypt a matching archive, even after the client drops the key.

| Flag | Default | Meaning |
|---|---|---|
| `--runner NAME` | the run's runner in this laptop's ledger | the runner, by its name in `client.json`; needed for a run the ledger does not hold |
| `--dir DIR` | `./allmyram-artifacts` | fetch into `DIR/RUN`; a relative DIR is from the current directory |
| `--config` | `~/.config/allmyram/client.json` | the client config; the ledger is in the same directory |
| `--verbose` | | as for `run` |

When it does not fetch them, it says why on stderr: `runner "NAME" holds
no artifacts of run RUN for this laptop`, as for a run whose job wrote none
or a run another laptop submitted, which are told alike; or `could not
fetch run RUN's artifacts:` and why, such as `fetched already at TIME`,
`expired at TIME`, `artifacts over 1 GiB, not kept`, `runner "NAME" is
still archiving them; try again shortly`, or `runner "NAME" is older than
this client and keeps no artifacts`. `N entries were left out (links,
special files or unreadable)` follows a fetch the runner left entries out
of.

| Exit | Meaning |
|---|---|
| 0 | fetched, also when the runner could not be told (a warning says it then keeps its copy until it expires) |
| 1 | none, gone, or the fetch failed; or, without `--runner`, the ledger could not be read whole and the run is not in what was read |
| 2 | a usage error, or without `--runner` a run the ledger, read whole, does not hold |

## `allmyram archive`

```sh
allmyram archive [--config PATH] [--sink-dir DATA] DIR
```

Creates a private directory at a new path. Reads local files without
contacting a runner, a sink or a signing agent.

| Flags | Files saved in DIR |
|---|---|
| None or `--config PATH` | `runs.json`, a JSON array of runs from every week of the laptop ledger beside the default or specified client config |
| `--sink-dir DATA` | Hourly `logs-*.jsonl` and `metrics-*.jsonl` from DATA and the build's copy of `sink.sql` |
| Both | Both sets of files |

Before the first submission, the laptop's `runs.json` contains `[]`.
The ledger records what the laptop observed. A sink can have the end
of a run that the laptop missed. The sink copy includes every runner
reporting to that sink, subject to its retention limits. The copy
reads files in turn, so records arriving during the copy may be absent.
When the sink has only logs or only metrics, the archive includes an
empty `metrics-empty.jsonl` or `logs-empty.jsonl` so the SQL views load.
With neither kind of hourly file, the command fails.
An unfinished final line in an hourly file is omitted with a warning.
If `INCOMPLETE` is present, the export did not finish. Retry with a
new directory after correcting the error.

The archive excludes job artifacts, key files and client configuration.
Treat it as private. Commands and job output may contain secrets.
See [Query an archive offline](../how-to/collect-telemetry-with-a-sink.md#query-an-archive-offline).

## `allmyram runs`

```
allmyram runs [--since 24h] [--repo PATH] [--runner NAME] [--state STATE] [--no-sink] [--json]
```

Lists the runs this laptop submitted, newest first. It reads the laptop's
ledger, then asks the sink how each run ended and which runs are running
now, so each run shows its duration and peak memory and whether it is still
going. It gives the sink 10 seconds in all, connecting included, and never
asks the owner key for anything. The endings the sink gives are written to the ledger,
and the sink is not asked about those runs again.

A run another laptop submitted appears while the sink lists it as running
or unknown,
with `sent from elsewhere` for its command, and once an `attach` from this
one sees it end, as an ended row with no repo or command. When nothing
matches it prints `no runs in the last 24h` (naming the `--since` value),
or `no runs` with `--since all`, to stderr and exits 0; with `--json` it prints the empty list,
`"runs":[]`, without that line (the lines about the sink and the ledger
still go to stderr).

| Flag | Default | Meaning |
|---|---|---|
| `--since` | `24h` | list runs from this long ago: a Go duration such as `90m` or `36h`, whole days such as `7d`, or `all` for every run the ledger holds. A run counts from the earliest of its submit, start and end times |
| `--repo PATH` | | list only runs of the repo at PATH. Every clone and worktree of a repo matches, since the match is on the repo's key, the first root commit reachable from its `HEAD`; a shallow clone that lacks that commit has another key. A run this laptop did not submit has no repo and never matches |
| `--runner NAME` | | list only runs on this runner |
| `--state` | | list only runs in this state, spelled as in JSON: `no_reply`, `started`, `running`, `unknown` or `ended`; `no-reply` is accepted too |
| `--no-sink` | | read the ledger alone, and make no connection |
| `--json` | | print the list as one JSON object instead of the table (see [Runs and hoard JSON](hoard-json.md)) |
| `--config` | `~/.config/allmyram/client.json` | the client config; the ledger is in the same directory |

The table has these columns:

| Column | Meaning |
|---|---|
| `WHEN` | the run's earliest time, in local time as `2006-01-02 15:04`; for a run from elsewhere, when the sink last saw it |
| `RUNNER` | the runner, or `-` when none is known |
| `STATE` | the run's state, as below |
| `RUN` | the run ID, `-` for a refused submit, or `key` and the submit's idempotency key for a run with no reply |
| `TIME` | how long the run took, or has run so far, as `45s`, `12m` or `1h04m`; `-` when not known. A `running` run well past the same command's [usual time](hoard-json.md#usual-time) shows that time too, as `36m (usually 2m)` |
| `MEMORY` | the run's peak memory, or for a `running` or `unknown` run its memory at its runner's latest heartbeat, as `31.8 MiB`; `-` when not known, as for an ended run whose peak is 0 or a run whose latest memory is 0, not yet measured. A native macOS run's peak is [sampled](mac-runner.md#native-macos-jobs) |
| `ARTIFACTS` | the artifacts the runner kept when the run ended, as `3 files, 2.0 KiB, until 2006-01-02 15:04`: the archive's size and when the runner deletes it unfetched, in local time. It shows what was kept, also after a fetch has deleted them. `none kept` when the runner kept none, and `-` when this laptop recorded none, as for a job that wrote no files |
| `REPO` | the last element of the origin's path without a trailing `.git` (`x` for `git@example.org:team/x.git`); when the origin gives no name, or there is none, the last element of the repo's path; `-` when neither gives a name, as for a run this laptop did not submit |
| `COMMAND` | the command, joined with spaces and cut to 40 characters with `…`; `sent from elsewhere` for a run from another machine; `-` for a run this laptop did not submit that one `attach` saw end |

A run is in one of five states:

| State | JSON | Meaning |
|---|---|---|
| `no reply` | `no_reply` | the client submitted the job and the runner's answer never arrived, so the run may or may not exist on the runner. `RUN` shows the key |
| `started` | `started` | the runner answered, and `runs` has no ending for the run it can use (this laptop saw none, and the sink gave none with a finished time) and no heartbeat listing it as running. It may still be in progress, as with `--no-sink`, while it waits for its services, or before a heartbeat lists it; or it ended with no ending that `runs` can use, as while the laptop was not watching |
| `running` | `running` | the latest heartbeat of the run's runner lists it, and the runner is up |
| `unknown since 15:04` | `unknown` | the run was running when its runner went quiet, last seen at that local time; it may have ended since |
| `ended` | `ended` | this laptop or the sink saw the run end. The table shows the end's reason (see [`status` output](#allmyram-status-output)) and, for `Completed`, `Error` and `OOMKilled`, the exit code, as `Completed 0` or `Error 3`; any other reason shows alone, as `TimedOut` |

A submit whose refusal the client takes as final, because the runner refused
it on a fresh connection too or because a second interrupt stopped the
client waiting to try again, is `ended` with reason `Refused`, no `run_id`,
no `end.state`, exit code 0 and the runner's refusal as `end.detail`; the
table shows `Refused` and `RUN` shows `-`. A submit the client gave up on,
or one interrupted before any answer, may have started a run and stays `no
reply`.

### When the sink cannot answer

`runs` then lists what the ledger holds, exits 0, and says on stderr
`allmyram runs: the sink did not answer, so this is the ledger alone:` and
the reason; when another `allmyram` process held the day key, it says
`allmyram runs: the sink could not be asked, so this is the ledger alone:`
instead. The reasons an owner will meet:

| Reason | What to do |
|---|---|
| `sink "NAME": the sink is too old to answer queries; upgrade it` | upgrade the sink |
| `sink "NAME": query: DuckDB is not installed where the sink can run it ...` | put the DuckDB CLI on the sink (see [Collect telemetry with a sink](../how-to/collect-telemetry-with-a-sink.md#let-the-laptop-ask-the-sink)) |
| `the day key has expired; ...`, naming `allmyram renew-day-key` | run `allmyram renew-day-key` at a terminal, or press Renew Day Key in Hoard; `runs` never prompts for it. The query stopped before it reached the sink; in JSON, `asked` is `true` and `day_key_problem` is `ended` |
| `sink "NAME": query: the sink is busy with other queries; try again` | other queries hold every slot on the sink; try again in a moment |
| `the day key is in use by another allmyram process, which may be waiting for you to approve a signature` | another `allmyram` command holds the day key, as while it waits for you to approve a signature; answer or end it, then try again. The query stopped before it reached the sink; in JSON, `asked` is `true` and `day_key_busy` is `true` |
| `the sink did not answer within 10s` | the sink is asleep, off or out of reach; try again later |

Nothing is said with `--no-sink`, or when the laptop has no sink, as with no
client config. When an ending the sink gave cannot be written to the ledger,
`runs` says `could not keep the sink's endings in the ledger:` and why; it
asks again next time. When the ledger cannot be read at all, `runs` lists
what the sink can tell it, the runs it lists as running or unknown, says
`could not read the ledger, so this is the sink alone:` and why, and exits
0.

### `--json`

With `--json`, `runs` prints one object, a `RunList`, and a newline, also
when the list is empty (`"runs":[]`); [Runs and hoard JSON](hoard-json.md)
has every field. Control characters in the table show as spaces; `--json`
keeps every value as recorded. A `submit` object always holds `repo_path`,
`repo_key`, `snapshot`, `image`, `command`, `limits` and `client_version`,
and an `end` object always holds `reason`, `exit_code` and `from`, and
`state` when the laptop saw the runner's state (a refused submit and an
ending only the sink gave have none); a run with no reply has no `end`, and
one this laptop did not submit has no `submit`. Every other field of a run
is left out when empty, except that `submit.entrypoint` is `[]` when the job
cleared its entrypoint and absent when it kept the image's.

| Field | Meaning |
|---|---|
| `submit` | what was submitted: `target` (`macos` for a job in a macOS VM, which has an empty `image` and zero `limits`; absent for a Linux container and in lines written before targets were recorded), `repo_path`, `repo_key`, `origin`, `branch`, `snapshot`, `service` and `compose_files` (the Compose service chosen for the job, and the Compose files that discovery, `--compose-file` or `COMPOSE_FILE` chose, in merge order and named from the repo's top level; files they `include` or `extends` are not listed. Both are absent for a job from the flags alone), `image`, `entrypoint`, `command`, `command_truncated`, `services` (each `name` and `image`), `limits`, `time_limit_seconds`, `gpu`, `serve` (for a [serving run](#serving-runs), `ports` and `idle`, as in [`status` output](#allmyram-status-output); absent otherwise) and `client_version` |
| `end` | how it ended: `state`, `reason`, `exit_code`, `detail`, `detail_truncated`, `usage` (as in [`status` output](#allmyram-status-output)), `artifacts` (what the runner kept of the run's artifacts when it ended, as `run` or `attach` on this laptop saw it: `files`, `bytes`, `skipped`, `expires` and `not_kept`, as in `status`), `from` (`client`, or `sink` for an ending the sink gave) and, from the sink, `sink` (see [Runs and hoard JSON](hoard-json.md#run)). A failure detail over 1 KiB is cut to 1 KiB, and `detail_truncated` is then true |

The ledger is the directory `ledger/` in the config directory, mode 0700,
with a file for each ISO week of the line's time in UTC, such as
`2026-W51.jsonl` (mode 0600). `run` appends a line just before it first
tries to send the submit and another when it gets a run ID or takes a
refusal as final, and `run` and `attach` each append one when they see a run
end. Once a week is over, the next write compresses it with zstd to
`2026-W50.jsonl.zst`; the current week stays plain text. Nothing prunes the
ledger, so its weeks stay until you delete them. It holds each job's command
and repo path, but not the job's or its services' environment: not `--env`,
not `environment:`. A value Compose interpolated into a field the ledger
keeps, such as an image or the entrypoint, is kept as it was resolved. A
line is at most 16 KiB: one over that loses the end of its command and is
marked `command_truncated`, and one still over it without its command is not
written. Line times are in UTC; the table shows them in local time.

A ledger that cannot be written never fails a run; the client warns once and
goes on. Keeping it costs each submit two quick local git calls, for the
repo path and origin, and the first line of a new week also compresses every
earlier week still in plain text. When `runs` meets lines it cannot read, it
skips them, says `skipped N unreadable ledger lines` on stderr and exits 0.
A ledger file it cannot open, decompress or read to the end is a problem
too: `runs` keeps the records read before the fault, lists the rest of the
ledger, says `could not read N ledger files:` and the file names on stderr,
and exits 0.

| Exit | Meaning |
|---|---|
| 0 | listed, or nothing to list, also when the sink did not answer or the ledger could not be read |
| 1 | the config directory is missing or open to others |
| 2 | a usage error, such as `--state bogus`, `--since soon`, or a `--repo` that is not a git repository |

## `allmyram hoard`

```
allmyram hoard [--json]
```

Shows the health of the hoard: first its verdict, `ok`, `attention` or
`wrong`, with a line for each problem, worst first, starting with its level (see
[Verdict](hoard-json.md#verdict)); then each runner's state as the sink
knows it, a line for each run well past its usual time, the sink, and
this laptop's keys. It gives the sink 10 seconds in all and
never asks the owner key for anything. With `--json` it prints one `Health` object and
a newline (see [Runs and hoard JSON](hoard-json.md)).

```
hoard: wrong
  wrong: delta is lost, with 1 run in flight when last seen 19:40 UTC
RUNNER   STATE  HEARTBEAT                          HOARDABLE  TOTAL     RUNS                   HOST CERT
alpha    up     11:59:50                           12.0 GiB   41.2 GiB  2 running              ends 2027-01-14 12:00 PST (30d0h left)
bravo    quiet  asleep or off, last seen 10:30     -          -         -                      ends 2027-01-13 12:00 PST (29d0h left)
charlie  quiet  asleep or off, not seen in 7 days  -          -         -                      not seen yet
delta    lost   last seen 11:40                    -          -         1 unknown since 11:40  ends 2027-01-12 12:00 PST (28d0h left)
r-0000000000006510 on alpha has run 36m; it usually takes 2m
sink collector: answered; host certificate ends 2027-03-05 14:00 PST (80d2h left)
laptop: day key ends 2026-12-15 21:12 PST (9h12m left); client certificate ends 2026-12-15 21:12 PST (9h12m left)
```

| State | Meaning | `HEARTBEAT` | `RUNS` |
|---|---|---|---|
| `up` | its latest heartbeat is at most 60 seconds old | the heartbeat's local time, `15:04:05` | `2 running`, or `idle` |
| `quiet` | no heartbeat for more than 60 seconds and no run in flight: asleep or off, which is not a problem | `asleep or off, last seen 15:04`, with the date when not today, or `asleep or off, not seen in 7 days` | `-` |
| `lost` | quiet with a run in flight at its last heartbeat | `last seen 15:04` | `1 unknown since 15:04`: those runs may have ended since |
| `unknown` | the sink did not answer, or the laptop has no sink (in JSON, `state` is then null) | `-` | `-` |

`HOARDABLE` is the memory left on the runner for new jobs at its latest
heartbeat: what the host could free, less the owner's reserve and what
running jobs may still take (their memory limits less the memory they hold
that can't be reclaimed, as read from `jobs_cgroup`; without it, the whole
limits). `TOTAL` is all the memory the runner offers,
counting what its running jobs hold; with `jobs_cgroup` set, as an install
sets it, it does not fall as jobs take memory, so it says how much the
runner offers, not how much room is left. A Mac runner adds nothing back
for what its running jobs hold, so its `TOTAL` can fall while a job runs.
On a Mac a job cannot have more memory than the runner's VM has, whatever
`HOARDABLE` says; see [the Mac runner's VM](mac-runner.md#the-vm). Each is `-` with no reading. An
older runner, or one whose heartbeats go through an older sink, does not
report what is left: its `HOARDABLE` is `-`, and while it is up and
reports its total, `hoard` lists an `attention` problem saying so until
both are upgraded. `HOST CERT` is when the runner's host certificate ends,
as the laptop last saw it, or `not seen yet`. A sink that did not answer
prints `sink collector: did not answer:` and the reason (the same reasons
as [`runs`](#when-the-sink-cannot-answer)), or `sink collector: could not
be asked:` and the reason when another `allmyram` process held the day key,
and the certificates still print; a laptop with no sink prints `sink: none`.

A run of this laptop's that the sink lists as running on an up runner, and
that has run well past the same command's [usual
time](hoard-json.md#usual-time), gets a line under the table, as `RUN on
RUNNER has run 36m; it usually takes 2m`, newest run first. The line is for
information: it is not a problem, and the verdict and the exit status are
what they would be without it. `hoard` reads the ledger for these lines
only when an up runner lists a run, and judges only runs sent in the last
8 days. When the sink did not answer, it prints no such lines; the sink's
own line says why. When those days of the ledger could not be read whole
(it could not be listed, a file could not be read, or a line was
skipped), or a file of the weeks before them that the runs' history
reaches could not be read, it prints `run times not compared with the
usual: the laptop's ledger could not be read whole` in their place. Either
way, in JSON, `notes` is left out.

| Exit | Meaning |
|---|---|
| 0 | printed, also when the sink did not answer |
| 1 | the laptop's own files could not be read, such as a missing `client.json`, or the output could not be written |
| 2 | a usage error |

## `allmyram watch`

```
allmyram watch [--config FILE]
```

Prints the hoard as it changes, one event a line, each line one JSON object
with no spaces and a newline, written in a single write. The events and
what a viewer does with each are in [Runs and hoard
JSON](hoard-json.md#events-allmyram-watch); the `snapshot`, `runner` and
`run` events each carry a whole `Health`, runner or run object, so a viewer
replaces what it holds by key.
Stdout carries events and nothing else; the command's own messages go to
stderr.

```sh
allmyram watch | jq -c 'select(.type == "run") | .run.state'
```

It reads this laptop's ledger as it grows, so the laptop's own runs show
without a sink, and it holds one [`follow`](sink-queries.md#follow) stream
to the sink for the runners' heartbeats and the sink's view of each run. A
laptop with no sink, or a sink it cannot reach, prints a `disconnected`
event saying why and keeps showing what the ledger tells.

While the sink cannot be reached, `watch` tries again after 1, 2, 4 seconds
and so on up to 30 seconds, and starts again from 1 second after an attempt
that lasted longer than 30 seconds, connecting included. A sink too old to have `follow` gives `disconnected` with `the
sink is too old to follow; upgrade it`, and `watch` tries again every 5
minutes. If the ledger cannot be watched, `watch` says so on stderr
(`allmyram: warning: cannot watch the ledger, ...`) and goes on with the
sink's events alone.

`watch` never asks the owner key for anything. It takes the day-key lock only to
refresh the client certificate before each connection to the sink, and
does not hold it while the stream is open, so `run`, `runs` and `hoard`
work beside it. When interrupted in the middle of writing a line, it gives
the reader up to 1 second to take the line whole, then exits. It runs until it is interrupted (Ctrl-C or SIGTERM) or the
reader of its output goes away. It finds that the reader has gone when it
next writes an event, so with nothing to report it can keep running for a
while after the reader has left; a sink's heartbeats arrive about every 30
seconds.

| Exit | Meaning |
|---|---|
| 0 | interrupted, or the output was closed (such as `| head` ending) |
| 1 | the client config (`client.json`) cannot be read, or the output cannot be written for a reason other than a closed reader; `allmyram watch:` and the reason are on stderr. A ledger that cannot be read does not end the command: it is reported once on standard error and the command carries on with the sink's events |
| 2 | a usage error |

## `allmyram serve`

```
allmyram serve [--config FILE] [--listen ADDR]
```

Answers the hoard's questions over HTTP on loopback: the health, the runs,
one run, its output, cancel, and the events of `watch` over a WebSocket. It
is for the Mac app, or another viewer, which starts it with a pipe for its
standard input; a person has no reason to run it by hand. What it answers,
and every status, is in [The hoard over HTTP](serve-api.md).

`--listen` defaults to `127.0.0.1:0`, a port the system picks; an address
that is not loopback is refused. Once listening it prints one JSON line on
stdout, with the address, a token every request must carry, and its version,
and nothing more there. Warnings go to stderr, one a line.

It exits when its standard input reaches end of file, so it stops when the
viewer that started it does, and on SIGINT or SIGTERM. Requests in flight
are told to stop at once and given a second; viewers of the events are sent a
close and cut a second later if they do not answer it. It never asks for
the owner key, and never renews the day key or a host
certificate: a request that would need either is answered with the words the
command line gives.

| Exit | Meaning |
|---|---|
| 0 | its standard input reached end of file, or it was interrupted |
| 1 | the config directory could not be opened, the address could not be listened on, or the ready line could not be written; `allmyram serve:` and the reason are on stderr. A `client.json` that cannot be read once `serve` is up does not end it: each request answers as [The hoard over HTTP](serve-api.md) says, such as `500` for `GET /v1/hoard` |
| 2 | a usage error, including a `--listen` address that is not loopback |

## `allmyram sink-query`

```
allmyram sink-query NAME [ARG...]
```

Runs one of the sink's [named queries](sink-queries.md) and prints its rows
as the sink sent them, one JSON object a line. The words after
`sink-query` are the query's own: `runners`, `active`, `runs [HOURS]` (with
the run IDs on stdin, one a line), `usage HOURS`, or `output RUN
[STDOUT_OFFSET STDERR_OFFSET [HOURS]]`. They are checked before anything is
sent. It gives the sink 30 seconds and never asks the owner key for anything. It takes
`--config` before NAME.

```sh
allmyram sink-query runners
printf '%s\n' r-0123456789abcdef | allmyram sink-query runs 48
```

| Exit | Meaning |
|---|---|
| 0 | the sink answered; its rows are on stdout |
| 1 | the sink did not answer, or the laptop has none; `allmyram sink-query:` and the reason are on stderr |
| 2 | words the query does not take, with the line that says why, starting `query: ` |

## `allmyram init`

```
allmyram init [--owner-key SHA256:...] [--agent-socket PATH] [--new-owner] [--config PATH] [--json]
```

| Flag | Meaning |
|---|---|
| `--owner-key` | the owner key's fingerprint, `SHA256:...`, as `ssh-add -l` lists it. The key must be `ssh-mldsa87-p384`, `ecdsa-sha2-nistp384`, `ecdsa-sha2-nistp256` or `ssh-ed25519`. Without it the key is Hoard's |
| `--agent-socket` | the ssh-agent holding the owner key, saved in `client.json`; default `$SSH_AUTH_SOCK`, read on each use. Needs `--owner-key` |
| `--new-owner` | replace this laptop's owner key, dropping its runners, sink, sink record and revocations |
| `--config PATH` | the client config file; `~/.config/allmyram/client.json` by default. The laptop's keys and state live in the same directory, so give each client config a directory of its own |
| `--json` | print the result as one JSON object, below, instead of two lines |

Without `--owner-key`, `init` asks Hoard's ssh-agent for its keys and uses
the one it offers, starting Hoard if it isn't running, and saves Hoard's
agent socket in `client.json`. With none, or when Hoard can't be started, it
fails and says to open Hoard and choose Set Up, or to pass `--owner-key` for
a key in another agent. With `--owner-key` it uses the agent named by
`--agent-socket`, or `$SSH_AUTH_SOCK`, as before.

`init` asks the owner key for two signatures, the client key's approval and
the first day key, and writes the owner, client and day key files only once
it has both. It prints the owner and client key fingerprints. A laptop that
already has an owner is refused unless `--new-owner` is given.

`--new-owner` with no `--owner-key` refuses, before changing any file, when
the key Hoard offers is already this laptop's owner key: it would drop every
runner and gain nothing. With `--owner-key` it goes ahead, so a replacement
that stopped part-way can be finished by running it again. Without
`--new-owner`, `init` goes ahead on a laptop whose `owner.pub` names the key
it was given and that has no `client.json`: a first setup that stopped
part-way.

With `--json` the object has `owner_fingerprint`, `client_key_fingerprint`,
and `dropped_runners` and `dropped_sinks`, the names `--new-owner` dropped
(`[]` when none). Hoard reads it.

[How to set up the laptop](../how-to/set-up-the-laptop.md) walks through
it.

## `allmyram invite`

| Flag | Meaning |
|---|---|
| `--sink` | invite the sink rather than a runner |

An invite is one line starting `allmyram-invite-v1:`, good for 15 minutes
and one connection. When the runner connects, both screens show the same
fingerprint, such as `ABCD-EFGH`, and the laptop asks
`Approve NAME (new runner), fingerprint ABCD-EFGH? [y/N]`; it says
`replacement for NAME` instead when `client.json` already has NAME with
another host key or address. Only `y` or `yes` approves. `invite` needs a
terminal, since nothing else can approve.

## `allmyram join`

| Flag | Default | Meaning |
|---|---|---|
| `--name` | required | this runner's or sink's name, a DNS label |
| `--state-dir` | required | the state directory; `--sink` creates it if missing |
| `--sink` | | join as the sink; it makes its own host and tailcat keys in the state directory and writes `trust.json` there |
| `--host-key` | required without `--sink` | the runner's SSH host private key; not for a sink |
| `--trust-file` | `/etc/allmyram/trust.json` | the trust settings from an earlier join; a rejoin sends the laptop the owner key and revocations this runner holds; not for a sink |

`join` reads the invite on stdin and prints the fingerprint on stderr.

## `allmyram sink`

| Flag | Default | Meaning |
|---|---|---|
| `--name` | required | the sink's name, as it joined |
| `--state-dir` | required | the directory `join --sink` wrote |
| `--dir` | required | where the telemetry files go; created if missing |
| `--retention` | `720h` | delete telemetry files older than this |
| `--max-bytes` | `0` (no limit) | delete the oldest files once `--dir` holds more than this many bytes |
| `--duckdb` | `duckdb` | the DuckDB CLI the sink runs to answer the laptop's queries: a path, or a name found on the PATH (see [Sink queries](sink-queries.md)). Without it the sink still collects |

The unit in `deploy/linux/allmyram-sink.service` sets `--max-bytes` to
10 GiB.

## `allmyram revoke` and `allmyram rotate-client-key`

Both send the laptop's revocations to every runner in `client.json`, then to
the sink. They exit 0 once the owner key has signed the revocation and the
laptop has saved it, whether or not every runner was reached, and 1 with an
error on stderr when it could not (`rotate-client-key` then prints the
`allmyram revoke` command that revokes the old key). The rest is the
delivery report:

| Stream | Line | Meaning |
|---|---|---|
| stdout | `revoked SHA256:...` (`revoke`), `replaced the client key and revoked the old one` (`rotate-client-key`) | the revocation is signed |
| stdout | `reached: a, b` | the runners that took the revocations |
| stderr | `allmyram COMMAND: not reached: NAME: ERROR` | the exchange with the runner failed, so the laptop could not confirm it took the revocation; if it did not, it still admits the revoked key while its certificate lasts and gets the revocation on the laptop's next connection |
| stderr | `allmyram COMMAND: runners not reached still admit the revoked key while its certificate lasts; ...` | printed once after the `not reached` lines |
| stderr | `allmyram COMMAND: warning: NAME did not take the sink record, and gets it on the next connection: ERROR` | a runner reached that the laptop could not confirm took the sink record |
| stderr | `allmyram: warning: the sink has not got the revocations: ERROR; ...` | the laptop could not confirm the sink took them; `sync-sink` sends it the revocations again |

COMMAND is the command's name. None of these lines changes the exit status.
The connection to the sink can also warn about its host certificate or trust
files, as other commands that connect do.

A runner that takes a revocation deletes the unfetched artifacts of every
run the revoked key submitted, and a run of that key still going keeps
none when it ends. The runner checks the submitting SSH key before
serving an archive. Fetch the files you want
with [`allmyram artifacts`](#allmyram-artifacts) before rotating.

## Certificates and clocks

| Item | Lifetime | Renewal |
|---|---|---|
| day key and client certificate | 24 hours | from the owner key, one approval (with Hoard's key, a macOS password, Touch ID or Apple Watch prompt); a command at a terminal renews early once under 8 hours are left, others wait for expiry |
| runner or sink host certificate | 30 days | whenever the laptop connects with under 10 days left; `run`, `attach`, `status` and `forward` also connect to the sink, at most once an hour, when its cached expiry is under 10 days away, past, or unknown; `renew NAME` now or after expiry |

A certificate is stamped by the laptop's clock and judged by the runner's;
the two must agree to within five minutes. On a refusal the client reports
the gap and the runner logs both times. Each side checks its own clock
against `ntp_server` (default `pool.ntp.org`, run by the
[NTP Pool project](https://www.ntppool.org/)):

- the runner, when its kernel doesn't keep the clock in sync (as chrony or
  systemd-timesyncd do), about every six hours, and whenever a refusal
  looks like clock trouble;
- the laptop, only when it disagrees with a runner, at most once an hour;
  `info` shows the last result.

NTP only explains a refusal; the clocks' gap decides it.

## The tunnel

Every command that connects to a runner or the sink (`run`, `attach`,
`status`, `cancel`, `forward`, the git helper `run` starts, `renew`, `sync-sink`,
trust sync and the owner commands that dial) connects through one
`allmyram tunnel` process, started by whichever of them needs it. There is
one per client tailcat key, so a laptop with two configs and two keys has two. The
command, `allmyram tunnel --config PATH --want ID`, is not meant to be run by hand.

A tailcat server keeps one peer per client key, so two client processes with
the same key take the connection from each other; the tunnel is the one
process that holds a tailcat client for each runner, and each command
reaches it on a Unix socket carrying only its SSH bytes. [How the client
reaches a runner](../explanation/how-allmyram-runs.md#how-the-client-reaches-a-runner)
explains why.

| Path (in `~/.config/allmyram/run/KID`, mode 0700) | Holds |
|---|---|
| `lock` | an fcntl lock the running tunnel holds; the file stays when it exits |
| `config` | the real path of the config the tunnel serves; present while it is ready |
| `log` | the tunnel's log, mode 0600, replaced each time a tunnel starts; each line starts with the time in UTC to the nanosecond. At 4 MiB it is moved to `log.1`, replacing the one there, and started again |
| `MID.sock` | one socket per runner or sink in the config, mode 0600 |

`KID` is the first 16 hex digits of a SHA-256 over the client's tailcat public
key, and `MID` the same over the key, the config's real path, the member's
name and its address. Neither names a member or shows an address, and
neither do the tunnel's command line and log: tailcat's lines pass the
same filter as `--verbose`, and each carries a short tag that tells one
destination from another. A member that is added to the config or given a new
address has a new `MID`.

| Behaviour | |
|---|---|
| Start | a command that finds no socket for its member starts the tunnel, detached from its terminal, and waits up to 12 s for it |
| Config change | a command whose member has no socket, because the config changed, makes the running tunnel exit and starts a new one; connections through the old one are cut, as by a dropped network: `run` and `attach` following a run reconnect, and a `run` still pushing its snapshot fails before it submits and has to be run again |
| Two configs, one key | the second config is refused, with an error naming the first |
| Tailcat client | made on a destination's first connection, closed after 1 minute with no connection through it |
| Exit | the tunnel exits when it holds no connection and no tailcat client, never earlier than 10 s after it was ready, and it removes its sockets and `config`; it also exits when its `lock` or `config` file is removed |
| `SIGTERM` | closes every connection and exits |
| A dial that fails | closes the local connection; the command's error names the tunnel's log. A tailcat client whose dial timed out (10 s) is replaced at once, and the dial tried once more, if nothing else uses it or nothing has come from its runner for 20 s (a laptop that slept, a runner that restarted); its other connections are cut: `run` and `attach` following a run reconnect, and a `run` still pushing its snapshot fails before it submits and has to be run again. If its runner was heard from in the last 20 s, other connections through it are kept and new ones refused until it is heard from again or has been silent for 20 s, when it is replaced |
| `--verbose` | `run`, `attach`, `status`, `cancel` and `forward` print `tunnel log: PATH` once |

The 1 minute, 10 s, 10 s and 20 s are fixed, not settings. Every connection
the client makes sends an SSH keepalive every 15 s, so a runner that is there
is heard from within 20 s.

## `client.json`

Paths left empty mean the file of that name beside `client.json`.

| Field | Meaning |
|---|---|
| `runners` | each runner by name: `address` (its tailcat address, a secret) and `host_key` |
| `sinks` | the sink by name: `address`, `host_key` and `client_node_key` |
| `owner_public_key` | default `owner.pub` |
| `owner_agent_socket` | the ssh-agent holding the owner key; default `$SSH_AUTH_SOCK` |
| `client_key`, `client_cert`, `tailcat_key` | defaults `client`, `client-cert.pub`, `tailcat.json` |
| `ntp_server` | NTP server for checking the laptop's clock; empty for `pool.ntp.org`, `off` to never ask |

The files beside `client.json`, by default in `~/.config/allmyram`, with a
`.lock` file beside several of them:

| File | Holds |
|---|---|
| `owner.pub` | the owner key's public half |
| `client`, `client-approval` | the client key and the owner key's approval of it |
| `client-cert.pub` | the client certificate, signed by the day key |
| `day-key`, `day-key-cert.pub` | the day key and its certificate from the owner key |
| `tailcat.json` | this laptop's tailcat key, which runners know it by |
| `revocations` | the client keys the owner key revoked |
| `sink-record` | the owner-signed record naming the sink, once there is one |
| `host-expiry.json`, `clock-offset.json` | each runner's and the sink's host-certificate expiry as last seen, and the laptop's last clock check |
| `sink-renew-tried` | when `run`, `attach`, `status` or `forward` last tried to renew the sink's host certificate, which they do at most once an hour |
| `ledger/` | the ledger of jobs this laptop submitted, and of the ends `attach` saw of runs other laptops submitted, which [`runs`](#allmyram-runs) lists |

A name belongs to a runner or a sink, never both. `allmyram` refuses a
config directory, `client.json` or key file that others can read or write
(anything looser than 0700 for the directory, 0600 for files), and a
`client.json` with fields it doesn't know.
