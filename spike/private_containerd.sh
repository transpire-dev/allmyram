#!/usr/bin/env bash
# Experiment 31: run allmyram's own containerd on the Bazzite desktop (Fedora
# atomic, SELinux enforcing), entirely under allmyram's own paths, next to the
# host's containerd, Docker and Podman, and find out how to label it for
# SELinux. Throwaway spike; run as root, one step at a time:
#
#   sudo private_containerd.sh snapshot before   # checksums of the host's dirs
#   sudo private_containerd.sh up --labels equivalence|module|none
#            [--no-loopback] [--internal-loopback] [--bind-shim-sockets]
#   sudo private_containerd.sh pod [--runtime runsc|runc]
#   sudo private_containerd.sh check              # AVCs, host paths, labels
#   sudo private_containerd.sh down               # pods, unit, bridge, mounts
#   sudo private_containerd.sh undo               # down + labels + every file
#
# undo refuses on a host allmyram-warden installed (/etc/allmyram/install.json
# exists): use `allmyram-warden uninstall [--purge]` there. `--undo` is
# accepted for `undo`. Evidence (snapshots, config dump, logs) goes to OUT
# (default ~SUDO_USER/allmyram-plan/spike/out), which undo keeps.
#
# What up does:
#   - downloads containerd, runc, the CNI plugins and gVisor at the pins in
#     deploy/components.toml, and crictl v1.37.0, checking each against its
#     checksum, and unpacks them into /var/lib/allmyram/bin/spike;
#   - labels allmyram's paths for SELinux, by `semanage fcontext -a -e`
#     equivalences or by a CIL module loaded with `semodule -i`, then
#     restorecon (or, with `none`, leaves the default labels);
#   - writes /etc/allmyram/containerd/{config.toml,runsc.toml} and
#     /etc/allmyram/cni/05-allmyram-egress.conflist, every path under
#     /var/lib/allmyram and /run/allmyram;
#   - runs containerd as the transient unit allmyram-spike-containerd with
#     /var/lib/allmyram/cni bind-mounted over /var/lib/cni in its own mount
#     namespace (libcni's result cache has no setting).
set -euo pipefail

# Pins from deploy/components.toml (containerd, runc, cni-plugins, gvisor).
ctd_url=https://github.com/containerd/containerd/releases/download/v2.4.2/containerd-static-2.4.2-linux-amd64.tar.gz
ctd_sum=sha256:da656542e754c699a0f438eab925e6ffdbd6346a4428e659f83dc058f04dcffe
runc_url=https://github.com/opencontainers/runc/releases/download/v1.6.0/runc.amd64
runc_sum=sha256:84da88622bbfa6dcccf52262ef52e81847ff5831190be71fdc7db1358bd199a4
cni_url=https://github.com/containernetworking/plugins/releases/download/v1.10.0/cni-plugins-linux-amd64-v1.10.0.tgz
cni_sum=sha256:ce8603d6a1bd448efba5bd6dc44f38dce349f821aa57e1bb354b52628ebf1853
gvisor_url=https://storage.googleapis.com/gvisor/releases/release/20261116.0/x86_64/gvisor.tar.zstd
gvisor_sum=sha512:a34261504066142b6c1cc4d1813bb2d092761675416e350edc98c4cc66469b63b6f41acdeed09681b6c717c00e80e437f5f2f9c8d37705b8a9260632867c2b7d
# crictl v1.37.0, the release spike/install_bazzite_cri.sh used; the sum is
# the release's crictl-v1.37.0-linux-amd64.tar.gz.sha256.
crictl_url=https://github.com/kubernetes-sigs/cri-tools/releases/download/v1.37.0/crictl-v1.37.0-linux-amd64.tar.gz
crictl_sum=sha256:67c983ee8a6bbce73d39a186e633c5fe4f8a70e62171ac3bd92a9c1b2c601670

lib=/var/lib/allmyram
run=/run/allmyram
etc=/etc/allmyram
bin=$lib/bin/spike
dl=$lib/spike-dl
ctd_root=$lib/containerd
ctd_state=$run/containerd
cni_dir=$lib/cni
sock=$ctd_state/containerd.sock
unit=allmyram-spike-containerd
module=allmyram_spike
pod_image=docker.io/library/alpine:3.20

user="${SUDO_USER:-gavin}"
out="${OUT:-$(getent passwd "$user" | cut -d: -f6)/allmyram-plan/spike/out}"
mode_file=$etc/spike-labels   # which label mechanism up applied

# The host's directories that must not change (the brief's command), plus
# other default paths of containerd, CNI and NRI, listed with labels.
sum_dirs=(/etc/containerd /var/lib/containerd /run/containerd /var/lib/cni /etc/cni)
list_dirs=("${sum_dirs[@]}" /run/netns /run/nri /opt/cni /opt/containerd /opt/nri /etc/nri /etc/cdi /run/cdi)

die() { echo "private_containerd: $*" >&2; exit 1; }
say() { echo "== $*"; }

need_root() { [[ $EUID -eq 0 ]] || die "run as root (sudo)"; }

mkout() {
  mkdir -p "$out"
  chown "$user:" "$out" "$(dirname "$out")" 2>/dev/null || true
}

# snapshot NAME: checksums of every regular file in the host's container
# directories, and a listing of every entry (sockets and dirs too) with
# its label, under the default paths allmyram's containerd must not use.
cmd_snapshot() {
  local name=${1:?snapshot needs a name}
  mkout
  find "${sum_dirs[@]}" -xdev -type f -exec sha256sum {} + 2>/dev/null | sort -k2 > "$out/$name.sha256" || true
  local d
  for d in "${list_dirs[@]}"; do
    [[ -e $d ]] || { echo "absent $d"; continue; }
    find "$d" -xdev -printf '%y %m %u %Z %p\n' 2>/dev/null
  done | sort -k5 > "$out/$name.list"
  chown "$user:" "$out/$name.sha256" "$out/$name.list"
  say "snapshot $name: $(wc -l < "$out/$name.sha256") files summed, $(wc -l < "$out/$name.list") entries listed, in $out"
}

# fetch URL SUM FILE: download once into $dl and check the checksum.
fetch() {
  local url=$1 sum=$2 file=$dl/$3 algo=${2%%:*} hex=${2#*:}
  if [[ ! -f $file ]]; then
    curl -fsSL --retry 3 -o "$file.part" "$url"
    mv "$file.part" "$file"
  fi
  echo "$hex  $file" | "${algo}sum" -c --quiet - || { rm -f "$file"; die "$3 does not match $sum"; }
  echo "  $3: $algo ok"
}

cmd_fetch() {
  mkdir -p "$dl"
  say "downloading and checking"
  fetch "$ctd_url" "$ctd_sum" containerd.tar.gz
  fetch "$runc_url" "$runc_sum" runc
  fetch "$cni_url" "$cni_sum" cni-plugins.tgz
  fetch "$gvisor_url" "$gvisor_sum" gvisor.tar.zstd
  fetch "$crictl_url" "$crictl_sum" crictl.tar.gz
}

# unpack [no-loopback]: the binaries into $bin, CNI plugins into $bin/cni.
unpack() {
  local no_loopback=$1 tmp
  rm -rf "$bin"
  mkdir -p "$bin/cni"
  tmp=$(mktemp -d)
  tar -xzf "$dl/containerd.tar.gz" -C "$tmp"
  install -m 0755 "$tmp"/bin/* "$bin/"
  install -m 0755 "$dl/runc" "$bin/runc"
  mkdir "$tmp/gvisor"
  tar --zstd -xf "$dl/gvisor.tar.zstd" -C "$tmp/gvisor"
  install -m 0755 "$tmp/gvisor/runsc" "$tmp/gvisor/containerd-shim-runsc-v1" "$bin/"
  cp -r "$tmp/gvisor/gvisor-bin" "$bin/gvisor-bin"
  local plugins=(bridge host-local)
  [[ $no_loopback == 1 ]] || plugins+=(loopback)
  tar -xzf "$dl/cni-plugins.tgz" -C "$bin/cni" "${plugins[@]/#/./}"
  tar -xzf "$dl/crictl.tar.gz" -C "$bin" crictl
  chown -R root:root "$bin"
  chmod -R go-w "$bin"
  rm -rf "$tmp"
  echo "  $bin: $(cd "$bin" && ls | tr '\n' ' ')"
  echo "  $bin/cni: $(ls "$bin/cni" | tr '\n' ' ')"
}

# The CIL module: file contexts for allmyram's paths, copied from
# container-selinux's rules for /usr/bin/containerd.*, /usr/bin/runc,
# /var/lib/containerd, /run/containerd and /var/lib/cni. The binary rules
# match any directory under /var/lib/allmyram/bin, so they don't depend on
# the version.
write_module() {
  local c='((s0) (s0))'
  cat > "$1" <<EOF
(filecon "/var/lib/allmyram/bin(/.*)?" any (system_u object_r bin_t $c))
(filecon "/var/lib/allmyram/bin/[^/]+/containerd.*" file (system_u object_r container_runtime_exec_t $c))
(filecon "/var/lib/allmyram/bin/[^/]+/runc" file (system_u object_r container_runtime_exec_t $c))
(filecon "/var/lib/allmyram/containerd(/.*)?" any (system_u object_r container_var_lib_t $c))
(filecon "/var/lib/allmyram/containerd/[^/]*/snapshots(/.*)?" any (system_u object_r container_file_t $c))
(filecon "/var/lib/allmyram/containerd/[^/]*/sandboxes(/.*)?" any (system_u object_r container_ro_file_t $c))
(filecon "/run/allmyram/containerd(/.*)?" any (system_u object_r container_var_run_t $c))
(filecon "/run/allmyram/containerd/[^/]*/sandboxes/[^/]*/shm(/.*)?" any (system_u object_r container_runtime_tmpfs_t $c))
(filecon "/var/lib/allmyram/cni(/.*)?" any (system_u object_r container_var_lib_t $c))
EOF
}

# Equivalences: each allmyram path labels like the host path named first.
equivalences=(
  "/usr/bin $bin"
  "/var/lib/containerd $ctd_root"
  "/run/containerd $ctd_state"
  "/var/lib/cni $cni_dir"
)

apply_labels() {
  local mode=$1 pair
  case $mode in
    equivalence)
      for pair in "${equivalences[@]}"; do
        set -- $pair
        echo "  + semanage fcontext -a -e $1 $2"
        semanage fcontext -a -e "$1" "$2"
      done
      ;;
    module)
      write_module "$out/$module.cil"
      echo "  + semodule -i $out/$module.cil"
      semodule -i "$out/$module.cil"
      ;;
    none) ;;
    *) die "--labels must be equivalence, module or none" ;;
  esac
  echo "$mode" > "$mode_file"
  echo "  + restorecon -R $lib $run"
  restorecon -R "$lib" "$run"
}

remove_labels() {
  local pair
  if semanage fcontext -l -C 2>/dev/null | grep -q allmyram; then
    for pair in "${equivalences[@]}"; do
      set -- $pair
      if semanage fcontext -l -C | grep -q "^$2 = $1\$"; then
        echo "  + semanage fcontext -d -e $1 $2"
        semanage fcontext -d -e "$1" "$2"
      fi
    done
  fi
  if semodule -l | grep -qx "$module"; then
    echo "  + semodule -r $module"
    semodule -r "$module"
  fi
  rm -f "$mode_file"
}

write_configs() {
  local internal_loopback=$1
  mkdir -p "$etc/containerd" "$etc/cni"
  cat > "$etc/containerd/config.toml" <<EOF
# allmyram spike (experiment 31): every default path moved under allmyram's.
# Version 4 is containerd 2.4's own format (what containerd config migrate
# writes), so containerd loads it without migrating.
version = 4
root = '$ctd_root'
state = '$ctd_state'
temp = '$ctd_root/tmp'
# Only the imports a loaded file names are read; none here. (config dump
# still prints the default /etc/containerd/conf.d/*.toml.)
imports = []

[plugins]
  [plugins.'io.containerd.server.v1.grpc']
    address = '$sock'
  [plugins.'io.containerd.server.v1.ttrpc']
    address = '$sock.ttrpc'
  [plugins.'io.containerd.server.v1.debug']
    address = '$ctd_state/debug.sock'
  [plugins.'io.containerd.internal.v1.opt']
    path = '$ctd_root/opt'
  [plugins.'io.containerd.image-verifier.v1.bindir']
    bin_dir = '$ctd_root/image-verifier/bin'
  # NRI's socket defaults to /var/run/nri/nri.sock, the host's.
  [plugins.'io.containerd.nri.v1.nri']
    disable = true
  [plugins.'io.containerd.shim.v1.manager']
    socket_dir = '$ctd_state/s'
  [plugins.'io.containerd.cri.v1.runtime']
    netns_mounts_under_state_dir = true
    [plugins.'io.containerd.cri.v1.runtime'.cni]
      bin_dirs = ['$bin/cni']
      conf_dir = '$etc/cni'
      use_internal_loopback = $internal_loopback
    [plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.runc]
      runtime_type = 'io.containerd.runc.v2'
      [plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.runc.options]
        Root = '$ctd_state/runc'
    [plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.runsc]
      runtime_type = 'io.containerd.runsc.v1'
      [plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.runsc.options]
        TypeUrl = 'io.containerd.runsc.v1.options'
        ConfigPath = '$etc/containerd/runsc.toml'

# containerd always registers these two ocicrypt decoders, with their keys and
# key-provider config under /etc/containerd/ocicrypt; a file can't remove
# them, but naming the same ids replaces each whole.
[stream_processors]
  [stream_processors.'io.containerd.ocicrypt.decoder.v1.tar']
    accepts = ['application/vnd.oci.image.layer.v1.tar+encrypted']
    returns = 'application/vnd.oci.image.layer.v1.tar'
    path = 'ctd-decoder'
    args = ['--decryption-keys-path', '$etc/containerd/ocicrypt/keys']
    env = ['OCICRYPT_KEYPROVIDER_CONFIG=$etc/containerd/ocicrypt/ocicrypt_keyprovider.conf']
  [stream_processors.'io.containerd.ocicrypt.decoder.v1.tar.gzip']
    accepts = ['application/vnd.oci.image.layer.v1.tar+gzip+encrypted']
    returns = 'application/vnd.oci.image.layer.v1.tar+gzip'
    path = 'ctd-decoder'
    args = ['--decryption-keys-path', '$etc/containerd/ocicrypt/keys']
    env = ['OCICRYPT_KEYPROVIDER_CONFIG=$etc/containerd/ocicrypt/ocicrypt_keyprovider.conf']
EOF
  cat > "$etc/containerd/runsc.toml" <<EOF
# The runsc shim's state root (default /run/containerd/runsc).
root = '$ctd_state/runsc'
[runsc_config]
  overlay2 = "root:self"
EOF
  cat > "$etc/cni/05-allmyram-egress.conflist" <<EOF
{
  "cniVersion": "1.0.0",
  "name": "allmyram-egress",
  "plugins": [
    {
      "type": "bridge",
      "bridge": "allmyram-e0",
      "isGateway": false,
      "ipMasq": false,
      "ipam": {
        "type": "host-local",
        "dataDir": "$cni_dir/networks",
        "ranges": [[{ "subnet": "10.78.0.0/24", "rangeStart": "10.78.0.10" }]]
      }
    }
  ]
}
EOF
  cat > "$etc/crictl.yaml" <<EOF
runtime-endpoint: unix://$sock
image-endpoint: unix://$sock
timeout: 60
EOF
}

crictl() { "$bin/crictl" --config "$etc/crictl.yaml" "$@"; }

cmd_up() {
  local labels="" no_loopback=0 internal_loopback=false bind_shim=0
  while [[ $# -gt 0 ]]; do
    case $1 in
      --labels) labels=${2:?}; shift 2 ;;
      --no-loopback) no_loopback=1; shift ;;
      --internal-loopback) internal_loopback=true; shift ;;
      --bind-shim-sockets) bind_shim=1; shift ;;
      *) die "up: unknown argument $1" ;;
    esac
  done
  [[ -n $labels ]] || die "up needs --labels equivalence|module|none"
  systemctl is-active -q "$unit" && die "$unit is running; run down first"
  [[ -f $mode_file && $(cat "$mode_file") != "$labels" ]] && die "labels $(cat "$mode_file") are applied; run undo first"
  mkout
  [[ -f $out/before.sha256 ]] || cmd_snapshot before
  # ausearch -ts parses the date with the locale's %x; journalctl takes @epoch.
  date '+%x %T' > "$out/up.time"
  date +%s > "$out/up.epoch"
  chown "$user:" "$out/up.time" "$out/up.epoch"
  cmd_fetch
  say "unpacking (no-loopback=$no_loopback)"
  unpack "$no_loopback"
  mkdir -p "$ctd_root" "$ctd_state" "$cni_dir"
  chmod 0711 "$ctd_root"
  say "writing configs (use_internal_loopback=$internal_loopback)"
  write_configs "$internal_loopback"
  if [[ ! -f $mode_file ]]; then
    say "labels: $labels"
    apply_labels "$labels"
  else
    say "labels: $labels (already applied)"
    restorecon -R "$lib" "$run"
  fi
  echo "  matchpathcon:"
  local p
  for p in "$bin/containerd" "$bin/containerd-shim-runsc-v1" "$bin/containerd-shim-runc-v2" "$bin/runc" \
           "$bin/runsc" "$bin/gvisor-bin" "$bin/cni/bridge" "$ctd_root" "$ctd_root/io.containerd.snapshotter.v1.overlayfs/snapshots" \
           "$ctd_state" "$cni_dir/results" "$etc/containerd/config.toml"; do
    echo "    $(matchpathcon "$p")"
  done
  say "containerd config dump"
  if "$bin/containerd" --config "$etc/containerd/config.toml" config dump > "$out/config-dump.toml" 2> "$out/config-dump.err"; then
    echo "  accepted; $out/config-dump.toml"
    if [[ -s $out/config-dump.err ]]; then echo "  config dump said:"; cat "$out/config-dump.err"; fi
  else
    cat "$out/config-dump.err"; die "config dump failed"
  fi
  chown "$user:" "$out"/config-dump.*
  say "starting $unit"
  local props=(-p Type=notify -p Delegate=yes -p KillMode=mixed
    -p "BindPaths=$cni_dir:/var/lib/cni"
    -p "Environment=PATH=$bin:/usr/bin:/usr/sbin")
  if [[ $bind_shim == 1 ]]; then
    mkdir -p "$ctd_state/shim-sockets"
    restorecon -R "$ctd_state"
    props+=(-p "BindPaths=$ctd_state/shim-sockets:/run/containerd/s")
  fi
  if ! systemd-run --unit "$unit" --description "allmyram spike containerd (experiment 31)" "${props[@]}" \
      "$bin/containerd" --config "$etc/containerd/config.toml"; then
    journalctl -u "$unit" --no-pager -n 30 || true
    die "$unit did not start"
  fi
  systemctl is-active "$unit"
  ps -eo label,pid,comm | grep -E 'containerd$' | grep -v ' 1 ' || true
  crictl version
  crictl info > "$out/crictl-info.json" 2>&1 || true
  chown "$user:" "$out/crictl-info.json"
}

cmd_pod() {
  local runtime=runsc
  [[ ${1:-} == --runtime ]] && runtime=${2:?}
  local dir=$etc/spike-pod-$runtime
  mkdir -p "$dir"
  cat > "$dir/pod.json" <<EOF
{"metadata": {"name": "spike-$runtime", "namespace": "allmyram-spike", "uid": "spike-$runtime-1", "attempt": 0},
 "log_directory": "$ctd_root/pod-logs/spike-$runtime", "linux": {}}
EOF
  cat > "$dir/container.json" <<EOF
{"metadata": {"name": "alpine"}, "image": {"image": "$pod_image"},
 "command": ["sleep", "3600"], "log_path": "alpine.log", "linux": {}}
EOF
  say "pull $pod_image"
  crictl pull "$pod_image"
  say "runp --runtime $runtime"
  local pod ctr
  pod=$(crictl runp --runtime "$runtime" "$dir/pod.json") || { journalctl -u "$unit" --no-pager -n 40; die "runp failed"; }
  echo "  pod $pod"
  ctr=$(crictl create "$pod" "$dir/container.json" "$dir/pod.json") || { journalctl -u "$unit" --no-pager -n 40; die "create failed"; }
  crictl start "$ctr" >/dev/null || { journalctl -u "$unit" --no-pager -n 40; die "start failed"; }
  crictl ps -a
  crictl inspectp "$pod" | grep -E '"(state|runtimeHandler|ip)"' | sort -u
  say "inside the container"
  echo "-- dmesg | head -3"; crictl exec "$ctr" dmesg 2>&1 | head -3 || true
  echo "-- ip addr"; crictl exec "$ctr" ip addr 2>&1 || true
  echo "-- ping -c1 -W2 127.0.0.1"; crictl exec "$ctr" ping -c1 -W2 127.0.0.1 2>&1 | tail -2 || true
  say "processes"
  ps -eo label,pid,ppid,args | grep -E "$bin|runsc-(gofer|sandbox)|exe " | grep -v grep | cut -c1-200 || true
}

cmd_check() {
  mkout
  # Both auditd's log (ausearch; --input-logs, or it reads stdin when that
  # isn't a terminal) and journald's audit messages are searched: on Bazzite
  # AVCs logged early in boot are only in the journal.
  local t
  t=$(cat "$out/up.time")
  say "SELinux denials since up ($t)"
  ausearch --input-logs -m AVC,USER_AVC,SELINUX_ERR,USER_SELINUX_ERR -ts ${t% *} ${t#* } > "$out/avc-ausearch.log" 2>&1 || true
  echo "  ausearch: $(grep -c 'type=AVC' "$out/avc-ausearch.log" || true) AVC records ($(tail -1 "$out/avc-ausearch.log"))"
  journalctl _TRANSPORT=audit --since "@$(cat "$out/up.epoch")" --no-pager -o short-iso -g 'avc: |SELINUX_ERR' > "$out/avc.log" 2>&1 || true
  echo "  journald audit: $(grep -cE 'avc: +denied' "$out/avc.log" || true) AVC denials, $(grep -c 'SELINUX_ERR' "$out/avc.log" || true) SELINUX_ERR; all in $out/avc.log"
  grep -oE 'avc: +denied +\{[^}]*\} for .*' "$out/avc.log" |
    sed -E 's/.*denied +(\{[^}]*\}).* comm="([^"]*)".*scontext=([^ ]*) tcontext=([^ ]*) tclass=([^ ]*) permissive=([01]).*/\1 comm=\2 \3 -> \4 \5 permissive=\6/' |
    sort | uniq -c | head -40 || true
  chown "$user:" "$out/avc.log" "$out/avc-ausearch.log"
  cmd_snapshot after
  say "diff of the host's file checksums (before vs after)"
  diff "$out/before.sha256" "$out/after.sha256" && echo "  no difference"
  say "diff of the host's listings (before vs after)"
  diff "$out/before.list" "$out/after.list" && echo "  no difference"
  say "host paths"
  echo "-- ls -la /run/containerd"; ls -la /run/containerd
  echo "-- ls -la /run/containerd/s"; ls -la /run/containerd/s 2>&1 || true
  echo "-- ls -la /var/lib/cni/results"; ls -la /var/lib/cni/results
  echo "-- ls -la /var/lib/cni/networks"; ls -la /var/lib/cni/networks
  echo "-- ls /run/netns /run/nri /var/run/nri"; ls /run/netns /run/nri 2>&1 || true
  say "allmyram's paths"
  echo "-- $cni_dir"; find "$cni_dir" -maxdepth 3 -printf '%y %Z %p\n' 2>/dev/null | head -20
  echo "-- $ctd_state"; find "$ctd_state" -maxdepth 2 -printf '%y %Z %p\n' 2>/dev/null | head -40
  echo "-- restorecon -Rnv (what restorecon would change)"
  restorecon -Rnv "$lib" "$run" 2>&1 | head -20
  echo "-- mounts under allmyram's paths, seen from the host's mount namespace"
  findmnt -rno TARGET,FSTYPE | grep -E "^($lib|$run)" || echo "  none"
  local pid
  pid=$(systemctl show -p MainPID --value "$unit" 2>/dev/null || echo 0)
  if [[ $pid != 0 ]]; then
    echo "-- the same, in the unit's mount namespace (pid $pid)"
    nsenter -t "$pid" -m findmnt -rno TARGET,FSTYPE | grep -E "^($lib|$run|/var/lib/cni|/run/containerd)" | head -20 || true
  fi
  echo "-- links"; ip -br link | grep -E 'allmyram|veth' || echo "  none"
  echo "-- nft tables"; nft list tables
}

cmd_down() {
  if systemctl is-active -q "$unit"; then
    say "removing pods"
    crictl rmp -fa || true
    say "stopping $unit"
    systemctl stop "$unit"
  fi
  systemctl reset-failed "$unit" 2>/dev/null || true
  local m
  for m in $(findmnt -rno TARGET | grep -E "^($lib|$run)/" | sort -r || true); do
    echo "  umount $m"; umount "$m" || umount -l "$m"
  done
  if ip link show allmyram-e0 >/dev/null 2>&1; then
    echo "  ip link del allmyram-e0"; ip link del allmyram-e0
  fi
  rm -rf --one-file-system "$ctd_state" "$ctd_root" "$cni_dir"
  say "down"
}

cmd_undo() {
  cmd_down
  say "removing labels"
  remove_labels
  say "removing allmyram's files"
  findmnt -rno TARGET | grep -E "^($lib|$run|$etc)" && die "mounts remain under allmyram's paths"
  rm -rf --one-file-system "$lib" "$run" "$etc"
  # The runsc shim (built against containerd 2.1's shim library) ignores
  # socket_dir and makes its sockets in /run/containerd/s. Remove that
  # directory only if it wasn't there before and is empty.
  if [[ -d /run/containerd/s ]] && ! grep -q ' /run/containerd/s$' "$out/before.list"; then
    echo "  rmdir /run/containerd/s (made by allmyram's runsc shim): $(ls -A /run/containerd/s | wc -l) entries"
    rmdir /run/containerd/s || true
  fi
  echo "  left: $(ls -d $lib $run $etc 2>/dev/null || echo nothing)"
  echo "  semanage local fcontexts: $(semanage fcontext -l -C | grep -c allmyram || true)"
  echo "  module: $(semodule -l | grep -x "$module" || echo none)"
  echo "  unit: $(systemctl list-units --all --no-legend "$unit*" | wc -l) loaded"
  echo "  links: $(ip -br link | grep -c allmyram || true)"
  echo "  nft: $(nft list tables | grep -c allmyram || true) allmyram tables"
  cmd_snapshot undone
  say "diff of the host's file checksums (before vs undone)"
  diff "$out/before.sha256" "$out/undone.sha256" && echo "  no difference"
  diff "$out/before.list" "$out/undone.list" && echo "  listing: no difference"
}

cmd=${1:-}
shift || true
# undo removes every file under allmyram's paths, which on a host
# allmyram-warden installed are the real install's. Checked before need_root
# so the refusal shows without sudo.
if [[ $cmd == undo || $cmd == --undo ]] && [[ -e $etc/install.json ]]; then
  die "$etc/install.json exists: allmyram-warden installed this host, so undo would remove its files; use allmyram-warden uninstall (with --purge to remove the settings and install.json too)"
fi
need_root
case $cmd in
  snapshot) cmd_snapshot "$@" ;;
  fetch) cmd_fetch ;;
  up) cmd_up "$@" ;;
  pod) cmd_pod "$@" ;;
  check) cmd_check ;;
  down) cmd_down ;;
  undo|--undo) cmd_undo ;;
  *) sed -n '2,19p' "$0"; exit 2 ;;
esac
