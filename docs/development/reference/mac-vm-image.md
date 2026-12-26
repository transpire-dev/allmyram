# Mac VM image

The disk image the Mac runner's Lima VM (vz, arm64) boots: Garden Linux's
`lima` platform plus the `allmyram` feature in `deploy/vmimage/`, made with
Garden Linux's own builder at a pinned release
([experiment 24](../../experiments/24-garden-linux-lima.md)). To rebuild it,
see [How to build the Mac VM image](../how-to/build-the-mac-vm-image.md).

## Contents

The image is the OS layer only: Garden Linux, nftables, rsync, allmyram's
own containerd with runc, the CNI plugins and gVisor's `runsc` and shim,
the files rendered from `deploy/linux`'s templates, and allmyram's users
with fixed ids. The VM runs allmyram's containerd as a Linux runner does,
from the same binaries and the same rendered config and units. The image
changes when those are bumped, not with allmyram. The `allmyram` and
`allmyram-warden` binaries and the VM's `warden.json` come from the runner
through the share at every boot.

## Build outputs

In `dist/vmimage/`, named for the Garden Linux release `<tag>` and image
`mac`'s `revision` in `deploy/components.toml` (`<rev>`):

| File | Contents |
|---|---|
| `allmyram-vm-<tag>-<rev>.raw.zst` | the disk image, zstd -10; what the runner downloads and pins by sha512 |
| `allmyram-vm-<tag>-<rev>.raw` | the same unpacked and sparse, for `check.sh` |
| `SHA512SUMS` | sums of the images |
| `manifest.txt` | every package and version |
| `release.txt` | the image's `/etc/os-release` |
| `build.log` | everything the build steps printed |

## Pins

Every input is pinned in `deploy/components.toml`, which `build.sh` reads
with `go run ./deploy/tools/components get`:

- Image `mac`: Garden Linux `2150.15.0` at commit `fb5e4ef5`, which fixes
  the package set (the builder bootstraps from the release's own apt
  suite); the builder image that tag's `build` script names
  (`ghcr.io/gardenlinux/builder:0196add0…`), which `build.sh` checks; the
  build VM's Debian 13 cloud image and its sha512, which `build-vm.yaml`'s
  digest must match; the revision; and the components it takes.
- The arm64 containerd, runc, CNI plugins and gVisor, each by its release
  URL and checksum. containerd, its runc shim, runc and the CNI plugins
  come from the same host payload a Linux runner's warden carries
  (`components payload`).

The image itself is pinned by `File`, `URL` and `SHA512` in
`internal/vmimage/vmimage.go`, beside what it was built from:
`ComponentsDigest`, the sha256 of the components file, and
`RenderedDigest`, `hostrender.Digest` of the rendered files. `build.sh`
prints both, and a test fails when either differs from what the repository
gives now.

## The `allmyram` feature

`feature/allmyram`, on top of `lima` (`info.yaml`, `pkg.include`,
`pkg.exclude`, `file.include`, `exec.config`, `fstab.mod`):

- `/usr` on its own ext4 partition, mounted read-only (`fstab.mod`, from the
  `gardener` feature). Lima's guest agent goes under `/var/usrlocal`
  (`guestInstallPrefix` in the runner's Lima template).
- `init_on_free=0` on the kernel command line. Garden Linux's cloud kernel
  zeroes every free page at boot, and under vz the Mac keeps every page the
  guest touched: without it the VM holds all of its RAM.
- The files `internal/hostrender` renders for the image from
  `deploy/linux`'s templates (`components render --image mac`), as a Linux
  runner's install renders them: allmyram's containerd config and runsc
  settings in `/etc/allmyram/containerd/` (runsc's `overlay2 =
  "root:self"` included, experiment 30), the CNI network in
  `/etc/allmyram/cni/`, the egress rules, the polkit rule
  `50-allmyram.rules`, and in `/usr/lib/systemd/system/` `allmyram.slice`,
  `allmyram-jobs.slice`, the containerd, egress, warden and proxy units, and
  containerd's drop-in `allmyram-containerd.service.d/50-egress-proxy.conf`,
  which makes it pull through the proxy.
- The components in `/usr/libexec/allmyram/components`, where the rendered
  config and unit name them: `containerd`, `containerd-shim-runc-v2`,
  `runc`, the CNI plugins in `cni/`, and gVisor's `runsc`,
  `containerd-shim-runsc-v1` and `gvisor-bin/`. Garden Linux's
  `containerd`, `runc` and `containernetworking-plugins` packages are not
  in the image.
- sysusers with fixed ids: allmyram-warden 880,
  allmyram-proxy 881, allmyram-job 882, allmyram-share 883 (the rendered
  containerd config names 880 as its socket group); tmpfiles, including
  `/var/lib/allmyram/cni`, which `allmyram-containerd.service` binds over
  `/var/lib/cni`, and a boot-only rule that drops the egress network's
  cached CNI results there.
- The warden's `vm.conf` drop-in (see
  [Mac runner](../../reference/mac-runner.md#inside-the-vm)).
- The job data disk: `xfsprogs`, `allmyram-data-makefs.service`,
  `var-lib-allmyram-warden.mount` and the warden's `data-disk.conf`
  drop-in.
- `exec.config`: runs sysusers, checks the containerd config with the
  image's containerd and runs runsc, enables `allmyram-containerd`, the
  egress, warden and proxy units and the data disk's mount, and masks
  `nftables.service` (its `/etc/nftables.conf` flushes every ruleset) and
  `systemd-networkd-wait-online.service`. They are masked rather than
  disabled because a fresh instance's first boot runs systemd's
  preset-all.

## Binaries at boot

- Before it starts the VM, the runner writes `allmyram`, `allmyram-warden`,
  `warden.json` and a `SHA256SUMS` of the three into `<share>/bin`.
- At every boot `allmyram-binaries.service`, a oneshot ordered before the
  warden and the proxy, runs `/usr/libexec/allmyram/copy-binaries`. It
  copies the binaries into `/var/lib/allmyram/bin` and `warden.json` to
  `/etc/allmyram/warden.json`, and checks each copy against `SHA256SUMS`.
  A missing file, a missing sum or a mismatch fails the unit and leaves no
  copy.
- The warden's and the proxy's `binaries.conf` drop-ins require that unit,
  so neither starts without a checked set. Their units are the rendered
  ones, unchanged: `/usr/local/bin/allmyram` and `allmyram-warden` link to
  the copies.
- cloud-init's `mounts` module mounts the share from Lima's user-data. On a
  later boot it is an fstab mount unit, which `allmyram-binaries` requires
  (`RequiresMountsFor=`). On an instance's first boot cloud-init's network
  stage writes and mounts it, so the unit also runs after
  `cloud-init-network.service`.

## The job data disk

- A Lima disk named `allmyram-data`, which the runner creates blank in its
  Lima home (`limactl disk create allmyram-data --size 100GiB --format raw`,
  sparse on APFS) and attaches with `format: false, mount: false`. Lima keeps
  a disk apart from the instance, and `limactl delete` leaves it.
- vz attaches it as the second virtio disk, `vdb` at PCI slot 7, with no
  serial; the image names it `/dev/disk/by-path/pci-0000:00:07.0`.
- At every boot `allmyram-data-makefs.service` runs `systemd-makefs xfs` on
  it, which formats only a disk with no filesystem or other signature, and
  `var-lib-allmyram-warden.mount` mounts it at `/var/lib/allmyram/warden`
  before `local-fs.target`.
- The warden requires the mount (`RequiresMountsFor=`): without the data
  disk it doesn't start.
- XFS gives reflink clones (`cp --reflink=always`); ext4 has none.
- Lima's own formatting (`format: true`) isn't used: Lima formats and mounts
  from `cloud-final.service`, after `multi-user.target`, by which time the
  warden would have started on the empty mount point.

## Idle footprint

The `footprint` of the VM's Virtualization.framework process 90 s after
`limactl start` returned, on warm boots, with 4 CPUs and 8 GiB, measured by
`check.sh` or `spike/lima_footprint.py idle --at 90`. Experiment 24's image
idled at 771–789 MB. Revision 3, which runs allmyram's own containerd,
idled at 797 MB, and Gavin accepted that on 2026-12-02. Revision 4, which
adds job slices, idled at 806–822 MB, and Gavin accepted that on
2026-12-04; it is the bar a change must not raise now. Footprints vary by
about 20 MB between boots of the same image. Per unit, revision 4 idles
with containerd at 86 MiB (70 of it page cache), Lima's guest agent at 51,
systemd at 40, the warden at 9, dbus at 2, and polkitd not running
(`check.sh --keep`, then `spike/lima_footprint.py inside`); what made it
10–20 MB higher than revision 3 wasn't measured. The footprint counts every
page the guest has touched since boot, including pages it has freed.

| Image | Warm boots, MB at 90 s |
|---|---|
| Experiment 24's image (`check.sh`'s red run) | 777 |
| Binaries copied from the share with `install` | 814, 819, 805, 822, 822 |
| Copied with `dd` `nocache` (kept) | 788, 776, 793 |
| `systemd-networkd-wait-online.service` masked (kept; userspace boot 2.4 s against 4.4 s) | 785, 775, 765, 784 |
| auditd, sysstat, systemd-cron and rng-tools5 in `pkg.exclude` (not kept: about 45 MB higher with 288 packages against 298; why wasn't looked into) | 812, 836, 823, 826 |
| Revision 1, with `/usr/local/bin` linked to the copies | 783 before the links, 781 after |
| Revision 1 with a blank data disk attached and not mounted | 785 |
| Revision 2: the job data disk, XFS, mounted | 792 |
| Revision 3: allmyram's containerd, runc, CNI plugins and gVisor from the components file, rendered config and units (accepted 2026-12-02), rebuilt on Tasks 10-13 | 797, 798 |
| Revision 4: job slices (the systemd cgroup driver, `allmyram-jobs.slice`, the polkit rule; accepted 2026-12-04) | 807, 817, 806, 822 |
| Revision 5: containerd's proxy drop-in and the proxy's `--host-networks` (two warm boots, with the Mac busy; not yet accepted) | 818, 812 |
