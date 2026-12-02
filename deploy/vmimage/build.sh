#!/usr/bin/env bash
# Build the Mac runner's VM image: Garden Linux's `lima` platform plus this
# directory's `allmyram` feature, with Garden Linux's own builder, as a disk
# image for Lima. Runs on an Apple-silicon Mac as the user, never as root, and
# needs a scratch --lima-home for its build VM:
#
#   deploy/vmimage/build.sh --lima-home /tmp/amr-vmimage
#
# (`just vm-image` does this with a scratch Lima home it makes and removes.)
#
# The image is the OS layer only: Garden Linux, nftables, rsync, allmyram's
# own containerd with runc, the CNI plugins and gVisor, the files
# internal/hostrender renders for it from deploy/linux's templates, and users
# with fixed ids. The allmyram binaries and the warden's config are not in
# it: the runner puts them in the share's bin/, and
# allmyram-binaries.service copies and checks them at every boot.
#
# Every pin comes from deploy/components.toml, read with `go run
# ./deploy/tools/components`: image mac's Garden Linux tag and commit,
# builder, build VM, revision and arch, and the components it takes. It
# stages the feature into a work directory: feature/allmyram; the files
# `components render --image mac` writes (allmyram's containerd config and
# runsc settings, the CNI network, the egress rules and the units); and in
# usr/libexec/allmyram/components the arm64 containerd, its runc shim, runc
# and the CNI plugins (the host payload `components payload` builds, so the
# hosts and the VM run the same binaries) beside gVisor's runsc, its shim
# and gvisor-bin. It then starts a throwaway Debian 13 VM (build-vm.yaml) in
# --lima-home, and there clones github.com/gardenlinux/gardenlinux at the
# pinned release tag, checks the tag's commit and the builder image its
# `build` script pins, copies the feature in and runs `./build
# lima-allmyram-arm64` with podman as the VM's root. The results come out
# over virtiofs. At the end it prints the component versions and the two
# digests internal/vmimage pins the image with (ComponentsDigest and
# RenderedDigest).
#
# Output in --out (default: <repo>/dist/vmimage), named for the Garden Linux
# release and image mac's revision in the components file:
#   allmyram-vm-<tag>-<rev>.raw.zst  the disk image, zstd -10; what the runner
#                                    downloads and pins by sha512
#   allmyram-vm-<tag>-<rev>.raw      the same unpacked, sparse: for check.sh
#                                    and Lima's images[].location
#   SHA512SUMS                       of the .raw.zst
#   manifest.txt                     every package in the image with its
#                                    version (the builder's .manifest)
#   release.txt                      the image's /etc/os-release (the
#                                    builder's .release)
#   build.log                        everything the steps printed
#
# Flags:
#   --lima-home DIR   LIMA_HOME for the build VM (required; never ~/.lima or a
#                     runner's state). Its path must be short: Lima's sockets
#                     live under it.
#   --out DIR         where the results go (default: <repo>/dist/vmimage)
#   --debian-image F  the Debian 13 arm64 cloud qcow2 for the build VM
#                     (default: <repo>/dist/cache/<the name in its URL>,
#                     downloaded there when missing); checked against the
#                     components file's build_vm_sha512, which
#                     build-vm.yaml's digest must match
#   --gvisor FILE     gVisor's arm64 gvisor.tar.zstd (default:
#                     <repo>/dist/cache/gvisor.tar.zstd, downloaded there
#                     when missing); checked against the components file
# containerd, runc and the CNI plugins are downloaded into
# <repo>/dist/cache by `components payload`, which checks each against the
# components file.
#   --keep-vm         leave the build VM running, to build again sooner (the
#                     clone and the builder image stay cached in it)
#   -h, --help        this text
#
# Exit status 0 when the image was built, 1 otherwise; the last lines of
# build.log are printed on failure.
set -Eeuo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo=$(cd "$here/../.." && pwd)
instance=build
cname=lima-allmyram-arm64
# The components file's image this builds.
image=mac
# The components gVisor's and the host payload's staging below put in the
# image; the components file's list for the image must name exactly these.
staged_components="containerd runc cni-plugins gvisor"

die() { echo "build.sh: $*" >&2; exit 1; }

lima_home="" out="$repo/dist/vmimage" keep_vm=no
gvisor="$repo/dist/cache/gvisor.tar.zstd" debian=""
while [[ $# -gt 0 ]]; do
  case $1 in
    --lima-home) lima_home=${2:?--lima-home needs a directory}; shift 2 ;;
    --out) out=${2:?--out needs a directory}; shift 2 ;;
    --debian-image) debian=${2:?--debian-image needs a file}; shift 2 ;;
    --gvisor) gvisor=${2:?--gvisor needs a file}; shift 2 ;;
    --keep-vm) keep_vm=yes; shift ;;
    -h|--help) sed -n '2,/^set -Eeuo/p' "$0" | sed '$d; s/^# \{0,1\}//'; exit 0 ;;
    *) die "unknown argument $1 (see --help)" ;;
  esac
done

[[ $EUID -ne 0 ]] || die "run as the Mac user, not root"
[[ $(uname -s) == Darwin && $(uname -m) == arm64 ]] || die "needs an Apple-silicon Mac (the build VM is arm64)"
[[ -n $lima_home ]] || die "--lima-home is required (see --help)"
[[ $lima_home == /* ]] || die "--lima-home $lima_home must be absolute"
case $lima_home in
  "$HOME/.lima"|"$HOME/.lima/"*|*"/Library/Application Support/allmyram"*) die "--lima-home $lima_home is not a scratch directory" ;;
esac
for tool in limactl zstd shasum tar curl go; do
  command -v "$tool" >/dev/null || die "$tool is not on PATH"
done

# components ARGS... runs the repo's components tool, which reads
# deploy/components.toml and prints its own errors.
components() { (cd "$repo" && go run ./deploy/tools/components "$@"); }
pin() { components get image "$image" "$1" || die "could not read image $image's $1 from deploy/components.toml"; }
arch=$(pin arch)
[[ $arch == arm64 ]] || die "image $image is for $arch; this build makes arm64 images only ($cname)"
revision=$(pin revision)
gl_tag=$(pin garden_linux_tag)
gl_commit=$(pin garden_linux_commit)
gl_builder=$(pin builder)
debian_url=$(pin build_vm_url)
debian_sha512=$(pin build_vm_sha512)
[[ $(pin components) == "$staged_components" ]] ||
  die "image $image takes the components \"$(pin components)\"; build.sh stages \"$staged_components\""
gvisor_url=$(components get gvisor url --arch "$arch") || die "could not read gVisor's $arch url"
gvisor_checksum=$(components get gvisor checksum --arch "$arch") || die "could not read gVisor's $arch checksum"
name=allmyram-vm-$gl_tag-$revision
[[ -n $debian ]] || debian="$repo/dist/cache/${debian_url##*/}"
# Lima checks the build VM's image against build-vm.yaml's digest.
yaml_digest=$(sed -n 's/^  digest: "\(.*\)"$/\1/p' "$here/build-vm.yaml")
[[ $yaml_digest == "sha512:$debian_sha512" ]] ||
  die "build-vm.yaml's digest is ${yaml_digest:-missing}; set it to the components file's build_vm_sha512: sha512:$debian_sha512"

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
  echo "build.sh: the build VM, if it started, is left running in $LIMA_HOME for inspection:" >&2
  echo "  LIMA_HOME=$LIMA_HOME limactl shell $instance" >&2
  echo "  LIMA_HOME=$LIMA_HOME limactl delete --force $instance   # when done" >&2
}
trap failed ERR
# run CMD... appends CMD's output to the log.
run() { "$@" >>"$log" 2>&1; }
# fetch URL FILE CHECKSUM: download once, check every time. CHECKSUM is
# sha256:<hex> or sha512:<hex>, as the components file writes it.
fetch() {
  local algo=${3%%:*} sum=${3#*:}
  [[ $algo == sha256 || $algo == sha512 ]] || die "$2: unsupported checksum $3"
  if [[ ! -f $2 ]]; then
    mkdir -p "$(dirname "$2")"
    run curl -fsSL -o "$2.part" "$1"
    mv "$2.part" "$2"
  fi
  echo "$sum  $2" | run shasum -a "${algo#sha}" -c - || die "$2 does not match its pinned $algo"
}

step "downloads"
fetch "$gvisor_url" "$gvisor" "$gvisor_checksum"
fetch "$debian_url" "$debian" "sha512:$debian_sha512"

step "feature"
work=$out/work
feat=$work/feature/allmyram
inc=$feat/file.include
# The build VM mounts $work, so it stays; only what is in it goes.
mkdir -p "$work"
find "$work" -mindepth 1 -delete
mkdir -p "$work/feature"
cp -R "$here/feature/allmyram" "$feat"
# The rendered files, by their paths in the image and with their modes.
digests=$(components render --image "$image" --out "$inc" 2>>"$log")
echo "$digests" >>"$log"
# The components where the rendered containerd config and unit name them
# (hostrender.Images): the host payload's containerd, runc shim, runc and
# CNI plugins, and gVisor beside them. containerd finds runc and both shims
# on its PATH, which starts there; runsc finds gvisor-bin/ next to itself.
comp=$inc/usr/libexec/allmyram/components
mkdir -p "$comp"
run components payload --arch "$arch" --out "$work/payload.tar.zst" --cache "$repo/dist/cache"
zstd -q -dc "$work/payload.tar.zst" | tar -xf - -C "$comp"
rm "$comp/MANIFEST.json" "$work/payload.tar.zst"
gv=$work/gvisor
mkdir -p "$gv"
zstd -q -dc "$gvisor" | tar -xf - -C "$gv"
install -m 0755 "$gv/runsc" "$gv/containerd-shim-runsc-v1" "$comp/"
cp -R "$gv/gvisor-bin" "$comp/gvisor-bin"
rm -rf "$gv"

step "build VM"
if limactl list --format '{{.Name}}' 2>/dev/null | grep -qx "$instance"; then
  run limactl start --tty=false "$instance" || true
else
  run limactl create --tty=false --name "$instance" \
    --set ".images[0].location=\"$debian\"" \
    --set ".mounts[0].location=\"$work\"" "$here/build-vm.yaml"
  run limactl start --tty=false "$instance"
fi
# An existing VM may have been made for another --out.
run limactl shell "$instance" -- test -d /mnt/work/feature/allmyram ||
  die "the build VM in $LIMA_HOME mounts another directory; delete it (limactl delete -f $instance) and rerun"

step "clone gardenlinux $gl_tag"
run limactl shell "$instance" -- sudo bash -c '
  set -euo pipefail
  gl=/var/tmp/gardenlinux
  [[ -d $gl/.git ]] || git clone -q --depth 1 --branch '"$gl_tag"' https://github.com/gardenlinux/gardenlinux.git $gl
  cd $gl
  [[ $(git rev-parse HEAD) == '"$gl_commit"' ]] || { echo "tag '"$gl_tag"' is $(git rev-parse HEAD), not '"$gl_commit"'"; exit 1; }
  grep -qx "container_image='"$gl_builder"'" build || { echo "build pins another builder: $(grep ^container_image= build)"; exit 1; }
  rm -rf features/allmyram .build
  cp -R /mnt/work/feature/allmyram features/allmyram
  chmod +x features/allmyram/exec.config features/allmyram/fstab.mod'

step "builder ($cname)"
run limactl shell "$instance" -- sudo bash -c "cd /var/tmp/gardenlinux && ./build $cname"

step "copy out"
run limactl shell "$instance" -- sudo bash -c '
  set -euo pipefail
  cd /var/tmp/gardenlinux/.build
  ls -ls
  base=$(ls *.qcow2 | sed "s/\.qcow2$//")
  [[ $(wc -w <<<"$base") -eq 1 ]] || { echo "expected one qcow2 in .build, found: $base"; exit 1; }
  if [[ -f $base.raw ]]; then raw=$base.raw; else qemu-img convert -f qcow2 -O raw $base.qcow2 /var/tmp/allmyram-vm.raw; raw=/var/tmp/allmyram-vm.raw; fi
  ls -ls $raw
  zstd -q -f -T0 -10 $raw -o /mnt/work/'"$name"'.raw.zst
  rm -f /var/tmp/allmyram-vm.raw
  cp $base.manifest /mnt/work/manifest.txt
  cp $base.release /mnt/work/release.txt'

step "unpack"
rm -f "$out/$name".raw "$out/$name".raw.zst
mv "$work/$name.raw.zst" "$work/manifest.txt" "$work/release.txt" "$out/"
# zstd writes the zeros back as holes.
run zstd -q -d --sparse "$out/$name.raw.zst" -o "$out/$name.raw"
(cd "$out" && shasum -a 512 "$name.raw.zst" > SHA512SUMS)
find "$work" -mindepth 1 -delete

if [[ $keep_vm == no ]]; then
  step "delete build VM"
  run limactl delete --force "$instance"
else
  echo "build.sh: the build VM is left running (--keep-vm): LIMA_HOME=$LIMA_HOME limactl delete --force $instance removes it"
fi

step "done"
ls -lsh "$out/$name".raw*
cat "$out/SHA512SUMS"
wc -l < "$out/manifest.txt" | sed 's/^ */packages: /'
for c in $staged_components; do
  echo "$c $(components get "$c" version)"
done
echo "$digests"
