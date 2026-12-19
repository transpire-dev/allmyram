---
search:
  exclude: true
---

# Job cgroups in systemd slices

Status: draft for Gavin, 2026-12-03. Kata allmyram#befb. Evidence:
[experiment 32](../../experiments/32-job-cgroups-in-systemd-slices.md).

## Why

The warden builds each job's cgroup inside its own unit
(`enterLeafCgroup` and `cgroup.Create` under
`allmyram-warden.service/jobs`). With `KillMode=process`, a job's gVisor
processes outlive a warden stop, the unit's cgroup keeps its
`subtree_control`, and systemd can't start the warden again until the job
ends: "Failed to spawn executor: Device or resource busy". On onyx a
`systemctl restart allmyram-containerd` took the warden down that way. Any
warden restart with a job running does the same: an upgrade, a crash
restart, a containerd restart.

## Goals

- A warden or containerd restart with jobs running comes back `active` at
  once, and the jobs keep running.
- Each job keeps today's limits (memory, no swap, CPU quota, idle CPU
  weight, task count), and the runner's metrics keep working.
- One layout on Linux runners and the Mac runner's VM, and integration
  tests that run against what install deployed.

Non-goals: changing the limits themselves; GPU jobs beyond keeping them
working; reboot survival (pods and transient slices both go at reboot, as
today).

## Approaches

1. **The kubelet's layout (Gavin's pick).** containerd and runsc use the
   systemd cgroup driver. The warden asks systemd over D-Bus for one
   transient slice per job, with the job's limits, and passes its name as
   the pod's `cgroup_parent`. runsc puts the sandbox in a scope under it.
   The warden's unit holds only the warden. Costs a polkit rule, since the
   warden isn't root.
2. **A holder unit.** A separate do-nothing service, running as
   `allmyram-warden` with `Delegate=yes`, owns the job cgroups; the warden
   keeps creating them with cgroupfs, under that unit. No polkit and little
   code change, but the holder unit has the same bug whenever an upgrade
   changes its file while jobs run.
3. **Keep the VM on today's layout** and change only Linux. Two code paths
   for job cgroups, and the Mac keeps the bug. Unneeded: the VM image
   already has polkitd 127.

## Design

### Names

- `allmyram-jobs.slice`: static, installed beside `allmyram.slice`. Its
  name puts it under `allmyram.slice`.
- `allmyram-jobs-r_<16 hex>.slice`: one per job, transient, named from the
  run ID with its dash as `_` (systemd nests slices by dashes). Under
  `allmyram-jobs.slice`.
- The sandbox's scope `cri-containerd-<sandbox id>.scope` is runsc's,
  under the job's slice.

### containerd and runsc

- Linux (`deploy/linux/containerd.toml`) and the VM
  (`feature/allmyram/.../etc/containerd/config.toml`): `SystemdCgroup =
  true` in the runc runtime's options.
- `allmyram-runsc.toml` (and the VM's runsc config): `systemd-cgroup =
  "true"` under `[runsc_config]`. With it, a cgroupfs-form parent fails
  loudly, so this change and the warden change ship together.

### The warden

- A new `internal/jobslice` package (replacing `internal/cgroup`'s
  `Create` and `Remove`) starts and stops a job's slice through
  `github.com/coreos/go-systemd/v22/dbus`, waiting for each job's result:
  `StartTransientUnit` with `MemoryMax`, `MemorySwapMax=0`,
  `CPUQuotaPerSecUSec` (millis × 1000), `CPUWeight=0` and `TasksMax`, the
  values `cgroup.Create` writes today; `StopUnit` after the pods are
  removed and the final usage is read.
- `ReadUsage` stays, reading the slice's directory, which outlives the
  sandbox's scope until the slice stops.
- Config: `cgroup_root` and `self_cgroup` go; `job_slice` (the parent,
  `allmyram-jobs.slice`) comes, and the job slice's name and directory
  derive from it. `enterLeafCgroup`, `cgroupParent`'s cgroupfs form and
  `jobControllers` go.
- The slice is stopped wherever the job's cgroup is removed today (the
  run's teardown and `RunPod`'s undo). Nothing sweeps job cgroups at
  start today, and nothing sweeps slices either; a slice left by a job
  whose teardown never ran holds no processes and goes at reboot, as a
  leftover cgroup does now.

### Permission

`/etc/polkit-1/rules.d/50-allmyram.rules`, as in experiment 32: the user
`allmyram-warden` may `start` and `stop`
`^allmyram-jobs-r_[0-9a-f]{16}\.slice$`, nothing else. Install writes it
for the runner role; the VM image carries it in `file.include`. Install
refuses a runner host with no polkit (`polkitd` not found), naming the
package to install, as it does for any missing tool: without it no job can
start, so there's nothing to degrade to.

### Units

- `allmyram-warden.service`: drops `Delegate=yes`,
  `DelegateSubgroup=warden` and `KillMode=process`. Its
  `RestrictAddressFamilies=AF_UNIX AF_NETLINK` already allows the system
  bus.
- `allmyram-containerd.service` keeps `KillMode=process` and
  `Delegate=yes`: the shims live there and must survive its restart.
- The VM's units come from `deploy/linux`, so they change with Linux's.

### Metrics

`runner.json`'s `jobs_cgroup` becomes
`/sys/fs/cgroup/allmyram.slice/allmyram-jobs.slice` and `warden_cgroup`
`/sys/fs/cgroup/allmyram.slice/allmyram-warden.service`, on Linux and in
`internal/vmpayload`. The code reading them is unchanged.

### Upgrade over running jobs

An install that moves a runner from the old layout to the new one ends
the old layout's jobs before restarting the warden, in uninstall's order:
stop `allmyram-runner` first, whose shutdown stops every active run
through the warden and records it as `RunnerRestarted` and takes no new
job; then remove any pod still left through the CRI (`removePods`); then
restart the warden and containerd, and start the runner again. The old
warden's cgroup tree can't be emptied any other way, and stopping it under
the new `KillMode=control-group` would kill the jobs anyway, without the
runner recording why. Install says how many pods it removed. (My call.)

### Uninstall

`allmyram-jobs.slice` joins `runnerUnitFiles`, and the polkit rule joins
what the runner's uninstall removes. Stopping `allmyram.slice` already
stops every job slice and scope under it.

### The Mac runner's VM

The image renders its containerd config, runsc config and units from
`deploy/linux` (`hostrender.MacImage`) and runs allmyram's own containerd,
so it gets the same changes, plus the new slice file and the polkit rule
in `MacImage`'s list, and `internal/vmpayload.WardenConfig`'s `job_slice`.
The Mac runner reads no job cgroup metrics, so `runner.json` doesn't
apply. Its systemd is Garden Linux's 259, older than the 262 experiment 32
ran; the Mac acceptance run checks the layout there. Shipping it to Mac
runners takes:

- `deploy/vmimage/check.sh`'s warden config gets `job_slice` in place of
  `cgroup_root` and `self_cgroup`, or the check VM's warden refuses its
  config;
- the image's revision in `deploy/components.toml` bumped, the image
  rebuilt (`just vm-image`, `just vm-image-check`) and published
  (`just vm-image-publish`);
- `internal/vmimage` repinned to it: `File`, `URL`, `SHA512` and the
  staged sources' hashes. Until then Mac runners keep booting revision 3.
- then the rest of the rollout in `docs/how-to/build-the-mac-vm-image.md`:
  a new darwin build, and each Mac runner upgraded to it, since an
  installed runner keeps the image its own binary pins.

### No dev host

`deploy/linux/dev-host.sh` and `internal/devhost` go (Gavin, 2026-12-03:
a hand-made dev host doesn't test what install deploys). The Linux
integration tests run on a host with a runner installed by
`allmyram-warden install`, as the user the code under test runs as:
`just test-linux` runs the warden's tests as `allmyram-warden` and the
runner's pads test as `allmyram-runner` (`sudo -u`). They use the
installed containerd, the installed polkit rule and real
`allmyram-jobs-r_<hex>.slice` names (random run IDs, so no collision with
the runner's jobs). The warden's tests keep their staging and workspaces
in a temporary directory under `/var/lib/allmyram/warden`, which
`allmyram-warden` owns, and their logs in one under its `logs` directory,
whose default ACL keeps the root-written CRI logs readable; the pads test uses one under
`/var/lib/allmyram/runner`, so it checks that the runner's real data
directory clones files. They remove them when done. The tests read the
CRI socket and `job_slice` from the installed `/etc/allmyram/warden.json`
rather than a second copy in Go. The test
binary has none of the unit's sandboxing; the acceptance runs cover that.
Undoing what `dev-host.sh` left on smaug (`/var/lib/allmyram-dev`,
`/sys/fs/cgroup/allmyram-dev`, Gavin's membership of `allmyram-warden`) is
a step of the acceptance run.

## Testing

- Unit tests: the slice name from a run ID; the D-Bus properties from
  `job.Limits`; the rendered configs, units and rule.
- Integration on smaug and onyx (`just test-linux`): a job slice made and
  stopped as `allmyram-warden`, its limits read back from the cgroup files; a
  gVisor pod placed under it; an OOM under a small memory limit.
- Acceptance on onyx and smaug: a real job through the runner, then
  `systemctl restart allmyram-warden` and `restart allmyram-containerd`
  while it runs, both `active` at once and the job finishing normally;
  the upgrade from the old layout with a job running; uninstall leaving no
  `allmyram-jobs*` unit. The same restart check in the Mac VM.

## Left to the builder

- The exact D-Bus wait (job-removed signal or polling the unit's state)
  and its timeout.
- Whether `internal/cgroup` keeps only `ReadUsage` or merges into
  `internal/jobslice`.
- The wording of install's and the warden's messages.
