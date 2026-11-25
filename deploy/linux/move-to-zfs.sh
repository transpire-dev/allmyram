#!/usr/bin/env bash
# Move one of allmyram's directories onto its own ZFS dataset, mounted at the
# same path, so nothing that uses the path changes. Use it to put a runner's
# data on a pool with copy-on-write (scratch pads need ZFS, btrfs or XFS; not
# ext4), or a development host's /var/lib/allmyram-dev.
#
#   sudo bash move-to-zfs.sh DATASET DIR [UNIT...]
#
#   sudo bash move-to-zfs.sh minipool/allmyram /var/lib/allmyram \
#     allmyram-runner allmyram-warden allmyram-egress
#   sudo bash move-to-zfs.sh minipool/allmyram-dev /var/lib/allmyram-dev
#
# DATASET must not exist yet. The UNITs that are running are stopped in one
# systemctl call (systemd orders it) before the copy, and all of them are
# started again after it. Running jobs end as RunnerRestarted when the
# runner stops.
#
# Steps: create DATASET (acltype=posix and xattr=sa, which allmyram's ACLs
# need; atime=off) mounted at a temporary path; stop the units; copy DIR
# into it with cp -a (owners, modes, setgid, ACLs, xattrs, links); move DIR
# aside to DIR.before-zfs; mount the dataset at DIR; start the units.
#
# Undo: stop the units, `zfs destroy DATASET`, `mv DIR.before-zfs DIR`,
# start the units. Once everything works, delete DIR.before-zfs.
set -euo pipefail

usage() { sed -n '2,24p' "$0" | sed 's/^# \{0,1\}//'; }
[[ ${1:-} == -h || ${1:-} == --help ]] && { usage; exit 0; }
[[ $# -ge 2 ]] || { usage >&2; exit 2; }
[[ $EUID -eq 0 ]] || { echo "run with sudo" >&2; exit 1; }

dataset=$1 dir=${2%/}
shift 2
units=("$@")
aside="$dir.before-zfs"
staging="/run/allmyram-move-to-zfs.$$"

die() { echo "move-to-zfs: $*" >&2; exit 1; }
zfs list -H "$dataset" >/dev/null 2>&1 && die "$dataset already exists"
zfs list -H "${dataset%/*}" >/dev/null 2>&1 || die "no parent dataset ${dataset%/*}"
[[ -d $dir ]] || die "$dir is not a directory"
[[ ! -e $aside ]] || die "$aside exists from an earlier move; check it and remove it first"
[[ $(findmnt -no TARGET --target "$dir") != "$dir" ]] || die "$dir is already a mount point"

echo "== create $dataset"
zfs create -o mountpoint="$staging" -o acltype=posix -o xattr=sa -o atime=off "$dataset"

stopped=()
restart() {
  if [[ ${#stopped[@]} -gt 0 ]]; then
    systemctl start "${stopped[@]}" || echo "move-to-zfs: starting ${stopped[*]} failed" >&2
  fi
}
trap 'echo "move-to-zfs: failed at the step above; $dataset is mounted at $staging, and $dir is untouched unless it was already moved to $aside" >&2; restart' ERR

# Which units are running is read before any is stopped: stopping one can
# stop others that require it.
for u in "${units[@]}"; do
  if systemctl is-active --quiet "$u"; then
    stopped+=("$u")
  fi
done
if [[ ${#stopped[@]} -gt 0 ]]; then
  echo "== stop ${stopped[*]}"
  systemctl stop "${stopped[@]}"
fi

echo "== copy $dir"
cp -a "$dir/." "$staging/"
# The top directory's own owner, mode and ACL.
chown --reference="$dir" "$staging"
chmod --reference="$dir" "$staging"
getfacl -p "$dir" | setfacl --set-file=- "$staging"

echo "== mount at $dir"
mv "$dir" "$aside"
mkdir "$dir"
zfs set mountpoint="$dir" "$dataset"
rmdir "$staging" 2>/dev/null || true
trap - ERR

if [[ ${#stopped[@]} -gt 0 ]]; then
  echo "== start ${stopped[*]}"
  systemctl start "${stopped[@]}"
fi
findmnt "$dir"
echo "done; the old copy is $aside (delete it once all is well)"
