#!/usr/bin/env bash
# Generates the fakeserve scenario JSON for HoardE2ETests (80+ runs and
# multi-screen output) so E2E tests exercise scrolling tables and long output
# without checking a large generated JSON blob into git.
set -euo pipefail

if [[ $# -ne 1 ]]; then
    echo "usage: $0 OUTPUT-JSON" >&2
    exit 2
fi

out=$1
mkdir -p "$(dirname "$out")"

health='{"time":"2026-12-15T14:07:00.250000000Z","verdict":"ok","problems":[],"runners":[{"name":"alpha","state":"up","last_heartbeat":"2026-12-15T14:06:50.000000000Z","age_seconds":10,"hoardable_bytes":44023414784,"active_runs":[],"host_cert":{"expires":"2027-01-14T00:00:00.000000000Z","days_left":29}}],"sink":{"name":"collector","asked":true,"answered":true,"day_key_busy":false,"host_cert":{"expires":"2027-01-14T00:00:00.000000000Z","days_left":29}},"laptop":{"day_key":{"expires":"2026-12-16T09:00:00.000000000Z","days_left":0},"client_cert":{"expires":"2026-12-16T09:00:00.000000000Z","days_left":0}}}'

runs='{"key":"k-long","run_id":"r-00000000000000a1","runner":"alpha","state":"ended","submitted":"2026-12-15T13:50:00.000000000Z","started":"2026-12-15T13:50:05.000000000Z","ended":"2026-12-15T14:01:05.000000000Z","duration_seconds":660,"peak_memory_bytes":1932735283,"submit":{"command":["cargo","build","--release"],"command_truncated":false,"repo_path":"/src/example","repo_key":"0123abcd","origin":"https://example.org/team/example.git","branch":"main","snapshot":"172afdaa","image":"rust:1","limits":{"memory_bytes":8589934592,"cpu_millis":4000,"pids":4096},"gpu":false,"client_version":"0.1.3"},"end":{"reason":"Completed","exit_code":0,"state":"Exited","from":"sink","detail_truncated":false,"usage":{"memory_peak_bytes":1932735283,"cpu_seconds":360}}}'
runs+=',{"key":"k-noreply","runner":"alpha","state":"no_reply","submitted":"2026-12-15T13:45:00.000000000Z","submit":{"command":["just","lint"],"command_truncated":false,"repo_path":"/src/example","repo_key":"0123abcd","origin":"https://example.org/team/example.git","branch":"main","snapshot":"172afdaa","image":"rust:1","limits":{"memory_bytes":8589934592,"cpu_millis":4000,"pids":4096},"gpu":false,"client_version":"0.1.3"}}'

for i in $(seq 0 79); do
    min=$(printf '%02d' $((i % 60)))
    hour=$(printf '%02d' $((12 - i / 60)))
    hex=$(printf '%04x' $((i + 1)))
    runs+=",{\"key\":\"k-pass-${i}\",\"run_id\":\"r-000000000000${hex}\",\"runner\":\"alpha\",\"state\":\"ended\",\"submitted\":\"2026-12-15T${hour}:${min}:00.000000000Z\",\"started\":\"2026-12-15T${hour}:${min}:02.000000000Z\",\"ended\":\"2026-12-15T${hour}:${min}:48.000000000Z\",\"duration_seconds\":46,\"peak_memory_bytes\":18874368,\"submit\":{\"command\":[\"sh\",\"-c\",\"echo run ${i}\"],\"command_truncated\":false,\"repo_path\":\"/src/repo\",\"repo_key\":\"0123abcd\",\"origin\":\"https://example.org/team/repo.git\",\"branch\":\"main\",\"snapshot\":\"abcdef01\",\"image\":\"alpine:3\",\"limits\":{\"memory_bytes\":4294967296,\"cpu_millis\":2000,\"pids\":1024},\"gpu\":false,\"client_version\":\"0.1.3\"},\"end\":{\"reason\":\"Completed\",\"exit_code\":0,\"state\":\"Exited\",\"from\":\"sink\",\"detail_truncated\":false}}"
done

runs_body="{\"runs\":[${runs}],\"sink\":{\"name\":\"collector\",\"asked\":true,\"answered\":true,\"day_key_busy\":false},\"ledger\":{\"files\":1,\"skipped_lines\":0,\"unread_files\":[]}}"

# What serve says of the sink in a list asked with sink=0, as Hoard asks
# each range's list first.
ledger_sink='{"name":"collector","asked":false,"answered":false,"day_key_busy":false,"skipped":"not asked (--no-sink)"}'
day_ledger_body="{\"runs\":[${runs}],\"sink\":${ledger_sink},\"ledger\":{\"files\":1,\"skipped_lines\":0,\"unread_files\":[]}}"

# The week's list, asked for with since=7d: the day's runs and one from days
# before.
older='{"key":"k-last-week","run_id":"r-00000000000000f1","runner":"alpha","state":"ended","submitted":"2026-12-10T09:00:00.000000000Z","started":"2026-12-10T09:00:02.000000000Z","ended":"2026-12-10T09:04:02.000000000Z","duration_seconds":240,"peak_memory_bytes":18874368,"submit":{"command":["just","release"],"command_truncated":false,"repo_path":"/src/repo","repo_key":"0123abcd","origin":"https://example.org/team/repo.git","branch":"main","snapshot":"abcdef00","image":"alpine:3","limits":{"memory_bytes":4294967296,"cpu_millis":2000,"pids":1024},"gpu":false,"client_version":"0.1.3"},"end":{"reason":"Completed","exit_code":0,"state":"Exited","from":"sink","detail_truncated":false}}'
week_body="{\"runs\":[${runs},${older}],\"sink\":{\"name\":\"collector\",\"asked\":true,\"answered\":true,\"day_key_busy\":false},\"ledger\":{\"files\":2,\"skipped_lines\":0,\"unread_files\":[]}}"
week_ledger_body="{\"runs\":[${runs},${older}],\"sink\":${ledger_sink},\"ledger\":{\"files\":2,\"skipped_lines\":0,\"unread_files\":[]}}"

# The month's list from the ledger alone, asked for with since=30d&sink=0;
# the same list with the sink comes two seconds later, with a run sent from
# elsewhere that only the sink knows, so the test sees the sink's answer.
# All runs are the month's, with the sink at once.
elsewhere='{"run_id":"r-00000000000000e9","runner":"alpha","state":"running","elsewhere":true,"live":{"seen":"2026-12-15T14:06:59.850000000Z","age_seconds":0.4,"memory_bytes":1048576,"cpu_seconds":12.5}}'
month_body="{\"runs\":[${elsewhere},${runs},${older}],\"sink\":{\"name\":\"collector\",\"asked\":true,\"answered\":true,\"day_key_busy\":false},\"ledger\":{\"files\":2,\"skipped_lines\":0,\"unread_files\":[]}}"
month_ledger_body="{\"runs\":[${runs},${older}],\"sink\":${ledger_sink},\"ledger\":{\"files\":2,\"skipped_lines\":0,\"unread_files\":[]}}"

output_b64=$(for i in $(seq 1 100); do printf '   Compiling crate-%d v0.1.%d\n' "$i" "$i"; done | base64 | tr -d '\n')
output_body="{\"frames\":[{\"stream\":\"stdout\",\"data\":\"${output_b64}\"}],\"more\":false,\"cursor\":\"\"}"

snapshot_event="{\"type\":\"snapshot\",\"time\":\"2026-12-15T14:07:00.250000000Z\",\"health\":${health}}"
snapshot_escaped=${snapshot_event//\\/\\\\}
snapshot_escaped=${snapshot_escaped//\"/\\\"}

cat > "$out" <<EOF
{
  "routes": {
    "GET /v1/hoard": {"status": 200, "body": ${health}},
    "GET /v1/runs?since=24h&sink=0": {"status": 200, "body": ${day_ledger_body}},
    "GET /v1/runs": {"status": 200, "body": ${runs_body}},
    "GET /v1/runs?since=7d&sink=0": {"status": 200, "body": ${week_ledger_body}},
    "GET /v1/runs?since=7d": {"status": 200, "body": ${week_body}},
    "GET /v1/runs?since=30d&sink=0": {"status": 200, "body": ${month_ledger_body}},
    "GET /v1/runs?since=30d": {"status": 200, "body": ${month_body}, "delay_ms": 2000},
    "GET /v1/runs?since=all&sink=0": {"status": 200, "body": ${month_ledger_body}},
    "GET /v1/runs?since=all": {"status": 200, "body": ${month_body}},
    "GET /v1/runs/k-long/output": {"status": 200, "body": ${output_body}}
  },
  "events": [
    "${snapshot_escaped}"
  ],
  "ping_interval_ms": 0
}
EOF
