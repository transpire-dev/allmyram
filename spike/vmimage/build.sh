#!/usr/bin/env bash
# Build the Mac runner's VM image for experiments 22 and 23: a Containerfile
# (Fedora bootc, digest-pinned, plus allmyram's VM bits) as a raw disk image
# for Lima. Run on an Apple-silicon Mac as the user, never as root:
#
#   spike/vmimage/build.sh --lima-home /private/tmp/claude-501/v22b
#   spike/vmimage/build.sh --lima-home /private/tmp/claude-501/v23b \
#       --image-dir spike/vmimage-min --out /private/tmp/claude-501/v23out
#
# It builds allmyram and allmyram-warden for linux/arm64, stages the build
# context (this directory, deploy/linux/, gVisor's tarball checked against
# the sha512 pinned in deploy/components.toml), starts a throwaway Fedora VM
# (build-vm.yaml) in its own LIMA_HOME, runs `podman build` and osbuild's
# `image-builder build raw` there as root (the VM's root, not the Mac's),
# copies the zstd-compressed disk out, unpacks it and deletes the build VM.
#
# Output in --out (default: dist/vmimage in the repo):
#   allmyram-vm.raw       the disk image, sparse; Lima's images[].location
#   allmyram-vm.raw.zst   the same, zstd -10
#   SHA256SUMS            of both
#   image-id.txt          podman's image ID and the base image's digest
#   rpms.txt              every package in the image, sorted
#   build.log             everything the steps printed
#
# Flags:
#   --lima-home DIR   LIMA_HOME for the build VM (required; never ~/.lima or
#                     a runner's state). Its path must be short: Lima's
#                     sockets live under it.
#   --out DIR         where the results go (default: <repo>/dist/vmimage)
#   --image-dir DIR   the directory holding the Containerfile and the files it
#                     copies (default: spike/vmimage, experiment 22's image);
#                     every file in it but build.sh and build-vm.yaml goes into
#                     the build context; its podman-build.args, when there is
#                     one, holds extra `podman build` flags, one per line, and
#                     its image-builder.args extra `image-builder build` flags
#   --target STAGE    build this stage of the Containerfile (podman build
#                     --target), such as spike/vmimage-min's floor image
#   --gvisor FILE     gVisor's aarch64 gvisor.tar.zstd (default:
#                     <repo>/spike/.cache/gvisor.tar.zstd, downloaded there
#                     when missing); checked against components.toml's sha512
#   --no-cache        build every layer again (podman build --no-cache)
#   --keep-vm         leave the build VM running, to build again sooner
#   -h, --help        this text
#
# Exit status 0 when the image was built, 1 otherwise; the last lines of
# build.log are printed on failure.
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo=$(cd "$here/../.." && pwd)
instance=build
gvisor_url=https://storage.googleapis.com/gvisor/releases/release/20261116.0/aarch64/gvisor.tar.zstd

die() { echo "build.sh: $*" >&2; exit 1; }

lima_home="" out="$repo/dist/vmimage" gvisor="$repo/spike/.cache/gvisor.tar.zstd" no_cache="" keep_vm=no
image_dir=$here target=()
while [[ $# -gt 0 ]]; do
  case $1 in
    --lima-home) lima_home=${2:?--lima-home needs a directory}; shift 2 ;;
    --out) out=${2:?--out needs a directory}; shift 2 ;;
    --image-dir) image_dir=${2:?--image-dir needs a directory}; shift 2 ;;
    --target) target=(--target "${2:?--target needs a stage}"); shift 2 ;;
    --gvisor) gvisor=${2:?--gvisor needs a file}; shift 2 ;;
    --no-cache) no_cache=--no-cache; shift ;;
    --keep-vm) keep_vm=yes; shift ;;
    -h|--help) sed -n '2,/^set -euo/p' "$0" | sed '$d; s/^# \{0,1\}//'; exit 0 ;;
    *) die "unknown argument $1 (see --help)" ;;
  esac
done

[[ $EUID -ne 0 ]] || die "run as the Mac user, not root"
[[ $(uname -s) == Darwin && $(uname -m) == arm64 ]] || die "needs an Apple-silicon Mac (image-builder builds for its own arch: arm64)"
[[ -f $image_dir/Containerfile ]] || die "no Containerfile in $image_dir"
image_dir=$(cd "$image_dir" && pwd)
[[ -n $lima_home ]] || die "--lima-home is required (see --help)"
[[ $lima_home == /* ]] || die "--lima-home $lima_home must be absolute"
case $lima_home in
  "$HOME/.lima"|"$HOME/.lima/"*|*"/Library/Application Support/allmyram"*) die "--lima-home $lima_home is not a scratch directory" ;;
esac
for tool in limactl go zstd shasum; do
  command -v "$tool" >/dev/null || die "$tool is not on PATH"
done
gvisor_sha512=$(awk '/^\[/ {in_arm64 = ($0 == "[components.gvisor.artifacts.arm64]")} in_arm64 && /^checksum = "sha512:/ {gsub(/^checksum = "sha512:|"$/, ""); print}' "$repo/deploy/components.toml")
[[ $gvisor_sha512 =~ ^[0-9a-f]{128}$ ]] || die "could not read the arm64 gVisor sha512 from deploy/components.toml"

mkdir -p "$out"
out=$(cd "$out" && pwd)
log=$out/build.log
: > "$log"
export LIMA_HOME=$lima_home
mkdir -p "$LIMA_HOME"

started=$SECONDS
step() { printf '== %s (%ds)\n' "$1" $((SECONDS - started)) | tee -a "$log"; }
failed() {
  local rc=$?
  echo "build.sh: failed (exit $rc); last lines of $log:" >&2
  tail -n 25 "$log" >&2
  echo "build.sh: the build VM, if it started, is left for inspection: LIMA_HOME=$LIMA_HOME limactl shell $instance" >&2
}
trap failed ERR
# run CMD... appends CMD's output to the log.
run() { "$@" >>"$log" 2>&1; }

step "gVisor"
if [[ ! -f $gvisor ]]; then
  mkdir -p "$(dirname "$gvisor")"
  run curl -fsSL -o "$gvisor.part" "$gvisor_url"
  mv "$gvisor.part" "$gvisor"
fi
echo "$gvisor_sha512  $gvisor" | run shasum -a 512 -c - || die "$gvisor does not match components.toml's pinned sha512"

step "context"
work=$out/work
ctx=$work/context
# The build VM mounts $work, so it stays; only what is in it goes.
mkdir -p "$work"
find "$work" -mindepth 1 -delete
mkdir -p "$ctx/deploy-linux"
find "$image_dir" -maxdepth 1 -type f ! -name build.sh ! -name build-vm.yaml -exec cp {} "$ctx/" \;
cp "$repo"/deploy/linux/{05-allmyram-egress.conflist,egress.nft,allmyram.slice,allmyram-egress.service,allmyram-warden.service,allmyram-proxy.service} "$ctx/deploy-linux/"
cp "$gvisor" "$ctx/gvisor.tar.zstd"
(cd "$repo" && GOOS=linux GOARCH=arm64 CGO_ENABLED=0 run go build -trimpath -ldflags='-s -w' -o "$ctx/" ./cmd/allmyram ./cmd/allmyram-warden)

step "build VM"
if limactl list --format '{{.Name}}' 2>/dev/null | grep -qx "$instance"; then
  run limactl start --tty=false "$instance" || true
else
  run limactl create --tty=false --name "$instance" \
    --set ".mounts[0].location=\"$work\"" "$here/build-vm.yaml"
  run limactl start --tty=false "$instance"
fi
# An existing VM may have been made for another --out.
run limactl shell "$instance" -- test -f /mnt/work/context/Containerfile ||
  die "the build VM in $LIMA_HOME mounts another directory; delete it (limactl delete -f $instance) and rerun"

step "podman build"
build_args=()
if [[ -f $image_dir/podman-build.args ]]; then
  while IFS= read -r line; do
    [[ -z $line || $line == \#* ]] || build_args+=("$line")
  done < "$image_dir/podman-build.args"
fi
run limactl shell "$instance" -- sudo podman build $no_cache ${target[@]+"${target[@]}"} ${build_args[@]+"${build_args[@]}"} -t localhost/allmyram-vm:latest /mnt/work/context
# A Containerfile with a stage named builder gets it tagged too, so that
# image-builder.args can name it (--bootc-build-ref) by a tag in local storage.
if grep -qi '^FROM .* AS builder$' "$image_dir/Containerfile"; then
  run limactl shell "$instance" -- sudo podman build --target builder ${build_args[@]+"${build_args[@]}"} -t localhost/allmyram-vm-builder:latest /mnt/work/context
fi
run limactl shell "$instance" -- sudo bash -c '
  set -euo pipefail
  base=$(sed -n "s/^FROM \([^ ]*\).*/\1/p" /mnt/work/context/Containerfile | grep / | sort -u)
  echo "image $(podman image inspect --format "{{.Id}}" localhost/allmyram-vm:latest)" > /mnt/work/image-id.txt
  echo "base $base" >> /mnt/work/image-id.txt
  # From the image'"'"'s own rpm database, read by the build VM'"'"'s rpm: a
  # small image need not hold rpm itself.
  mnt=$(podman image mount localhost/allmyram-vm:latest)
  rpm -qa --root "$mnt" | sort > /mnt/work/rpms.txt
  podman image unmount localhost/allmyram-vm:latest >/dev/null'

step "image-builder"
ib_args=""
if [[ -f $image_dir/image-builder.args ]]; then
  ib_args=$(grep -v '^#' "$image_dir/image-builder.args" | tr '\n' ' ')
fi
run limactl shell "$instance" -- sudo bash -c '
  set -euo pipefail
  rm -rf /var/tmp/allmyram-vm
  image-builder build raw --bootc-ref localhost/allmyram-vm:latest --bootc-default-fs xfs '"$ib_args"' --output-dir /var/tmp/allmyram-vm
  raw=$(find /var/tmp/allmyram-vm -name "*.raw" -type f)
  [[ $(wc -l <<<"$raw") -eq 1 && -n $raw ]] || { echo "expected one .raw under /var/tmp/allmyram-vm, found: $raw"; exit 1; }
  ls -ls "$raw"
  zstd -q -f -T0 -10 "$raw" -o /mnt/work/allmyram-vm.raw.zst
  rm -rf /var/tmp/allmyram-vm'

step "unpack"
mv "$work/allmyram-vm.raw.zst" "$work/image-id.txt" "$work/rpms.txt" "$out/"
rm -f "$out/allmyram-vm.raw"
# zstd writes the zeros back as holes.
run zstd -q -d --sparse "$out/allmyram-vm.raw.zst" -o "$out/allmyram-vm.raw"
(cd "$out" && shasum -a 256 allmyram-vm.raw allmyram-vm.raw.zst > SHA256SUMS)
find "$work" -mindepth 1 -delete

if [[ $keep_vm == no ]]; then
  step "delete build VM"
  run limactl delete --force "$instance"
fi

step "done"
ls -lsh "$out/allmyram-vm.raw" "$out/allmyram-vm.raw.zst"
cat "$out/image-id.txt"
