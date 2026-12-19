---
search:
  exclude: true
---

# Linux runner install, upgrade and GPU

## Intent

A Linux runner should install with one command on any systemd host Gavin
owns, Debian or Bazzite, and change nothing on that host that isn't
allmyram's. Today it can't: `deploy/linux/install.sh` is 573 lines of
untested root bash that only works on Debian. It installs apt packages,
rewrites the system containerd's `config.toml` and changes its socket group,
and puts gVisor in `/usr/local/bin`. On Bazzite (rpm-ostree) it doesn't run
at all, and the hand-built spike setup there was wiped by an image update.
So the desktop with the GPU can't be a runner, and the GPU tests owed from
the Compose jobs merge (kata 64my) can't run.

kata 0d5n chose the direction on 2026-11-23: ship the Linux runner the way
k3s ships, with containerd, the runsc shim and the CNI plugins inside the
binary, and a private containerd that is never the system's. This design
settles the rest, and adds what Gavin asked for while settling it:
GPU setup in the installer, self-upgrade per host as kata and roborev do,
and automatic upgrades, with releases built and attested on GitHub.

Other ways of deploying stay possible (0d5n's comment: packages, Ansible
per m6tj, a host's own containerd for debugging). Nothing here may
preclude them.

## Goals

- `sudo allmyram-warden install --join` sets up a runner on Debian 13
  (smaug) and on Bazzite (the desktop) from the two binaries alone: no apt,
  no rpm-ostree layering, no reboot.
- It replaces `install.sh`. smaug migrates to it, and `install.sh`,
  `containerd-cri-1.7.toml` and the undo list in its header are deleted.
- On a host with an NVIDIA GPU, install sets up GPU jobs: it reads the
  driver, picks the driver version gVisor runs with, adds a GPU handler to
  allmyram's containerd, runs a CUDA self-test and enables `--gpu` jobs.
- After a driver update (Bazzite updates drivers with its image), GPU jobs
  come back on their own once the self-test passes again. CPU jobs keep
  running meanwhile.
- `sudo allmyram-warden update` upgrades a Linux runner from the latest
  release, the way `kata update` and `roborev update` work: check, show
  what will be downloaded, confirm (or `--yes`), verify, replace, restart.
  `allmyram update` does the same for a Mac runner and for the laptop.
- Automatic upgrades, chosen at install: a timer runs the same update,
  but only installs a release once it has been out for a few days, unless
  the hoard's owner signed an approval expecting that release.
- Every binary `update` installs was built by allmyram's release workflow
  on GitHub, proven by a GitHub artifact attestation; anything else is
  refused.
- Every binary reports its version (kata vqjz): `version` commands,
  install and update print what they installed, the runner logs it at
  start.
- `sudo allmyram-warden install --role sink --join` sets up the sink on a
  runner or on any other Debian or Bazzite host, replacing the manual
  steps in `docs/how-to/collect-telemetry-with-a-sink.md`. Update and
  auto-update cover a sink host as they cover a runner. (Gavin,
  2026-12-02: the sink needs to be installable, and updated.)
- `sudo allmyram-warden uninstall` removes what install added.

## Non-goals

- Upgrading the whole hoard from the laptop. Per host comes first; a
  laptop-driven upgrade can be built on it later.
- `.deb`/`.rpm` packages, a systemd-sysext image, an Ansible playbook
  (m6tj). They stay possible; none is built here.
- Hosts without systemd, and Linux distributions beyond Debian 13 and
  Bazzite. Others may work; only those two are tested.
- Rootless containerd. gVisor doesn't support rootless runsc under a
  container engine, and rootless runs lose cgroup limits (experiment 2).
- Running the installer inside the Mac VM. The VM image (Garden Linux,
  `deploy/vmimage`) stays baked and tested whole; it takes its components
  and files from the same sources as the binary (see Components file),
  at image build time.
- Publishing a stable API or guaranteeing upgrades across arbitrary gaps.
  An upgrade from the previous release must work; older ones may need the
  release notes.

## Anti-goals

These would make it a failure even if it worked:

- Install, update, uninstall or a running runner touches anything of the
  host's own: the system containerd (its config, socket, state, images),
  podman, Docker, `/etc/cni`, host packages. (Memory rule: touch only
  allmyram's own things on a runner.)
- The network-facing binary (`allmyram`) can run as root, or carries the
  installer. The binary run under `sudo` is never the one that talks to
  the network (Gavin, 2026-12-01).
- A root process opens a network connection. Downloads (gVisor at
  install, releases at update) happen in a child running as an
  unprivileged user, the way apt fetches as `_apt` (Gavin, 2026-12-01:
  follow Debian here).
- `update` accepts a binary that allmyram's release workflow didn't build.
- An automatic upgrade kills running jobs, or installs a release on the
  day it's published.
- A missing GPU, an unsupported driver or a failed self-test stops the
  runner. It takes GPU jobs away with a reason and keeps running CPU jobs
  (memory rule: degrade, don't refuse).

## Constraints

- containerd runs as root: gVisor's supported setup is rootful containerd
  with the runsc shim (experiment 2, design of 2026-11-23). The sandboxes'
  `runsc` processes run as root too. The egress unit runs `ip` and `nft` as
  root at boot.
- The warden is root-equivalent through containerd's socket and is the
  only process that may reach it. The runner is unprivileged and the only
  network-facing process. Both stay as they are today
  (`docs/reference/linux-runner.md`), including the `allmyram-stage`
  group, `ReadWritePaths=/var/lib/allmyram` and the single-mount rule for
  `staging`, `warden/workspaces` and `runner/pads`.
- Bazzite's `/usr` is read-only. Install may write only `/etc`, `/var`,
  `/usr/local` and `/run`.
- Bazzite enforces SELinux (see SELinux below).
- Host tools stay host tools: the runner runs `git`; the egress unit runs
  `ip` and `nft`; install runs `setfacl`. Debian 13 and Bazzite both have
  them. Install checks they're present and names any that are missing; it
  installs nothing.
- Releases come from the public GitHub repo `transpire-dev/allmyram`.
  Gavin's Forgejo stays the source of truth; it requires sign-in, so
  runners can't download from it. Image releases already use tags
  `vmimage-*`; program releases use `v*`.

## Approaches

Where containerd, the runsc shim and the CNI plugins come from, and how
allmyram's containerd runs:

1. **Embedded, with its own systemd unit (chosen).** The privileged binary
   carries containerd, the shim and the CNI plugins, unpacks them into a
   versioned directory as k3s does, and runs them as
   `allmyram-containerd.service` with a socket only the warden's group can
   use. gVisor itself is downloaded and checked against a pinned sha512, as
   today. Every host runs the same containerd with the same config.
2. **Downloaded and pinned at install, like gVisor.** About 60 MB smaller
   binary, but every install and upgrade depends on more downloads. 0d5n
   chose embedding, and size was the only gain.
3. **The host's containerd binary with a private config.** Nothing to
   embed, but Debian ships 1.7 and Bazzite 2.4: different config schemas
   and behaviour per host, and Debian still needs apt. That's the drift
   this design removes.

k3s's own arrangement, its main process running containerd as a child,
doesn't fit: our long-running processes aren't root and containerd must be.

For trusting downloads, two ways were weighed: an allmyram release key
whose public half is in the binary (`ssh-keygen -Y sign`), and GitHub
artifact attestations, Sigstore signatures tied to the workflow that built
the binary, with no key to keep. Gavin chose attestations as the starting
point (2026-12-01). The cost: anyone who can push a tag or change the
release workflow in the GitHub repo can make a release runners accept, so
the repo's tag and branch protection, and two-factor sign-in, are part of
the security.

## Design

### Two binaries, split by privilege

| Binary | Runs as | Does |
|---|---|---|
| `allmyram` | an ordinary user; never root on Linux | client, runner, join, sink; on macOS also `allmyram install` and `allmyram update` (no root there) |
| `allmyram-warden` | root under `sudo` for `install`, `uninstall`, `update`; `allmyram-warden` user as the warden service | warden (today's job), installer, containerd payload, GPU setup, updater |

- `allmyram` refuses to run as root on Linux for every command that does
  real work (help and `version` may still print). No Linux command needs
  root any more.
- `allmyram install-step` (check-invite, host-key, write-trust,
  set-tailnet-peer) moves into `allmyram-warden`, because it runs as root.
  The join itself stays in `allmyram`: install runs
  `allmyram join` as `allmyram-runner` (dropping privileges in Go, with
  the invite on stdin as today), then verifies the trust bundle it prints
  and writes `/etc/allmyram/trust.json` as root.
- `allmyram-warden` with no subcommand keeps meaning "run the warden" only
  if that's simplest for the existing unit; otherwise the unit moves to
  `allmyram-warden serve`. Builder's call.

### What the privileged binary carries

- containerd (one pinned 2.x release, named in the components file),
  `containerd-shim-runc-v2` (containerd lists runc beside
  runsc), and the CNI plugins the egress network uses (`bridge`,
  `host-local`; `loopback` if containerd's CRI needs it).
- Not gVisor: `runsc` and `containerd-shim-runsc-v1` are downloaded at
  install from gVisor's release URL and checked against the sha512 in the
  components file, then unpacked in Go (no `zstd`). `install.sh` takes the
  tarball from `--bin-dir` and only checks it; the new install fetches it
  itself.
- The payload is per architecture (linux/amd64, linux/arm64), compressed.
  The linux/arm64 `allmyram-warden` that the Mac binary carries for its VM
  is built without the payload (a build tag): the VM image has the same
  components baked in.

### Components file

One file says what goes into the binary's payload and into every VM
image (Gavin, 2026-12-02). Nothing else pins a version: `install.sh`'s
gVisor sha512, `build.sh`'s Garden Linux tag and the Go source's
containerd version all move into it, and every build reads it.

It lives in the Go package that embeds it (`go:embed` can't reach outside
its package's directory), as TOML so it can carry comments on why each pin
is what it is. `build.sh` reads it through a small Go command in the repo
rather than parsing it in bash. Two parts:

- **Components**, shared by everything: containerd and its runc shim,
  runc itself (containerd lists runc beside runsc, so it must run), the
  CNI plugins, gVisor (`runsc` and its shim). Each has a version and, per
  architecture, its release URL and checksum.
- **Images**, one section per VM image (today `mac`, for Lima on vz,
  arm64): its base OS pins (Garden Linux tag and commit, the builder
  image's digest, the build VM's Debian image and sha512), its revision
  (today's `IMAGE_REVISION`), and the components it takes. A future image
  is a new section.

What uses it:

- The payload build fetches each component for each architecture, checks
  its checksum and embeds it. A component that doesn't match fails the
  build.
- `deploy/vmimage/build.sh` installs the same components, at the same
  versions, into the image, in place of Garden Linux's `containerd`, `runc`
  and `containernetworking-plugins` packages, which leave `pkg.include`.
  The VM and the hosts then run the same containerd, which is the point of
  the file.
- The files the VM needs from `deploy/linux` (units, containerd config,
  runsc handler file, conflist, egress rules, and the proxy's unit) come
  from the same renderer install uses, with the VM's values and no
  systemd, join or unpacking. `build.sh` runs it on the Mac through the
  repo's components tool (`go run ./deploy/tools/components render
  --image mac --out DIR`), since the warden builds for Linux only, and
  stages its output into the feature. Every rendered unit names
  allmyram's containerd: the proxy orders after
  `allmyram-containerd.service` and makes `/run/allmyram/containerd`
  inaccessible. The VM can't drift from the hosts, and `check.sh` stops
  comparing unit files; it checks that the proxy and the warden start on
  a fresh boot instead.
- `internal/vmimage` keeps pinning the built image by name and sha512, as
  today; that's an output of the build, not an input.

Bumping a component is one edit to this file, a payload build, and a
rebuilt VM image (`just vm-image`) whose new pin goes into
`internal/vmimage`. Beside the image's sha512, that pin records what the
image was built from: the components file's digest (which covers every
version, checksum and base OS pin) and the digest of the renderer's
output for the image. `build.sh` prints both. A unit test fails when
either differs from what the repo produces now, so no change to a
component, a pin or a rendered file can ship to hosts while the Mac VM
stays behind.

### Files and units

Paths move out of everything the host's container tools use:

| Path | Owner | Purpose |
|---|---|---|
| `/usr/local/bin/allmyram`, `allmyram-warden` | root 0755 | the two binaries |
| `/var/lib/allmyram/bin/<version>/` | root 0755 | unpacked containerd, shims, CNI plugins and gVisor for that version; older ones removed after a successful install |
| `/var/lib/allmyram/containerd/` | root 0711 | allmyram's containerd root (images, snapshots, metadata) |
| `/run/allmyram/containerd/` | root, socket group `allmyram-warden` | containerd state and `containerd.sock` |
| `/etc/allmyram/containerd/config.toml` | root 0644 | rendered by install; handlers `runc`, `runsc` and, with a GPU, `runsc-gpu` |
| `/etc/allmyram/containerd/runsc.toml`, `runsc-gpu.toml` | root 0644 | gVisor's flags per handler (`overlay2 = "root:self"`; `nvproxy`, `nvproxy-driver-version`) |
| `/etc/allmyram/cni/` | root | the egress network's conflist (today's `05-allmyram-egress.conflist`) |
| `/etc/allmyram/install.json` | root 0644 | what install was given and decided, per role (runner: name, registries, GPU mode; sink: name), and auto-update, so a rerun or update keeps it |
| `/var/lib/allmyram-sink/` | allmyram-sink, 0750 | the sink's state and telemetry, as today; only with the sink role |

Units, all rendered by install:

- `allmyram-containerd.service` (new): runs the pinned containerd with
  `--config /etc/allmyram/containerd/config.toml`, as root, in
  `allmyram.slice`.
- `allmyram-egress.service`, `allmyram-warden.service`,
  `allmyram-runner.service`, `allmyram.slice`: as today, except that the
  warden `Requires=`/`After=` `allmyram-containerd.service` instead of
  `containerd.service`, and `warden.json`'s `cri_socket` points at
  `/run/allmyram/containerd/containerd.sock`.
- `allmyram-gpu.service` (new, only with a GPU): a root oneshot ordered
  before the warden, `allmyram-warden gpu-setup` (see GPU below).
- `allmyram-update.timer` and `.service` (new, only with auto-update).
- `allmyram-sink.service` (only with the sink role): today's unit, with
  the sink's name rendered into `--name` in place of `%H`.

**Every default path must move.** containerd, the shims, runsc and CNI
each have defaults that would collide with a system containerd on the same
host: containerd's root, state, socket, ttrpc and debug addresses and its
`opt` directory; the runsc shim's state root (`/run/containerd/runsc` by
default); CNI's config, binary and cache directories (host-local's IP store
lives in `/var/lib/cni/networks` by default; set `ipam.dataDir`); network
namespaces (`netns_mounts_under_state_dir`). The config sets each one under
allmyram's own paths. One has no setting: libcni's result cache,
`/var/lib/cni/results` (the VM image's tmpfiles already create it). For
that, `allmyram-containerd.service` bind-mounts `/var/lib/allmyram/cni`
over `/var/lib/cni` in its own mount namespace (`BindPaths=`), so the
host's directory is never written. The runsc shim has a second: gVisor
release-20261116.0 builds its shim against containerd 2.1's shim library,
which ignores containerd 2.4's `socket_dir`, so its sockets go in
`/run/containerd/s` (experiment 31). The unit also bind-mounts
`/run/allmyram/containerd/shim-sockets` over `/run/containerd/s`, so the
shims of a system containerd on the same host never share a directory with
allmyram's. systemd creates the empty mount point `/run/containerd/s` on the
host (a tmpfs, gone at reboot); that is the accepted cost. A gVisor release
built against containerd 2.4's shim library lets this bind go. A test
(below) proves no other host path is written.

### SELinux (Bazzite)

Bazzite runs SELinux enforcing with Fedora's `container-selinux` policy in
its image. The host's `containerd`, `runc` and `podman` are labelled
`container_runtime_exec_t`; files allmyram unpacks under `/var/lib` would
be `var_lib_t`, so allmyram's containerd and runsc would be denied or run
outside the container policy.

k3s solves this with a policy package (`k3s-selinux`: its own types plus
file contexts that label its unpacked containerd, runc and CNI binaries
`container_runtime_exec_t`), layered with `rpm-ostree` on CoreOS and
followed by a reboot. That layering is what this design avoids, so:

1. **Equivalence labels (first choice).** On a host with SELinux enabled,
   install registers file-context equivalence rules that make allmyram's
   paths label like the standard containerd ones (`semanage fcontext -a -e`;
   for example `/var/lib/allmyram/containerd` as `/var/lib/containerd`,
   `/run/allmyram/containerd` as `/run/containerd`, the unpacked binaries
   as `/usr/bin/containerd`), then applies them (`restorecon`). No policy
   of allmyram's own; Fedora's container policy as shipped.
2. **If that isn't enough,** a small `allmyram-selinux` module, loaded
   with `semodule -i` rather than an rpm, modelled on k3s-selinux's
   `coreos` policy.
3. Either way, the rules or module name only allmyram's paths, they count
   as allmyram's own things (Gavin, 2026-12-01), and uninstall removes them.

The first spike of the first plan settles 1 versus 2: on bazzite, with
SELinux enforcing, allmyram's containerd and runsc run a job with no
denials logged, and whether `semodule -i` takes effect without a reboot on
rpm-ostree. Debian 13 has SELinux off by default; install skips this when
SELinux is disabled. kata kb9b folds into this.

### Install

`sudo allmyram-warden install [--role runner|sink] [--join] [--name NAME]
[--host-key FILE] [--tailnet-peer ADDR] [--registries FILE]
[--gpu auto|off] [--auto-update on|off]`

`--role` (default `runner`) says what this run sets up; the sink role is
described below. The rest of this section is the runner role.

The flags and their stored-or-not behaviour carry over from `install.sh`
(its header is the spec for them), plus `--gpu` (default `auto`) and
`--auto-update` (default `off`). `--bin-dir` goes: install takes
`allmyram` from beside its own executable (`os.Executable()`), which works
both from a download directory and when update runs the installed
`/usr/local/bin/allmyram-warden install`. Step 1 checks that the two
binaries report the same version, and install puts both in
`/usr/local/bin` (atomically) before the join runs. Exit statuses carry over: 0 when the
egress self-check passed; 1 on failure; 2 when everything but the runner is
installed and it awaits a join.

Install is Go, structured as the Mac install already is
(`cmd/allmyram/install_darwin.go`): read and check every input first, make
a plan, then apply it, so a bad invite or a missing host tool fails before
anything changes. Owner identity (host key, trust bundle, tailnet peer)
reuses the same Go code as the Mac install and `install-step`. The steps,
in order:

1. Check: root, systemd, cgroup v2, host tools present, architecture
   supported, invite well formed (when `--join`).
2. Users and groups (`allmyram-warden`, `allmyram-runner`,
   `allmyram-stage`, and `allmyram-fetch` for downloads), directories with their modes and the logs ACL, as
   today.
3. Unpack the payload into `/var/lib/allmyram/bin/<version>/`; download,
   check and unpack gVisor beside it. With SELinux enabled, register and
   apply allmyram's labels (see SELinux).
4. Render configs: containerd's, the runsc handler files, the CNI
   conflist, `egress.nft`, `warden.json`, `runner.json`, `install.json`.
   Each rendered file is checked (containerd: `containerd config dump`
   against the new file) before it replaces the old one.
5. GPU (see below), when `--gpu auto` finds an NVIDIA driver loaded.
6. Join and trust, as today.
7. Units: write, `daemon-reload`, restart in dependency order (containerd,
   egress, GPU setup, warden, runner) in one transaction, then wait up to 5
   minutes for the runner's egress self-check, as today.
8. Print the installed versions: `allmyram`, `allmyram-warden`, containerd,
   gVisor, and the GPU state.

Rerunning install is how settings change and how a hand-copied binary is
put in place; it's idempotent, like `install.sh`.

**The sink role.** `sudo allmyram-warden install --role sink [--join]
[--name NAME] [--auto-update on|off]` does what the sink how-to does by
hand today. A runner and a sink each join with their own invite and name,
so a host that is both runs install once per role; `install.json`
records every role installed, and a run for one role leaves the other's
settings alone. Auto-update is a setting of the host, not of a role:
there's one updater for both, and the last `--auto-update` given wins. The sink needs none of the runner's payload: no
containerd, gVisor, egress or GPU. The steps:

1. Check: root, systemd, invite well formed (when `--join`), `NAME` a DNS
   label (default the hostname). A sink already joined under another name
   keeps its name unless `--join` is given: its host certificate names
   the old sink, so the service couldn't start under the new one. Install
   refuses before changing anything and says to rejoin.
2. Create the `allmyram-sink` user and `/var/lib/allmyram-sink` (0750), and
   add the user who ran `sudo` (`SUDO_USER`) to the `allmyram-sink` group
   so they can read the telemetry, as the how-to does. Create
   `allmyram-fetch` too: update needs it on every host, whatever its
   roles.
3. Put `allmyram` in `/usr/local/bin` beside `allmyram-warden`.
4. With `--join`, run `allmyram join --sink --name NAME --state-dir
   /var/lib/allmyram-sink/state` as `allmyram-sink`, the invite on stdin.
   The sink writes its own `trust.json` in its state directory, as
   today, and, new, also prints the signed trust bundle the way the
   runner's join does. Root verifies that bundle against the invite, the
   sink's name and its host key (the runner's `write-trust` check), never
   the sink-owned file, and records the owner key in `install.json`'s
   sink entry: the key update uses to verify expected-update approvals on
   a sink-only host. `join --sink` needs that change.
   Without `--join`, a host whose sink state already holds a join keeps
   it.
5. Render `allmyram-sink.service` with `NAME`, write `install.json`,
   `daemon-reload`, enable and restart it.

Exit statuses match the runner's: 2 when the sink awaits a join. The
laptop side (`allmyram invite --sink`, approving, `sync-sink`) is
unchanged. The how-to's manual steps become this command.

A sink installed by hand is adopted the same way: install finds its unit
and joined state, takes the name from the unit's `--name` (`%H` meaning
the hostname), keeps the state and telemetry, and replaces the unit with
the rendered one. With no invite to check the sink's `trust.json`
against, adoption records no owner key: that sink updates on the cooldown
alone, and install says a rejoin (`--join`) enables expected updates.

### Migrating a host from install.sh

Install recognises an `install.sh` host by
`/etc/containerd/config.toml.before-allmyram-install`, allmyram's comment
in `/etc/containerd/config.toml`, or `/usr/local/bin/runsc` beside
`/etc/containerd/allmyram-runsc.toml`. Then, after its checks and before
step 2:

- Stop the runner and the warden. The runner stops its jobs and
  reconciles on start, as on any install.
- Remove allmyram's pods from the system containerd (they carry allmyram's
  labels). Leave its images: install can't tell which another user needs.
  Say so, with the command that would remove them.
- Restore the system containerd's config, but only if the current
  `config.toml` is still exactly what `install.sh` wrote (re-render
  `containerd-cri-1.7.toml` with the host's gid and compare). Then put back
  the `before-allmyram-install` copy, or, when there's none (no config
  before allmyram), remove allmyram's. If someone has edited the file
  since, leave it, keep the backup, and say what to do by hand; the
  migration goes on, since allmyram no longer uses that containerd.
  Restart the system containerd only if it was running and its config
  changed.
- When the config was restored, remove
  `/usr/local/bin/{runsc,containerd-shim-runsc-v1,gvisor-bin}`,
  `/etc/containerd/allmyram-runsc.toml`,
  `/etc/cni/net.d/05-allmyram-egress.conflist`. When an edited config was
  left in place, it may still name them, so leave them too and list them
  in what to do by hand.
- Leave the apt packages `install.sh` installed: something else may use
  them now. Print that they're no longer needed by allmyram.
- Keep `/etc/allmyram` and `/var/lib/allmyram` (trust, keys, repos, pads,
  state). Images are pulled again into allmyram's containerd on first use.

`deploy/linux/dev-host.sh` (a developer in the `allmyram-warden` group,
used by `just test-smaug`) moves to the new socket path; the integration
tests read the socket path rather than assuming
`/run/containerd/containerd.sock`.

### GPU

Install's GPU step and the boot-time `allmyram-gpu.service` run the same
code, `allmyram-warden gpu-setup`, as root:

1. No NVIDIA driver loaded (`/sys/module/nvidia/version` missing): GPU
   off; remove the GPU handler and `gpu.json`. Done.
2. No CDI spec for the GPU in `/etc/cdi` or `/var/run/cdi`: GPU off, with
   the reason ("install nvidia-container-toolkit's CDI spec"). The spec is
   the distribution's to produce (Bazzite ships it); install never writes
   it. allmyram's containerd reads both directories.
3. Read `runsc nvproxy list-supported-drivers`. If the loaded driver is in
   the list, run with it; if it's newer than the last entry, pin
   `nvproxy-driver-version` to the last entry (experiment 19: works on a
   newer 620 driver). Older and unlisted: GPU off with the reason.
4. Write `runsc-gpu.toml` and `/etc/allmyram/gpu.json` (loaded driver,
   pinned version, handler `runsc-gpu`, CDI device `nvidia.com/gpu=all`).
   Whether the runsc shim rereads its `ConfigPath` per sandbox, so that a
   changed pin needs no containerd restart, is to be checked; if not,
   `gpu-setup` restarts allmyram's containerd when the pin changed.

The warden, at start, reads `gpu.json` instead of a `gpu` section in
`warden.json`, then runs the self-test (the CUDA `vectorAdd` sample job,
the image `TestGPUJobRunsCUDASample` uses) through its CRI connection.
Until the self-test passes, the warden refuses GPU jobs with a reason the
client prints, and serves CPU jobs. It records the result keyed by
everything the test depends on: the driver, the pin, the gVisor and
containerd versions, a hash of the GPU handler's config, and the
self-test image's digest. Any change,
an update included, reruns the test before GPU jobs come back. Its
existing check (the loaded driver matches `gpu.json`, the handler is
runsc) stays.

A driver update needs a reboot to load, so the boot-time `gpu-setup`
followed by the warden's self-test is the whole self-healing path. Nothing
unprivileged writes root-owned files.

The self-test isn't a job, so the registry allowlist, which is the owner's
policy for jobs, doesn't apply to it. Its image is fixed in the binary and
pulled by digest: today that's the CUDA `vectorAdd` sample on `nvcr.io`,
which isn't in the warden's default allowlist.

### Versions (kata vqjz)

- Release builds carry their version (`v0.x.y`) by `-ldflags -X`; other
  builds report the commit and dirty flag from Go's build info, as the
  telemetry's `buildVersion()` already does.
- `allmyram version` and `allmyram-warden version` print it, and with
  `--json` the components too (containerd, gVisor, payload).
- Install and update print what they installed; the runner logs its
  version at start.
- Listing each runner's version from the laptop (vqjz's second comment)
  isn't part of this design; it fits the later hoard-wide upgrade.

### Releases

A workflow in `.github/workflows/release.yml`, on a pushed `v*` tag, on
GitHub-hosted runners only:

- Builds `allmyram` and `allmyram-warden` for linux/amd64 and linux/arm64,
  and `allmyram` for darwin/arm64 (which carries the linux/arm64 pair
  without the containerd payload, as `just build-darwin` does today).
- Ships the darwin binary with the ad-hoc signature Go's linker gives
  every darwin/arm64 binary. There's no Apple Developer ID certificate yet
  (Gavin, 2026-12-01), and nothing in the repo signs or notarizes today.
  A binary `allmyram update` downloads isn't quarantined, so Gatekeeper
  doesn't check it; one downloaded with a browser is, and the release notes
  say how to clear that. Developer ID signing and notarization join the
  workflow (a macOS runner, credentials in repository secrets, before
  attesting) once the certificate exists.
- Attests every final file with `actions/attest` (the successor of
  `actions/attest-build-provenance`) after signing, so the attested digest
  is the shipped file's.
- Publishes a GitHub release with the binaries, each attestation bundle as
  `<file>.sigstore.json`, and `SHA256SUMS`.

The first releases are test releases numbered `v0.0.x` (Gavin,
2026-12-01): at least two are needed, one for the attestation test fixture
and a second to test update, the cooldown and an expected update end to
end.

How a tag reaches GitHub from Forgejo (the mirror pushing tags, or Gavin
pushing the tag to both) is left to the plan; the repo's tag ruleset
limiting who may create `v*` tags is Gavin's to set.

### Update

`sudo allmyram-warden update [--check] [--yes] [--force] [--auto]
[--version vX.Y.Z] [--running wait|interrupt|abort]`, and `allmyram
update` with the same flags on macOS (no `sudo`). On a Mac, `allmyram
update` treats the machine as a runner when the runner's LaunchAgent is
installed, and otherwise as a laptop: it replaces only its own executable,
and there are no jobs to drain.

`allmyram-warden update` refuses on a host without
`/etc/allmyram/install.json` and says so (run install first; it adopts a
hand-installed runner or sink). It updates every role `install.json`
records. A host with only the sink role has no jobs, so step 6 is skipped
there; step 7's install reruns for each recorded role, which restarts the
sink. The sink being down for a restart loses nothing: runners keep
their telemetry until the sink dials them again.

1. Find the release: the newest `v*` release from the GitHub API, or the
   one `--version` names. Never `vmimage-*`. An unauthenticated request is
   enough for a public repo; rate limits make a daily timer fine.
2. Refuse to replace a dev build (no release version, or dirty) unless
   `--force`, as roborev does. Refuse to downgrade unless `--version` asks
   for it explicitly.
3. Show what will be downloaded, from where, and where it goes; ask unless
   `--yes`.
4. Download the binaries and their bundles. As apt does with `_apt`, the
   fetching runs as `allmyram-fetch`, a system user with no other rights
   and no shell, into a directory it owns. The process doing it is the
   unprivileged binary: root runs `/usr/local/bin/allmyram fetch` as
   `allmyram-fetch`, so the HTTP client never runs inside the binary that
   runs as root. The release lookup in step 1 and the Sigstore TUF metadata
   (step 5) are fetched the same way. Once the child has exited, root
   copies each file into a root-only directory on the same filesystem as
   `/usr/local/bin` and verifies only the copies. Install's gVisor download
   works the same way; on a first install, the `allmyram` beside
   `allmyram-warden` does the fetching.
5. Verify each binary's attestation in Go with `sigstore-go`, pinning the
   certificate, never the provenance predicate (which the workflow
   controls): issuer `https://token.actions.githubusercontent.com`;
   source repository `transpire-dev/allmyram`, and its numeric repository
   ID so a re-created repo of the same name fails; signer workflow
   `.github/workflows/release.yml`; source ref the release's tag; a
   GitHub-hosted runner. The digest must be the downloaded file's. A
   verified transparency-log entry is required: the signing certificate is
   short-lived, and the log's timestamp is what proves it was valid when it
   signed, and what the cooldown measures from. The Sigstore trusted root
   comes from TUF: the binary embeds the TUF root, `allmyram-fetch`
   downloads the TUF metadata, and root verifies it against the embedded
   root before using it. TUF is built for metadata that arrives over an
   untrusted channel, so root needn't trust what the fetch user wrote.
   Whether `sigstore-go` can be fed metadata fetched this way, rather than
   fetching it itself, is the first spike of the update plan.
6. Running jobs: drain the runner first (below), and count its jobs from
   its run records once it has acknowledged, starting jobs included. Then
   `wait` (default for the timer) waits until none is left, up to a
   limit, and otherwise ends the drain and gives up until next time;
   `interrupt` stops them as a restart does today; `abort` ends the drain
   and exits without changing anything if any are accepted.
7. Rename the new binaries into place (atomic, renameio), then run the new
   `allmyram-warden install` with no flags but `--role`, once per recorded
   role, so it reads `install.json`: it unpacks the new payload,
   re-renders configs and restarts units. If that
   install fails, put the previous binaries back and rerun it, and exit
   non-zero naming what failed.

Auto-update is `allmyram-update.timer` (daily, randomized delay) running
`allmyram-warden update --auto --yes --running wait`. `--auto` adds a
cooldown: it only installs a release published at least a few days ago
(default 3 days). Both clocks must have run that long: the GitHub
release's `published_at` and the attestation's transparency-log
timestamp must each be at least the cooldown in the past. And
`published_at` must not precede the log timestamp beyond a little clock
skew, which would mean a back-dated release; a build attested in a draft
days before it's published is fine. A release
that's withdrawn, or replaced by a fix, during its cooldown is never
installed automatically. A person running `update` by hand isn't held by
the cooldown. (Gavin, 2026-12-01: a delay before releases auto-update,
learned the hard way across the industry.)

**An expected update skips the cooldown.** The owner can tell the hoard to
take a release the moment it's published, or before its cooldown is
over. The case that matters is a disclosure window: the fixed build exists
(a draft release, say) but isn't public yet. `allmyram expect-update
v0.4.1` on the laptop reads that build's files and attestation bundles
(from the draft release, with the owner's GitHub credentials, or from
local copies), verifies them exactly as `update` does, and has the owner
key sign an approval over the version and the sha256 of every release
file it covers (one Touch ID prompt). It sends the approval to every runner, the
way `allmyram revoke` sends a revocation: runners not reached get it on the
laptop's next connection. Auto-update then installs that release at the
next timer run without waiting out the cooldown. Everything else still
applies: the attestation must verify, it's never a downgrade, and
`--running wait` still protects jobs.

- The approval binds the files, not the name (Gavin, 2026-12-01): a runner
  installs under it only files whose sha256 matches the approval. A
  release that's re-published under the same tag with different files
  isn't covered, and goes back to the cooldown.
- Runners still download the files from the published GitHub release;
  the laptop sends only the approval. An approval for a release that
  isn't public yet waits on each runner until the release appears, and the
  first timer run after that installs it.
- The approval carries an expiry (default 14 days), so a forgotten one
  doesn't sit in the hoard indefinitely.
- The runner (unprivileged) stores the approval in its state directory,
  as it stores revocations. The root updater reads it there, and acts on
  it only if the owner key in root-owned `/etc/allmyram/trust.json`
  verifies its signature; it treats the file as untrusted input otherwise.
- `--auto` with no valid approval for a release falls back to the
  cooldown.
- A Mac runner gets the same approval and its launchd job honours it.
- The sink gets it too: the laptop sends it to the sink along with the
  runners, and on its next connection to the sink if that fails. The sink
  stores it in its state directory. On a sink-only host the updater
  verifies it with the owner key root recorded when the sink joined
  (see The sink role); on a host that's also a runner, with
  `trust.json`.

On macOS, auto-update is a launchd job running `allmyram update --auto
--yes --running wait`: the same cooldown, approvals and running-job rules
as Linux. Both log to their service's log; a failed or refused update
leaves the installed version running.

**Draining before an update.** Waiting for zero jobs isn't enough: the
runner could accept a new job between the check and the restart. So
before it checks, update tells the runner to drain: it creates
`drain/draining` in the runner's state directory
(`/var/lib/allmyram/runner/state` on Linux, the same place on a Mac
under its own state directory), which the runner checks on every submit.
Install creates `drain/` owned by the runner (0700 on Linux, as `allmyram-runner`), so the runner can write its acknowledgement and remove expired files under its unit's `ProtectSystem=strict`, and root, which runs update on Linux, can read and write it too. While it exists the
runner refuses new jobs with a reason the client prints ("this runner is
upgrading; try another or retry shortly"), and keeps running the ones it
has.

- **The runner acknowledges.** A submit checks the drain and records its
  job under one lock, so no submit is half-way through when the runner
  notices the file (it watches for it). It then writes `drain/drained`
  beside it with the jobs it has accepted, starting ones included. Update waits for that acknowledgement, then counts jobs from
  the runner's run records, never from containerd's pods, so a job that's
  accepted but has no pod yet still counts.
- **A drain has a lifetime.** The file holds a deadline a few minutes
  ahead, which update keeps moving forward from the moment it drains
  until the runner has stopped for the restart: through the wait, the
  replacement and install's download and unpacking. A runner that finds
  the deadline passed treats the drain as over and removes both files, so
  an updater that crashed or was killed doesn't leave the runner refusing
  jobs. If update finds its drain lapsed anyway (a stalled disk, say), it
  drains again and recounts before it lets install restart the runner.
- Update then waits for the jobs to finish (`wait`), stops them
  (`interrupt`), or removes the file and exits (`abort`). The files go
  away when the restarted runner starts, and update removes them on every
  exit path that doesn't restart. With `interrupt`, a manual update still
  drains first, so the only jobs stopped are the ones already accepted.

### Uninstall

`sudo allmyram-warden uninstall [--role runner|sink] [--purge]` removes
the role named, or every recorded role when none is. What the roles
share goes only when no role is left: the binaries, `allmyram-fetch`, and
the update timer and service, which keep updating a remaining sink after
the runner is uninstalled. For the sink it stops, disables and removes
`allmyram-sink.service`, keeping `/var/lib/allmyram-sink` and its user
unless `--purge`, and drops the sink's entry from `install.json`; the laptop's `allmyram remove NAME` is still how the
hoard forgets the sink. For the runner it tears down in the order the
migration does: stop the runner first (it stops its jobs through the
warden), remove any pods left in allmyram's containerd, then stop and
disable the warden, containerd, egress and GPU units and remove them.
Only then does it delete the nft tables and the bridge,
`/var/lib/allmyram/bin`, allmyram's containerd root,
`/run/allmyram`, and the SELinux labels or module install registered. It
keeps
`/etc/allmyram` and the rest of `/var/lib/allmyram` (trust, keys, repos,
pads), and the users, so a reinstall needs no new join. `--purge` removes
those too, except what a remaining sink still needs: while the sink
stays, `install.json` stays with the runner's entry dropped, and so does
the rest of `/etc/allmyram` the sink uses. `docs/how-to/add-a-linux-runner.md`'s removal steps become this
command.

## Testing

- Unit tests for everything rendered (containerd config, runsc handler
  files, conflist, units, `warden.json`, `runner.json`, `gpu.json`, and
  `render --image mac`'s output), for the components file (every
  component has a checksum for every architecture it's built for; the Mac
  image's recorded components match it), for
  the install plan (inputs to plan, as the Mac install's tests do), for
  migration detection, for GPU driver selection against a
  `list-supported-drivers` fixture, and for update's release selection,
  downgrade, dev-build, cooldown and approval rules (an expired approval,
  one signed by another key, one for another version, one whose file
  digests don't match the download, a release inside its cooldown, and one
  whose `published_at` precedes its log timestamp all fall back or
  refuse), for draining (a submit during a drain is refused; the drain
  ends on every exit path), and for migration with an edited system
  containerd config (left alone, backup kept).
- Attestation verification tested against a real bundle from a real
  release of the workflow (a fixture checked into testdata), plus
  tampered-digest, wrong-workflow, wrong-repo and self-hosted-runner cases
  that must fail.
- On smaug (`just test-smaug`): integration tests run against allmyram's
  containerd.
- Acceptance, written up in `docs/acceptance/`:
  - smaug: migrate from `install.sh`; jobs, Compose jobs, pads and the
    egress self-check work; the system containerd runs on its restored
    config.
  - Bazzite: fresh install with `--join`; a CPU job and `just test-gpu
    bazzite` pass; podman containers started before install still run;
    the host containerd's files are byte-for-byte unchanged (checksums of
    `/etc/containerd`, `/var/lib/containerd`, `/run/containerd` taken
    before and after).
  - A driver change on Bazzite (or a simulated one: a changed `gpu.json`
    driver) takes GPU jobs away and brings them back after the self-test.
  - `update` from one release to the next on smaug, Bazzite and the Mac
    mini, with a job running (`--running wait`); a tampered asset is
    refused.
  - `uninstall` then `install` on Bazzite keeps the runner's join.
  - The Mac VM image rebuilt from the components file and the renderer:
    `check.sh` passes, its idle footprint stays within the bar, and a
    Compose job runs on the Mac mini.
  - The sink: install `--role sink --join` on a host that isn't a runner,
    and adopt smaug's hand-installed sink, if it has one; telemetry keeps
    arriving after `update` on each.

### Calls made while writing this up

These were settled by the author, not by Gavin; check them.

- **The VM's files come from the warden's renderer.** The unit files,
  `egress.nft` and the conflist stay in `deploy/linux` as templates,
  embedded in `allmyram-warden`. `render --image mac` fills them in at
  image build time, so no template syntax reaches the image and the VM
  runs `allmyram-containerd.service` like a host. The VM's own pieces
  (the data disk, `copy-binaries`, `vm.conf`, `init_on_free=0`) stay in
  the feature. The VM image is rebuilt when the components file or the
  rendered files change.
- **The VM takes upstream containerd, runc and CNI.** Garden Linux's
  packages leave the image so the VM runs exactly what the hosts do. The
  idle-footprint bar (771–789 MB) still applies: `check.sh` measures it,
  and a rise is a finding.
- **The sink as a role.** One install per role, recorded together in
  `install.json`, rather than one run setting up both: each role joins
  with its own invite and name, and one invite on stdin per run keeps
  `--join` unambiguous. The sink runs on Linux only, as today.
- **What `allmyram update` replaces on a Mac.** The executable it runs as
  (`os.Executable`, the laptop's copy on its PATH or the runner's copy in
  `~/Library/Application Support/allmyram`), and on a Mac runner it then
  reruns `allmyram install`, which copies itself into place and restarts
  the LaunchAgent as it does today. The VM image needs no separate
  compatibility check: each program release already pins the image it
  boots (`internal/vmimage`) and downloads it on first start.

## Left to the builder

- The containerd 2.x release to pin, and whether `loopback` is needed.
- The components file's exact schema, and the Go command `build.sh`
  queries it with.
- Subcommand names and layout inside `allmyram-warden`; whether the
  warden service keeps the bare command.
- Payload compression format and how it's embedded per architecture.
- Exact timer schedule and the wait limit for `--running wait`.
- How install drops privileges to run `allmyram join` as
  `allmyram-runner`.
- The order of the work. One design, several plans: the privileged binary,
  the components file, allmyram's containerd, install (both roles),
  migration and uninstall first (it unblocks Bazzite as a CPU runner),
  with the Mac VM moved onto the components file and renderer at its end; GPU second (it unblocks 64my); versions,
  releases, update and auto-update third. Roughly 4,000 to 6,000 lines with
  tests across the three.

## Related

- kata 0d5n (this design), 64my (GPU jobs on Bazzite, blocked by this),
  vqjz (versions), m6tj (Ansible, stays possible), kb9b (SELinux denials
  on Bazzite, folded into the SELinux section).
- Experiments 2 (rootless), 19 and 20 (GPU under gVisor), 30 (file-backed
  overlays, kept in `runsc.toml`).
