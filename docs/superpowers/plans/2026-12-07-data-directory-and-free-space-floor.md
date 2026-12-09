# Data directory and free-space floor

Kata xtb5. A working document: deleted once the branch merges.

**Goal.** Where a runner keeps job data becomes an install setting, and the
runner stops a job before it fills that disk, including the writes gVisor
sends to a job's root overlay.

**Evidence.** `docs/experiments/30-file-backed-overlay.md` (runsc's root
overlay and its `dir=` and `size=` options), `34-what-a-job-wrote-and-threw-away.md`
and `35-in-sandbox-probe.md` (what jobs write, and the probe that measures
it), `deploy/components.toml` (runsc release-20261116.0, whose source was
read for `dir=`: `createGoferFilestoreInDir` in `runsc/container/container.go`).

## What moves and what stays

`--data-dir PATH`, default `/var/lib/allmyram`. Under it, laid out as today's
default install has them (so a default install changes nothing):

| Under the data directory | Was |
|---|---|
| `staging` | `/var/lib/allmyram/staging` |
| `warden/workspaces` | `/var/lib/allmyram/warden/workspaces` |
| `warden/logs` | `/var/lib/allmyram/warden/logs` |
| `runner/pads` | `/var/lib/allmyram/runner/pads` |
| `warden/overlay` (new) | n/a; see "The overlay gap" |

Staying under `/var/lib/allmyram`: `bin`, `containerd` (the image store and
snapshots, which are the host's containerd territory: documented, not
moved), `cni`, `fetch`, `runner/state` and `runner/repos`. Run records stay
there so a full data disk cannot stop them being saved.

The warden's unit already names `/var/lib/allmyram` whole so the
staging-to-workspace rename stays inside one bind mount. With a data
directory elsewhere the units name the data directory whole instead (the
runner's unit names both, since it keeps state under `/var/lib/allmyram`),
and gain `RequiresMountsFor=` so a data directory on its own mount is up
first.

Templates take a `DataDir` value. The Mac VM image renders the same templates
with `/var/lib/allmyram`, so the image's output does not change except for
the runsc setting below.

## What install checks, and what it records

- Absolute, already clean, not `/`, not a symlink at any step (`openDir`
  already refuses those), and not below the paths the units hide or replace
  (`/home`, `/root`, `/run`, `/tmp`, `/var/tmp`, `/proc`, `/sys`, `/dev`,
  `/boot`, `/etc`, `/usr`, `/bin`, `/sbin`, `/lib`, `/lib64`). Not inside
  `/var/lib/allmyram` (other than equal to it) and not a parent of it.
- An existing data directory is never chowned or chmoded: install creates it
  (root, 0755) only when it is missing, and makes allmyram's own
  subdirectories in it. Install refuses a data directory the unprivileged
  users cannot traverse.
- Recorded in `install.json` under `runner.data_dir`; a rerun without
  `--data-dir` keeps it, as with `--gpu`. A record without it means the
  default.
- **Changing it on an existing install is refused**, with the instruction to
  `uninstall` (which keeps keys, trust and data) and install again with the
  new `--data-dir`. Install moves nothing and deletes nothing: the old
  directories stay where they were, and the owner decides what to move or
  delete. Moving data in install would need the runner stopped mid-install,
  a cross-filesystem copy and a rule for runs in flight; the refusal is the
  simplest safe thing, and `uninstall` already ends the jobs cleanly.
- `uninstall --purge` removes allmyram's own subdirectories of the recorded
  data directory and the data directory itself only if it is then empty. It
  never removes a data directory it did not create with anything else in it.
- SELinux hosts: an equivalence rule labels the data directory as
  `/var/lib/allmyram` is labelled, and install runs `restorecon` on
  allmyram's own subdirectories (not the whole data directory). Not yet run
  on Bazzite; see the acceptance.

## The floor

- **Measurement.** `statfs` of the staging root's filesystem: free bytes
  available to unprivileged users against the floor. On Linux that is the
  data directory's filesystem (staging, workspaces, pads and the overlay
  directory are on it). On a Mac it is the volume holding the runner's state
  directory, which also holds the VM's disks as sparse files, so a job
  filling the VM's data disk or root disk shows as shrinking free space
  there.
- **Default and override.** The smaller of 10% of the filesystem and 40 GiB
  (Gavin's ruling), the same rule as the pads floor, reusing `floorFor`.
  `runner.json`: `data_free_floor_bytes` (0 = default). The pads floor keeps
  its own setting: pads delete old versions at publish time to stay above
  theirs, which is a different action.
- **At Submit.** A new run is refused below the floor, before any record is
  made. A repeated idempotency key still returns the run it already has.
  Error to the client: `the runner's disk is nearly full (X free; it keeps Y free for the runner's own use); try again when space has been freed`,
  no host paths. If `statfs` fails the runner logs it and lets the run
  through (degrade, don't refuse).
- **During a run.** In `watch`, on the existing once-a-second poll: when free
  space is under the floor, the run ends with state Stopped, reason
  `DiskFull`, exit code -1, a Warn in the runner's log naming free and floor
  bytes. The runner cannot say which job wrote the bytes, and the floor
  protects the disk the owner's other work shares, so every active run is
  stopped (each sees the same reading). Pads are not published for such a
  run.
- **What the client sees.** `allmyram: run r-... was stopped because the
  runner's disk was nearly full`, exit status 123 (new; 124 to 126 and 130
  are taken, and 123 is not one `timeout(1)` or the shell uses). `status`
  shows `reason` `DiskFull`. Telemetry: `run_ends.reason` is `DiskFull` (the
  field is free-form).

## The overlay gap

Experiment 30: runsc's default `root:self` puts a job's root-filesystem
writes in `.gvisor.filestore.<sandbox>` inside containerd's snapshot, on the
filesystem holding containerd's root. With the data directory moved off
`/var/lib/allmyram` (smaug's case in the issue) that is the host's root
filesystem, which the floor does not watch. Measured there: 2 GiB written to
`/var/tmp` took 2,048 MiB of that filesystem (`self`), and the same through
`root:dir=` took 2,048 MiB of the directory's filesystem and left no named
file.

| Option | Bounds a job? | Floor sees it? | Cost |
|---|---|---|---|
| `size=` in `allmyram-runsc.toml` | each container's overlay, at one number for everything including Postgres and image builds; not the sum | no | a job that legitimately writes more than the number (a build into `/var/tmp`, a database without a volume) fails with ENOSPC; any number is wrong for someone; host root still fills with enough jobs |
| `size=` per pod by annotation | one job | no | needs a job field and `pod_annotations` in containerd's config; `self` medium only |
| `root:dir=<data dir>/warden/overlay` | by the floor (and the data disk's real size), not per job | yes | the file is unlinked at once, so `du` and containerd's writable-layer figure (experiment 34's candidate 4) can't see it; `df` and the probe's in-sandbox `statfs` can; per-pod override is impossible (needs `allow-flag-override`); one runaway job stops every job |

**Choice: `root:dir=<data dir>/warden/overlay`.** It puts the writes where
the floor and the owner's choice of disk already apply, with no per-job
number to get wrong, and a job that really needs 60 GiB of overlay gets it
while the disk has it. The data-directory floor's default (10% or 40 GiB)
leaves the poll's one-second lag plenty of room; ENOSPC on the data disk is
the last backstop, and it is the disk the owner chose. The directory is
`root` 0700, made by install; runsc runs as root and creates the file there
(`os.CreateTemp`, then `unlink`). Runs already in flight keep the overlay
they started with; the shim reads `runsc.toml` at each pod start, so no
restart is needed.

I took no new measurement: experiment 30's `dir=` row is the measurement
(scratch containerd, 2 GiB, free space −2,048 MiB on that directory's
filesystem and +0 after removal). The probe's `overlay_peak` (in `run_ends`
and the client's usage report) is the main container's highest sampled
root-overlay use: it misses short bursts between probes and every service
container, such as Postgres, which a global cap would also hit. It would say
something about real jobs, but no host was free to collect it today, so the cap question has no job data
behind it; a cap picked without it would be a guess, and the floor answers
the question that matters, who keeps the disk from filling. What is not measured: `dir=` under allmyram's own
containerd on smaug, on SELinux (Bazzite), and on the Mac VM; the acceptance
covers them.

**Mac VM.** The image's data disk (XFS, 100 GiB sparse) is mounted at
`/var/lib/allmyram/warden`, so `warden/overlay` is on it, not on the VM's
small root disk, and the overlay stops being able to fill the VM root. The
image's tmpfiles need `d /var/lib/allmyram/warden/overlay 0700 root root`
and the image revision in `deploy/components.toml` needs bumping for the
next image build. Building and publishing an image is outside this branch:
the template and tmpfiles change land, the revision bump and build do not.

## Pruning items (kept in xtb5, not built here)

- **Prune finished runs' log directories.** Not in this branch. The rule is
  not simple: containerd writes the CRI logs as root into a directory the
  warden owns, the runner reads them for `attach`, and the telemetry shipper
  keeps read offsets into them; deleting one needs an agreed retention (by
  age, by count, by size) and a rule for runs whose output the client has
  not yet read. That is a design question for Gavin.
- **Cap the total size of pushed repos.** Not in this branch. Each push is
  already bounded; a total cap needs an eviction rule (which repo goes, and
  what a client does when its repo has vanished). Repos stay under
  `/var/lib/allmyram/runner/repos`, outside the floor's reach, and the docs
  say so.

## Order of work

1. This plan.
2. The floor in the runner: config, Submit refusal, the stop during a run,
   the client's message and exit status.
3. The data directory: templates, units, install flag, record, checks,
   directories, labels, uninstall.
4. The overlay directory: runsc setting, install creates it, Mac image's
   tmpfiles.
5. Docs (install how-to, Linux and Mac references, CLI exit codes, README)
   and the acceptance to run later.

## Questions for Gavin (defaults chosen)

1. Layout under the data directory mirrors today's default
   (`warden/workspaces`, `runner/pads`, ...) so default installs need no
   migration. Default kept; a flatter layout is possible at the price of
   migrating installs.
2. Exit status 123 for "stopped for disk". Default 123.
3. When free space falls under the floor every active run is stopped, as the
   runner can't tell which job wrote. Default: stop all.
4. Changing `--data-dir` is refused with an uninstall-then-install
   instruction. Default: refuse.
5. Overlay on `dir=` rather than `size=`. Default: `dir=`.
6. The Mac image's revision bump and build are left to you.

## Decisions made while building

- A data directory that exists must be empty or carry `.allmyram-data-dir`; the record keeps the path after a plain uninstall so a purge finds it; a purge removes only what install made and only where the marker is.
- One runner-wide guard goroutine reads free space and stops every owned run, including runs waiting for services. A job that exits between two readings may be reported `DiskFull`; a second status look to prevent that was built and reverted as a compound-failure hardening.
- The floor is a sampled best-effort threshold. Image `VOLUME` files and containerd's store stay on `/var/lib/allmyram`'s filesystem and are not measured; the Mac VM's data disk is not measured either.
- The Mac image keeps its pinned runsc config; adding the overlay directory to it needs an image rebuild.
- Acceptance to run later: `docs/acceptance/data-directory-and-floor.md`.
