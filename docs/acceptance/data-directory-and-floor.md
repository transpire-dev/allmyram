# Data directory and free-space floor acceptance: to run

Nothing here has run. The branch was verified by unit tests, real-filesystem tests and `just test-linux-unit smaug ./internal/hostinstall`, with nothing installed on any host. Run these on an installed runner, from a build of the branch, and record results under a new heading each.

## Linux, default data directory

1. `sudo allmyram-warden install` (rerun, no flags). Expect no drop-ins (`ls /etc/systemd/system/allmyram-*.service.d` shows no `50-data-dir.conf`), and `/etc/allmyram/containerd/runsc.toml` now has `overlay2 = "root:dir=/var/lib/allmyram/warden/overlay"`. `/var/lib/allmyram/warden/overlay` is root, 0700.
2. Run a job that writes 1 GiB to its root filesystem (`dd if=/dev/zero of=/big bs=1M count=1024`) and holds for 30 s. While it holds, `df /var/lib/allmyram` shows the 1 GiB used and `ls /var/lib/allmyram/warden/overlay` lists nothing. The probe's `overlay_peak` reports about 1 GiB. After it ends, the space is back.
3. Containers restarted by the runsc.toml change: runs going before the install keep their old overlay. Check a run from before the rerun still finishes.

## Floor

4. Set `"data_free_floor_bytes"` in `/etc/allmyram/runner.json` to a value a little under the current free space (`df -B1 --output=avail /var/lib/allmyram`), restart `allmyram-runner`. Start a job that writes 2 GiB to its root filesystem and `/workspace`. Expect: the run ends `Stopped`, reason `DiskFull`; `allmyram run` exits 123 with `run r-... was stopped because runner "NAME"'s disk was nearly full`; the runner's log has the warning with free and floor bytes; the pods are gone and the overlay's space returns.
5. With free space still below the floor, `allmyram run` exits 125 with `the runner's disk is nearly full (... free; the runner keeps ... free for its own use)`. Free space (or lower the floor, restart), and a run is accepted again.
6. Run a job that writes to a pad and is stopped for disk: the pad's latest version is unchanged.

## Linux, --data-dir on smaug's minipool

smaug's ZFS pool is Gavin's. Describe, then run only with Gavin's go-ahead.

7. Make a dataset for it: `sudo zfs create -o mountpoint=/minipool/allmyram-data minipool/allmyram-data`. Optionally `-o quota=200G` to see the floor act on a dataset smaller than the pool (the floor reads the dataset's available space).
8. `sudo allmyram-warden uninstall` (keeps keys, trust, data), then `sudo allmyram-warden install --data-dir /minipool/allmyram-data` with no `--join`. Expect: the data directory holds `.allmyram-data-dir`, `staging`, `runner/pads`, `warden/{workspaces,logs,overlay}`; `runner.json` has `staging_root` and `pads_root` under it; both services have `50-data-dir.conf`; `install.json` has `data_dir`. A rerun with no flag keeps it; a rerun with another directory is refused with "Nothing is moved or deleted".
9. Run a job with a pad twice. The second run's pad clones (ZFS clone) rather than copies: the runner's log or `zfs list -t snapshot` shows it. The `df` figure in step 2 is now the dataset's.
10. `sudo allmyram-warden install --data-dir /minipool` is refused (not empty), and `/home/x` is refused (unusable).
11. Uninstall, then `uninstall --purge`: the dataset's `runner`, `staging`, `warden` and the marker go, the directory goes only if empty, and the dataset (a mount point that was in use) stays when anything else is in it.

## Bazzite (onyx, SELinux enforcing)

12. Install with `--data-dir` on a second disk or a directory of its own. `sudo semanage fcontext -l -C` lists the equivalences: the data directory to `/var/lib/allmyram`, and `<data dir>/warden/overlay` to `/var/lib/containerd`. The second is a guess, untested before this run; if the first overlay job logs an AVC denial (`sudo ausearch -m avc -ts recent`) fix the rule here and in `internal/hostinstall/selinux.go`.
13. Steps 2 and 4 again, then `ausearch -m avc` shows nothing for allmyram's domains.

## Mac

14. The Mac VM image still has runsc's defaults; its overlay is on the VM's system disk. Do not expect `--data-dir`.
15. `data_free_floor_bytes` in the Mac `runner.json` is accepted. Set it near the Mac volume's free space and check a refused submit and (with a job that writes to `/workspace`) the stop, as steps 4 and 5.
16. Fill the VM data disk with a job (more than 100 GiB sparse is too much to do casually; use a smaller `allmyram-data` disk if you have one): the job gets ENOSPC and the floor does not act. That is the documented gap.
17. Image rebuild is a separate step: add `d /var/lib/allmyram/warden/overlay 0700 root root` to the image's tmpfiles, use the host's runsc template, bump the revision in `deploy/components.toml`, and update the pins in `internal/vmimage`.
