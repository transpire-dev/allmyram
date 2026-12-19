---
search:
  exclude: true
---

## 32. Job cgroups in systemd slices

**Result: works.** With the systemd cgroup driver, each gVisor pod lands in
a scope systemd makes under a per-job slice `allmyram-jobs-r_<hex>.slice`,
under a static `allmyram-jobs.slice`, under `allmyram.slice`. The job's
limits sit on the per-job slice and apply (a 400 MiB write under a 256 MiB
limit is `OOMKilled`). `systemctl restart allmyram-warden`, `stop` + `start`,
and `systemctl restart allmyram-containerd` all came back `active` at once
with a pod running; the container stayed `Running`, answered `crictl exec`,
and was then stopped and removed cleanly. No SELinux denials. The one new
requirement: the warden, an unprivileged user, must ask systemd for the
per-job slice over D-Bus, which takes a polkit rule.

**Learning goal:** the warden builds each job's cgroup inside its own unit
(`enterLeafCgroup`, `internal/warden/server.go`), so under `KillMode=process`
a job's gVisor processes outlive a warden stop, the unit's cgroup keeps its
`subtree_control`, and systemd can't start the warden again ("Failed to
spawn executor: Device or resource busy", Result=resources; seen on Bazzite
on 2026-12-03 when `systemctl restart allmyram-containerd` pulled the warden
down with it; allmyram#befb). Gavin chose the kubelet's layout instead
(k3s `pkg/agent/containerd/config_linux.go:72`,
`pkg/daemons/agent/agent_linux.go:161`): job pods in systemd units under a
slice of their own, the warden's unit holding only the warden. The spike
answers:

1. what runsc (release-20261116.0) and runc (1.6.0) need under containerd
   2.4.2 for the systemd driver, and the `cgroup_parent` format;
2. whether a gVisor pod made through crictl lands in a unit under
   `allmyram-jobs.slice`;
3. whether the limits apply, and what metrics must change;
4. whether SELinux enforcing allows it;
5. whether the warden and containerd restart cleanly with a pod running,
   the container stays `Running`, and crictl can still stop and remove it;
6. what `allmyram-warden uninstall` must change.

### Setup

Host: the Bazzite desktop, Fedora 45 atomic, kernel 7.3.5-ogc3.1.fc45,
systemd 262 (262.1-1.fc45), polkit 127-5.fc45, SELinux `Enforcing`. A
joined runner installed by `allmyram-warden install` from main at
`fcbdb67` (the binary's `vcs.revision`), with containerd 2.4.2, runc 1.6.0
and gVisor release-20261116.0 in `/var/lib/allmyram/bin/f783180d5594`.

`spike/systemd_cgroup.sh`, run as root through `sudo -n`, one step at a
time:

- `up [--no-runsc-flag]`: stops `allmyram-runner` (so no real job arrives
  while the configs change); writes `/etc/systemd/system/allmyram-jobs.slice`
  (a `[Unit]` with a `Description=` only); adds `SystemdCgroup = true` to
  the runc runtime's `options` in `/etc/allmyram/containerd/config.toml`
  and, unless `--no-runsc-flag`, `systemd-cgroup = "true"` to `runsc.toml`'s
  `[runsc_config]`; `daemon-reload`; restarts `allmyram-containerd` (and,
  through `Requires=`, the warden). The warden's unit and config stay as
  installed.
- `polkit on|off|probe`: writes or removes
  `/etc/polkit-1/rules.d/50-allmyram-spike.rules` (below); `probe` tries
  names the rule must refuse.
- `pod NAME [--as root|warden] [--runtime runsc|runc] [--cmd …]`: what
  the warden would do for a job. Makes a run ID `r-<hex>`, then calls
  systemd's `StartTransientUnit` through `busctl` (as root, or as the
  `allmyram-warden` user through `setpriv`) for
  `allmyram-jobs-r_<hex>.slice` with `MemoryMax=268435456`,
  `MemorySwapMax=0`, `CPUQuotaPerSecUSec=500000` (500 millicpu),
  `CPUWeight=0` (idle) and `TasksMax=128`, the same values
  `internal/cgroup.Create` writes today. Then `crictl runp --runtime runsc`
  with `linux.cgroup_parent` set to the slice's name, and one alpine:3.20
  container (`sleep 3600` by default) that also carries
  `resources.memory_limit_in_bytes` and a CPU quota, to see where those
  land.
- `check NAME`: units, `systemd-cgls /allmyram.slice`, the slice's
  limit and usage files, every cgroup under it, `/proc/<pid>/cgroup` of each
  process in it, the shims' cgroups, the warden's unit, `crictl ps` and
  `crictl stats`, and `ausearch --input-logs -m AVC,USER_AVC,SELINUX_ERR`
  since `up`.
- `reload NAME`: `daemon-reload`, then the slice's limits again.
- `rm NAME [--as root|warden]`: `crictl stopp` + `rmp`, then `StopUnit` on
  the slice, and whether its cgroup directory is gone.
- `restore`: removes the spike's pods, transient slices, slice file,
  polkit rule and state, `daemon-reload`, then runs `allmyram-warden
  install` with no flags, which re-renders allmyram's configs and units and
  restarts what changed.

The restarts in question 5 were run directly with `sudo -n systemctl`.

### Question 1: the settings, from the sources

Sources read at the pinned tags: containerd `v2.4.2` (b7a25261), gVisor
`release-20261116.0` (89cacada), runc `v1.6.0` (8445dfbf), systemd `v262`
(`src/core/dbus-manager.c`, `dbus-util.c`, `dbus-cgroup.c`,
`src/basic/cgroup-util.h`), and the kubelet at `v1.37.3-k3s1`.

**containerd picks the cgroup path's form from `cgroup_parent` alone.**
`getCgroupsPath` (`internal/cri/server/podsandbox/helpers_linux.go:62`, and
the same in `internal/cri/server/helpers.go:447` for containers): if the
parent's last path element ends in `.slice`, the OCI `cgroupsPath` is
`<that slice>:cri-containerd:<id>`, runc's systemd form; otherwise it is
`<parent>/<id>`, a cgroupfs path. So the pod's `cgroup_parent` is just the
per-job slice's name, `allmyram-jobs-r_<hex>.slice`. There is no CRI-level
driver switch: `SystemdCgroup` in runc's options only changes what
containerd reports as the cgroup driver
(`internal/cri/server/runtime_config_linux.go:75`) and what the runc shim
passes to runc.

**runc needs `SystemdCgroup = true`.** The runc shim hands
`options.SystemdCgroup` to runc (`cmd/containerd-shim-runc-v2/runc/container.go:205`,
`process/init.go:92`), which becomes `--systemd-cgroup`; only then does runc
parse `slice:prefix:name` (`libcontainer/specconv/spec_linux.go:807-818`
at v1.6.0). The option's documented default is false
(`internal/cri/config/config_unix.go:69-70`). Key:
`[plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.runc.options]
SystemdCgroup = true`.

**runsc: `systemd-cgroup = "true"` under `[runsc_config]`, which works
with or without it.** `runsc/config/config.go:365` has `SystemdCgroup bool
flag:"systemd-cgroup"`; its help text says "EXPERIMENTAL. Use systemd for
cgroups." (`runsc/config/flags.go:73`). `createParentCgroup`
(`runsc/container/container.go:2433-2456`) also switches to systemd on its
own when the path has three `:`-separated fields (`LikelySystemdPath`,
`runsc/cgroup/cgroup.go:455`), and logs "Detected systemd cgroup path".
Two reasons to set it anyway: the shim reports a container's stats in cgroup
v2 form only when `RunscConfig["systemd-cgroup"] == "true"`
(`pkg/shim/v1/runsc/container.go:213-216`, used by `Stats` at :449), and
with it set a cgroupfs-form parent fails outright (`TransformSystemdPath`,
`cgroup.go:463-470`, "invalid systemd path") instead of silently using
cgroupfs. That second point means the config change and the warden change
must ship together.

**What runsc makes.** `cgroupSystemd.Install` and `Join`
(`runsc/cgroup/systemd.go:166-260`) start a transient scope
`cri-containerd-<sandbox id>.scope` in the given slice through
`StartTransientUnit`, with `Delegate=true`, `DefaultDependencies=false`,
accounting on, and resource properties from the *pause container's* OCI
resources. The sandbox joins that scope. The gVisor shim's `setPodCgroup`
(`pkg/shim/v1/runsc/service.go:875`), which moves the sandbox into a
`pod…` cgroup, splits on `/` and never matches a systemd path, so the
sandbox stays in the pause container's scope. Subcontainers get only a
process-less "compat" directory under the slice with their OCI limits
written in, which "have no kernel-side effect"
(`setupCgroupForSubcontainer`, `container.go:2560-2585`).

**So the job's limits must sit on the slice.** containerd turns the pod
config's `linux.resources` into annotations only
(`io.kubernetes.cri.sandbox-memory` and the CPU ones,
`internal/cri/server/podsandbox/sandbox_run_linux.go:197-203`), and gVisor
reads none of them (no match for `sandbox-memory` or `SandboxMem` in its
tree). The kubelet does the same: it creates each pod's slice with its
limits itself, through libcontainer's systemd manager (`cgroupCommon.Create`,
`pkg/kubelet/cm/cgroup_manager_linux.go:383-410`), before the pod exists.

**The slice's name.** systemd nests slices by the dashes in their names, so
`allmyram-jobs.slice` is always under `allmyram.slice`, and a job slice
named with the run ID as is (`allmyram-jobs-r-<hex>.slice`) would sit under
an `allmyram-jobs-r.slice`. runsc rejects empty components (`validSlice`,
`systemd.go:315-339`). The run ID's dash becomes `_`, as the kubelet does
for pod UIDs (`escapeSystemdCgroupName`, `cgroup_manager_linux.go:70`).

**systemd properties for today's limits** (`dbus-cgroup.c` at v262):
`MemoryMax` (t), `MemorySwapMax` (t, 0), `CPUQuotaPerSecUSec` (t, CPU
millis × 1000), `TasksMax` (t), and `CPUWeight` (t) 0, which is
`CGROUP_WEIGHT_IDLE` (`cgroup-util.h:71`, accepted at `dbus-cgroup.c:949-957`)
and writes `cpu.idle = 1`.

**Who may start the slice.** `StartTransientUnit` asks polkit for
`org.freedesktop.systemd1.manage-units` with the details `unit` and `verb`
(`method_start_transient_unit`, `dbus-manager.c`, and
`bus_verify_manage_units_async_impl`, `dbus-util.c:161-200`); `StopUnit`
passes the verb `stop` (`dbus-unit.c:411-413`). The warden runs as
`allmyram-warden` with no capabilities, so it needs a rule:

```js
polkit.addRule(function(action, subject) {
  if (action.id == "org.freedesktop.systemd1.manage-units" &&
      subject.user == "allmyram-warden" &&
      /^allmyram-jobs-r_[0-9a-f]{16}\.slice$/.test(action.lookup("unit")) &&
      (action.lookup("verb") == "start" || action.lookup("verb") == "stop")) {
    return polkit.Result.YES;
  }
});
```

### Raw results (2026-12-03)

`up` (with the runsc flag):

```
== containerd: SystemdCgroup = true for runc
49-      [plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.runc.options]
50-        Root = '/run/allmyram/containerd/runc'
51:        SystemdCgroup = true
== runsc.toml: systemd-cgroup = "true"
[runsc_config]
  overlay2 = "root:self"
  systemd-cgroup = "true"
== restarting allmyram-containerd
```

#### Question 2: where the pod lands

`pod sleeper` (slice made as root), then `check sleeper`:

```
== sleeper: r-17096dfb5c53ed02 in allmyram-jobs-r_17096dfb5c53ed02.slice (memory 268435456, cpu 500m, pids 128), slice made as root
o "/org/freedesktop/systemd1/job/123362"
active
pod 332417f77e8dee8c691be0df96b4ec28c38ba26a3b09f42e62182e4d898ae1cd
6344bd170f7a1  docker.io/library/alpine:3.20  Less than a second ago  Running  main
```

```
● allmyram-jobs-r_17096dfb5c53ed02.slice - allmyram job r-17096dfb5c53ed02
     Loaded: loaded (/run/systemd/transient/allmyram-jobs-r_17096dfb5c53ed02.slice; transient)
  Transient: yes
     Active: active since Thu 2026-12-03 13:30:41 PST; 2s ago
      Tasks: 39 (limit: 128)
     Memory: 13.4M (max: 256M, swap max: 0B, available: 242.5M, peak: 17.2M)
        CPU: 55ms
     CGroup: /allmyram.slice/allmyram-jobs.slice/allmyram-jobs-r_17096dfb5c53ed02.slice
             └─cri-containerd-332417f77e8dee8c691be0df96b4ec28c38ba26a3b09f42e62182e4d898ae1cd.scope
```

`systemd-cgls /allmyram.slice` (gVisor's sentry threads trimmed):

```
CGroup /allmyram.slice:
├─allmyram-warden.service …
│ └─warden
│   └─73823 /usr/local/bin/allmyram-warden -config /etc/allmyram/warden.json
├─allmyram-containerd.service …
│ ├─73780 /var/lib/allmyram/bin/f783180d5594/containerd --config /etc/allmyram/containerd/config.toml
│ ├─74039 …/containerd-shim-runsc-v1 -namespace k8s.io -address /run/allmyram/containerd/containerd.sock -id 332417f7…
│ ├─74089 runsc --root=/run/allmyram/containerd/runsc/k8s.io …
│ ├─74135 …/containerd-shim-runsc-v1 -namespace k8s.io -address /run/allmyram/containerd/containerd.sock -id 6344bd17…
│ └─74172 runsc --root=/run/allmyram/containerd/runsc/k8s.io …
└─allmyram-jobs.slice
  └─allmyram-jobs-r_17096dfb5c53ed02.slice
    └─cri-containerd-332417f77e8dee8c691be0df96b4ec28c38ba26a3b09f42e62182e4d898ae1cd.scope …
      ├─74059 runsc-gofer --overlay2=root:self --systemd-cgroup=true …
      ├─74063 runsc-sandbox … --systemd-cgroup=true …
      ├─74064 runsc-fd-parking
      ├─74078 [gvisor_sentry]
      …
      └─74181 [gvisor_sentry]
```

`/proc/<pid>/cgroup`, the same for all 11 processes in the slice:

```
74063    gvisor_sentry      0::/allmyram.slice/allmyram-jobs.slice/allmyram-jobs-r_17096dfb5c53ed02.slice/cri-containerd-332417f77e8dee8c691be0df96b4ec28c38ba26a3b09f42e62182e4d898ae1cd.scope
74157    exe                0::/allmyram.slice/allmyram-jobs.slice/allmyram-jobs-r_17096dfb5c53ed02.slice/cri-containerd-332417f77e8dee8c691be0df96b4ec28c38ba26a3b09f42e62182e4d898ae1cd.scope
== the shims and their cgroups
  74039    0::/allmyram.slice/allmyram-containerd.service
  74135    0::/allmyram.slice/allmyram-containerd.service
```

`systemctl list-units 'allmyram*' 'cri-containerd-*'` showed the sandbox's
scope as a unit (`Secure container 332417f7…`), the job slice, and
`allmyram-jobs.slice` `active`. The container's own
`cri-containerd-6344bd17….scope` is a directory only (runsc's compat
directory), never a unit.

Without the runsc flag (`up --no-runsc-flag`, `pod auto`) the layout was
the same; the runsc processes lacked `--systemd-cgroup=true` and the sandbox
still landed in `…/allmyram-jobs-r_a5937c3e555ea49f.slice/cri-containerd-9190bd2e….scope`.

A runc pod (`pod runc1 --runtime runc`) with `SystemdCgroup = true`:

```
└─allmyram-jobs.slice
  └─allmyram-jobs-r_aca2128bc27c5d44.slice
    ├─cri-containerd-62394645746b4651379978faa3f7f679258508624d2e5349393bfbd3c112e841.scope …
    │ └─78540 sleep 3600
    └─cri-containerd-7e8da9284c8bf391101fb3b806d4061d834443e76aaa7cb383e3f1ac6c387591.scope …
      └─78488 /pause
```

#### Question 3: limits and accounting

On the slice, `sleeper`:

```
  memory.max       268435456
  memory.swap.max  0
  cpu.max          50000 100000
  cpu.idle         1
  cpu.weight       1
  pids.max         128
  memory.current   14012416
  memory.peak      18067456
  pids.current     39
  cpu.stat         usage_usec 55310
  memory.events    low 0 high 0 max 0 oom 0 oom_kill 0 oom_group_kill 0 sock_throttled 0
== the cgroups under it
  cri-containerd-332417f7….scope
    procs=11 memory.max=max cpu.max=max 100000 pids.max=76763 memory.peak=17551360
  cri-containerd-6344bd17….scope
    procs=0 memory.max=268435456 cpu.max=50000 100000 pids.max=max memory.peak=0
```

The container's CRI limits land on the empty compat directory, as the
gVisor source says, and do nothing; the sandbox's scope has none; the
slice's limits bound the whole sandbox.

`pod hog --cmd 'dd if=/dev/zero of=/tmp/fill bs=1M count=400; echo filled;
sleep 3600'` (gVisor's `/tmp` is memory-backed), checked 8 s later:

```
     Memory: 180K (max: 256M, swap max: 0B, available: 255.8M, peak: 256M)
  memory.peak      268435456
  memory.events    low 0 high 0 max 26 oom 1 oom_kill 1 oom_group_kill 0 sock_throttled 0
b50d24b48d69e  docker.io/library/alpine:3.20  8 seconds ago  Exited  main
```

```
$ crictl inspect b50d24b48d69e
    "exitCode": 137,
    "reason": "OOMKilled",
    "state": "CONTAINER_EXITED",
```

The scope went with the sandbox; the slice stayed, still holding the run's
`memory.peak` and `cpu.stat`, until `rm` stopped it. The shim reported
`OOMKilled` through its fallback for this layout: "Under the systemd cgroup
driver systemd removes the scope as soon as the process dies. The pod
cgroup outlives it" (`pkg/shim/v1/runsc/oom_v2.go:253`), which applies when
the spec's slice is the sandbox cgroup's parent (`hasPodCgroupParent`,
`service.go:232`), as it is here.

`crictl stats -a` reported the running container's CPU and memory
(`6344bd170f7a1  main  0.11  1.487MB`) with and without the runsc flag.

The limits survive `daemon-reload` (`reload sleeper`):

```
  memory.max       268435456
  memory.swap.max  0
  cpu.max          50000 100000
  cpu.idle         1
  pids.max         128
```

The warden as the `allmyram-warden` user, without and then with the
polkit rule (`pod w2 --as warden`, `rm w2 --as warden`):

```
== w2: r-d55fe1bc8db23cae in allmyram-jobs-r_d55fe1bc8db23cae.slice (…), slice made as warden
Call failed: Access denied as the requested operation requires interactive authentication. However, interactive authentication has not been enabled by the calling program.
---
wrote /etc/polkit-1/rules.d/50-allmyram-spike.rules
== w2: r-7583832b687ac123 in allmyram-jobs-r_7583832b687ac123.slice (…), slice made as warden
o "/org/freedesktop/systemd1/job/124829"
active
pod 8213b666dc8a595896a529f0fe53b9e162debbc61740f555beccb2502056e0e9
b004927a33e2e  docker.io/library/alpine:3.20  Less than a second ago  Running  main
---
== stopping allmyram-jobs-r_7583832b687ac123.slice as warden
o "/org/freedesktop/systemd1/job/124860"
allmyram-jobs-r_7583832b687ac123.slice: inactive; cgroup dir: gone
```

`polkit probe`, with the rule in place: starting
`allmyram-jobs-evil.slice`, `allmyram-jobs-r_0123456789abcdef0.slice` (17
hex digits) and `system-x.slice`, and stopping `allmyram-jobs.slice`, as
the warden all failed with the same "Access denied".

**Metrics.** `internal/hostmetrics/read_linux.go:57-75` reads `memory.stat`
and `cpu.stat` from `jobs_cgroup` and `memory.current` from
`warden_cgroup`, both paths from `runner.json`
(`internal/runner/runner.go:153-158, 225-226`, rendered from
`deploy/linux/runner.json`). The code needs no change; the two paths do:

- `jobs_cgroup`: `/sys/fs/cgroup/allmyram.slice/allmyram-jobs.slice`,
  which holds every job (cgroup v2's `memory.stat` and `cpu.stat` are
  hierarchical);
- `warden_cgroup`: `/sys/fs/cgroup/allmyram.slice/allmyram-warden.service`,
  with no `warden` leaf any more.

The warden's per-run usage (`runUsage`, `server.go:812`) reads
`<cgroup_root>/<run id>`; it becomes the job slice's directory,
`…/allmyram-jobs.slice/allmyram-jobs-r_<hex>.slice`, which outlives the
sandbox (above) but goes when the slice is stopped, so the warden reads the
final usage before `StopUnit`, as it reads it before `cgroup.Remove` today.

#### Question 4: SELinux

`ausearch --input-logs -m AVC,USER_AVC,SELINUX_ERR -ts <up>` in every
`check`, and `ausearch -m AVC,USER_AVC,SELINUX_ERR -ts recent` after the
restarts, and `-ts today` at the end: `<no matches>` each time, 0 denials.
runsc (as `container_runtime_t`) creating scopes over D-Bus, and the
`allmyram-warden` user creating slices, both pass under Fedora's policy.

#### Question 5: restarts with a pod running

With `sleeper` (gVisor, `sleep 3600`) running:

```
== before
6344bd170f7a1  docker.io/library/alpine:3.20  About a minute ago  Running  main
== systemctl restart allmyram-warden
rc=0
active
active
== systemctl stop allmyram-warden; systemctl start allmyram-warden
rc=0
active
== systemctl restart allmyram-containerd
rc=0
active
active
active
ActiveEnterTimestamp=Thu 2026-12-03 13:32:25 PST
MainPID=76764
Result=success
NRestarts=0

ActiveEnterTimestamp=Thu 2026-12-03 13:32:25 PST
MainPID=76698
Result=success
NRestarts=0
== after
6344bd170f7a1  docker.io/library/alpine:3.20  About a minute ago  Running  main
332417f77e8de  About a minute ago  Ready  r-17096dfb5c53ed02  allmyram-spike  0  runsc
== crictl exec 6344bd170f7a1…
alive
 21:32:26 up 1 min,  0 users,  load average: 0.00, 0.00, 0.00
```

The journal over the same minutes (`journalctl -u allmyram-warden -u
allmyram-containerd`, grepped for `resource busy|Failed to spawn|Started|Stopped`)
has only clean stops and starts, and these lines for containerd's restart:

```
allmyram-containerd.service: Unit process 74039 (containerd-shim) remains running after unit stopped.
allmyram-containerd.service: Unit process 74089 (runsc) remains running after unit stopped.
allmyram-containerd.service: Unit process 74135 (containerd-shim) remains running after unit stopped.
allmyram-containerd.service: Unit process 74172 (runsc) remains running after unit stopped.
Stopped allmyram-containerd.service - …
Started allmyram-containerd.service - …
Started allmyram-warden.service - …
```

No "Device or resource busy". Afterwards the sandbox processes were still
in `allmyram-jobs-r_17096dfb5c53ed02.slice/cri-containerd-332417f7….scope`
with the slice's limits unchanged, the shims still in
`allmyram-containerd.service` beside the new containerd (PID 76698), and the
warden's unit held only the warden. Then `rm sleeper`:

```
Stopped sandbox 332417f77e8dee8c691be0df96b4ec28c38ba26a3b09f42e62182e4d898ae1cd
Removed sandbox 332417f77e8dee8c691be0df96b4ec28c38ba26a3b09f42e62182e4d898ae1cd
after rmp, under /sys/fs/cgroup/allmyram.slice/allmyram-jobs.slice/allmyram-jobs-r_17096dfb5c53ed02.slice:
== stopping allmyram-jobs-r_17096dfb5c53ed02.slice as root
allmyram-jobs-r_17096dfb5c53ed02.slice: inactive; cgroup dir: gone
```

`rmp` left nothing under the slice (runsc removes its compat directories),
and stopping the slice removed its cgroup.

The warden's unit kept its `subtree_control` (`cpu memory pids dmem`)
throughout, because the installed warden still runs `enterLeafCgroup` at
start. That is harmless once no job lives under it, and goes with the
change below.

#### Restore

`restore`, which ends with `allmyram-warden install`:

```
== configs
wrote /etc/allmyram/containerd/config.toml
== services
restarted: allmyram-containerd allmyram-runner
allmyram-containerd runs as system_u:system_r:container_runtime_t:s0
2026/12/03 13:34:34 INFO egress self-check passed=true run_id=r-3b4a37e07c4e856e pod_ip=10.78.0.18
…
== status
allmyram-containerd  active
allmyram-egress      active
allmyram-warden      active
allmyram-runner      active
containerd 2.4.2, runc 1.6.0, gVisor release-20261116.0 (/var/lib/allmyram/bin/f783180d5594)
egress self-check: passed
```

Then: `config.toml` without `SystemdCgroup`, `runsc.toml` without
`systemd-cgroup` (0 matches each), no `allmyram-jobs.slice` file or unit,
no `allmyram-jobs-r_*` or `cri-containerd-*` units, no pods,
`/var/lib/allmyram/spike32` gone, 0 AVC denials today, and
`systemd-cgls /allmyram.slice` back to the warden in its `warden` leaf and
containerd.

### Question 6: uninstall

`uninstallRunner` (`internal/hostinstall/uninstall_linux.go:121-170`)
stops the runner, removes pods through the CRI, stops the warden,
containerd and egress, stops `allmyram.slice` ("systemd keeps an active
slice after its file is gone, with its cgroup"), removes the unit files,
and kills what still runs from the bin directories. It does not clean job
cgroups itself; stopping `allmyram.slice` takes them with it. In the new
layout:

- stopping `allmyram.slice` stops `allmyram-jobs.slice`, every
  `allmyram-jobs-r_*.slice` and the sandbox scopes in them, so systemd kills
  any sandbox `removePods` missed;
- `runnerUnitFiles` gains `allmyram-jobs.slice`;
- the polkit rule file joins the files the runner's uninstall removes;
- the comments about shims and sandboxes "in the warden's cgroup" go: the
  shims sit in `allmyram-containerd.service`, the sandboxes in job slices.

### What it changes

The recommendation for the design change, from what ran here:

- **containerd** (`deploy/linux/containerd.toml`): `SystemdCgroup = true`
  under the runc runtime's `options` (runc needs it to read the
  `slice:prefix:name` path). Nothing else in containerd.
- **runsc** (`deploy/linux/allmyram-runsc.toml`): `systemd-cgroup = "true"`
  under `[runsc_config]`. runsc detects the path without it, but with it the
  shim's stats use the v2 form and a stray cgroupfs path fails loudly. The
  flag's help calls it experimental; it worked here.
- **Slices**: a static `allmyram-jobs.slice` in `deploy/linux` (installed
  next to `allmyram.slice`; its name puts it under `allmyram.slice`, which
  keeps every allmyram cgroup under one slice for `systemd-cgtop`, metrics
  and uninstall). One transient `allmyram-jobs-r_<hex>.slice` per job,
  started by the warden before `RunPod` with `MemoryMax`,
  `MemorySwapMax=0`, `CPUQuotaPerSecUSec`, `CPUWeight=0` and `TasksMax`,
  stopped after the pods are removed and the final usage is read.
  Transient units vanish at reboot, as the pods do.
- **Warden**: `cgroupParent` returns the slice's name instead of a path
  under the cgroup mount; `internal/cgroup.Create`/`Remove` become
  `StartTransientUnit`/`StopUnit` calls (waiting for each job's result);
  `ReadUsage` reads the slice's directory. `enterLeafCgroup`, `self_cgroup`
  and `jobControllers` go. `cgroup_root` becomes
  `/sys/fs/cgroup/allmyram.slice/allmyram-jobs.slice`. The D-Bus client is
  `github.com/coreos/go-systemd/v22/dbus` on `github.com/godbus/dbus/v5`
  (already an indirect dependency of allmyram), the pair runsc
  (`runsc/cgroup/systemd.go`) and runc 1.6.0 (`go.mod`) use for the same
  calls.
- **Permission**: the polkit rule above, installed by `allmyram-warden
  install` (for example as `/etc/polkit-1/rules.d/50-allmyram.rules`). It
  lets `allmyram-warden` start and stop only `allmyram-jobs-r_<16 hex>.slice`.
  polkit is on Bazzite (127) and smaug (polkitd 126-2); install must check
  for it on a runner and say so when it is missing.
- **Unit templates**: `allmyram-warden.service` drops `Delegate=yes`,
  `DelegateSubgroup=warden` and `KillMode=process`; the default
  `KillMode=control-group` is right, since nothing but the warden lives in
  it. `allmyram.slice`'s description and comment change (the warden's
  `Delegate=` note goes). `allmyram-containerd.service` keeps
  `KillMode=process` and `Delegate=yes`, as upstream's unit does: the shims
  live in its cgroup and must survive a containerd restart, and they did,
  with containerd starting again at once because it creates no child
  cgroups of its own under the systemd driver.
- **Metrics**: `runner.json`'s `jobs_cgroup` becomes
  `/sys/fs/cgroup/allmyram.slice/allmyram-jobs.slice` and `warden_cgroup`
  `/sys/fs/cgroup/allmyram.slice/allmyram-warden.service`; the code reading
  them is unchanged.
- **Uninstall**: as in question 6.
- **For Gavin:** two places this layout doesn't reach yet. The Mac
  runner's VM (`internal/vmpayload/vmpayload.go:62-76`, and the warden
  drop-in in `deploy/vmimage`) uses the same cgroup paths, so it needs the
  same change and the same polkit rule. The image already has polkit:
  Garden Linux's `lima` platform includes `cloud`, which includes `server`,
  whose `pkg.include` lists `polkitd` (tag 2150.15.0), and
  `allmyram-vm-2150.15.0-2`'s `manifest.txt` has `polkitd 127-1`; nothing
  in `feature/allmyram` masks it. And `deploy/linux/dev-host.sh`'s delegated
  `/sys/fs/cgroup/allmyram-dev` for development keeps the cgroupfs path.
- Not run: a reboot; a real job through a changed warden (no warden code
  was changed); a GPU (`nvproxy`) pod; a pids-limit breach (gVisor's
  guest processes are not host tasks, so `TasksMax` bounds the sandbox's
  host threads, as `pids.max` does today).
