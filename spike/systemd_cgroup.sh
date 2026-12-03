#!/usr/bin/env bash
# Copyright 2026 Gavin Carothers
# SPDX-License-Identifier: Apache-2.0
#
# Experiment 32: put each job's pod in systemd units under a static
# allmyram-jobs.slice, the kubelet's layout, instead of in cgroups the warden
# makes inside its own unit. Throwaway spike for a joined runner (Bazzite);
# run as root, one step at a time:
#
#   sudo systemd_cgroup.sh up [--no-runsc-flag]  # slice, configs, restart
#   sudo systemd_cgroup.sh polkit on|off|probe   # the warden's slice rule
#   sudo systemd_cgroup.sh pod NAME [--as root|warden] [--mem BYTES]
#            [--cpu-millis N] [--pids N] [--cmd 'shell command'] [--runtime runsc|runc]
#   sudo systemd_cgroup.sh check NAME            # units, cgroups, limits, AVCs
#   sudo systemd_cgroup.sh reload NAME           # daemon-reload, limits again
#   sudo systemd_cgroup.sh rm NAME [--as root|warden]
#   sudo systemd_cgroup.sh restore               # back to the installed state
#
# What up does: stops allmyram-runner, so no real job arrives while the
# configs are changed; writes /etc/systemd/system/allmyram-jobs.slice; sets
# SystemdCgroup = true in the runc runtime's options in
# /etc/allmyram/containerd/config.toml and, unless --no-runsc-flag,
# systemd-cgroup = "true" in runsc.toml's [runsc_config]; daemon-reload;
# restarts allmyram-containerd (and with it the warden).
#
# What pod does, as the warden would for a job: makes a run ID, asks systemd
# over D-Bus for the transient slice allmyram-jobs-r_<hex>.slice carrying the
# job's limits (as root, or as the allmyram-warden user, which needs
# `polkit on`), then creates a pod (gVisor unless --runtime runc) with that slice as cgroup_parent and
# one container running --cmd (default: sleep 3600).
#
# restore removes the spike's pods, transient slices, slice file, polkit rule
# and state, then runs `allmyram-warden install`, which re-renders allmyram's
# configs and units and restarts what changed. Evidence goes to OUT (default
# ~SUDO_USER/allmyram-plan/spike/out32).
set -euo pipefail

crictl_bin=/home/gavin/allmyram-plan/crictl
warden_bin=/home/gavin/allmyram-plan/allmyram-warden
sock=unix:///run/allmyram/containerd/containerd.sock
etc=/etc/allmyram
ctd_conf=$etc/containerd/config.toml
runsc_conf=$etc/containerd/runsc.toml
jobs_slice=allmyram-jobs.slice
slice_file=/etc/systemd/system/$jobs_slice
rule_file=/etc/polkit-1/rules.d/50-allmyram-spike.rules
state=/var/lib/allmyram/spike32
image=docker.io/library/alpine:3.20
cg=/sys/fs/cgroup

user="${SUDO_USER:-gavin}"
out="${OUT:-$(getent passwd "$user" | cut -d: -f6)/allmyram-plan/spike/out32}"

die() { echo "systemd_cgroup: $*" >&2; exit 1; }
say() { echo "== $*"; }
need_root() { [[ $EUID -eq 0 ]] || die "run as root (sudo)"; }
# A pod's NAME names files under $state, so it must be a plain word.
check_name() { [[ ${1:-} =~ ^[a-z0-9][a-z0-9-]*$ ]] || die "pod name ${1:-<none>} must match [a-z0-9][a-z0-9-]*"; }
# crictl, without its warning that /etc/crictl.yaml is missing.
crictl() { "$crictl_bin" --runtime-endpoint "$sock" --image-endpoint "$sock" "$@" 2> >(grep -v 'level=warning msg="Config' >&2); }

# systemd's D-Bus Manager API, through busctl. With --as warden the call is
# made as the allmyram-warden user, the way the warden itself would make it.
sd_call() {
  local as=$1; shift
  local cmd=(busctl call org.freedesktop.systemd1 /org/freedesktop/systemd1 org.freedesktop.systemd1.Manager "$@")
  if [[ $as == warden ]]; then
    setpriv --reuid=allmyram-warden --regid=allmyram-warden --init-groups "${cmd[@]}"
  else
    "${cmd[@]}"
  fi
}

cmd_up() {
  local runsc_flag=1
  [[ ${1:-} == --no-runsc-flag ]] && runsc_flag=0
  mkdir -p "$out" "$state"
  chown "$user:" "$out"
  date '+%m/%d/%Y %H:%M:%S' > "$out/up.time"
  say "stopping allmyram-runner (no real job while the configs change)"
  systemctl stop allmyram-runner
  say "writing $slice_file"
  cat > "$slice_file" <<'EOF'
# Experiment 32: the slice holding every job's slice. Its name puts it under
# allmyram.slice (systemd nests slices by the dashes in their names).
[Unit]
Description=allmyram: the jobs, one slice each
EOF
  say "containerd: SystemdCgroup = true for runc"
  if ! grep -q 'SystemdCgroup' "$ctd_conf"; then
    sed -i "/Root = '\/run\/allmyram\/containerd\/runc'/a\\        SystemdCgroup = true" "$ctd_conf"
  fi
  grep -n -B2 'SystemdCgroup' "$ctd_conf"
  sed -i '/systemd-cgroup/d' "$runsc_conf"
  if [[ $runsc_flag == 1 ]]; then
    say "runsc.toml: systemd-cgroup = \"true\""
    echo '  systemd-cgroup = "true"' >> "$runsc_conf"
  else
    say "runsc.toml: no systemd-cgroup (runsc's own detection of a slice:prefix:name path)"
  fi
  sed -n '/\[runsc_config\]/,$p' "$runsc_conf" | grep -v '^ *#'
  systemctl daemon-reload
  say "restarting allmyram-containerd"
  systemctl restart allmyram-containerd
  systemctl is-active allmyram-containerd allmyram-warden allmyram-egress allmyram-runner || true
  systemctl status --no-pager "$jobs_slice" | head -5 || true
}

cmd_polkit() {
  case ${1:-} in
    on)
      # systemd asks polkit for org.freedesktop.systemd1.manage-units with the
      # details "unit" and "verb" (src/core/dbus-util.c,
      # bus_verify_manage_units_async_impl, v262).
      cat > "$rule_file" <<'EOF'
// Experiment 32: the warden may start and stop its jobs' slices, and nothing else.
polkit.addRule(function(action, subject) {
  if (action.id == "org.freedesktop.systemd1.manage-units" &&
      subject.user == "allmyram-warden" &&
      /^allmyram-jobs-r_[0-9a-f]{16}\.slice$/.test(action.lookup("unit")) &&
      (action.lookup("verb") == "start" || action.lookup("verb") == "stop")) {
    return polkit.Result.YES;
  }
});
EOF
      chmod 0644 "$rule_file"
      echo "wrote $rule_file" ;;
    off) rm -f "$rule_file"; echo "removed $rule_file" ;;
    probe)
      # Names the rule must refuse; each must fail with "Access denied".
      local n
      for n in allmyram-jobs-evil.slice allmyram-jobs-r_0123456789abcdef0.slice system-x.slice; do
        echo "-- start $n as warden"
        sd_call warden StartTransientUnit 'ssa(sv)a(sa(sv))' "$n" fail 0 0 2>&1 || true
      done
      echo "-- stop allmyram-jobs.slice as warden"
      sd_call warden StopUnit ss allmyram-jobs.slice fail 2>&1 || true ;;
    *) die "polkit on|off|probe" ;;
  esac
}

# pod NAME: a job's slice and its gVisor pod, as the warden would make them.
cmd_pod() {
  local name=${1:-}; check_name "$name"; shift
  local as=root mem=268435456 cpu=500 pids=128 cmdline='sleep 3600' runtime=runsc
  while [[ $# -gt 0 ]]; do
    case $1 in
      --as) as=$2; shift 2 ;;
      --mem) mem=$2; shift 2 ;;
      --cpu-millis) cpu=$2; shift 2 ;;
      --pids) pids=$2; shift 2 ;;
      --cmd) cmdline=$2; shift 2 ;;
      --runtime) runtime=$2; shift 2 ;;
      *) die "pod: unknown option $1" ;;
    esac
  done
  [[ -e $state/$name.env ]] && die "pod $name exists; rm it first"
  crictl pull "$image" >/dev/null || die "pull $image failed"
  mkdir -p "$state/$name"
  local hex rid slice
  hex=$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')
  rid=r-$hex
  # A dash in a slice's name nests it, so the run ID's dash becomes '_', as
  # the kubelet does for pod UIDs (escapeSystemdCgroupName).
  slice=allmyram-jobs-r_$hex.slice
  say "$name: $rid in $slice (memory $mem, cpu ${cpu}m, pids $pids), slice made as $as"
  # CPUWeight 0 is "idle" (cpu.idle=1); CPUQuotaPerSecUSec is CPU time per
  # second, so cpu millis * 1000.
  sd_call "$as" StartTransientUnit 'ssa(sv)a(sa(sv))' "$slice" fail 6 \
    Description s "allmyram job $rid" \
    MemoryMax t "$mem" MemorySwapMax t 0 \
    CPUQuotaPerSecUSec t $((cpu * 1000)) CPUWeight t 0 \
    TasksMax t "$pids" 0 || die "StartTransientUnit $slice as $as failed"
  printf 'rid=%s\nslice=%s\n' "$rid" "$slice" > "$state/$name.env"
  # StartTransientUnit returns once the job is queued; wait for the slice.
  for _ in $(seq 50); do systemctl is-active -q "$slice" && break; sleep 0.1; done
  systemctl is-active "$slice" || die "$slice did not become active"
  cat > "$state/$name/pod.json" <<EOF
{"metadata": {"name": "$rid", "uid": "$rid", "namespace": "allmyram-spike", "attempt": 0},
 "hostname": "$rid", "log_directory": "$state/$name/logs",
 "labels": {"allmyram-spike": "$name"},
 "linux": {"cgroup_parent": "$slice",
           "security_context": {"namespace_options": {"network": 0, "pid": 0, "ipc": 0}}}}
EOF
  # The command as a JSON string: backslashes, then double quotes, escaped.
  local cmd_json=${cmdline//\\/\\\\}
  cmd_json=${cmd_json//\"/\\\"}
  # Container limits too, to see where containerd and runsc put them.
  cat > "$state/$name/container.json" <<EOF
{"metadata": {"name": "main"}, "image": {"image": "$image"},
 "command": ["sh", "-c", "$cmd_json"], "log_path": "main.log",
 "labels": {"allmyram-spike": "$name"},
 "linux": {"resources": {"memory_limit_in_bytes": $mem, "cpu_period": 100000, "cpu_quota": $((cpu * 100))},
           "security_context": {"namespace_options": {"network": 0, "pid": 0, "ipc": 0}}}}
EOF
  mkdir -p "$state/$name/logs"
  local pod ctr
  pod=$(crictl runp --runtime "$runtime" "$state/$name/pod.json") || { echo "$pod"; journalctl -u allmyram-containerd --no-pager -n 30; die "runp failed"; }
  echo "pod $pod"
  printf 'pod=%s\n' "$pod" >> "$state/$name.env"
  ctr=$(crictl create "$pod" "$state/$name/container.json" "$state/$name/pod.json") || { echo "$ctr"; die "create failed"; }
  crictl start "$ctr" >/dev/null || die "start failed"
  printf 'ctr=%s\n' "$ctr" >> "$state/$name.env"
  crictl ps -a --pod "$pod"
}

load() {
  local name=${1:-}
  check_name "$name"
  [[ -e $state/$name.env ]] || die "no pod $name"
  # shellcheck disable=SC1090
  source "$state/$name.env"
}

# The cgroup directory of a unit, from systemd.
unit_cgroup() { echo "$cg$(systemctl show -p ControlGroup --value "$1")"; }

cmd_check() {
  load "${1:-}"
  local dir f pid
  dir=$(unit_cgroup "$slice")
  say "units"
  systemctl list-units --no-pager --all 'allmyram*' 'cri-containerd-*' | grep -v '^$' | head -30
  echo; systemctl status --no-pager "$slice" | head -12
  say "systemd-cgls /allmyram.slice"
  systemd-cgls --no-pager -l /allmyram.slice | cut -c1-150
  say "limits and usage on $dir"
  for f in memory.max memory.swap.max cpu.max cpu.idle cpu.weight pids.max memory.current memory.peak pids.current; do
    printf '  %-16s %s\n' "$f" "$(cat "$dir/$f" 2>&1)"
  done
  printf '  %-16s %s\n' cpu.stat "$(grep usage_usec "$dir/cpu.stat")"
  printf '  %-16s %s\n' memory.events "$(tr '\n' ' ' < "$dir/memory.events")"
  say "the cgroups under it"
  find "$dir" -mindepth 1 -type d | while read -r d; do
    printf '  %s\n    procs=%s memory.max=%s cpu.max=%s pids.max=%s memory.peak=%s\n' "${d#"$dir"/}" \
      "$(wc -l < "$d/cgroup.procs")" "$(cat "$d/memory.max" 2>/dev/null || echo -)" "$(cat "$d/cpu.max" 2>/dev/null || echo -)" \
      "$(cat "$d/pids.max" 2>/dev/null || echo -)" "$(cat "$d/memory.peak" 2>/dev/null || echo -)"
  done
  say "/proc/<pid>/cgroup of each process in it"
  for pid in $(find "$dir" -name cgroup.procs -exec cat {} + | sort -n); do
    printf '  %-8s %-18s %s\n' "$pid" "$(cat /proc/$pid/comm 2>/dev/null)" "$(cat /proc/$pid/cgroup 2>/dev/null)"
  done
  say "the shims and their cgroups"
  for pid in $(pgrep -f containerd-shim-runsc-v1 || true); do
    printf '  %-8s %s\n' "$pid" "$(cat /proc/$pid/cgroup)"
  done
  say "the warden's unit"
  systemd-cgls --no-pager /allmyram.slice/allmyram-warden.service | cut -c1-150
  printf '  subtree_control: %s\n' "$(cat $cg/allmyram.slice/allmyram-warden.service/cgroup.subtree_control)"
  say "crictl"
  crictl ps -a --pod "$pod"
  crictl stats -a 2>&1 | head -5 || true
  say "SELinux"
  # --input-logs: ausearch reads stdin when it is not a terminal.
  ausearch --input-logs -m AVC,USER_AVC,SELINUX_ERR -ts "$(cut -d' ' -f1 "$out/up.time")" "$(cut -d' ' -f2 "$out/up.time")" 2>&1 | tail -20 || true
}

# reload NAME: daemon-reload, then the job slice's limits again. systemd
# reapplies a unit's cgroup settings on reload; a transient unit keeps its
# properties in /run/systemd/transient.
cmd_reload() {
  load "${1:-}"
  local dir f
  dir=$(unit_cgroup "$slice")
  systemctl daemon-reload
  for f in memory.max memory.swap.max cpu.max cpu.idle pids.max; do
    printf '  %-16s %s\n' "$f" "$(cat "$dir/$f" 2>&1)"
  done
}

cmd_rm() {
  load "${1:-}"
  local as=root
  [[ ${2:-} == --as ]] && as=${3:?}
  local dir
  dir=$(unit_cgroup "$slice")
  if [[ -n ${pod:-} ]]; then
    say "removing pod $pod ($rid)"
    crictl stopp "$pod" || true
    crictl rmp "$pod" || true
  fi
  echo "after rmp, under $dir: $(find "$dir" -mindepth 1 -type d 2>/dev/null | sed "s|$dir/||" | tr '\n' ' ')"
  say "stopping $slice as $as"
  sd_call "$as" StopUnit ss "$slice" fail || echo "StopUnit failed"
  for _ in $(seq 50); do systemctl is-active -q "$slice" || break; sleep 0.1; done
  echo "$slice: $(systemctl is-active "$slice" || true); cgroup dir: $( [[ -d $dir ]] && echo present || echo gone)"
  rm -rf "${state:?}/$1" "$state/$1.env"
}

cmd_restore() {
  say "spike pods"
  local p
  for p in $(crictl pods -q --label allmyram-spike 2>/dev/null || true); do
    crictl stopp "$p" || true; crictl rmp "$p" || true
  done
  say "spike slices"
  local u
  for u in $(systemctl list-units --no-legend --plain --all 'allmyram-jobs-r_*.slice' | awk '{print $1}'); do
    systemctl stop "$u"; echo "stopped $u"
  done
  systemctl stop "$jobs_slice" 2>/dev/null || true
  rm -f "$slice_file" "$rule_file"
  rm -rf "$state"
  systemctl daemon-reload
  systemctl reset-failed 'allmyram-jobs*' 2>/dev/null || true
  say "allmyram-warden install"
  "$warden_bin" install
  say "after install"
  systemctl is-active allmyram-containerd allmyram-egress allmyram-warden allmyram-runner || true
  grep -c SystemdCgroup "$ctd_conf" || true
  grep -c systemd-cgroup "$runsc_conf" || true
  systemctl list-units --no-legend --all 'allmyram-jobs*'
}

cmd=${1:-}
shift || true
need_root
case $cmd in
  up) cmd_up "$@" ;;
  polkit) cmd_polkit "$@" ;;
  pod) cmd_pod "$@" ;;
  check) cmd_check "$@" ;;
  reload) cmd_reload "$@" ;;
  rm) cmd_rm "$@" ;;
  restore) cmd_restore ;;
  *) sed -n '4,34p' "$0"; exit 2 ;;
esac
