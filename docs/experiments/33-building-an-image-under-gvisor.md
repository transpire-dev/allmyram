---
search:
  exclude: true
---

## 33. Building an image under gVisor

**Result: works, with two changes to the job's security context.** Standalone
rootless BuildKit (`buildkitd` under `rootlesskit`, `--oci-worker-no-process-sandbox`,
no Docker daemon) builds a Dockerfile inside a runsc pod shaped like a job.
Every `RUN` step runs inside gVisor. Base image and apt packages came
through the runner's HTTP proxy with no extra setup. It needs two things a
job does not have today: `no_new_privs` off, and `SETUID` and `SETGID` in
the container's bounding set. The build ran as the builder image's own
uid 1000, which has a subuid range. The runner's uid, which has none,
cannot do it. The OCI archive left the sandbox through `crictl exec ... cat`
on stdout, byte-identical, and the pod is gone afterwards. Importing the
archive into allmyram's containerd was not tried: the grant for this
experiment has no `ctr`.

**Learning goal:** issue axxm asks whether a job's image can be built on the
runner from the Dockerfile in the pushed snapshot, with the build's `RUN`
steps (untrusted code) never running outside gVisor, and what the sandbox
must allow for that. Gavin ruled out Docker (`dockerd`). The order to try:
(1) rootless standalone `buildkitd` as a non-root uid; (2) standalone
`buildkitd` or buildah as root with capabilities inside the sandbox. Stop
at the first that works.

**Method:** `spike/build_image_pod.py` makes one pod through `crictl` against
allmyram's containerd on smaug (Debian 13, kernel 6.12.118, runsc
`release-20261116.0`, 12 CPUs, 27 GiB shared with other agents' real jobs):
handler `runsc`, `cgroup_parent` `allmyram-jobs.slice`, the jobs' CNI
network, `HTTP_PROXY`/`HTTPS_PROXY` set as `internal/warden/podspec.go` sets
them, pod-mode network, pid and ipc namespaces, container limits 3 GiB and
4 CPUs, and one container running `sleep infinity`. Builder commands then go
in with `crictl exec`. The builder image is `docker.io/moby/buildkit:rootless`
(BuildKit v0.35.1, rootlesskit 3.2.0), which has user `user` (uid 1000)
with `user:100000:65536` in `/etc/subuid`, and `newuidmap` and `newgidmap`
carrying file capabilities (not setuid). Every object was named `exp33-*`.

The Dockerfile, as transpire's check needs it:

```dockerfile
FROM docker.io/library/buildpack-deps:bookworm
RUN apt-get update && apt-get install -y jq libharfbuzz-subset0
```

The daemon and the build, inside the container (the working shape):

```sh
export TMPDIR=/home/user/.local/tmp
rootlesskit --state-dir /home/user/rk buildkitd --oci-worker-no-process-sandbox \
  --oci-worker-snapshotter=native --addr unix:///home/user/run/bk.sock &
buildctl --addr unix:///home/user/run/bk.sock build --frontend dockerfile.v0 \
  --local context=/home/user/ctx --local dockerfile=/home/user/ctx \
  --opt build-arg:HTTP_PROXY=$HTTP_PROXY --opt build-arg:HTTPS_PROXY=$HTTPS_PROXY \
  --output type=oci,dest=/home/user/out.tar
```

The pod: `build_image_pod.py up rl docker.io/moby/buildkit:rootless --uid 1000
--cap SETUID --cap SETGID --env HOME=/home/user --env XDG_RUNTIME_DIR=/home/user/run`.
That is a CRI container with `run_as_user` 1000, `add_capabilities`
`[SETUID, SETGID]`, and `no_new_privs` false. That adds the two to the
runtime's default set (`CapBnd` `a80405fb`); no capability is effective or
permitted (`CapEff` and `CapPrm` are 0). Attempt 9 below drops all first, so
the bounding set is only those two (`CapBnd` `c0`).

No predictions were written down before the run.

### Attempts, in order (2026-12-05)

Shape 1, rootless buildkitd, as a non-root uid:

| # | Pod | What happened |
|---|---|---|
| 1 | uid 1000, no capabilities (all dropped), `no_new_privs` on (a job's context, with the image's uid) | `rootlesskit buildkitd ...` exits: `[rootlesskit:parent] error: failed to setup UID/GID map: newuidmap 20 [0 1000 1 1 100000 65536] failed: : fork/exec /usr/bin/newuidmap: operation not permitted` |
| 2 | uid 986 (the runner's uid), same context | The same error, with the map `[0 986 1 1 100000 65536]`. (rootlesskit took the name `user` from `$USER=user`, which the image sets; uid 986 is not in `/etc/passwd`.) |
| 3 | uid 1000, no capabilities, `no_new_privs` off | The same `fork/exec ... operation not permitted`: the exec itself fails. The pod's `CapBnd` was not printed here (it was 0 in the pod of attempt 1). Linux refuses to exec a file whose capabilities the bounding set lacks, so the likely cause is the emptied bounding set, not `no_new_privs`. Attempt 7 changes only the bounding set relative to this one, and works. |
| 4 | uid 986, `unshare -U -r -m` then `buildkitd` directly, no rootlesskit, `no_new_privs` on | gVisor accepts the user namespace (`unshare -U -r id` prints `uid=0`; a tmpfs mount inside it works). The daemon starts and pulls and unpacks `buildpack-deps` through the proxy. The `RUN` step fails: `failed to Lchown ".../etc/gshadow" for UID 0, GID 42: lchown ...: invalid argument (Hint: try increasing the number of subordinate IDs in /etc/subuid and /etc/subgid)`. An unprivileged user namespace can map only one id; the image has files owned by other ids. |
| 5 | uid 1000, `add_capabilities` `[SETUID, SETGID]`, `no_new_privs` on | `newuidmap` now runs, then fails: `newuidmap: Could not set caps`. With `no_new_privs`, an exec does not gain file capabilities. |
| 6 | Pod 5 with `add_ambient_capabilities` `[SETUID, SETGID]` as well | The same error. `CapAmb` is `0` in the container: containerd or runsc did not set ambient capabilities. |
| 7 | **uid 1000, `add_capabilities` `[SETUID, SETGID]`, `no_new_privs` off** | rootlesskit starts, buildkitd serves, **the build succeeds**. |
| 8 | uid 986, the capabilities of 7, `no_new_privs` off | `newuidmap: Cannot determine your user name.` newuidmap looks the caller up in passwd and `/etc/subuid`. With `$USER` set to something else rootlesskit says `no subuid ranges found for user 986`. |
| 9 | uid 1000, `drop_capabilities` `[ALL]` then `add_capabilities` `[SETUID, SETGID]` (`--drop-all`), `no_new_privs` off | `CapBnd` is `00000000000000c0`, exactly the two. The full build succeeded again (`rc=0`, 188.1 s on the root overlay; `RUN` 77.4 s, export 16.0 s). So `SETUID` and `SETGID` are enough, with nothing else in the bounding set. |

Shape 2 (root with capabilities, or buildah) was **not run**: shape 1 worked.

rootlesskit 3.2.0 calls `newuidmap` unconditionally
(`pkg/parent/parent.go`, `setupUIDGIDMap`), so there is no single-id fallback
without it; attempt 4 is the equivalent by hand.

### Results of the working shape (attempt 7)

Build of the Dockerfile above, `buildctl build` wall time as `time` printed it.
Two runs of the same builder pod, differing only in where the builder's state
lives:

| State directory | Wall time | Layer unpack | `RUN apt-get ...` | Export | Sandbox memory peak |
|---|---|---|---|---|---|
| `/tmp` (gVisor's memory-backed tmpfs) | 39.1 s | about 20 s | 10.3 s | 7.4 s | **4.13 GiB** (3.9 GiB at the end of the build, 2.7 GiB of it the builder's store) |
| `/home/user` (the root file-backed overlay, experiment 30) | 194.7 s | 101 s | 74.7 s | 17.3 s | **0.59 GiB** |

- **Cached rebuild** of the same Dockerfile in the same daemon: 4.0 s (step
  `RUN` `CACHED`; the rest is the export).
- **Image:** the OCI archive is 367,338,496 bytes (350 MiB): five gzip layers
  (the four of `buildpack-deps:bookworm` and one new 18.2 MB layer for the
  packages). `usr/bin/jq` is in the new layer. The builder's store on disk is
  2.7 GiB (the `native` snapshotter keeps a full copy per layer).
- **The proxy:** the base image pull (`docker.io`, through the daemon's
  `HTTP(S)_PROXY`) and apt (`http://deb.debian.org`, through the proxy
  variables passed as build args) both worked. apt printed `Fetched 2320 kB in 1s`.
  Nothing needed adding to the pod. A `RUN` step sees the proxy only because
  the build passes it; a Dockerfile run elsewhere with no proxy setting would
  not reach the network.
- **Getting the archive out:** `crictl exec <container> cat /home/user/out.tar`
  with stdout to a file on smaug: 2.7 s for 350 MiB, `sha256` identical to the
  hash computed in the container. (`crictl exec` streams; `ExecSync` caps are
  not in play. `spike/build_image_pod.py exec` writes bytes.)
- **Memory accounting:** the container's `memory.max` (3 GiB) showed `memory.peak`
  0, because gVisor's sentry memory is accounted to the sandbox's scope
  (`memory.max` `max`). A real job's limit comes from its slice (experiment
  32); this experiment's pods had no slice limit, so the 4.13 GiB peak was
  not capped by anything. It is the main reason to build on disk.

### What we learned

- **Rootless BuildKit works under runsc as it is.** gVisor provides user
  namespaces, a mount namespace and tmpfs mounts inside them, and
  `newuidmap`/`newgidmap` write multi-range id maps. BuildKit's no-process-sandbox
  mode (the `RUN` step's runc runs without its own pid namespace; the
  gVisor sandbox is the isolation) needed no further privilege.
- **What the job's security context has to allow, minimum found:** run as a
  uid with a passwd entry and a subuid/subgid range (the builder image's
  uid 1000), `SETUID` and `SETGID` in the bounding set (not effective,
  not permitted), and `no_new_privs` off. Each of those three failed on its
  own (attempts 1, 5, 8). Nothing else was needed.
- **`no_new_privs` and ambient capabilities are the places this could be
  improved.** With `no_new_privs` on, rootlesskit's `newuidmap` cannot work
  via file capabilities, and the ambient route is not honoured by this
  containerd and runsc. Not tried: a setuid-root `newuidmap` (also blocked by
  `no_new_privs`); a builder image whose uid map is made before the container
  starts.
- **`no_new_privs` off for the build container weakens the sandbox only
  inside gVisor's kernel.** The capabilities and file capabilities exist in
  the sentry's model, not the host's. The container has no capability it
  can use outside the user namespaces it makes. That is the same argument
  gVisor's Docker tutorial makes; nothing here tests the sandbox's escape
  resistance.
- **State on tmpfs is fast and costs memory; state on the file-backed
  overlay costs 5 times the wall time and little memory.** The layers of
  `buildpack-deps` alone are about 350 MiB compressed; unpacked, the store
  is 2.7 GiB. A build job needs the disk-backed store and a memory limit
  that fits, or a pad mount of the host's disk for the builder's state.
- **A single-id user namespace is not enough** (attempt 4): real base images
  have files owned by other ids. This is the reason subuid ranges matter.

### What it changes

- A build job is a job with a different security context, set by the warden
  from a build job's type, never from the job's own fields (the warden
  does not accept a pod spec from the runner): image
  `moby/buildkit:rootless` (pinned by digest), uid 1000, `SETUID`/`SETGID`
  in the bounding set, `no_new_privs` off, its state under the builder's own
  home on the root overlay.
- The archive can leave through the job's own stdout (or a file in its
  workspace), so the job never holds containerd's socket: the warden reads it
  and imports it itself. The 350 MiB of this image takes seconds through
  `exec`. The warden would use the CRI exec stream or a pad directory.
- The runner's uid (986) can't be the builder. Its files in the workspace
  would be owned by uid 1000 unless the build output goes into a pad the
  warden then hands over. This is a design choice, not tested.
- Egress needs no new rule: the proxy served `docker.io` and `deb.debian.org`.
  Build-time network access is the job's own: builds can fetch anything the
  proxy allows.

### Not run, and unknown

- **Importing the archive into allmyram's containerd.** The grant gave `crictl`
  only: no `ctr images import`, no warden code. The archive is a valid OCI
  layout (`oci-layout`, `index.json`, `blobs/sha256`); that is all that was
  checked. Whether containerd imports it as-is (including the platform
  annotations, the image name it needs set at export) is not known.
- **That the built image runs.** Not started in a pod, because it could not be
  imported.
- **Shape 2** (root with capabilities, rootful buildkitd, buildah), and
  **rootless buildah**: not run.
- **Each of `SETUID` and `SETGID` alone**, and `no_new_privs` off without the
  capabilities with the default bounding set kept (attempt 3 dropped all).
- **The `overlayfs` snapshotter** (BuildKit defaulted to `native` because
  `--oci-worker-snapshotter=native` was given; the `overlay` snapshotter under
  gVisor was not tried), **a pad-mounted store, arm64** (the Mac runner's VM),
  and **parallel builds** were not tried.
- **Another uid with the builder image's subuid range:** the build ran as uid
  1000 only.
- **`RUN` steps' own network isolation:** the build used the pod's network
  (`org.mobyproject.buildkit.worker.network:host`); it was not checked that a
  `RUN` step could not reach the pod's own loopback services.
- **Memory under a slice limit:** the pods had none.

### Cleanup

All six pods (`exp33-rootless986`, `exp33-rl1000`, `exp33-rl`, `exp33-nnp`,
`exp33-u986`, `exp33-min`) and their containers were stopped and removed; the pulled image
`docker.io/moby/buildkit:rootless` was no longer present when removed (it did
not show in `crictl images` afterwards, and `crictl rmi` said `no such
image`). `crictl pods` and `crictl ps -a` list nothing named `exp33`.
The other pods on the host were not touched.
