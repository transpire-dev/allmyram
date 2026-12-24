#!/bin/bash
# Records what a native macOS job's memory looks like from inside the guest,
# to choose how the runner should measure a job's peak.
#
# Start it in the background from inside a job; it writes one block every
# INTERVAL seconds (default 2) to OUT, and goes on after the job's command
# exits, until the job's process group is killed or the VM goes:
#
#   bash spike/mac_job_memory_sample.sh "$ALLMYRAM_ARTIFACTS/memory-samples.txt" >/dev/null 2>&1 &
#
# Redirect its output as shown: a background process that keeps the job's
# output open keeps the run from ending after the job's command exits.
#
# Each block is a "== EPOCH pgid PGID" line, vm_stat's page counts, and one
# "pid ppid pgid rss_kb comm" line per process. Analyse the file afterwards
# with spike/mac_job_memory_report.py.
set -u
if [[ ${1:-} == --help || $# -lt 1 ]]; then
    sed -n '2,16p' "$0"; exit 0
fi
out=$1 interval=${INTERVAL:-2}
pgid=$(ps -o pgid= -p $$ | tr -d ' ')
while :; do
    {
        echo "== $(date +%s) pgid $pgid"
        vm_stat | sed -n '2,$p'
        ps -A -o pid=,ppid=,pgid=,rss=,comm=
    } >> "$out" 2>&1
    sleep "$interval"
done
