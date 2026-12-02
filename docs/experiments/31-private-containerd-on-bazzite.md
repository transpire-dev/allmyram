## 31. allmyram's own containerd on Bazzite under SELinux

**Learning goal:** can allmyram run a containerd of its own next to the
host's (Bazzite's containerd, Docker and Podman), with every path under
`/var/lib/allmyram`, `/run/allmyram` and `/etc/allmyram`, under SELinux
enforcing; which way of labelling those paths works (equivalence rules
with `semanage fcontext -a -e`, or a CIL module loaded with `semodule -i`);
which containerd 2.x config keys move every default path; whether the
`loopback` CNI plugin is needed; and which host tools the installer can
rely on (design, 'Files and units' and 'SELinux (Bazzite)').

### Setup

Host: the Bazzite desktop, Bazzite 45.20261125 (Kinoite, Fedora 45 atomic),
kernel 7.3.5-ogc3.1.fc45, SELinux `Enforcing`, `container-selinux`
2.251.0-1.fc45, `policycoreutils-python-utils` 3.11-2.fc45. The host's own
containerd (`containerd.io` 2.4.2, CRI disabled, Docker's) was active
throughout as PID 4745; Docker was inactive and `podman.socket` active,
before and after.

`spike/private_containerd.sh`, run as root through `sudo` one step at a
time (`snapshot`, `up --labels equivalence|module|none [--no-loopback]
[--internal-loopback] [--bind-shim-sockets]`, `pod [--runtime runsc|runc]`,
`check`, `down`, `undo`). It:

- downloads the pins in `deploy/components.toml` (containerd 2.4.2 static,
  runc 1.6.0, CNI plugins 1.10.0, gVisor release-20261116.0) and crictl
  v1.37.0, checks each against its sha256 or sha512, and unpacks them into
  `/var/lib/allmyram/bin/spike` (CNI plugins `bridge`, `host-local` and,
  unless `--no-loopback`, `loopback` into `bin/spike/cni`);
- labels allmyram's paths (below), then runs `restorecon -R` on
  `/var/lib/allmyram` and `/run/allmyram`;
- writes `/etc/allmyram/containerd/config.toml` (the TOML block under
  "What we learned"), `/etc/allmyram/containerd/runsc.toml` and
  `/etc/allmyram/cni/05-allmyram-egress.conflist` (`deploy/linux`'s, with
  `"dataDir": "/var/lib/allmyram/cni/networks"` in `ipam`), and checks the
  config with `containerd --config … config dump`;
- runs containerd as a transient unit:
  `systemd-run --unit allmyram-spike-containerd -p Type=notify
  -p Delegate=yes -p KillMode=mixed
  -p BindPaths=/var/lib/allmyram/cni:/var/lib/cni
  -p Environment=PATH=/var/lib/allmyram/bin/spike:/usr/bin:/usr/sbin
  /var/lib/allmyram/bin/spike/containerd --config /etc/allmyram/containerd/config.toml`;
- `pod`: pulls `alpine:3.20`, then `crictl runp --runtime runsc`, `create`,
  `start` (`sleep 3600`) on the egress network, and runs `dmesg`, `ip addr`
  and `ping -c1 127.0.0.1` in the container;
- `check`: searches for SELinux denials since `up` in both auditd's log
  (`ausearch --input-logs -m AVC,USER_AVC,SELINUX_ERR,USER_SELINUX_ERR -ts …`)
  and journald (`journalctl _TRANSPORT=audit -g 'avc: |SELINUX_ERR'`); takes
  the brief's checksum (`find /etc/containerd /var/lib/containerd
  /run/containerd /var/lib/cni /etc/cni -xdev -type f -exec sha256sum {} +`)
  and a listing with labels of every entry under those and `/run/netns`,
  `/run/nri`, `/opt/cni`, `/opt/containerd`, `/opt/nri`, `/etc/nri`,
  `/etc/cdi`, `/run/cdi`, and diffs both against the snapshot taken before
  the first run;
- `undo`: removes the pods, stops the unit, deletes the `allmyram-e0`
  bridge, removes the equivalences or the module, deletes `/var/lib/allmyram`,
  `/run/allmyram` and `/etc/allmyram`, and diffs again.

Equivalence labels (`up --labels equivalence`):

```sh
semanage fcontext -a -e /usr/bin /var/lib/allmyram/bin/spike
semanage fcontext -a -e /var/lib/containerd /var/lib/allmyram/containerd
semanage fcontext -a -e /run/containerd /run/allmyram/containerd
semanage fcontext -a -e /var/lib/cni /var/lib/allmyram/cni
restorecon -R /var/lib/allmyram /run/allmyram
# undo
semanage fcontext -d -e /usr/bin /var/lib/allmyram/bin/spike   # and so on for each
```

The CIL module (`up --labels module`, `semodule -i allmyram_spike.cil`,
undone with `semodule -r allmyram_spike`) copies `container-selinux`'s
rules for `/usr/bin/containerd.*`, `/usr/bin/runc`, `/var/lib/containerd`,
`/run/containerd` and `/var/lib/cni`:

```lisp
(filecon "/var/lib/allmyram/bin(/.*)?" any (system_u object_r bin_t ((s0) (s0))))
(filecon "/var/lib/allmyram/bin/[^/]+/containerd.*" file (system_u object_r container_runtime_exec_t ((s0) (s0))))
(filecon "/var/lib/allmyram/bin/[^/]+/runc" file (system_u object_r container_runtime_exec_t ((s0) (s0))))
(filecon "/var/lib/allmyram/containerd(/.*)?" any (system_u object_r container_var_lib_t ((s0) (s0))))
(filecon "/var/lib/allmyram/containerd/[^/]*/snapshots(/.*)?" any (system_u object_r container_file_t ((s0) (s0))))
(filecon "/var/lib/allmyram/containerd/[^/]*/sandboxes(/.*)?" any (system_u object_r container_ro_file_t ((s0) (s0))))
(filecon "/run/allmyram/containerd(/.*)?" any (system_u object_r container_var_run_t ((s0) (s0))))
(filecon "/run/allmyram/containerd/[^/]*/sandboxes/[^/]*/shm(/.*)?" any (system_u object_r container_runtime_tmpfs_t ((s0) (s0))))
(filecon "/var/lib/allmyram/cni(/.*)?" any (system_u object_r container_var_lib_t ((s0) (s0))))
```

`--labels none` leaves the default labels, as a check that the denial
search finds denials.

Before the first run, what earlier spikes left: `/var/lib/cni/networks/allmyram/`
(`last_reserved_ip.0`, `lock`; experiment 15's network) and an empty
`/etc/cni/net.d`. `/etc/containerd/config.toml` was Docker's stock file
(`disabled_plugins = ["cri"]`) with no `config.toml.before-allmyram`
beside it, `/usr/local/bin` was empty, `/opt/cni` and `/etc/crictl.yaml`
were absent, and `file_contexts.subs` and `file_contexts.local` were
empty: what `spike/install_bazzite_cri.sh` changed is gone. None of it was
touched.

No predictions were written down before the run.

### Raw results (2026-12-02)

| Run | Labels | Result | SELinux denials since `up` |
|---|---|---|---|
| 1 | equivalence | containerd runs as `container_runtime_t`; runsc pod `SANDBOX_READY`, container running, `dmesg` "Starting gVisor...", `lo` 127.0.0.1 and `eth0` 10.78.0.10, ping of 127.0.0.1 answered | none |
| 2 | equivalence, `--bind-shim-sockets` | runsc pod and a runc pod both run | none |
| 3 | module | runsc pod runs, as in 1 | none |
| 4 | none | the unit fails: `Unable to locate executable '/var/lib/allmyram/bin/spike/containerd': Permission denied`, `status=203/EXEC` | 1: `avc: denied { execute } for comm="(containerd)" name="containerd" scontext=system_u:system_r:init_t:s0 tcontext=system_u:object_r:var_lib_t:s0 tclass=file permissive=0`, found by both ausearch and journald |
| 5 | module, `--no-loopback` | `runp` fails: `failed to setup network for sandbox …: plugin type="loopback" failed (add): failed to find plugin "loopback" in path [/var/lib/allmyram/bin/spike/cni]` | none |
| 6 | module, `--no-loopback --internal-loopback` | runsc and runc pods run; in both, `lo` is up with 127.0.0.1 and ping answers | none |
| 7 | equivalence, `--no-loopback --internal-loopback`, config `version = 4` | runsc and runc pods run; `config dump` printed nothing on stderr | none |

Runs 1 to 6 used the config with `version = 3`; `config dump` accepted it
and warned `Configuration migrated from version 3, use 'containerd config
migrate' to avoid migration`. `containerd config migrate` on that file
writes `version = 4`, with `[grpc]`, `[ttrpc]` and `[debug]` moved into
`[plugins.'io.containerd.server.v1.grpc']`, `…ttrpc'` and `…debug'`; run 7
used that form.

`matchpathcon` after labelling, the same for equivalence and module:
`containerd`, `containerd-shim-runsc-v1`, `containerd-shim-runc-v2` and
`runc` are `container_runtime_exec_t`; `runsc`, `gvisor-bin` and the CNI
plugins `bin_t`; `/var/lib/allmyram/containerd` and `/var/lib/allmyram/cni`
`container_var_lib_t`; the snapshotter's `snapshots` `container_file_t`;
`/run/allmyram/containerd` `container_var_run_t`. `semodule -i` and the
`semanage` equivalences took effect at once on this rpm-ostree host, with
no reboot. The first `up`, downloads and labelling included, took 7.5 s.

Processes during a run (`ps -eo label,…`): allmyram's containerd, the
runsc shim, `runsc-gofer`, `runsc-sandbox` and `runsc-fd-parking` all run
as `system_u:system_r:container_runtime_t:s0`. With runc the pause and
`sleep` processes ran as `spc_t` (the config leaves `enable_selinux`
false). runsc ran with `--root=/run/allmyram/containerd/runsc/k8s.io`.

Path isolation (`check`, every run): the checksums of the host's files
never changed (7 files). The listing differed in one place: without
`--bind-shim-sockets`, `/run/containerd/s/` appeared with two sockets, one
per runsc shim, while the runc shim's socket was in
`/run/allmyram/containerd/s/`. With `--bind-shim-sockets` the runsc shims'
sockets were in `/run/allmyram/containerd/shim-sockets/` and only the empty
directory `/run/containerd/s` appeared on the host. `/var/lib/cni/results`
stayed empty and `/var/lib/cni/networks` held only experiment 15's
`allmyram`; libcni's cache files (`cni-loopback-<id>-lo`,
`allmyram-egress-<id>-eth0`) and host-local's `10.78.0.10` were in
`/var/lib/allmyram/cni`. Nothing appeared in `/run/netns` or `/run/nri`.
The pods' network namespaces, `shm` and rootfs mounts and the bind of
`/var/lib/cni` exist only in the unit's mount namespace; from the host's,
`findmnt` shows none under allmyram's paths.

`restorecon -Rnv` during a run reports one difference:
`/run/allmyram/containerd/io.containerd.grpc.v1.cri/netns` and the
namespaces in it are `ifconfig_var_run_t` (a type transition when
containerd creates `netns`) where the file contexts say
`container_var_run_t`. No denial came of it.

After every `undo` the checksums and the listing matched the first
snapshot exactly, `semanage fcontext -l -C` listed nothing of allmyram's,
`semodule -l` had no `allmyram_spike`, no unit, link or nft table of
allmyram's was left, and `/var/lib/allmyram`, `/run/allmyram` and
`/etc/allmyram` were gone. (`undo` removes `/run/containerd/s` when it
wasn't there before and is empty.)

On this host `ausearch` without `--input-logs` reads standard input when
that isn't a terminal, so over ssh it printed `<no matches>` at once and
under `sudo` in a script it hung; with `--input-logs` it found run 4's
denial. Denials logged early in boot (Bazzite's own, from 2026-12-01) are
only in journald.

#### What k3s does

k3s also runs a private containerd (`k3s-io/k3s` at `7b983f3`,
`pkg/agent/templates/templates.go`, `pkg/agent/config/config.go` and
`config_linux.go`, `pkg/agent/flannel/setup.go`, `install.sh`):

| Default | k3s | Here |
|---|---|---|
| config format | `version = 3` template (k3s passes `-a`, `--state`, `--root` on the command line only for older versions) | `version = 4` |
| root | `/var/lib/rancher/k3s/agent/containerd` | `root` |
| state, gRPC socket | `/run/k3s/containerd`, `…/containerd.sock` | `state`, `server.v1.grpc` `address` |
| ttrpc address | not set | set; containerd 2.4.2's `server.go` falls back to `/run/containerd/containerd.sock.ttrpc` when it is empty |
| debug address | not set (off) | set |
| `opt` | `path` = containerd's root | `path` under the root |
| CNI | `bin_dirs` = k3s's data bin dir, `conf_dir` = `/var/lib/rancher/k3s/agent/etc/cni/net.d` (when k3s runs flannel) | the same keys |
| `/var/lib/cni` | used as is; uninstall runs `rm -rf /var/lib/cni/`; only rootless mode bind-mounts it from k3s's state | bind-mounted in the unit |
| netns | not set: namespaces go to `/run/netns` (uninstall unmounts `/run/netns/cni-*`) | `netns_mounts_under_state_dir = true` |
| runc state root | not set (`/run/containerd/runc`) | `Root` in runc's options |
| shim sockets | not set | `socket_dir`, and see the runsc shim below |
| NRI | disabled only in rootless (user namespace) mode | disabled |
| imports | its own `config-v3.toml.d/*.toml` | none |
| ocicrypt, image verifier | not set | moved |
| SELinux | the `k3s-selinux` rpm (its own policy and file contexts); `enable_selinux` true when k3s runs as `container_runtime_t` | equivalences or a CIL module; `enable_selinux` false |

### What we learned

**(a) Labels.** Both mechanisms work: with either, a runsc pod (and a runc
pod) runs under SELinux enforcing with no denial logged, containerd and
everything it starts run as `container_runtime_t`, and both take effect
without a reboot on rpm-ostree. Without labels systemd can't even execute
containerd (`init_t` may not execute `var_lib_t`). The exact commands are
the `semanage`/`restorecon` block and the CIL module under Setup. The
difference is the binaries' directory: an equivalence takes literal path
prefixes only (`semanage fcontext --help`: "does not support regular
expressions"), so `/var/lib/allmyram/bin/<version>` needs its own rule per
version, added before the version is used and removed with it. The
module's `/var/lib/allmyram/bin/[^/]+/…` rules cover every version.

**(b) Config keys.** This is the config of run 7 (with the spike's binary
directory), which `containerd config dump` (containerd 2.4.2) accepted with
nothing on stderr, and under which runsc and runc pods ran:

```toml
version = 4
root = '/var/lib/allmyram/containerd'
state = '/run/allmyram/containerd'
temp = '/var/lib/allmyram/containerd/tmp'
imports = []

[plugins]
  [plugins.'io.containerd.server.v1.grpc']
    address = '/run/allmyram/containerd/containerd.sock'
  [plugins.'io.containerd.server.v1.ttrpc']
    address = '/run/allmyram/containerd/containerd.sock.ttrpc'
  [plugins.'io.containerd.server.v1.debug']
    address = '/run/allmyram/containerd/debug.sock'
  [plugins.'io.containerd.internal.v1.opt']
    path = '/var/lib/allmyram/containerd/opt'
  [plugins.'io.containerd.image-verifier.v1.bindir']
    bin_dir = '/var/lib/allmyram/containerd/image-verifier/bin'
  [plugins.'io.containerd.nri.v1.nri']
    disable = true
  [plugins.'io.containerd.shim.v1.manager']
    socket_dir = '/run/allmyram/containerd/s'
  [plugins.'io.containerd.cri.v1.runtime']
    netns_mounts_under_state_dir = true
    [plugins.'io.containerd.cri.v1.runtime'.cni]
      bin_dirs = ['/var/lib/allmyram/bin/spike/cni']
      conf_dir = '/etc/allmyram/cni'
      use_internal_loopback = true
    [plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.runc]
      runtime_type = 'io.containerd.runc.v2'
      [plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.runc.options]
        Root = '/run/allmyram/containerd/runc'
    [plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.runsc]
      runtime_type = 'io.containerd.runsc.v1'
      [plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.runsc.options]
        TypeUrl = 'io.containerd.runsc.v1.options'
        ConfigPath = '/etc/allmyram/containerd/runsc.toml'

[stream_processors]
  [stream_processors.'io.containerd.ocicrypt.decoder.v1.tar']
    accepts = ['application/vnd.oci.image.layer.v1.tar+encrypted']
    returns = 'application/vnd.oci.image.layer.v1.tar'
    path = 'ctd-decoder'
    args = ['--decryption-keys-path', '/etc/allmyram/containerd/ocicrypt/keys']
    env = ['OCICRYPT_KEYPROVIDER_CONFIG=/etc/allmyram/containerd/ocicrypt/ocicrypt_keyprovider.conf']
  [stream_processors.'io.containerd.ocicrypt.decoder.v1.tar.gzip']
    accepts = ['application/vnd.oci.image.layer.v1.tar+gzip+encrypted']
    returns = 'application/vnd.oci.image.layer.v1.tar+gzip'
    path = 'ctd-decoder'
    args = ['--decryption-keys-path', '/etc/allmyram/containerd/ocicrypt/keys']
    env = ['OCICRYPT_KEYPROVIDER_CONFIG=/etc/allmyram/containerd/ocicrypt/ocicrypt_keyprovider.conf']
```

and `/etc/allmyram/containerd/runsc.toml`, whose top-level `root` is the
runsc shim's state root (gVisor's `pkg/shim/v1/runsc/options.go`, `toml:"root"`;
default `/run/containerd/runsc`):

```toml
root = '/run/allmyram/containerd/runsc'
[runsc_config]
  overlay2 = "root:self"
```

plus, in the unit, `BindPaths=/var/lib/allmyram/cni:/var/lib/cni` for
libcni's result cache, which has no setting, and the conflist's
`ipam.dataDir`.

Notes on the keys:

- **Stream processors.** containerd registers two ocicrypt decoders by
  default, with `--decryption-keys-path /etc/containerd/ocicrypt/keys` and
  `OCICRYPT_KEYPROVIDER_CONFIG=/etc/containerd/ocicrypt/ocicrypt_keyprovider.conf`
  (`streamProcessors()` in `cmd/containerd/command/config.go`). They can't
  be dropped: containerd starts from its defaults and `mergeConfig` copies a
  file's `[stream_processors]` entries over them by id (`maps.Copy`), so an
  entry is only ever replaced. Naming both ids, as above, moves their paths;
  `config dump` then shows only allmyram's. They run only for encrypted
  layers, through `ctd-decoder` found on `PATH`, which neither the static
  tarball nor this host has.
- **`imports`.** `config dump` prints
  `imports = ['/etc/containerd/conf.d/*.toml']` even with `imports = []`.
  That line is the default merged in for display: containerd resolves only
  the imports each loaded file names (`LoadConfigWithPlugins` calls
  `resolveImports(path, config.Imports)` on the file just read). Read from
  the source; not tried with a file in `/etc/containerd/conf.d`, since that
  directory is the host's.
- **The runsc shim ignores `socket_dir`.** gVisor release-20261116.0 builds
  its shim against containerd 2.1.5's shim library, whose `SocketAddress`
  puts sockets in `/run/containerd/s`; containerd 2.4 passes `socket_dir`
  in a start parameter that only 2.4's library reads. The runc shim from
  the 2.4.2 tarball honours it. `-p BindPaths=/run/allmyram/containerd/shim-sockets:/run/containerd/s`
  on the unit moves the runsc shims' sockets too (run 2), but systemd then
  makes an empty `/run/containerd/s` on the host to mount over, which
  `undo` removed.
- **gVisor's shim reads one more host path:** its `GetRuntimeOptions`
  looks for `/run/containerd/runsc/config.toml` and then
  `/etc/containerd/runsc/config.toml` for the `grouping` setting only. On
  Bazzite neither exists.
- **Left at their defaults, read-only:** `cdi_spec_dirs` (`/etc/cdi`,
  `/var/run/cdi`; Bazzite has `nvidia.yaml` in both, which the GPU handler
  may want) and NRI's plugin paths (NRI is off).
- `temp` is set because containerd otherwise uses `TMPDIR`, `/tmp`.

**(c) Loopback.** containerd's CRI adds a loopback network to every pod
through the `loopback` CNI plugin: without the plugin in `bin_dirs`,
`runp` fails (run 5). With `use_internal_loopback = true` the plugin is
unnecessary: runsc and runc pods both get `lo` up with 127.0.0.1 (run 6).
So either ship `loopback` or set `use_internal_loopback = true`; the latter
is one binary fewer and was the config of the final run.

**(d) Host tools on Bazzite.** Present, all in `/usr/bin`: `ip`, `nft`,
`setfacl`, `semanage`, `restorecon`, `useradd`, and also `semodule`,
`matchpathcon`, `chcon`, `systemd-run`, `zstd`, `curl`, `sha256sum`,
`sha512sum`. Absent: `crictl`, `runsc`. `semanage` comes from
`policycoreutils-python-utils`, which Bazzite's image includes.

### What it changes

- The rulings for Tasks 4, 5 and 8, as found here: (a) label with
  `semanage fcontext -a -e` equivalences, the design's first choice, since
  they work; each new `/var/lib/allmyram/bin/<version>` needs its own
  `-e /usr/bin` rule, added before that version runs and deleted with it.
  (b) the config above, in version 4, with `runsc.toml`'s `root` and the
  unit's `BindPaths` for `/var/lib/cni`. These move every default path
  except one: no key moves the runsc shim's sockets out of the host's
  `/run/containerd/s`, so that ruling waits on Gavin's choice below. (c) `use_internal_loopback = true`;
  ship only `bridge` and `host-local`. (d) every tool the design lists is
  on Bazzite.
- **For Gavin:** the module would make the per-version rule unnecessary
  (one regex covers every version) at the cost of a policy module of
  allmyram's own. Both took effect without a reboot. The design prefers
  equivalences; this spike found no reason they fall short, only the
  bookkeeping per version.
- **For Gavin:** the runsc shim writes its sockets in the host's
  `/run/containerd/s` (two sockets per pod while it runs; gone when the pod
  goes, the directory stays). The choices in view: accept it (the socket
  names hash allmyram's own socket path, so they can't collide with the
  host's shims), or bind a directory of allmyram's over `/run/containerd/s`
  in the unit, which leaves an empty directory on the host instead (and,
  untested, presumably creates `/run/containerd` where the host has none). A gVisor
  release built against containerd 2.4's shim library would end this.
- **For Gavin:** pods' network namespaces and mounts live only in
  `allmyram-containerd.service`'s mount namespace (the result of
  `BindPaths=`). Anything outside the unit that opens a pod's namespace by
  path, such as `/run/allmyram/containerd/io.containerd.grpc.v1.cri/netns/cni-…`,
  sees an empty file and would have to enter the unit's mount namespace.
- k3s gives the same shape of answer (its own root, state and socket, CNI
  dirs and `opt`) and leaves more of the host's defaults in use: ttrpc,
  runc's root, netns in `/run/netns`, `/var/lib/cni`, NRI, ocicrypt. Those
  are fine for k3s, which owns the host's Kubernetes networking; allmyram
  sits beside a host containerd, so it moves each one.
- Not run: a reboot with the labels in place (Bazzite is Gavin's desktop;
  both mechanisms write to the policy store under `/etc/selinux`, which
  persists); `enable_selinux = true` (with it false, runc pods ran as `spc_t`
  and runsc's processes as `container_runtime_t`); a GPU handler.
