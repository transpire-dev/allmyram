#!/usr/bin/env bash
# Compare ways of cloning a scratch pad, for experiment 26 (part C): cp -a
# --reflink=always against padclone (spike/padclone, otiai10/copy) at 1, 4
# and 16 workers. Also checks
# that the library's copy shares blocks (pool free space and bclonesaved
# after a ZFS commit) and that cargo treats a cloned target/ as up to date.
#
#   pad_clone_parallel.sh DIR PADCLONE CARGO_PROJECT [EXTRA_SOURCE...]
#
# DIR is a fresh directory on the filesystem under test (ZFS here: the pool
# counters are read with zpool). PADCLONE is the linux/amd64 padclone
# binary. CARGO_PROJECT is a Rust project; it is built with
# `cargo test --no-run` into DIR/target, which becomes the first source.
# EXTRA_SOURCEs (such as ~/.cache/go-build) are copied into DIR first.
# Prints one line per measurement; times are wall-clock seconds.
set -euo pipefail

[[ $# -ge 3 ]] || { sed -n '2,16p' "$0" | sed 's/^# \{0,1\}//'; exit 2; }
dir=$1 padclone=$2 project=$3
shift 3
mkdir -p "$dir"
pool=$(findmnt -no SOURCE --target "$dir" | cut -d/ -f1)

secs() { local t0; t0=$(date +%s.%N); "$@" >/dev/null; awk -v a="$t0" -v b="$(date +%s.%N)" 'BEGIN { printf "%.3f", b - a }'; }
counter() { zpool get -Hp -o value "$1" "$pool"; }
settle() { sync -f "$dir"; sleep 10; }

echo "== build $project"
t=$(secs bash -c "cd '$project' && cargo test --no-run --quiet --target-dir '$dir/target'")
echo "cargo_cold_build_s=$t"

sources=("$dir/target")
for s in "$@"; do
  cp -a "$s" "$dir/$(basename "$s")"
  sources+=("$dir/$(basename "$s")")
done

for src in "${sources[@]}"; do
  n=$(find "$src" | wc -l)
  size=$(du -sb --apparent-size "$src" | cut -f1)
  echo "== $(basename "$src"): $n entries, $size bytes"
  for run in 1 2 3; do
    for how in cp 1 4 16; do
      out="$dir/clone"
      rm -rf "$out"
      case $how in
        cp) t=$(secs cp -a --reflink=always "$src" "$out") ;;
        *) t=$(secs "$padclone" -workers "$how" "$src" "$out") ;;
      esac
      echo "run=$run how=\"$how\" clone_s=$t"
    done
  done
  rm -rf "$dir/clone"
done

echo "== does the library's copy share blocks?"
settle
f0=$(counter free) s0=$(counter bclonesaved)
"$padclone" -workers 16 "$dir/target" "$dir/clone" >/dev/null
settle
f1=$(counter free) s1=$(counter bclonesaved)
echo "lib copy of target: pool_free_drop=$((f0 - f1)) bclonesaved_rise=$((s1 - s0)) apparent=$(du -sb --apparent-size "$dir/target" | cut -f1)"

echo "== is a cloned target up to date for cargo?"
# A pad is mounted at the same path every run, so the clone takes the
# original's place.
rm -rf "$dir/clone"
mv "$dir/target" "$dir/original"
"$padclone" -workers 16 "$dir/original" "$dir/target" >/dev/null
out=$(cd "$project" && cargo test --no-run --target-dir "$dir/target" 2>&1)
echo "crates_recompiled=$(echo "$out" | grep -c Compiling || true)"
echo "$out" | tail -1
