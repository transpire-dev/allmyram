---
search:
  exclude: true
---

# Linux installer acceptance: Bazzite and smaug

`allmyram-warden install` and `uninstall` replace `deploy/linux/install.sh`. These runs used two hosts, driven from Gavin's laptop over ssh and the passwordless sudo grants set up for the plan:

- **Bazzite** (the desktop): Fedora 45 atomic, kernel 7.3.5, systemd 262, SELinux enforcing, `container-selinux` 2.251.0. Docker's containerd 2.4.2 runs there with CRI disabled, and `podman.socket` is active. Nothing allmyram had been installed on it (only the leftovers of the spike).
- **smaug** (Debian 13, x86-64): set up earlier by `install.sh`, with a join to the laptop, a hand-installed sink and Debian's containerd 1.7.

The runs of 2026-12-02 are below. Everything that needs Gavin's Touch ID waits under [Still to run](#still-to-run), because no joined Bazzite install, sink join or Mac mini install has happened yet. This file records only what ran.

## Spike: allmyram's own containerd under SELinux

`spike/private_containerd.sh` ran allmyram's own containerd 2.4.2 as a transient unit on Bazzite, with the pinned runc 1.6.0, CNI plugins 1.10.0 and gVisor release-20261116.0, every path under `/var/lib/allmyram`, `/run/allmyram` and `/etc/allmyram`, and an alpine:3.20 pod under runsc on the egress network. [Experiment 31](../experiments/31-private-containerd-on-bazzite.md) has the details; the results:

| Run | Labels and flags | Result | Denials |
|---|---|---|---|
| 1 | equivalence | runsc pod runs (gVisor `dmesg`, `lo` and `eth0` 10.78.0.10, ping 127.0.0.1) | none |
| 2 | equivalence, bind over the shim sockets | runsc and runc pods run | none |
| 3 | module | runsc pod runs | none |
| 4 | none (control) | unit fails 203/EXEC | `avc: denied { execute } ... scontext=init_t tcontext=var_lib_t` |
| 5 | module, no loopback plugin | `runp` fails: `failed to find plugin "loopback"` | none |
| 6 | module, internal loopback | runsc and runc pods run | none |
| 7 | equivalence, internal loopback, config version 4 | runsc and runc pods run; `config dump` clean | none |

- Both labelling mechanisms took effect with no reboot, on rpm-ostree. The installer uses equivalence rules.
- containerd, the shims, runsc-gofer and runsc-sandbox all ran as `container_runtime_t`.
- The host's containerd kept PID 4745 throughout, and the sha256 sums of its files and the labelled listing of its trees matched the snapshot taken before the first run, after every `undo`. The one host-side effect was runsc's shim sockets in `/run/containerd/s`, which the installer's bind over that path now keeps out of the host's directory.

## Bazzite: fresh install, unjoined

Build `c8d5407` (Task 9's head), copied to `/home/gavin/allmyram-plan/`. No `--join`, because the invite needs Touch ID.

`sudo -n ~/allmyram-plan/allmyram-warden install` printed, in short:

```
== users / == directories / == binaries
/var/lib/allmyram/bin/7671952c6016
== labels
== configs
wrote ... (config.toml, runsc.toml, conflist, egress.nft, warden.json, slice, 4 units)
== services
restarted: allmyram-containerd allmyram-egress allmyram-warden
allmyram-containerd runs as system_u:system_r:container_runtime_t:s0
The runner has not joined the owner's hoard yet. ...
allmyram-containerd active / egress active / warden active / runner inactive (disabled)
containerd 2.4.2, runc 1.6.0, gVisor release-20261116.0 (/var/lib/allmyram/bin/7671952c6016)
egress self-check: not run: the runner is not configured
EXIT 2
```

Exit 2 is the unjoined case. On the host:

- SELinux labels: the units are `systemd_unit_file_t`; containerd and runc are `container_runtime_exec_t`; `/var/lib/allmyram/{containerd,cni}` and `/run/allmyram/containerd{,/shim-sockets}` carry the container labels. `runsc` is `bin_t`, because Fedora's policy has no rule for `/usr/bin/runsc`; nothing was denied.
- `ausearch -m AVC -ts <first install>` printed `<no matches>`, covering every run on this page.
- The journal showed four `USER_MAC_CONFIG_CHANGE ... op=add-equal` records on the first run and none on any rerun, and `/etc/selinux/targeted/contexts/files/file_contexts.subs` held the four lines.

### Reruns

- `install` with no flags: `nothing changed: no unit restarted`, exit 2. The InvocationID and MainPID of containerd, egress and the warden were identical before and after.
- After one comment line was appended to `deploy/linux/containerd.toml` in a throwaway build:
  - `install --test-die-after=files` wrote the new `config.toml`, then exited 137 with no unit restarted.
  - The plain rerun wrote nothing, because the files were on disk, yet printed `restarted: allmyram-containerd allmyram-warden` (the config was newer than containerd's start; the binary was newer than the warden's), exit 2. Egress kept its InvocationID. A second rerun gave `nothing changed: no unit restarted`.
  - The head build again rewrote the config and restarted containerd and the warden; the rerun restarted nothing.
- Each new build restarted only the warden (its binary changed), and the rerun after it restarted nothing.

### Interrupted run

`install --test-die-after=binaries` exited 137 right after `== binaries`. The rerun exited 2, restarted nothing, and left the same InvocationIDs. (The hook is a flag, because sudo's `env_reset` on Bazzite refuses an environment variable: `sudo: sorry, you are not allowed to set the following environment variables: ALLMYRAM_X`.)

### Host checksums

`deploy/linux/host-checksums.sh` runs `find /etc/containerd /var/lib/containerd /run/containerd /var/lib/cni /etc/cni -xdev -type f -exec sha256sum {} +`, sorted by path.

- As gavin, before and after the install and after the last run: no difference. That covers `/etc/containerd/config.toml` and the empty `/etc/cni/net.d`; the other trees are root-only.
- As root, after the install (the grant came later), seven files: `/etc/containerd/config.toml`, `/run/containerd/io.containerd.mount-manager.v1.bolt/mounts.db`, `/var/lib/cni/networks/allmyram/{last_reserved_ip.0,lock}` and `/var/lib/containerd/` (introspection uuid, metadata `meta.db`, overlayfs `metadata.db`). A baseline, then after `sudo systemctl restart allmyram-containerd`, then after a reinstall of the head build: all identical. The four files unreadable to gavin have no pre-install root sum, so for them the check was `stat` (size, mtime, owner, label) before against after. Everything matched except one new entry: the empty directory `/run/containerd/s`, created at 13:09:46 when allmyram's containerd first started. It is the mount point of the shim-sockets bind, a tmpfs directory that goes at reboot, and no mount shows on the host (`findmnt`). The design accepts that cost.

### Restart of allmyram's containerd, with no job

`sudo systemctl restart allmyram-containerd` exited 0. containerd came back active as `container_runtime_t` with a new InvocationID and PID. The warden restarted with it (`Requires=`) and recreated `/run/allmyram-warden/warden.sock`. `crictl --runtime-endpoint unix:///run/allmyram/containerd/containerd.sock` reported containerd v2.4.2, RuntimeReady and NetworkReady true and no pods. Egress was untouched, and no AVCs.

### The host's own containers

Checked on 2026-12-02, after the install and the uninstall runs:

```
$ ssh bazzite podman ps
CONTAINER ID  IMAGE       COMMAND     CREATED     STATUS      PORTS       NAMES
$ ssh bazzite podman ps -a --format '{{.Names}} {{.Status}}'
dev Exited (137) 4 months ago
```

Nothing was running in Podman before the install, so there was no running container to survive it, and `podman ps` before and after is empty. The only evidence on the host's own tools is from experiment 31 and the checksums above: Docker stayed inactive and `podman.socket` stayed active before and after, and the host containerd kept its PID. The run with a Podman container still running is under [Still to run](#still-to-run).

## smaug: migration from install.sh

Before the migration, read-only:

- `docker.service` does not exist; `podman-restart.service` is there, and Podman does not use containerd.
- The system containerd was Debian's 1.7.24~ds1-6+deb13u1, `KillMode=process`, no drop-ins. `ctr` (gavin is in the socket's group) listed the namespaces `default`, `k8s.io` and `moby`, every one with no containers and no tasks; `crictl pods` showed none. Images: 1 in `default`, 39 in `k8s.io`, 0 in `moby`. Only allmyram's idle things used that containerd.
- `/etc/containerd/config.toml` matched the legacy template rendered with gid 986, byte for byte.
- The installed `/usr/local/bin/allmyram{,-warden}` were `install.sh`'s from Dec 1; the run used a build copied to `/home/gavin/allmyram-plan/`, its sha256 checked before each run (vcs.revision `834c408` for the migration, `4a7067d` for the rerun).

`sudo /home/gavin/allmyram-plan/allmyram-warden install` (no flags):

```
== moving off install.sh's setup
stopped allmyram-runner
stopped allmyram-warden
put back /etc/containerd/config.toml from /etc/containerd/config.toml.before-allmyram-install
restarted containerd
removed /usr/local/bin/runsc
removed /usr/local/bin/containerd-shim-runsc-v1
removed /usr/local/bin/gvisor-bin
removed /etc/containerd/allmyram-runsc.toml
removed /etc/cni/net.d/05-allmyram-egress.conflist
(images note, apt note)
moved /etc/allmyram/runner-name into /etc/allmyram/install.json
== users / directories / binaries /var/lib/allmyram/bin/7671952c6016 / configs (wrote the 6 new files)
restarted: allmyram-containerd allmyram-warden allmyram-runner
egress self-check passed=true (all 11 checks ok)
allmyram-containerd/egress/warden/runner active; containerd 2.4.2, runc 1.6.0, gVisor release-20261116.0
EXIT=0
```

This is the first build's order; the current build removes runsc and its settings last. There were no pods to remove.

- Rerun with the same build: no migration, `nothing changed: no unit restarted`, exit 0. Rerun with `4a7067d`: no migration; the warden and runner restarted for the new binaries, the self-check passed, exit 0.
- `install.json` was `{"runner":{"name":"smaug","gpu":"auto"},"auto_update":false}`. The system containerd was active, restarted at 13:49:40 on the restored config.
- A job from the laptop, with no Touch ID prompt, because the join survived:

  ```
  allmyram run --config ~/.config/allmyram-join/client.json --runner smaug --no-compose \
    --image docker.io/library/alpine:3.22 -- uname -a
  Linux r-9fabd62a069f6f5b 4.19.0-gvisor ...
  ```

  It exited 0.
- `just test-linux smaug ./internal/warden`: 170 tests passed, none skipped, against the new socket.
- Host checksums before and after, by diff:

  ```
  - /etc/cni/net.d/05-allmyram-egress.conflist        (removed, expected)
  - /etc/containerd/allmyram-runsc.toml               (removed, expected)
  ~ /etc/containerd/config.toml  0ce98c...  ->  86cca3... (= the old before-allmyram-install, expected)
  - /etc/containerd/config.toml.before-allmyram-install (moved into place, expected)
  ~ /var/lib/containerd/io.containerd.metadata.v1.bolt/meta.db (the system containerd's restart)
  ```

  Both runs logged `sha256sum: /run/containerd/runsc/k8s.io/null-netns: Invalid argument`, a known unreadable nsfs file. Outside those trees nothing changed: the nft tables and links, Podman, the sink and the other files in `/usr/local/bin` are untouched. `allmyram-containerd.service` was added and enabled, and `allmyram-warden.service` was rewritten.
- An interrupted migration followed by a rerun was tested only through the decision logic, because smaug cannot be put back into an `install.sh` state.

### Upgrade over the joined install

On 2026-12-03 Gavin ran `sudo allmyram-warden install` with no flags, upgrading smaug from the migration's build (`4a7067d`) to `main` at `fcbdb67`. smaug has a runner beside a hand-installed sink that `install.json` doesn't record, so this also checked that the `--role` refusal leaves such a host alone.

```
== status
allmyram-containerd  active
allmyram-egress      active
allmyram-warden      active
allmyram-runner      active
containerd 2.4.2, runc 1.6.0, gVisor release-20261116.0 (/var/lib/allmyram/bin/f783180d5594)
note: group allmyram-warden (containerd's socket, root-equivalent) also has: gavin
egress self-check: passed
```

- Both binaries in `/usr/local/bin` report `vcs.revision=fcbdb67…`.
- `allmyram-containerd`, `allmyram-warden`, `allmyram-runner` and `allmyram-egress` each restarted once, at 11:13:33, with `NRestarts=0`. Before the upgrade they had been active since 2026-12-02.
- `install.json` is byte-for-byte the same (`runner: smaug, gpu: auto`), and no invite was asked for.
- `allmyram-sink.service` stayed active since 2026-11-30 and was untouched.
- A job from the laptop ran under gVisor: `allmyram run --runner smaug --image docker.io/library/alpine:3.20 -- uname -a` printed `Linux r-802fcf5aee82c2d0 4.19.0-gvisor #1 SMP … x86_64 Linux`.

## Bazzite: uninstall, purge, reinstall

On Bazzite, from the Task 9 build and then the Task 12 build:

- `host-checksums.sh` before and after the uninstall: identical, and identical again after the purge.
- `sudo allmyram-warden uninstall` with a live runsc pod, made with `crictl`: the pod was removed over CRI, no runsc or shim process was left, the bridge `allmyram-e0` and the nft tables were gone (other tables untouched, `/var/lib/cni` stays), no allmyram unit file remained, no `allmyram.slice` cgroup, and the bin directory, containerd root, `/run/allmyram` and the two binaries in `/usr/local/bin` were gone. `/etc/allmyram`, the runner's state and the users stayed, and `install.json` became `{"auto_update": false}`.
- SELinux: it printed `removed allmyram's SELinux equivalences`, and `ls -Z /var/lib/allmyram` showed `var_lib_t` where it had shown `container_var_lib_t`. `semanage` could not be run as root through sudo, so the rules were checked by their effect on the label.
- Found while testing: an active `allmyram.slice` stayed loaded with its cgroup after its file was removed. Uninstall now stops the slice, and it was rechecked.
- Reinstall with no `--join`: exit 2 (never joined), name `bazzite` kept, the three units active.
- `uninstall --purge` with the runner as the only role: it removed `/etc/allmyram` and `/var/lib/allmyram` entirely, `install.json` with them, all three users and the group. A reinstall afterwards exited 2 and started fresh.
- A second uninstall after a complete one: `nothing installed`, exit 0. `uninstall --purge` on the empty record removed everything that was left. A reinstall exited 2.
- Purge with a remaining sink is covered by the plan tests only, because no sink was installed on the host.

Bazzite ends installed and unjoined: the runner is inactive and disabled, and the other three units are active.

## Tests

- `go test ./...` on the Mac: everything passes except `internal/vmimage` `TestStagedSourcesArePinned`. It fails because this task changed comments in files the VM image stages (unit files, the vmimage feature files). Task 14 re-pinned the image on top of them; see [the re-pinned image](#the-re-pinned-image-and-a-green-test-run).
- `just test-linux smaug ./internal/hostinstall` and `./cmd/allmyram-warden`: pass.
- `just docs-build`: no issues.

## Still to run

These need Gavin's Touch ID for an invite, or a joined host, so no agent could run them. Each step is from the task reports. In the commands, `P` is `/home/gavin/allmyram-plan` on Bazzite, and `<runner>` is its name in `client.json`.

### The joined Bazzite install, a job, and the job surviving a containerd restart

1. On Bazzite: `sudo -n P/host-checksums.sh > before.txt`. Run `podman run -d --name allmyram-accept docker.io/library/alpine:3.22 sleep 3600` first, and note `podman ps` (this also closes the Podman check above).
2. Join:
   - On the laptop: `allmyram invite` (Touch ID).
   - On Bazzite, in an interactive ssh session for the prompt: `sudo P/allmyram-warden install --join`, then paste the invite. Compare the fingerprint with the laptop's and approve there.
   - Expect `== join`, `joined as bazzite`, `wrote /etc/allmyram/runner.json`, `restarted: allmyram-runner` only, `egress self-check: passed` and exit 0.
   - `systemctl is-active allmyram-containerd allmyram-warden allmyram-runner` shows all active, and `sudo -n /usr/bin/ausearch -m AVC -ts recent` shows none.
3. `sudo -n P/allmyram-warden install` with no flags: exit 0, `nothing changed: no unit restarted`, the same name, and the runner's InvocationID unchanged.
4. On the laptop: `allmyram run --runner <runner> -- uname -a` prints gVisor's kernel.
5. The job surviving a restart:
   - On the laptop, start `allmyram run --runner <runner> -- sleep 300` and leave it running.
   - On Bazzite: `sudo -n P/crictl --runtime-endpoint unix:///run/allmyram/containerd/containerd.sock ps`, and note the container ID.
   - On Bazzite: `sudo -n /usr/bin/systemctl restart allmyram-containerd`.
   - `crictl ... ps` lists the same container ID, still Running, and `crictl ... pods` shows its pod Ready.
   - The laptop's run is still running, and `allmyram-warden` and `allmyram-runner` are active. The warden restarts with containerd; the runner should not, so its InvocationID is the same before and after.
   - Let the sleep finish or cancel it. The run ends normally and `crictl ... pods` empties, which shows the shims' teardown works after the restart. This also answers whether a containerd restarted in its own mount namespace reconnects to the old shims.
6. `sudo -n P/allmyram-warden install --test-die-after=binaries` exits 137; then `sudo -n P/allmyram-warden install` exits 0 and restarts nothing.
7. `sudo -n P/host-checksums.sh > after.txt; diff before.txt after.txt`: no difference, apart from Docker's own containerd if it ran meanwhile. `podman ps` shows `allmyram-accept` still running; remove it with `podman rm -f allmyram-accept`.

### Uninstall, then reinstall keeping the join

On the joined Bazzite, from the directory holding the copied binaries: `sudo ./allmyram-warden uninstall`, then `sudo ./allmyram-warden install` (no `--join`). A complete uninstall removes `/usr/local/bin/allmyram-warden`, so the copy matters. Expect exit 0, the egress self-check passing, and no new invite. Uninstall keeps `runner.json`, `trust.json` and the host key, and nothing on Bazzite was joined when it was run before.

### The sink, as bazzite-sink

Bazzite holds a runner too, so `--name bazzite-sink` keeps the names apart. Both Linux test hosts run runners, so the sink on a host with no runner is checked separately, [after a purge](#a-sink-on-a-host-that-has-never-been-a-runner). smaug's hand-installed sink is the adoption case.

0. On Bazzite: `systemctl is-active allmyram-runner` (note it), and confirm `/var/lib/allmyram-sink` is absent.
- A. Unjoined, from the build copied beside `allmyram`: `sudo allmyram-warden install --role sink --name bazzite-sink`. Expect exit 2 and the `has not joined` text. `systemctl is-enabled allmyram-sink` shows `disabled` and `is-active` shows `inactive`. `/var/lib/allmyram-sink` is 0750 `allmyram-sink`, `id $USER` shows `allmyram-sink`, the runner is untouched, and `install.json` has a sink entry with no `owner_key`.
- B. Joined: on the laptop `allmyram invite --sink` (Touch ID when asked). On Bazzite `sudo allmyram-warden install --role sink --name bazzite-sink --join`, paste the invite, compare the fingerprint and approve. Expect `joined as bazzite-sink`, exit 0, `allmyram-sink` active, `install.json`'s `sink.owner_key` equal to the owner key in `allmyram info`, and `trust.json` and `host-cert.pub` in `state/`.
- C. On the laptop `allmyram sync-sink`; within a few minutes `ls /var/lib/allmyram-sink/data` shows `logs-*.jsonl` (readable after a new login, for the group).
- D. Rerun B's install without `--join`: `nothing changed: the sink was not restarted`, exit 0, the runner undisturbed.
- E. Adoption, on smaug: `sudo allmyram-warden install --role sink` keeps `state/` and `data/`, replaces the unit, prints the warning about rejoining, and records no `owner_key`. Rejoining with `--join` records one.

### A sink on a host that has never been a runner

The first sink install on a host without `/etc/allmyram` failed writing `install.json` until the sink made that directory itself. To check it on Bazzite, after the runner checks above:

1. `sudo P/allmyram-warden uninstall --purge`, then confirm `/etc/allmyram`, `/var/lib/allmyram` and `/var/lib/allmyram-sink` are absent. The purge also removes `/usr/local/bin/allmyram-warden`, so the next step runs the copy in `P`, beside `allmyram`.
2. On the laptop `allmyram invite --sink` (Touch ID). On Bazzite `sudo P/allmyram-warden install --role sink --join --name bazzite-sink`, paste the invite, compare the fingerprint and approve.
3. Expect `joined as bazzite-sink` and exit 0. `/etc/allmyram` is 0755 root:root and holds `install.json` with a sink entry and no runner entry, `allmyram-sink` is active, and no `allmyram-runner`, `allmyram-warden` or `allmyram-containerd` unit exists.

### The Mac mini

From the Task 14 report. The image is rebuilt on Tasks 10-13 and pinned as `vmimage-2150.15.0-3` (`allmyram-vm-2150.15.0-3.raw.zst`, sha512 `d8b973d58267fb477bb2d9b6d1809b9480705fdd67f71a0779a632ce8180fe576240e3802134a9fcd7352d498eec048baf2d5103d43a24b109757d34c8894e97`). Gavin published it as `vmimage-2150.15.0-3` on 2026-12-02, and a download of the published file matched that sha512, at 267467481 bytes. Then:

1. On the laptop, from the branch: `just build-darwin`, then copy `dist/darwin-arm64/allmyram` to the mini.
2. On the mini: `allmyram install --join` with the client config in `~/.config/allmyram-join` (Touch ID on the laptop for the invite).
3. From the laptop: `allmyram run --runner <mini> -- uname -a` prints gVisor's kernel; run a Compose job too.
4. Add a Mac section to this file with the results.

### Compose jobs and scratch pads on both runners

Once Bazzite is joined and smaug has the new install, run the [Compose jobs](compose-jobs.md) workload and the [scratch pads](scratch-pads.md) workload against `smaug` and against `<runner>` on Bazzite, with the client config `~/.config/allmyram-join/client.json`. Each file's steps and expected output are the reference. Those two files record smaug under `install.sh`, so the point here is the new containerd: the db and job containers of the Compose run, and a pad published, cloned and reused across runs.

### The egress self-check on a joined Bazzite

The egress self-check runs only on a joined runner. In step 2 above, `egress self-check: passed` and exit 0 are the proof, and `journalctl -u allmyram-runner` holds one `egress self-check passed=true` line and an `ok=true` line for each check. The unjoined Bazzite install printed `egress self-check: not run: the runner is not configured`.

### The re-pinned image and a green test run

Task 14 re-pinned the VM image (revision 3, sha512 prefix `d8b973d5`) on top of this task's changes to the staged files. `go test ./...` passes with no exception, `TestStagedSourcesArePinned` included.

## Open

- **smaug's system containerd: resolved 2026-12-02.** The migration put back `/etc/containerd/config.toml.before-allmyram-install`, which on smaug held the old dev-host config: a `runsc` runtime whose shim was gone, and `[grpc] gid = 986`. Gavin copied Debian's original, `/etc/containerd/config.toml.before-allmyram` (255 bytes), into place and restarted containerd at 16:17:02 PST. `cmp` shows the two files identical, containerd is active, and `allmyram-containerd`, `allmyram-warden` and `allmyram-runner` stayed active through the restart. The backups `config.toml.before-allmyram` and `config.toml.before-allmyram-dev` are still in `/etc/containerd`; nothing reads them.
- **The Mac idle footprint is 797 MB**, against a bar of 771 to 789 MB, from one boot of the Task 14 image (798 MB after the rebuild on Tasks 10-13). Gavin accepted it on 2026-12-02, and `docs/reference/mac-vm-image.md` carries 797 MB as the bar.

## Not checked here

- The joined paths of `install`: the join, `WriteTrust`, `runner.json`, the self-check wait and the restart of a runner that was ready before. Their pieces are `install.sh`'s, ported line by line; the checklist above exercises them on a real host.
- A Podman container running through an install.
- The unmount path of `uninstall`: Bazzite had no mounts under allmyram's directories, so only the mountinfo parser was tested.
- An interrupted migration on smaug.
- A reboot with the SELinux rules in place, `enable_selinux = true`, and a GPU handler.
- Pruning an old bin directory while a job's shim still runs from it: unit-tested (`TestBinDirsInUse`), and a real old shim could appear in step 5.
