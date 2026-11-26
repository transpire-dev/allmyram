# The Mac runner's VM image

The Mac runner runs jobs in gVisor inside its own Lima VM (vz, arm64). This
directory builds that VM's disk image: Garden Linux's `lima` platform plus the
`allmyram` feature here, made with Garden Linux's own builder at a pinned
release (experiment 24, `docs/experiments/24-garden-linux-lima.md`).

The image is the OS layer only: Garden Linux, containerd, runc, the CNI
plugins, nftables, rsync, gVisor's `runsc` and shim, `deploy/linux`'s units,
the egress rules and the CNI network, and allmyram's users with fixed ids. It
changes only when those are bumped. The `allmyram` and
`allmyram-warden` binaries and the VM's `warden.json` come from the runner
through the share at every boot (below).

## Build and check

    just vm-image          # deploy/vmimage/build.sh in a scratch Lima home
    just vm-image-check    # deploy/vmimage/check.sh on dist/vmimage/'s .raw

Both run on an Apple-silicon Mac as the user. `build.sh --help` and
`check.sh --help` say what each does and takes. A build writes
`dist/vmimage/allmyram-vm-<tag>-<rev>.raw.zst`, its `SHA512SUMS`, the
unpacked sparse `.raw`, `manifest.txt` (every package and version) and
`release.txt` (the image's `/etc/os-release`).

`<tag>` is the Garden Linux release and `<rev>` is `IMAGE_REVISION` in
`build.sh`. Bump `IMAGE_REVISION` by hand with every change to `feature/` or
to what `build.sh` stages into it (`deploy/linux`'s units, `egress.nft`, the
CNI conflist, gVisor): the runner pins the `.raw.zst` by name and sha512.
`internal/vmimage` also pins each staged source file by sha256
(`stagedSources`), and its tests fail when one changes, until the image is
rebuilt and those pins, `File` and `SHA512` are updated.

## What is pinned

- Garden Linux `2150.15.0` at commit `fb5e4ef5` (`gl_tag`, `gl_commit` in
  `build.sh`), which fixes the package set: the builder bootstraps from the
  release's own apt suite.
- The builder image that tag's `build` script names
  (`ghcr.io/gardenlinux/builder:0196add0…`); `build.sh` checks it.
- gVisor's aarch64 release tarball, by the sha512 in `deploy/linux/install.sh`.
- The build VM's Debian 13 cloud image, by the sha512 in `build-vm.yaml`.

## The feature

`feature/allmyram`, on top of `lima` (`info.yaml`, `pkg.include`,
`pkg.exclude`, `file.include`, `exec.config`, `fstab.mod`):

- `/usr` on its own ext4 partition, mounted read-only (`fstab.mod`, the
  `gardener` feature's). Lima's guest agent goes under `/var/usrlocal`
  (`guestInstallPrefix` in the runner's Lima template).
- `init_on_free=0` on the kernel command line. Garden Linux's cloud kernel
  zeroes every free page at boot, and under vz the Mac keeps every page the
  guest touched: without it the VM holds all of its RAM.
- containerd's config, sysusers (fixed ids: allmyram-warden 880,
  allmyram-proxy 881, allmyram-job 882, allmyram-share 883) and tmpfiles,
  the last with the boot-only rule that drops the egress network's cached
  CNI results.
- The warden's `vm.conf` drop-in: no stage group or `runner/` directory in
  the VM, the share reached through `allmyram-share`, and the capabilities
  the warden needs to copy workspaces.
- The job data disk (below): `xfsprogs`, `allmyram-data-makefs.service`,
  `var-lib-allmyram-warden.mount` and the warden's `data-disk.conf` drop-in.
- `exec.config`: runs sysusers, checks containerd's config and runsc, enables
  containerd, the three allmyram units and the data disk's mount, and masks `nftables.service`
  (its `/etc/nftables.conf` flushes every ruleset), `cni-dhcp.socket` and
  `cni-dhcp.service`. A mask holds through a fresh instance's first boot,
  which runs systemd's preset-all.

## The binaries

The runner writes `allmyram`, `allmyram-warden`, `warden.json` and a
`SHA256SUMS` of the three into `<share>/bin` before it starts the VM. At every
boot `allmyram-binaries.service` (a oneshot, before the warden and the proxy)
runs `/usr/libexec/allmyram/copy-binaries`, which copies the binaries into
`/var/lib/allmyram/bin` and `warden.json` to `/etc/allmyram/warden.json`, and
checks each copy against `SHA256SUMS`. A missing file, a missing sum or a
mismatch fails the unit and leaves no copy behind. The warden's and the
proxy's `binaries.conf` drop-ins require the unit, so neither starts without
a checked set. Their units are `deploy/linux`'s, unchanged: the image links
`/usr/local/bin/allmyram` and `/usr/local/bin/allmyram-warden` to the copies.

The share is mounted by cloud-init's `mounts` module from Lima's user-data.
On a later boot it is an fstab mount unit, which the unit requires
(`RequiresMountsFor=`); on an instance's first boot cloud-init's network
stage writes and mounts it, so the unit also runs after
`cloud-init-network.service`.

## The job data disk

The warden keeps running workspaces, and later scratch pads, under
`/var/lib/allmyram/warden`. In the VM that is a disk of its own, apart from
the 20 GiB root disk: a Lima disk named `allmyram-data` that the runner makes
blank in its Lima home (`limactl disk create allmyram-data --size 100GiB
--format raw`, sparse on APFS) and attaches with `additionalDisks:
[{name: allmyram-data, format: false, mount: false}]`. Lima keeps a disk
apart from the instance and `limactl delete` leaves it, so the data survives
the runner recreating the VM for a new image, new binaries or an unclean
stop.

vz attaches it as the second virtio disk, `vdb` at PCI slot 7, with no
serial, so the image names it `/dev/disk/by-path/pci-0000:00:07.0`. At every
boot `allmyram-data-makefs.service` runs `systemd-makefs xfs` on it, which
formats only a disk with no filesystem or other signature, and
`var-lib-allmyram-warden.mount` mounts it before `local-fs.target`. So the
tmpfiles rules that give `/var/lib/allmyram/warden` (0755) and its
`workspaces/` (0711, allmyram-warden) their owners and modes apply to the
mounted disk, and every service, the warden and `allmyram-binaries` among
them, starts after it. The warden also requires it (`RequiresMountsFor=`):
with no data disk it does not start, so it never writes workspaces to the
root disk. XFS gives reflink clones (`cp --reflink=always`), which scratch pads
need; ext4 has none.

Lima could format the disk itself (`format: true` with `fsType: xfs`), but
its boot script does that, and mounts it, from cloud-init's per-boot stage
(`cloud-final.service`, after `multi-user.target`): by then the warden has
started on the empty mount point.

## Idle footprint

Measured as experiment 24 did: `footprint` of the VM's Virtualization.framework
process 90 s after `limactl start` returned, on warm boots (the instance
started before), 4 CPUs and 8 GiB, with `spike/lima_footprint.py idle --at
90` or `check.sh`. Experiment 24's image, with the binaries in `/usr`, idled
at 771–789 MB; that is the bar a change to the image must not raise.

| Image | Warm boots, MB at 90 s |
|---|---|
| Experiment 24's image (`check.sh`'s red run) | 777 |
| Binaries copied from the share with `install` | 814, 819, 805, 822, 822 |
| Copied with `dd` `nocache` (kept) | 788, 776, 793 |
| Trim: `systemd-networkd-wait-online.service` masked (kept; userspace boot 2.4 s against 4.4 s) | 785, 775, 765, 784 |
| Trim: auditd, sysstat, systemd-cron and rng-tools5 in `pkg.exclude` (left out: higher; 288 packages against 298) | 812, 836, 823, 826 |
| Revision 1 as built by `just vm-image`, with `/usr/local/bin` linked to the copies (`just vm-image-check`) | 783 before the links, 781 after |
| Revision 1 with a blank data disk attached and not mounted (Task 11b's red `check.sh` run) | 785 |
| Revision 2: the job data disk, XFS, mounted (`just vm-image-check`) | 792 |

The package trim raised the footprint by about 45 MB; why was not looked
into. Footprints vary by about 20 MB between boots of the same image, so a
change needs several boots to show.
