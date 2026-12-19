---
search:
  exclude: true
---

# Job artifacts: design

Date: 2026-12-17. Status: approved (Gavin, 2026-12-17).

## Why

A job can say only what it prints and how it exits. Some jobs make files
the owner needs back on the laptop:

- Hoard's documentation screenshots, rendered inside a macOS guest because
  a real capture needs a window server and must never take over the
  owner's screen;
- the Hoard UI tests' result bundle (`.xcresult`), which explains a failure
  better than the log;
- later, JUnit and coverage files, which the
  [fundamentals design](2026-11-22-allmyram-design.md) left out of v1.

Today the only way back is to print the files into the output, which
stores them in the sink as job output. This design gives a job a
directory whose contents come back to the laptop that submitted it, and to
no one else.

## Goals

- A job writes files into one directory; when it ends, pass or fail, they
  are kept and handed to the laptop that submitted it.
- Only that laptop can fetch them, and only it can read them: the runner's
  disk holds them encrypted to that laptop's client key.
- They wait on the runner until fetched, for a time that grows with what
  the job cost to run.
- The same behaviour on Linux runners, Mac runners with Lima, and native
  macOS guests.

## Non-goals

- Fetching from Hoard, or from any laptop but the submitter.
- Sharing artifacts between laptops, or publishing them anywhere.
- Passing one job's artifacts into another job (pads cover caches).
- Artifacts in the sink. The sink gets a count and a size, never a name
  or a byte of content, as it never gets a directory name today.

## Anti-goals

- A runner disk that holds anything a reader of that disk could open.
- A job that fails because its artifacts were too large or the disk was
  short: the job's result stands and the artifacts are reported missing,
  with the reason (the owner's rule: degrade, don't refuse).
- Cryptography written here.

## Approaches considered

**How a job marks its files.**

1. *The submitter names workspace paths* (`allmyram run --artifact PATH`)
   and the runner collects them at the end. No change to the job, but the
   runner must walk a workspace the job controlled, guarding against
   symlinks out of it and files swapped at the last moment.
2. *The job writes into a directory it is given*, `$ALLMYRAM_ARTIFACTS`,
   mounted into the sandbox the way a pad is. The job must know about it;
   the runner never walks the workspace, and the directory can be kept
   apart from the workspace's teardown.

Chosen (Gavin): 2. It is the simpler and safer mechanism, and the one CI
systems use.

**How the files are protected on the runner.**

1. *age, to the laptop's client key.* At the job's end the runner makes a
   random key for this job, encrypts the archive with it, wraps it to the
   submitting laptop's `ssh-ed25519` client key, and forgets it.
2. *A key the laptop makes at submit.* The client keeps a copy and sends
   it with the job; the runner holds it until the job ends, on disk if the
   job is to survive a runner restart, so the disk holds both the files
   and their key while the job runs.

Chosen (Gavin): 1. Both use a random key per job; in 1 the runner never
stores anything that opens the files. `filippo.io/age` does the whole
scheme (a random file key per encryption, ChaCha20-Poly1305 for the data,
X25519 wrapping converted from the ed25519 key), so nothing is written
here.

**Which part builds the archive.**

1. *The warden, wherever there is one.* It is the part that can reach
   the job's directory on a Linux host and inside a Mac runner's Lima VM.
   It gets the recipient key with the job, and only ciphertext leaves it.
   A native macOS guest has no warden; there the Mac side does the same
   work over `tart exec` (see Constraints).
2. *The runner, on the host.* The warden copies the plaintext out to the
   runner's staging directory and the runner archives it. The warden stays
   narrower, but plaintext sits on the Mac's disk, and the runner reads a
   tree the job wrote.

Chosen (Gavin): 1. A Lima VM's copy of a workspace never comes back out
(the warden removes it at Stop), so 2 needs a new copy-out path anyway.
1 gives Linux and Lima one code path (native macOS does the same steps from the Mac side), and it follows the
[scratch pads design](2026-11-25-scratch-pads-design.md)'s plan for Macs,
where the warden in the VM keeps a job's data on the VM's own disk.

## The design

### In the job

- Every job gets `ALLMYRAM_ARTIFACTS`, the absolute path of an empty,
  writable directory. A job that writes nothing there has no artifacts and
  costs nothing. Compose jobs get it in the job's container; services do
  not.
- The directory is the run's own, apart from the workspace and from pads,
  on the same disk as the warden's copy of the workspace (the host's disk
  on Linux, the VM's data disk on a Mac), and it counts against the same
  free-space floor.

### When the job ends

On every ending (passed, failed, cancelled, out of time, out of memory;
not a run that never started), before the workspace is removed:

1. The warden archives the directory, with the recipient key the runner
   gave it at Create, in one new operation of fixed shape that returns the
   ciphertext to the runner. The warden is privileged and the tree is the
   job's, so it walks without following any link: every open is
   `O_NOFOLLOW` relative to an already-open directory, and a file that
   changes type or vanishes mid-walk is left out and counted. The archive
   is tar (regular files and directories
   only; a symlink, device or other special file is left out and counted
   in the report), then zstd (`github.com/klauspost/compress/zstd`,
   already a dependency), then age to the submitting laptop's client key.
   Compression comes before encryption, since ciphertext does not
   compress.
2. The warden removes the plaintext directory; the runner stores the
   ciphertext on its own disk.
3. The runner records on the run: whether there are artifacts, the file count, the
   archive's size, the expiry, or why none were kept.

Limit: at most 1 GiB of plaintext per run. Over it, nothing is kept and
the run records "artifacts over 1 GiB, not kept"; the job's result is
unchanged.

### Who may fetch

- At submit, the runner records the fingerprint of the session's client
  key. The client certificate's key ID is
  `ssh.FingerprintSHA256` of the laptop's client key (`trust.SignClient`),
  stable across day-key renewals and changed only by `rotate-client-key`.
  The runner also keeps that public key on the run, to encrypt to at the
  end.
- A fetch is served only to a session whose key ID matches. Anyone else
  gets the same answer as for a run with no artifacts, so a refusal says
  nothing about what exists.
- The fingerprint check is the access rule; the encryption is the
  guarantee.

### How long they are kept

- Until fetched and confirmed, or until expiry, whichever comes first.
- Expiry is 24 × the run's duration, at least 1 hour and at most 7 days
  (Gavin): a 30-second job keeps them an hour, a 10-minute job 4 hours,
  an hour-long job a day, anything over 7 hours a week.
- Below the free-space floor the runner deletes unfetched archives early,
  nearest expiry first, before it stops any running job for disk.
- A revoked key's archives can no longer be fetched or opened, so they are
  deleted when the runner learns of the revocation.
- A later fetch of a deleted archive says why: fetched already, expired
  on a date, removed to free disk, or its key revoked.

### On the laptop

- `allmyram run` fetches the archive as soon as the job ends, decrypts it
  with the client key, unpacks it into `./allmyram-artifacts/<run-id>/`
  (or `--artifacts-dir DIR`), confirms to the runner, and prints where the
  files went. A fetch that fails leaves the job's exit code alone, and
  says how to fetch later.
- `allmyram attach` fetches the same way when the run it follows ends
  (*my call*: it ends a run as `run` does, so the fetch sits in their
  shared end-of-run path).
- `allmyram artifacts RUN_ID [--dir DIR]` fetches later, from the runner
  that ran it.
- Unpacking refuses absolute paths and `..` in the archive, and never
  follows or writes symlinks.
- `allmyram runs` and Hoard's run details show "artifacts: N files,
  SIZE, until TIME" or why there are none, from what `run` or `attach`
  wrote to the laptop's ledger when the run ended (*my call*: `runs` and
  Hoard never ask runners today, and the sink keeps to count and size).
  An archive deleted early still shows as available there; the fetch says
  what became of it. Hoard shows artifacts; it does not fetch them.

### On the sink

Per run: whether it had artifacts, the file count and the archive's size.

## Constraints

- The archive is written atomically and survives a runner restart; a
  restart between the job's end and the archive's completion records the
  artifacts as lost, with that reason, and never serves half an archive.
- A Mac runner with Lima: the warden removes its copy of a workspace at
  Stop and nothing comes back, so the archive must be made and handed to
  the runner before Stop.
- A native macOS guest (`--target macos`) has no warden: the Mac side
  drives the guest with `tart exec` and deletes it at Stop
  (`internal/tartvm/guest_darwin.go`, found by the
  Mac pads design (`2026-12-17-mac-pads-design.md`)). There the Mac side
  takes the warden's part before Stop: it runs `tar` in the guest over
  `tart exec` with symlinks and special files left out, reads the stream,
  and compresses and encrypts it in memory as it writes, so only
  ciphertext reaches the Mac's disk. The guest's `tar` walks the job's
  tree inside a guest that is deleted next, so the link rules that bind
  the privileged warden matter less there; the 1 GiB limit is counted on
  the stream.
- Mac runners refuse scratch pads today; this design does not change that.

## What is left to the builder

- The wire form of the fetch (a new SSH command beside `submit`, `attach`,
  `status`, `cancel`) and how the confirmation is sent.
- Where the archive and the recorded public key live on the runner, and
  how the runner learns of a revocation for the deletion rule.
- How the ciphertext crosses from the warden to the runner (the existing
  warden connection, or a file on a share).
- Whether a Compose service can see the directory (proposed: no).
