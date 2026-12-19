---
search:
  exclude: true
---

# Job slices acceptance: smaug, onyx and the Mac image

Each job now runs in its own transient systemd slice,
`allmyram-jobs-r_<hex>.slice` under `allmyram-jobs.slice`, instead of a
cgroup inside the warden's unit. A warden or containerd restart with a job
running used to fail with "Device or resource busy" (allmyram#befb). These
runs used the build of `wip/job-slices` at `15d5e93` (its `vcs.modified`
was set only by the image revision bump in `deploy/components.toml`, which
the Linux binaries don't read), driven from Gavin's laptop over ssh and the
plan's passwordless sudo grant:

- **smaug**: Debian 13, systemd 257, polkitd 126, a joined runner and the
  sink, first installed by `allmyram-warden install` at `70e5f02`, the
  old-layout baseline the upgrade started from.
- **onyx** (the Bazzite desktop, joined as `bazzite`): Fedora 45 atomic,
  systemd 262, polkit 127, SELinux enforcing, first installed at `70e5f02`, the same old-layout
  baseline.

The runs of 2026-12-03 are below. What still needs Gavin waits under
[Still to run](#still-to-run).

## Upgrade over a running job

On each host a job ran under the old layout (`sh -c 'echo started; sleep
900'`, alpine:3.20); before the upgrade its cgroup was
`allmyram.slice/allmyram-warden.service/jobs/r-…` (smaug: `r-e2e104d14ca04826`).
Then the new binaries were staged and `sudo allmyram-warden install` ran
without flags.

smaug:

```
== configs
wrote /etc/allmyram/containerd/config.toml
wrote /etc/allmyram/containerd/runsc.toml
wrote /etc/allmyram/warden.json
wrote /etc/polkit-1/rules.d/50-allmyram.rules
wrote /etc/systemd/system/allmyram.slice
wrote /etc/systemd/system/allmyram-jobs.slice
wrote /etc/systemd/system/allmyram-containerd.service
wrote /etc/systemd/system/allmyram-warden.service
wrote /etc/allmyram/runner.json
== services
stopped allmyram-runner.service
ended the old layout's jobs: removed 0 pods
restarted: allmyram-containerd allmyram-warden allmyram-runner
…
egress self-check: passed
```

onyx printed the same, plus `allmyram-containerd runs as
system_u:system_r:container_runtime_t:s0`. "removed 0 pods": the runner's
own shutdown had already stopped the job and removed its pod. The client
on the laptop reported it as the design says:

```
started
allmyram: lost the connection to runner "smaug": wait: remote command exited without exit status or exit signal; reconnecting
allmyram: runner "smaug" restarted and stopped run r-e2e104d14ca04826; last heard from it at 2026-12-03 20:25:59 PST
exit=126
```

(onyx: the same for `r-4b0f6158884e3ad2`.) Afterwards
`/sys/fs/cgroup/allmyram.slice` held `allmyram-containerd.service`,
`allmyram-jobs.slice` and `allmyram-warden.service` only, and
`allmyram-jobs.slice` was `active` before any new job.

## Restarts with a job running

A two-minute job (`tick` every 5 s, then `exit 7`) on each host. While it
ran, `systemd-cgls /allmyram.slice/allmyram-jobs.slice` showed it in its
own slice (smaug):

```
└─allmyram-jobs-r_f0c21c22bcd3d603.slice
  └─cri-containerd-e28f48f88c1ad3c17a9bd6fd4626276d9a03f18ea7903e2be88043d3a5fa980c.scope …
    ├─1655309 runsc-gofer …
    ├─1655313 runsc-sandbox …
```

Then `systemctl restart allmyram-warden`, and 3 s later `systemctl restart
allmyram-containerd`:

```
warden rc=0
active
containerd rc=0
busy-lines: 0
```

(`busy-lines`: journal lines of either unit matching `resource busy` or
`Failed to spawn` since the restarts.) The warden then showed `active`,
`Result=success`, `NRestarts=0`. The job kept printing through both
restarts and ended with its own status on both hosts:

```
tick 23
tick 24
done
exit=7
```

Afterwards no `allmyram-jobs-r_*` unit was loaded and no job slice
directory was left under `allmyram-jobs.slice`. On onyx, `ausearch -m
AVC,USER_AVC,SELINUX_ERR -ts 20:28:53` (from before the upgrade) printed
`<no matches>`.

## Uninstall and reinstall on onyx

`sudo allmyram-warden uninstall --role runner` removed the units, the
slice file, the polkit rule, allmyram's containerd, bridge, nft tables
and SELinux equivalences; afterwards no `allmyram-jobs*` unit was listed
and `/etc/systemd/system/allmyram-jobs.slice` was gone.

The reinstall without flags brought every unit but the runner up, and the
runner failed on start:

```
allmyram runner: sshsrv: host certificate: trust: host certificate: ssh: principal "onyx" not in the set of valid principals for given certificate: ["bazzite"]
```

This is not the slices change. `uninstall --role runner` drops the
runner's entry from `install.json`, which held its name, so the reinstall
took the host name (`onyx`, since Gavin renamed the machine) while the
host certificate still names `bazzite`. A second `install --name
bazzite` was then refused ("this runner is joined as "onyx""), because the
first reinstall had recorded `onyx`. Uninstalling again and installing
with `--name bazzite` restored it: every unit `active`, `egress self-check:
passed`. Gavin's ruling: the software did what it should, since the
machine had been renamed; the runner was then rejoined as `onyx` (`allmyram
invite`, `install --name onyx --join`, `allmyram remove bazzite`) on
2026-12-04, and a job ran on `--runner onyx`.

## The Mac VM image, revision 4

`just vm-image` built `allmyram-vm-2150.15.0-4.raw.zst` (255 MB, sha512
`ac952b33…cbacccfe`, 301 packages, `polkitd 127-1` among them),
`ComponentsDigest 2c627f96…`, `RenderedDigest 6967d79a…`, now pinned in
`internal/vmimage`. `just vm-image-check` (with `TMPDIR=/tmp`: under the
default `$TMPDIR` Lima's socket path came to 104 characters, one over
`UNIX_PATH_MAX`) passed all 57 checks. Idle footprint at 90 s: 807 MB and
817 MB on two boots, then 806 and 822 MB, against the 797 MB revision 3
was accepted at. Gavin accepted revision 4's on 2026-12-04; the per-unit
breakdown is in [Mac VM image](../development/reference/mac-vm-image.md#idle-footprint).

## The Mac mini, on revision 4

The darwin build of `df1df89`, with revision 4 copied into the mini's
cache (`~/Library/Application Support/allmyram/cache`, sha512 checked
there) before publishing. `./allmyram install` with no flags stopped the
agent, logged `limavm: VM is broken or out of date, recreating it`, and
passed the egress self-check, whose pod is the VM's first job slice.

A two-minute job (as on Linux) from the laptop. Inside the VM (Garden
Linux's `systemd 259 (259.11-1gl0+bp2150)`):

```
└─allmyram-jobs-r_fbfe1a3a4c7de83c.slice
  └─cri-containerd-f96da95f64e6387c85acfd5b3f07023f426ce4a1c568e5f6b0ba3b6c622b19a9.scope …
warden rc=0
containerd rc=0
active
active
NRestarts=0
busy-lines: 0
```

The job printed through both restarts and ended `exit=7`; afterwards no
`allmyram-jobs-r_*` unit was left in the VM.

Revision 4 was published on 2026-12-04 as
[vmimage-2150.15.0-4](https://github.com/transpire-dev/allmyram/releases/tag/vmimage-2150.15.0-4);
the pinned URL serves bytes with the pinned sha512.

## Integration tests on installed hosts

`just test-linux` on 2026-12-04, at `26a17c0`, as the installed service
users, through a grant added to home-infra's `ops/allmyram-dev-sudo.yml`
(`gavin ALL=(allmyram-warden, allmyram-runner) NOPASSWD:
/tmp/allmyram-test-*/*.test`). The same on smaug and onyx:

| Package | User | Result |
|---|---|---|
| `./internal/jobslice` | `allmyram-warden` | 12 passed |
| `./internal/warden` | `allmyram-warden` | 117 passed |
| `./internal/runner` | `allmyram-runner` | 168 passed, 2 skipped |

The skips are `TestJobThatChangesItsWorkspaceStillEnds/chgrp` and
`TestJobThatChangesItsPadStillEnds/chgrp`: `allmyram-runner` is in one
group, so a job's chgrp can't be imitated. The warden's WARN lines are
from tests that make a create fail on purpose (a missing image, a
workspace that is a symlink or mode 000). On onyx, `ausearch -m
AVC,USER_AVC,SELINUX_ERR -ts today` printed `<no matches>`.

## The dev host's leftovers on smaug

Removed on 2026-12-04: `/sys/fs/cgroup/allmyram-dev` (empty), Gavin's
membership of `allmyram-warden`, and the ZFS dataset
`minipool/allmyram-dev` (1.8 GB, experiments 25 and 26's scratch and the
dev host's logs) with its mountpoint `/var/lib/allmyram-dev`. The first
`zfs destroy` failed with "dataset is busy": paperless's rootless
`aardvark-dns` had started while the dataset was mounted, so its mount
namespace held a copy, locked because the namespace belongs to the
paperless user's namespace, so not unmountable on its own. Stopping
paperless's three quadlets for under a minute let it exit; the destroy
then worked and paperless came back `active`.

## Metrics at the sink

Read on smaug's sink with `deploy/linux/sink.sql` on 2026-12-04.
`allmyram.host.memory.hoardable`, which reads `jobs_cgroup`
(`allmyram-jobs.slice`), came from smaug every 30 s across the upgrade,
missing one heartbeat at 20:26 while the runner restarted;
`allmyram.warden.memory` (`warden_cgroup`) kept coming from smaug and onyx.
Every job run after the upgrade reported its usage from its slice:

| runner | run | exit | memory_peak | used GiB-min | core-min |
|---|---|---|---|---|---|
| smaug | r-f0c21c22bcd3d603 | 7 | 18,259,968 | 0.0298 | 0.0059 |
| bazzite (onyx before its rename) | r-9d8caca1ce0d1ed1 | 7 | 19,976,192 | 0.0168 | 0.0040 |
| gavins-mac-mini | r-fbfe1a3a4c7de83c | 7 | 33,251,328 | 0.0599 | 0.0042 |
| onyx | r-0df69b3fbbc75877 | 3 | 19,439,616 | 0.0 | 0.0012 |

The two jobs the upgrades ended (`r-e2e104d14ca04826`,
`r-4b0f6158884e3ad2`) have no run end at the sink. This predates job
slices: `cmd/allmyram/runner.go` stops telemetry before `r.Close()` ends
the active runs, so their run ends go into a buffer no longer shipped, in
RAM until the process exits. The client and the runner's own records have
them as `RunnerRestarted`.

## Still to run

Nothing.
