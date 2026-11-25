#!/usr/bin/env bash
# Experiment 23's breakdown: change a stopped bootc instance's disk (the
# floor image's) from a helper VM, one variable at a time. Run as root in a
# helper Lima VM that mounts the scratch LIMA_HOME (writable) and spike/.
# The instance must be stopped. Subcommands:
#
#   mount DISK           attach DISK (an instance's `disk`) on a loop device and
#                        mount its root at /mnt/floor, its /boot at /mnt/floorboot
#   install-probe SCRIPT put SCRIPT (from `lima_footprint.py probe`) at the
#                        deployment's /etc/amr-probe.sh with amr-probe.service
#                        enabled, both SELinux-labelled as the image expects
#   karg-add ARG         append ARG to the boot entry's options
#   karg-del ARG         remove ARG from the boot entry's options
#   initramfs FILE       boot FILE as the initramfs (the image's own is kept
#                        as .orig); `initramfs orig` puts it back
#   paths                print the deployment, kernel version and initramfs
#   umount               unmount and detach
#
#   limactl shell helper sudo bash spike/floor_probe.sh mount \
#       /private/tmp/claude-501/v23c/floor/disk
set -euo pipefail

ROOT=/mnt/floor
BOOT=/mnt/floorboot

entry() { ls $BOOT/loader/entries/*.conf; }
deploy() { ls -d $ROOT/ostree/deploy/default/deploy/*.0 | head -1; }
initrd() { echo "$BOOT$(awk '$1 == "initrd" {print $2}' "$(entry)" | sed 's#^/boot##')"; }

case "${1:-}" in
mount)
  dev=$(losetup -P -f --show "$2")
  udevadm settle
  mkdir -p $ROOT $BOOT
  mount "${dev}p3" $ROOT
  mount "${dev}p2" $BOOT
  echo "mounted $2 on $dev"
  ;;
install-probe)
  etc=$(deploy)/etc
  install -m 0755 "$2" "$etc/amr-probe.sh"
  cat > "$etc/systemd/system/amr-probe.service" <<'EOF'
[Unit]
Description=Experiment 23 memory probe to the virtio console

[Service]
Type=simple
ExecStart=/usr/bin/bash /etc/amr-probe.sh

[Install]
WantedBy=multi-user.target
EOF
  mkdir -p "$etc/systemd/system/multi-user.target.wants"
  ln -sf /etc/systemd/system/amr-probe.service "$etc/systemd/system/multi-user.target.wants/amr-probe.service"
  chcon system_u:object_r:bin_t:s0 "$etc/amr-probe.sh"
  chcon system_u:object_r:systemd_unit_file_t:s0 "$etc/systemd/system/amr-probe.service"
  chcon -h system_u:object_r:systemd_unit_file_t:s0 "$etc/systemd/system/multi-user.target.wants/amr-probe.service"
  ls -Z "$etc/amr-probe.sh" "$etc/systemd/system/amr-probe.service"
  ;;
karg-add)
  sed -i "/^options /s#\$# $2#" "$(entry)"
  grep '^options' "$(entry)"
  ;;
karg-del)
  sed -i "/^options /s# $2\( \|\$\)#\1#" "$(entry)"
  grep '^options' "$(entry)"
  ;;
initramfs)
  f=$(initrd)
  [ -e "$f.orig" ] || cp -a "$f" "$f.orig"
  if [ "$2" = orig ]; then cp "$f.orig" "$f"; else cp "$2" "$f"; fi
  ls -la "$f" "$f.orig"
  ;;
paths)
  echo "deploy $(deploy)"
  echo "kver $(ls "$(deploy)/usr/lib/modules")"
  echo "initramfs $(initrd)"
  ;;
umount)
  dev=$(findmnt -n -o SOURCE $ROOT | sed 's/p3$//')
  umount $BOOT $ROOT
  losetup -d "$dev"
  echo "detached $dev"
  ;;
*)
  sed -n '2,22p' "$0"
  exit 2
  ;;
esac
