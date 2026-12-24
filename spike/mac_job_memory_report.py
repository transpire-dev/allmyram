#!/usr/bin/env python3
"""Compare ways of measuring a native macOS job's memory from inside the guest.

Reads the file spike/mac_job_memory_sample.sh wrote and prints, per sample and
at the peak, three sums:

  group   resident memory of the job's process group
  new     resident memory of every process that was not there in the first sample
  guest   the whole guest's memory in use (active + wired + compressor pages)

It also says when the 'new' sum settled and which late processes are largest.

Usage: mac_job_memory_report.py SAMPLES_FILE [--every N]
"""
import re
import sys


def main():
    if len(sys.argv) < 2 or sys.argv[1] in ("-h", "--help"):
        print(__doc__)
        return 0 if len(sys.argv) > 1 else 2
    every = int(sys.argv[3]) if len(sys.argv) > 3 and sys.argv[2] == "--every" else 5
    blocks, cur = [], None
    for line in open(sys.argv[1], errors="replace"):
        if line.startswith("== "):
            _, t, _, pgid = line.split()
            cur = {"t": int(t), "pgid": pgid, "vm": {}, "procs": []}
            blocks.append(cur)
        elif cur is None:
            continue
        elif m := re.match(r"(Pages [\w -]+|Pages occupied by compressor):\s+(\d+)\.", line):
            cur["vm"][m.group(1)] = int(m.group(2))
        else:
            p = line.split(None, 4)
            if len(p) == 5 and p[0].isdigit() and p[3].isdigit():
                cur["procs"].append((p[0], p[2], int(p[3]), p[4].strip()))
    if not blocks:
        print("no samples in", sys.argv[1], file=sys.stderr)
        return 1
    first = {pid for pid, *_ in blocks[0]["procs"]}
    gib = 2**30
    rows = []
    for b in blocks:
        group = sum(rss for _, pg, rss, _ in b["procs"] if pg == b["pgid"]) * 1024
        new = sum(rss for pid, _, rss, _ in b["procs"] if pid not in first) * 1024
        v = b["vm"]
        guest = (v.get("Pages active", 0) + v.get("Pages wired down", 0) + v.get("Pages occupied by compressor", 0)) * 16384
        rows.append((b["t"] - blocks[0]["t"], group, new, guest, b))
    print(f"{len(rows)} samples over {rows[-1][0]}s; {len(first)} processes in the first sample")
    print("   t   group     new   guest (GiB)")
    for r in rows[::every]:
        print(f"{r[0]:4d}  {r[1]/gib:6.2f}  {r[2]/gib:6.2f}  {r[3]/gib:6.2f}")
    for name, i in (("group", 1), ("new", 2), ("guest", 3)):
        top = max(rows, key=lambda r: r[i])
        print(f"peak {name}: {top[i]/gib:.2f} GiB at {top[0]}s")
    last = rows[-1][2]
    if last:
        settled = next(r[0] for r in rows if r[2] >= 0.9 * last)
        print(f"'new' reached 90% of its last value ({last/gib:.2f} GiB) at {settled}s")
    seen = {}
    for t, _, _, _, b in rows:
        for pid, _, rss, comm in b["procs"]:
            if pid not in first:
                first_t, peak, name = seen.get(pid, (t, 0, comm))
                seen[pid] = (first_t, max(peak, rss), name)
    print("processes that began after the first sample, largest first: began, peak, name")
    for first_t, peak, name in sorted(seen.values(), key=lambda v: -v[1])[:15]:
        print(f"  {first_t:4d}s  {peak/1024:7.1f} MiB  {name[-80:]}")
    print(f"  ({len(seen)} such processes in all)")
    top = max(rows, key=lambda r: r[2])[4]
    print("largest processes outside the job's group at the 'new' peak:")
    outside = sorted(((rss, comm) for pid, pg, rss, comm in top["procs"] if pg != top["pgid"] and pid not in first), reverse=True)
    for rss, comm in outside[:8]:
        print(f"  {rss/2**20:5.2f} GiB  {comm[-90:]}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
