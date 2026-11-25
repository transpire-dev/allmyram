# Scratch pads: warm caches that carry over between jobs

Kata issue jyck. Brainstormed with Gavin on 2026-11-25. Evidence: experiment
25 in `docs/experiments.md`.

## Why

Every job starts with empty caches. Running allmyram's own unit tests as a
job took 114 s, almost all of it downloading Go modules and compiling
dependencies cold (kata h94t); meristem's suite spent ~10 s of 16 s
downloading the same 55 packages through the egress proxy (jyck). Rust
compile jobs will be worse. Until a job on the hoard can start warm, many
suites are slower there than on the laptop, which defeats the point of
moving them.

The fundamentals spec already settled the shape (Gavin): **named scratch
pads**. A job may use named pad X, with a soft maximum size; pads persist on
a runner between jobs; the job's creator says which pads a job uses and
whether it may write them; a soft limit means a warning and a clean-up
candidate, never a failed job; each runner has a hard limit on the disk all
its pads use.

What this document adds: how concurrent jobs share a pad safely, how pads
are scoped, and how they are stored.

## The problem experiment 25 found

Two gVisor sandboxes that mount the same host directory see each other's
writes within milliseconds, but **file locks do not cross sandboxes**:
`flock()` and POSIX locks live in each sandbox's own kernel, so two jobs
each get an exclusive lock on the same file at once, with no error. cargo,
uv and git all protect their caches and build directories with locks. Two
jobs writing one shared directory could corrupt it silently, which is
worse than two processes on one machine.

Gavin's position is that sharing is the job creator's choice ("the same
thing that happens on a normal system"). Since gVisor takes away the
protection a normal system gives, the design removes the need for it: **no
two jobs ever write the same directory.** Each job gets its own
copy-on-write clone.

## Goals

- A job can name pads and where each is mounted in its main container, and
  starts with their contents from earlier jobs.
- Any number of concurrent jobs may use the same pad; none waits for
  another, and none can corrupt another's view or the pad.
- A branch gets back its own last version of a repo pad (a branch's cargo
  `target/`), and a new branch starts from the repo's most recent version
  (Gavin: "a branch can likely safely share a pile of files").
- Pads are cheap to start: cloning is copy-on-write, not a byte copy.
- Disk use stays bounded: a hard limit per runner, clean-up of the least
  recently used versions.

## Non-goals

- Coordinating concurrent writers or merging their changes. Each job's
  changes are its own; the last to finish wins.
- Pads on filesystems without copy-on-write. **ext4 is not supported**
  (Gavin: "zfs is fine, btrfs is fine, xfs is fine. ext4 is NOT fine").
- Pads for service containers. Only the job's main container mounts pads.
- Pads on macOS runners, for now (see "Where it touches the code").
- Moving pads between runners, or backing them up. A pad is a cache: losing
  one costs a cold start, nothing more.
- A job spec file format (kata sqg7). Pads are `allmyram run` flags until
  that exists, and the submit request carries them as data the format can
  later fill.

## Anti-goals

- **A corrupt cache passed on silently** by two jobs writing one directory.
  This is why every writing job gets its own clone.
- **A pad filling the runner's disk.** The hard limit and clean-up hold
  pads to a budget the owner sets.
- **A job that silently runs cold because its pad failed.** If a requested
  pad can't be cloned, the run fails to start and says why.
- **Root.** Nothing about pads may need root at run time. This rules out
  ZFS clones (see Approaches).

## Concepts

- **Pad:** a named directory tree on a runner. Names are 1 to 63 characters
  of `[a-z0-9-]`, starting and ending with a letter or digit.
- **Scope** (Gavin: "two sets, default is by repo, and then some are
  global but you have to ask for global"):
  - **repo pad** (the default): belongs to one repo, by its repo key (the
    root commit, as runners already key repos). `target` in repo A and
    `target` in repo B are different pads.
  - **global pad**: shared by every repo on that runner, requested
    explicitly. For content-keyed caches that are the same across projects:
    uv's cache, cargo's registry, Go's module cache.
- **Version:** one complete state of a pad, as some job left it. A repo pad
  keeps a latest version per branch; a global pad keeps one latest version.
- **Branch:** the client's current branch name when it submits (from
  `git symbolic-ref --short HEAD`); empty for a detached HEAD.

## How a job uses pads

On the command line:

```sh
allmyram run --runner smaug --image ... \
  --pad target:/work/target \
  --global-pad uv:/cache/uv \
  --global-pad cargo-registry:/cache/cargo:ro \
  --env CARGO_TARGET_DIR=/work/target --env UV_CACHE_DIR=/cache/uv -- cargo test
```

`--pad NAME:PATH[:ro][:max=SIZE]` and `--global-pad` (same form) are
repeatable. PATH is the absolute path in the main container; it must not be
`/workspace`, inside it, or overlap another pad's path. `ro` mounts the pad
read-only. `max=SIZE` sets the soft maximum (sizes as `--memory` takes
them); without it the runner's default applies. Pointing tools at the path
(`UV_CACHE_DIR`, `CARGO_TARGET_DIR`, `GOMODCACHE`, `CARGO_HOME`) is the
job's business; allmyram sets no environment for pads.

The pad list (name, scope, path, read-only, soft max) is part of
`job.Job`, so it reaches the warden as the rest of the job does; the warden
validates names and paths itself, as it validates everything it receives
from the runner. The submit request also carries the branch. The runner
validates names, paths and the count (a small fixed maximum, such as 8).

The repo key and the branch come from the client and are trusted: a runner
has one owner (multiple owners are a non-goal of the fundamentals), so any
client the owner admits may use any of that owner's pads.

## Lifecycle of a writable pad in one run

1. **Pick the source.** For a repo pad: the latest version for this branch;
   if none, the repo's most recently published version on any branch; if
   none, empty. For a global pad: its latest version, or empty.
2. **Clone.** The runner makes a copy-on-write clone of the source into the
   run's staging area, in a directory beside the workspace
   (`<staging>/<run ID>.pads/<name>`, so the pads never appear inside
   `/workspace`), before the warden's Create. While it clones, the runner
   holds the source version in memory so clean-up won't delete it; nothing
   about an in-flight clone needs to survive a restart, because Reconcile
   already removes a dead run's staged directories.
   Cloning happens on the runner's side of the staging boundary, as
   snapshot extraction does today, so a Cancel or Close during cloning
   interrupts it the same way.
3. **Mount.** The warden moves the run's pads directory into its own area
   with the workspace (two renames, undone in reverse if a later step of
   Create fails, as the workspace's is today) and bind-mounts each pad at
   its path in the main container, under the same checks it applies to the
   workspace (a real directory, not a symlink, inside the warden's root).
4. **Run.** The job reads and writes its clone. No other job can see it.
5. **Hand back.** At Stop the warden moves the pads directory back to
   staging, as it does the workspace (including restoring access a job may
   have taken away). If it can't, the run's teardown is pending as it is
   for a workspace today, and nothing is published until it succeeds.
6. **Publish.** The runner makes the clone the pad's new latest version
   (for the branch, for a repo pad), replacing the previous one atomically
   (publish a new version directory, then switch a pointer to it with an
   atomic rename). Before switching the pointer, the runner flushes the
   new version to disk with one `syncfs()` on the pads filesystem, so a
   crash just after publishing can't leave the latest version half
   written (my call: one call per publish, not an fsync per file). The
   replaced version is deleted once no clone is being made from it.

**When a run publishes** (Gavin: "always, yes, except cancelled"):

| How the run ended | Published |
|---|---|
| Completed, Error (non-zero exit), OOMKilled | yes |
| TimedOut | yes (Gavin: the IO it did may be what lets the next run finish in time) |
| Cancelled | no |
| StartFailed | no (nothing ran) |
| RunnerRestarted | no (my call: publishing would mean the runner finishing an old run's work during Reconcile; it is rare and costs one cache update) |

Two runs that finish in turn both publish; the later one is the latest. A
run never sees another's changes until it publishes and a later run clones.

**A read-only pad** is cloned like any other (a reflink clone is cheap) and
mounted read-only; nothing is published. My call: mounting a version in
place would make the warden trust paths outside its root and would pin
versions for a whole run, for little saving. An empty pad mounts an empty
directory.

## Storage

- Pads live under the runner's data directory, on the same filesystem as
  staging and the warden's workspaces (clone and rename don't cross
  filesystems). Layout is the builder's, along the lines of
  `pads/repo/<repo key>/<name>/versions/<id>` plus a per-branch pointer,
  and `pads/global/<name>/...`. Branch names are encoded so any name is a
  safe single path component.
- **Cloning is a reflink copy, file by file** (`FICLONE`, as
  `cp --reflink=always` does), on ZFS (2.2+ with block cloning), btrfs and
  XFS. Directories, regular files and symlinks only; symlinks are copied as
  links, never followed; anything else fails the clone. Modes are kept.
- **The filesystem check:** at start the runner tries one reflink clone
  from its pads directory into its staging directory, the pair real clones
  use, so a layout that splits them across filesystems (two ZFS datasets,
  say) fails here rather than at run time. If it fails, pads are off on that runner: it logs why
  once, and a submit that asks for a pad is refused with a reason naming
  the data directory's filesystem. Jobs without pads are unaffected.
- **Sizes** are apparent sizes (the sum of file sizes), measured when a
  version is published. Clones share blocks, so real disk use is at most
  this: the budget is conservative.
- **Soft maximum:** a published version over its pad's soft maximum is
  kept, logged, reported to the client at the end of the run (a warning
  line on stderr naming the pad, its size and its maximum), and cleaned up
  before any version under its maximum.
- **How the client hears about pads:** the runner records each pad's
  publish result (published or not, size, over its soft maximum, or why
  publishing failed) in the run record before it marks the teardown done.
  Attach already waits for the teardown, so its final line carries these
  results and the client prints the warnings; `status` shows them too, for
  a client that wasn't attached at the end.
- **Hard limit:** the runner config sets the total budget for all pad
  versions (default: the builder's, stated in the plan; it must leave room
  for the data directory's free-space floor, kata xtb5). After each
  publish, while the total is over the budget, the runner deletes versions:
  those over their soft maximum first, then least recently used (cloned or
  published). A version being cloned from right now is never deleted. The
  budget counts published versions only, not clones in flight. If the
  versions that can't be deleted keep the total over budget, the publish
  goes ahead and the runner logs that pads are over budget; only a single
  new version larger than the whole budget is refused, and the client is
  told.

## Failure reporting

- A pad the runner can't clone (out of space, an entry it won't copy, a
  read error) fails the run to start, with a reason naming the pad. A job
  never silently runs without a pad it asked for.
- A publish that fails is logged and reported to the client as a warning;
  the run's own outcome is unchanged.
- Pads are refused, with a reason, on a runner whose data directory can't
  clone.

## Where it touches the code

- `job`: the pad list on the submit request (or the job), with validation.
- `client` and `cmd/allmyram`: `--pad` and `--global-pad`; the branch in the
  submit request; printing pad warnings at the end of a run.
- `runner`: the filesystem check; choosing sources; cloning into staging;
  publishing; versions, pointers and clean-up; the run record keeps which
  pads it used, so Reconcile can clean up a dead run's clones.
- `warden`: moving clones in and out with the workspace; mounting them at
  the requested paths; the same symlink and ownership checks as the
  workspace.
- `deploy/linux`: no root step beyond what exists; the data directory must
  be on ZFS, btrfs or XFS for pads to work (on smaug, a minipool dataset;
  creating it is Gavin's call).
- macOS (Plan 2, on its branch) is not part of this work; Mac runners
  refuse pads until a follow-up. What that follow-up starts from (the
  Plan 2 session, 2026-11-25): the VM is Garden Linux; staging is on the
  virtiofs share (APFS underneath, which FICLONE can't reach), and the
  warden copies the staged workspace onto the VM's own disk at Create
  (with `CAP_CHOWN`, `CAP_FOWNER` and `CAP_DAC_OVERRIDE` inside the VM).
  So on a Mac, pads must live on the VM's disk beside the warden's
  workspace root, and the warden in the VM makes the clones, not the
  runner. Gavin's ruling for Plan 2 (its Task 11b): the VM's job data gets
  its own Lima disk, XFS, created once in allmyram's Lima home and mounted
  at `/var/lib/allmyram/warden`. It survives the instance being recreated
  (a new image or binaries, or after an unclean stop), so pads on a Mac
  persist too.

## Approaches

The ways considered, for how concurrent jobs share a pad:

- **Plain sharing (rejected).** Jobs mount one directory and share writes.
  Simplest, and Gavin's first instinct, but experiment 25 shows gVisor
  silently disables the locking cargo, uv and git rely on, so concurrent
  writers can corrupt a pad.
- **One writer at a time (rejected).** The runner lets one job write a pad
  and makes others wait. Safe, but a job holds its pad for its whole run,
  so ten agents on one uv cache would run one after another.
- **A pool of copies (superseded).** Several full copies per pad, one job
  per copy, a new empty copy when all are busy. Safe and never waits, but
  costs a full copy of disk per concurrent job and starts new copies cold.
- **Copy-on-write clone per job, published at the end (chosen).** Every
  job starts warm from the latest version, no two jobs share a writable
  directory, and clones share blocks. It needs a copy-on-write filesystem
  (Gavin: "then we need the file system to be COW").

And for how to make the clone:

- **Reflink copy, file by file (chosen; Gavin: "A is the safest").** One
  implementation for ZFS, btrfs and XFS; no root. Its cost grows with the
  number of files.
- **The filesystem's own snapshots (a note for later).** btrfs subvolume
  snapshots and ZFS clones copy any tree in constant time ("so so so fast
  on ZFS"). But each filesystem needs its own code, XFS has none, mounting a
  ZFS clone needs root ("the root requirement is very bad"), and deleting a
  btrfs snapshot needs root unless the filesystem is mounted with
  `user_subvol_rm_allowed`. Revisit only if reflink cloning measures too
  slow for real pads.
- **Copy on first write (what Gavin actually wants; a note for later).** An
  overlay with the pad's version as the read-only lower layer and a
  private upper layer per job copies a file up only when the job writes
  it. Kernel overlayfs does this, cloning by reflink since Linux 4.10. But
  mounting it where containerd can see it needs root ("it's the WITHOUT
  root bit"). fuse-overlayfs needs no root, but whether its copy-up uses a
  reflink is unconfirmed, every read would go through a FUSE daemon, and
  containerd's root-run gVisor side would need `allow_other` in
  `/etc/fuse.conf`. gVisor's own `--overlay2` discards its upper layer, so
  nothing could be published. Any overlay also makes publishing a merge of
  the upper layer, deletions included, onto a clone. Revisit if reflink
  cloning measures too slow and a rootless overlay with reflink copy-up
  turns up.

## Left to the builder

- **First, measure** (an experiment, before the plan's code tasks): reflink
  clone time on a minipool dataset for a real cargo `target/` (tens of
  thousands of files) and a real uv cache, and publish time. If a large
  pad's clone takes long enough to matter, bring the numbers to Gavin
  before building.
- The on-disk layout, the pointer format and how versions are named.
- The default hard limit and default soft maximum.
- The maximum number of pads per job.
- How cloning is tested: reflink needs ZFS, btrfs or XFS, which the
  laptop (APFS) and the default test temp directory don't have. Along the
  lines of a small cloning function the runner's unit tests can replace
  with a plain copy, so versioning, publishing and clean-up are tested
  everywhere, with the real reflink clone and the filesystem check tested
  in the Linux integration suite on smaug.
- How clean-up and publishing are serialized within one runner.
- Whether the branch name is sent raw or encoded.
