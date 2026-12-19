---
search:
  exclude: true
---

# Data directory and free-space floor acceptance

The steps below are written as "to run". The record of the runs so far is [at the end](#run-on-smaug-2026-12-08): steps 1 to 3 on smaug, with the default data directory, and then [steps 4 to 6 once the installer could set the floor](#steps-4-to-6-with-the-floor-option). Steps 7 to 17 wait. Run the rest on an installed runner, from a build of the branch, and record each run under a new heading.

## Linux, default data directory

1. `sudo allmyram-warden install` (rerun, no flags). Expect no drop-ins (`ls /etc/systemd/system/allmyram-*.service.d` shows no `50-data-dir.conf`), and `/etc/allmyram/containerd/runsc.toml` now has `overlay2 = "root:dir=/var/lib/allmyram/warden/overlay"`. `/var/lib/allmyram/warden/overlay` is root, 0700.
2. Run a job that writes 1 GiB to a writable directory of its root filesystem (`dd if=/dev/zero of=/var/tmp/big bs=1M count=1024`, in an image with no mount at `/var/tmp`; `dd` must succeed) and holds for 30 s. While it holds, `df` of the data directory shows the 1 GiB used and `sudo ls /var/lib/allmyram/warden/overlay` lists nothing. The probe's `overlay_peak` reports about 1 GiB. After it ends, the space is back.
3. Containers restarted by the runsc.toml change: runs going before the install keep their old overlay. Check a run from before the rerun still finishes. (A rerun that upgrades a binary restarts the runner and ends active runs; this holds only for a rerun that changes `runsc.toml` alone, which no installer path does today. See the record below.)

## Floor

4. First note the runner's own floor, before anything changes it: `grep data_free_floor_bytes /etc/allmyram/install.json` (no line means the default). Note it once, here; step 6 ends by putting it back, and the steps between change it several times. Set the floor with the installer: `sudo allmyram-warden install --data-free-floor-bytes N`, with `N` a few GiB under the current free space (`df -B1 --output=avail /var/lib/allmyram`; take it from the filesystem holding `staging_root`, wherever that is). It prints `free-space floor: N bytes`, restarts the runner, and the runner's journal says `free-space floor floor_bytes=N configured=true`. Start a job that keeps writing incompressible data (`dd if=/dev/urandom`, since a compressing filesystem hides zeros; a loop of 1 GiB files with a pause) so it is still alive when the floor is crossed. Expect: the run ends `Stopped`, reason `DiskFull`; `allmyram run` exits 123 with `run r-... was stopped because runner "NAME"'s disk was nearly full`; the runner's log has the warning with free and floor bytes; the pods are gone and the overlay's space returns.
5. Install again with `--data-free-floor-bytes` above the current free space (no pressure file is needed). `allmyram run` exits 125 with `the runner's disk is nearly full (... free; the runner keeps ... free for its own use)`. Install with a floor under the free space again and a fresh submit is accepted. Then a flagless install keeps the floor (same output line, `nothing changed: no unit restarted`), and `--data-free-floor-bytes 0` puts back the default.
6. Step 5 ended on the default floor, so install the step 4 floor again first (a few GiB under the current free space). Then run a job that writes to a pad and is stopped for disk, as in step 4: the pad's latest version is unchanged, and `allmyram status` shows the pad `published: false`. Then, with every floor check done, restore what step 4 noted: install with that number, or with `0` if there was no line, and check the runner's journal shows it. A repeat of step 4 on another host (step 13) notes and restores that host's floor the same way.

## Linux, --data-dir on smaug's minipool

smaug's ZFS pool is Gavin's. Describe, then run only with Gavin's go-ahead.

7. Make a dataset for it: `sudo zfs create -o mountpoint=/minipool/allmyram-data -o acltype=posix -o xattr=sa -o atime=off minipool/allmyram-data`. Optionally `-o quota=200G` to see the floor act on a dataset smaller than the pool (the floor reads the dataset's available space).
8. Keep the unpacked build of the branch and run it by its path: uninstall removes `/usr/local/bin/allmyram-warden`. `sudo ~/allmyram-install/allmyram-warden uninstall` (keeps keys, trust, data), then `sudo ~/allmyram-install/allmyram-warden install --data-dir /minipool/allmyram-data` with no `--join`. Expect: the data directory holds `.allmyram-data-dir`, `staging`, `runner/pads`, `warden/{workspaces,logs,overlay}`; `runner.json` has `staging_root` and `pads_root` under it; both services have `50-data-dir.conf`; `install.json` has `data_dir`. A rerun with no flag keeps it; a rerun with another directory is refused with "Nothing is moved or deleted".
9. Run a job with a pad twice. The second run's pad clones (ZFS clone) rather than copies: the runner's log or `zfs list -t snapshot` shows it. The `df` figure in step 2 is now the dataset's.
10. `sudo allmyram-warden install --data-dir /minipool` is refused (not empty), and `/home/x` is refused (unusable).
11. Uninstall, then `sudo ~/allmyram-install/allmyram-warden uninstall --purge`: the dataset's `runner`, `staging`, `warden` and the marker go, the directory goes only if empty, and the dataset (a mount point that was in use) stays when anything else is in it.

## Bazzite (onyx, SELinux enforcing)

12. Install with `--data-dir` on a second disk or a directory of its own. `sudo semanage fcontext -l -C` lists the equivalences: the data directory to `/var/lib/allmyram`, and `<data dir>/warden/overlay` to `/var/lib/containerd`. The second is a guess, untested before this run; if the first overlay job logs an AVC denial (`sudo ausearch -m avc -ts recent`) fix the rule here and in `internal/hostinstall/selinux.go`.
13. Steps 2 and 4 again (note this host's floor first and restore it afterwards, as steps 4 and 6 say), then `ausearch -m avc` shows nothing for allmyram's domains.

## Mac

14. The Mac VM image still has runsc's defaults; its overlay is on the VM's system disk. Do not expect `--data-dir`.
15. `data_free_floor_bytes` in the Mac `runner.json` is accepted, but the Mac installer has no flag for it and rewrites `runner.json` on each install, so set it by hand just before the check and do not reinstall. Note first whether `runner.json` has the key and its value. The runner reads the file at start: restart the LaunchAgent after each edit, only while no job is running on the Mac (a restart ends running jobs as `RunnerRestarted`), and check the startup log for the floor. Set it near the Mac volume's free space and check a refused submit and (with a job that writes to `/workspace`) the stop, as steps 4 and 5. After both checks put `runner.json` back as it was (the noted value, or no key), restart once more while no job is running, and check the startup log shows the restored floor.
16. Fill the VM data disk with a job (more than 100 GiB sparse is too much to do casually; use a smaller `allmyram-data` disk if you have one): the job gets ENOSPC and the floor does not act. That is the documented gap.
17. Image rebuild is a separate step: add `d /var/lib/allmyram/warden/overlay 0700 root root` to the image's tmpfiles, use the host's runsc template, bump the revision in `deploy/components.toml`, and update the pins in `internal/vmimage`.

## Run on smaug, 2026-12-08

From Gavin's laptop (macOS), with `ALLMYRAM_CONFIG=~/.config/allmyram-join/client.json`, to smaug (Debian 13). Nothing else used smaug during the run.

The build is `v0.1.2-0.20261209021425-514697fc9658` (514697f): `wip/data-dir-floor` with `origin/main` (1c0ccff) merged in. Main's build, `v0.1.2-0.20261209015934-1c0ccff6b0e6`, was installed before. The client was built from the branch (`go build ./cmd/allmyram`) and run from a scratch git repository with one commit, with `--image debian:stable-slim`. The sudo grant on smaug is limited (no root shell, no editing of `/etc/allmyram`, no `ls` of root-only directories), which decides which steps could run.

### What main's build had, before

- `/etc/allmyram/containerd/runsc.toml` (sha256 `3f973286...`): `overlay2 = "root:self"`.
- No `/etc/systemd/system/allmyram-*.service.d` directory.
- `/var/lib/allmyram` is already its own ZFS dataset, `minipool/allmyram` (compression `on`, no quota; 2.73T available, 11.9G used; root disk `/` has 145G free). So the data filesystem is the pool, and the default floor there is 40 GiB.
- `/var/lib/allmyram/warden` held `logs` and `workspaces` only.
- A hello-world job (`echo hello`) ran.
- `host-checksums.sh` output (70815 lines) saved to compare.

### Install

`export ALLMYRAM_CONFIG=~/.config/allmyram-join/client.json; just upgrade-runner smaug` from the branch worktree. The playbook ended `ok=18 changed=3 failed=0`, the installer printed `egress self-check: passed`, and all of `allmyram-warden`, `allmyram-runner`, `allmyram-containerd`, `allmyram-egress` and `allmyram-sink` were active. The runner's journal has no WARN or ERROR line.

What changed on the host:

- `runsc.toml` (sha256 `6606060e...`): `overlay2 = "root:dir=/var/lib/allmyram/warden/overlay"`. `overlay2` is the only setting that changed (the file's comments changed too).
- `/var/lib/allmyram/warden/overlay` exists, `drwx------ root root`.
- Still no `allmyram-*.service.d` directory, and `install.json` has no `data_dir` (it still has only the runner, the sink and `auto_update`).
- `host-checksums.sh` after: the same content as before.
- The staged `previous/` now holds main's build.

### Step 1: pass (as far as the grant allows)

`sudo -n /usr/local/bin/allmyram-warden install` (rerun, no flags) printed `nothing changed: no unit restarted`. `ls /etc/systemd/system/allmyram-*.service.d` fails with "No such file or directory" (so no `50-data-dir.conf`). The `overlay2` line and the overlay directory's owner and mode are as above, read with `grep` and `ls -ld`.

### Step 2: space use and cleanup pass; overlay placement not shown

Command, with `am` standing for `allmyram run --config ~/.config/allmyram-join/client.json --runner smaug --image debian:stable-slim`: `am -- sh -c 'dd if=/dev/zero of=/var/tmp/big bs=1M count=1024 2>&1 | tail -1; ls -l /var/tmp/big; sleep 30'`. `df -B1 --output=used /var/lib/allmyram` on smaug 25 s into the run:

| source | used before | used during | used after (8 s later) |
|---|---|---|---|
| `/dev/zero` | 12754485248 | 12754616320 | 12754485248 |
| `/dev/urandom` | 12754485248 | 13829013504 (+1.00 GiB) | 12754485248 |

- `dd` succeeded both times; the job exited 0.
- Deviation 1: `/dev/zero` is no test on this host. The dataset has ZFS compression on, so 1 GiB of zeros takes about 128 KiB. The second run, from `/dev/urandom`, shows the 1 GiB land on the data filesystem and come back when the run ends. On a filesystem without compression the doc's command is enough.
- The probe line for the urandom run read `wrote 1.0 GiB to disk outside /workspace and pads, lost when it ends, largest /var 783.0 MiB`. The zero run reported `largest /var 1.0 GiB` and the same 1.0 GiB total, so the probe counts logical bytes, not the dataset's. The telemetry attribute `overlay_peak` was not read (the sink was not queried).
- The overlay's placement is not established. On smaug main's `root:self` overlay (under containerd's root, `/var/lib/allmyram/containerd`) and the new one (`/var/lib/allmyram/warden/overlay`) are on the same ZFS dataset, so the rise and fall of `df` would look the same in both modes. Showing the placement needs a host whose containerd root is on another filesystem than the data directory (a directory listing is not enough: runsc may unlink its backing file as soon as it creates it).
- Deviation 2: `sudo ls /var/lib/allmyram/warden/overlay` is not in the grant, so "lists nothing" was not checked (and an empty listing would not prove placement). `ls -la` without sudo says `Permission denied` (the directory is 0700 root).
- Before the change, nothing measured where these writes went (this run did not repeat the 1 GiB job on main's build), so the claim that they used to land on the root filesystem is not tested here.

### Step 3: not testable as written, and the step needs rewriting

A run started before an install is ended by the install: with main's build installed (after a rollback, see below), a 120 s job was started, then `just upgrade-runner smaug` ran. The client printed `runner "smaug" restarted and stopped run r-71713e057c95073f` and exited 126. The runner restart is part of every install that changes a binary, so no run can span the change to `runsc.toml`. The no-flag rerun in step 1 changed nothing and restarted nothing. The step's expectation, that a run from before the install still finishes, cannot hold for a binary upgrade: active runs stop. It could be checked only by a config-only change that restarts nothing (a hand edit of `runsc.toml` with the runner and the pod kept running), which the grant does not allow. The question the step was after, whether a pod created with the old overlay setting still works, has no way to come up on smaug.

### Rollback

`just rollback-runner smaug` (playbook `ok=17 changed=2 failed=0`) put main's binaries back, and also put `runsc.toml` back: sha256 `3f973286...`, `overlay2 = "root:self"`, the same bytes as before the first upgrade, because the installer rewrites the file from the installed build's template. It leaves the empty `/var/lib/allmyram/warden/overlay` directory (root, 0700) behind. A job ran on main's build afterwards. Then `just upgrade-runner smaug` again put the branch's build back.

### Steps 4 to 6: not run in this first pass

The floor could be set only by editing the root-only `runner.json`, which the sudo grant does not allow, and the installer had no option for it. The installer gained `--data-free-floor-bytes`; steps 4 to 6 ran after that, [below](#steps-4-to-6-with-the-floor-option). Step 5's default-floor variant (a pressure file taking about 2.7 TiB of Gavin's pool) stays not run.

### Steps 7 to 17: not run

Steps 7 to 11 (ZFS dataset, `--data-dir`) wait for Gavin's go-ahead; nothing was created on `minipool` and no `zfs` command that changes anything was run. Steps 12 and 13 (Bazzite) and 14 to 17 (Mac) were not in this run's scope.

### Open questions, with what this run shows

- Whether the floor setting survives a reinstall: the reference says no (`install` rewrites `runner.json` from its template). Not observed: `runner.json` is unreadable without root and no floor was set. The runsc config does follow the installed build, in both directions (see Rollback).
- The Mac VM's overlay, containerd's store under the floor, and the SELinux rule on Bazzite: no evidence from this run.

### Steps 4 to 6 with the floor option

The installer got `--data-free-floor-bytes N` (stored in `install.json` as the runner's `data_free_floor_bytes`, kept by a rerun, `0` puts back the default, a non-number or negative value is refused before anything changes). Build `v0.1.2-0.20261209032520-1bc9968c192e` (1bc9968), installed with `just upgrade-runner smaug` (`ok=18 changed=3 failed=0`, self-check passed). The installer then ran from `~/allmyram-plan` with `sudo -n /home/gavin/allmyram-plan/allmyram-warden install ...`, which the grant allows with any arguments. No pressure file was made and nothing was created on `minipool`. The data filesystem (`minipool/allmyram`) had 3006681186304 bytes free at the start and never went below 2999657431040.

Where the effective floor can be read without root: the installer prints `free-space floor: ...` under `== configs`, and the runner's journal has `INFO free-space floor floor_bytes=N configured=true|false` at each start (`sudo journalctl -u allmyram-runner`, in the grant). `install.json` is world-readable and holds the stored value. After the upgrade with no floor stored the journal said `floor_bytes=42949672960 configured=false` (40 GiB, the default on this pool).

**Step 4: pass.** `sudo -n .../allmyram-warden install --data-free-floor-bytes 3000200000000` (about 6.2 GiB under free): printed `free-space floor: 3000200000000 bytes (--data-free-floor-bytes)`, `restarted: allmyram-runner`, `egress self-check: passed`; the journal said `floor_bytes=3000200000000 configured=true`. The job, with `am` for `allmyram run --config ~/.config/allmyram-join/client.json --runner smaug --image debian:stable-slim --pad cache:/cache`:

```
am --time-limit 10m -- sh -c 'echo v2 > /cache/f; i=0; while [ $i -lt 40 ]; do dd if=/dev/urandom of=/var/tmp/big$i bs=1M count=1024 2>/dev/null; echo wrote $i GiB; i=$((i+1)); sleep 1; done'
```

Observed: output `wrote 0 GiB` to `wrote 6 GiB`, then `allmyram: run r-7e1e07f3403aa0b9 wrote 4.7 GiB to disk outside /workspace and pads, lost when it ends, largest /var 796.0 MiB` and `allmyram: run r-7e1e07f3403aa0b9 was stopped because runner "smaug"'s disk was nearly full`; exit status 123. `allmyram status` printed `"state":"Stopped","exit_code":-1,"reason":"DiskFull"` with `"pads":[{"name":"cache","scope":"repo","published":false}]` and `overlay_peak_bytes` 5004853248. The runner's journal: `WARN the data disk is nearly full: stopping its runs runs=1 free_bytes=2999657431040 floor_bytes=3000200000000`. Free space right after the stop was 2999657431040; 15 s later 3006680924160, within 256 KiB of the start. The runner stayed active.

**Step 5: pass.** Install with `--data-free-floor-bytes 3100000000000` (above the free space): `restarted: allmyram-runner`, journal `floor_bytes=3100000000000`. `am -- sh -c 'echo should-not-run'` printed `allmyram: runner "smaug": the runner's disk is nearly full (2800.2 GiB free; the runner keeps 2887.1 GiB free for its own use); try again when space has been freed` and exited 125. Install with `3000200000000` again, and a fresh `am -- echo accepted` printed `accepted`. (The runner's start-up egress self-check passed with the floor above free space: it does not go through the submit check.)

**Step 6: pass.** Before the stop, a first run wrote `v1` to `/cache/f` (published) and a second read it. The stopped run in step 4 wrote `v2` first. After it, a new run printed `v1`, and `status` showed `published: false` for the stopped run.

**Flagless reinstall keeps the floor: pass.** `install --gpu auto` and then plain `install` both printed the same `free-space floor: 3000200000000 bytes (--data-free-floor-bytes)` line and `nothing changed: no unit restarted`; `install.json` still held 3000200000000.

**Reset: pass.** `install --data-free-floor-bytes 0` printed `free-space floor: the default (the smaller of 10% of the data filesystem and 40 GiB)`, restarted the runner, the journal said `floor_bytes=42949672960 configured=false`, and `install.json` no longer holds the key. `install --data-free-floor-bytes 40G` was refused with `--data-free-floor-bytes must be a whole number of bytes, 0 or more (0 is the default floor), got "40G"` before anything changed. A job ran after the reset.

**Hand edit and Mac.** A hand edit of `runner.json`'s `data_free_floor_bytes` does not survive an install (the file is rewritten from the template and `install.json`); this follows from the code and was not tried on smaug, where the file is root-only. The Mac installer keeps no settings file and rewrites its `runner.json` from a fixed config on every install, so a stored option would need new storage there; it was left alone.
