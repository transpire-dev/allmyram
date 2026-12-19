---
search:
  exclude: true
---

# Job artifacts acceptance: a Linux runner, a Mac runner and a macOS guest

These runs went from the owner's laptop (macOS 27.2.1, arm64) on
2026-12-18 between 04:54 and 05:55 UTC, with the default client config.
The client was built from `wip/job-artifacts` at 0e6cbda into a scratch
directory (`v0.1.3-0.20261218042139-0e6cbdae739b`); nothing was installed
on the laptop. Both runners were upgraded to the same build with
`just upgrade-runner` first, and each upgrade's egress self-check passed.
Jobs ran from a scratch git repository with one commit. The design is
[Job artifacts](../superpowers/specs/2026-12-17-job-artifacts-design.md).

| Name | Machine |
|---|---|
| `alpha` | the Linux runner (Debian 13, x86_64): `allmyram` and `allmyram-warden` at 0e6cbda |
| `bravo` | the Mac runner (macOS 27.2.1, arm64) with Lima, and native macOS jobs in a Tart guest: `allmyram` at 0e6cbda |

The owner's login on `alpha` has no general `sudo` and cannot read the
runner's data directory (`/var/lib/allmyram/runner` is 0700, the staging
root is the `allmyram-stage` group's). The checks that need root there are
marked blocked, with the command to run. `bravo`'s runner runs as the
owner, so its store could be read directly, and the Step 2 check of the
stored ciphertext was done there.

Linux jobs used `--no-compose --image docker.io/library/alpine:3.20`.

## Step 1: Linux

```
allmyram run --runner alpha ... -- sh -c 'mkdir -p "$ALLMYRAM_ARTIFACTS/d";
  head -c 1048576 /dev/urandom > "$ALLMYRAM_ARTIFACTS/d/r.bin"; sha256sum "$ALLMYRAM_ARTIFACTS/d/r.bin";
  ln -s /etc/passwd "$ALLMYRAM_ARTIFACTS/l"; echo ok > "$ALLMYRAM_ARTIFACTS/x.txt";
  chmod 600 "$ALLMYRAM_ARTIFACTS/x.txt"; id; exit 3'
```

- Exit status 3. The job saw `ALLMYRAM_ARTIFACTS=/.allmyram-artifacts` and
  ran as `allmyram-job` (uid 986).
- `run` printed `artifacts (1 files, 1.0 MiB) are in
  allmyram-artifacts/RUN` and `2 entries were left out (links, special
  files or unreadable)`. `d/r.bin` arrived with the SHA-256 the job
  printed. The link was left out, and so was `x.txt`: the warden holds no
  capabilities and cannot read a 0600 file the job made, as the design
  expects. The runner's log: `artifacts done files=1
  plaintext_bytes=1048576 skipped=2`, then `kept`, `sent`, `fetched`.
- `runs` shows the row: `Error 3`, `1 files, 1.0 MiB, until` an hour on.
  `runs` gives the archive's size; `run` gives the unpacked size, so a
  12-byte file shows as 12 B in one and 314 B in the other.
- The sink's `runs` query holds `artifact_files` 1 and `artifact_bytes`
  1050119 for the run, and nulls for the run in Step 4 that kept none.
- **Blocked:** the runner-side check (its store empty and staging holding
  nothing of the run) needs root on `alpha`:
  `sudo ls -la /var/lib/allmyram/runner/artifacts /var/lib/allmyram/staging`.

Also seen on `alpha`: a second `allmyram artifacts` for the run refuses
before asking the runner, because `allmyram-artifacts/RUN` exists; with
`--dir` elsewhere it says `fetched already at …`. An unknown run ID says
`no run …`. `attach` to a run whose `run` client was killed followed it to
its end (exit 4) and fetched its artifacts, and `status` then shows
`"gone":"fetched"` with the time.

**Pass**, apart from the blocked check.

## Step 2: the runner's disk holds only ciphertext

The job wrote a 2000-line file of a marker string and slept; it ran with
`--time-limit 30m --artifacts-dir` set to a read-only directory, and was
cancelled with `allmyram cancel` once it had written.

- On both runners `cancel` returned at once, `run` exited 130, said
  `could not fetch … permission denied; fetch them until … with: allmyram
  artifacts --runner NAME RUN`, and the archive stayed.
- On `bravo` the stored `<state_dir>/artifacts/RUN.age` (331 bytes, mode
  0640) begins `age-encryption.org/v1`, and `grep -c` of the marker in it
  is 0. Across the Mac's share, its staging, its store and its run records
  the marker is only in the run record's `Job.command`, the command line
  that carried it.
- `allmyram artifacts --runner bravo RUN` then fetched the 2000 lines; on
  `alpha`, `allmyram artifacts RUN` (runner taken from the ledger) did too.
- **Blocked:** the same read on `alpha` needs root. Run the job above with
  `--artifacts-dir` read-only, then
  `sudo head -c 21 /var/lib/allmyram/runner/artifacts/RUN.age` and
  `sudo grep -c MARKER /var/lib/allmyram/runner/artifacts/RUN.age`.

**Pass** on `bravo`; blocked on `alpha`.

## Step 3: another laptop

**Blocked.** It needs a second client that `alpha` admits, and none
exists. A new client key needs the owner key's approval (`allmyram init`
asks for Touch ID twice), and that is not all: `init` writes no runners
and makes its own tailcat identity, so the second client also needs
`alpha`'s pinned entry and a runner that admits both clients' tailcat
keys. Setting that up was not worked out here. With it in place, the
step is: from the owner's client, a job that leaves its artifacts
unfetched; from the second, `allmyram artifacts --config DIR/client.json
--runner alpha RUN` (expect the answer for a run with no artifacts, exit
1) and `allmyram attach --config DIR/client.json --runner alpha RUN`
(expect no artifact figures and no fetch). Without `--config` on the
owner's laptop these use the owner's client, which would fetch the
archive itself.

## Step 4: over the limit, and the disk floor

- A job writing 1,181,116,006 bytes of `/dev/urandom` and exiting 5 on
  `alpha`: exit 5; `run` printed `artifacts were not kept: artifacts over
  1 GiB, not kept`; `runs` shows `none kept`; `allmyram artifacts` says
  `artifacts over 1 GiB, not kept`.
- The floor was raised on `bravo`, whose `runner.json` the owner can
  edit (on `alpha` it is root's). `runner.json` had no
  `data_free_floor_bytes` before (the default, 40 GiB). With one
  unfetched archive in the store, the key was set to 1 TiB (420 GiB were
  free) and the runner's LaunchAgent restarted; its log said
  `free-space floor floor_bytes=1099511627776 configured=true`. A submit
  then: the runner deleted the archive (`deleted the run's artifacts for
  disk space`, then `the data disk is nearly full: deleted unfetched
  artifacts runs=1`) and only after that refused the submit with `the
  runner's disk is nearly full (420.1 GiB free; the runner keeps 1024.0
  GiB free for its own use)`. `allmyram artifacts` for the archive's run
  says `removed at … to free the runner's disk`. No job was running, so
  the order is seen in the log rather than in a stopped job.
- `runner.json` was put back byte for byte (same SHA-1, no key) and the
  runner restarted 37 s after the raise; its log says `free-space floor
  floor_bytes=42949672960 configured=false`.

**Pass.**

## Step 5: Mac with Lima

Step 1's job on `bravo`: exit 3, `artifacts (2 files, 1.0 MiB)`, one entry
left out. `r.bin` matched the SHA-256 the job printed. Here `x.txt` arrived
too: the warden in the VM reads the job's 0600 file. The link was left
out.

A loop on the Mac listed every entry newer than a mark under `vm-share`,
`<state_dir>/artifacts` and `macos-staging`, ten times a second, through
the run. Under `<state_dir>/artifacts` it saw only `RUN.age`; in the
share it saw the run's snapshot and the empty `RUN.artifacts` directory
the runner stages for the warden, with nothing in it. After the fetch all
three held nothing.

**Pass.**

## Step 6: native macOS guest

```
allmyram run --runner bravo --target macos -- /bin/bash -ec 'echo hi > "$ALLMYRAM_ARTIFACTS/hi.txt";
  ln -s /etc "$ALLMYRAM_ARTIFACTS/etc"; mkdir -p .../tree/a/b .../tree/c; (three small files,
  one binary); xattr -w com.example.acc yes .../tree/a/one.txt'
```

- Exit 0; `artifacts (4 files, 14 B)`, one entry left out (the link).
  `hi.txt` and the tree arrived byte for byte. No `._` AppleDouble file came
  with the file that had an extended attribute, and the attribute did not
  come either: `tar --no-mac-metadata` works in the guest.
- A job writing a readable file and a `chmod 000` file and exiting 7:
  exit 7, `1 files`, `1 entries were left out`. The guest's tar skipped the
  file it could not read and the archive was kept with one entry skipped,
  which is the path for the archive script's exit 70, so that status
  passes through `tart exec`.
- `allmyram cancel` of a native job that ignores TERM
  (`trap "" TERM`, a background `sleep 600`, a loop appending the date
  each second): `cancel` returned in 8.3 s, and `run` ended 0.1 s later,
  exit 130, with the artifacts fetched. The file's last line was written
  6 s after the cancel, so the job was killed after the 5 s grace. The
  runner's log has no `could not stop the native job` line, and the job's
  output no `Terminated`. Whether the job's process group was gone between
  the stop and the archive was not looked at from inside the guest: that
  needs a pause between the steps.
- A native job running `cat; exit 9` ended at once with 9: its standard
  input is at end of file, and its exit status is its own.
- The Mac's `macos-staging` and `<state_dir>/artifacts`, watched as in
  Step 5 through three native runs, held nothing of the job's files.
  Besides the snapshots, the watcher saw two staged archives
  (`macos-staging/RUN.artifacts.age`) and two stored ones
  (`<state_dir>/artifacts/RUN.age`); the others came and went between two
  samples, a tenth of a second apart.
- The `.xcresult` part was replaced by the tree above (the UI tests'
  wiring to artifacts is follow-up work).

**Pass.**

## Step 7: revocation and expiry

- **Revocation: blocked.** It needs the second client of Step 3, and
  `allmyram revoke`, which asks for Touch ID. With it in place: the
  second client runs a job on `alpha` that leaves its artifacts
  unfetched (`allmyram run --config DIR/client.json --runner alpha
  --artifacts-dir RO ...`, with `RO` a read-only directory); the owner's client
  revokes the second client's key with `allmyram revoke` and its default
  config (`init` writes no `client.pub`; `ssh-keygen -y -f
  DIR/client` gives the authorized-key line `revoke` takes); a command from the
  owner's client to `alpha` lets the runner learn of it. The runner's
  log should then say the run's artifacts were deleted; as root on the
  runner, `RUN.age` should be in the store before the revocation and gone
  after it, and the run's record should say `gone: revoked`.
- **Expiry:** a job of about a second on `alpha` wrote one file, with
  `--artifacts-dir` read-only so the fetch failed; `run` said `fetch them
  until` an hour after the archive was stored (the one-hour least).
  26 s past that time `allmyram artifacts --runner alpha RUN` said
  `expired at …` with the stored expiry, exit 1; the runner's log has
  `deleted the run's expired artifacts`, and `status` shows
  `"gone":"expired"` with `gone_at` equal to `expires`. **Pass.**

## What this did not cover

- Steps 3 and 7's revocation, which need a second client key (Touch ID) that `alpha` admits.
- The checks on `alpha` that need root (Steps 1 and 2).
- A job stopped for disk while archives remain: no job was running when
  the floor was raised, since the runner reads its floor at start.
