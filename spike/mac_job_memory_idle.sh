#!/bin/bash
# A native macOS job that does nothing for SECONDS while recording what the
# guest's processes hold, to see what an idle job is charged and how long a
# fresh guest takes to settle.
#
#   allmyram run --runner NAME --target macos --time-limit 15m \
#       --artifacts-dir DIR -- /bin/bash spike/mac_job_memory_idle.sh 300
#
# The samples come back as the artifact memory-samples.txt; read them with
# spike/mac_job_memory_report.py.
set -eu
if [[ ${1:-} == --help || $# -lt 1 ]]; then
    sed -n '2,10p' "$0"; exit 0
fi
bash "$(dirname "$0")/mac_job_memory_sample.sh" "$ALLMYRAM_ARTIFACTS/memory-samples.txt" >/dev/null 2>&1 &
sampler=$!
sleep "$1"
kill "$sampler" 2>/dev/null || true
wait "$sampler" 2>/dev/null || true
uptime
