#!/bin/sh
# The job `just test-race` runs on a runner: the unit tests under Go's race detector, COUNT passes, with DuckDB on the
# PATH so the sink's query tests run too. It is not for running by hand on a laptop; use `just test-race RUNNER`.
#
# Usage (inside the job, from the repo's root): sh scripts/race-job.sh COUNT [go test packages and flags...]
#
# Pass 1 is verbose into a file, so this can say which tests skipped themselves and why; the file is printed only when
# the pass fails. The other COUNT-1 passes run together, quiet: go test prints a failing test and a race report in full.
# Needs GOCACHE set (the build pad): DuckDB and the Go build directory are kept beside it, off /tmp, which is memory.
set -eu

count=$1
shift
[ "$#" -gt 0 ] || set -- ./...
: "${GOCACHE:?race-job: GOCACHE is not set; run this through just test-race}"

# The DuckDB the sink is tested with (docs/how-to/collect-telemetry-with-a-sink.md). Each download is checked.
duckdb_version=v2.0.1
case $(uname -m) in
    x86_64) arch=amd64 sum=b676268be4d39e4e41a904442c9796c9914e645cc085c7505f048f2c992b5eca ;;
    aarch64) arch=arm64 sum=84e37891fcc45c887e30220f51a4914995cd8174139e87f8efd311ac83c956a7 ;;
    *) echo "race-job: no DuckDB download for $(uname -m)" >&2; exit 2 ;;
esac
tools=$GOCACHE/tools/duckdb-$duckdb_version-$arch
if [ ! -x "$tools/duckdb" ]; then
    mkdir -p "$tools"
    curl -fsSL -o "$tools/duckdb.tar.gz" \
        "https://github.com/duckdb/duckdb/releases/download/$duckdb_version/duckdb-cli-linux-$arch.tar.gz"
    echo "$sum  $tools/duckdb.tar.gz" | sha256sum -c - >/dev/null
    tar -xzf "$tools/duckdb.tar.gz" -C "$tools" duckdb
    rm "$tools/duckdb.tar.gz"
fi
PATH=$tools:$PATH
export PATH

# go test builds in GOTMPDIR; the tests run without it, as their temp files need /tmp's real filesystem.
GOTMPDIR=$GOCACHE/tmp
export GOTMPDIR
rm -rf "$GOTMPDIR"
mkdir -p "$GOTMPDIR"
log=$GOCACHE/race-pass-1.log

echo "race-job: $(go version | cut -d' ' -f3), $(nproc) CPUs, $(duckdb --version | cut -d' ' -f1), $count pass(es) of: $*"
rc=0
go test -race -count=1 -v -exec "env -u GOTMPDIR" "$@" >"$log" 2>&1 || rc=$?
if [ "$rc" -ne 0 ]; then
    echo "race-job: pass 1 failed (exit $rc); its output, without the lines of passing tests:"
    grep -v -E '^(=== (RUN|PAUSE|CONT|NAME)|\s*--- PASS|PASS$)' "$log" || true
    exit "$rc"
fi
echo "race-job: pass 1: $(grep -c '^ok' "$log") packages ok, $(grep -c -E '^\s*--- PASS' "$log") tests passed, $(grep -c 'WARNING: DATA RACE' "$log" || true) races"
skips=$(grep -c -E '^\s*--- SKIP' "$log" || true)
echo "race-job: $skips tests skipped themselves:"
# go test -v prints a skip's reason on the line before its --- SKIP line.
grep -B1 -E '^\s*--- SKIP' "$log" | grep -v '^--$' | sed 's/^ */  /' || true

if [ "$count" -gt 1 ]; then
    echo "race-job: passes 2 to $count:"
    go test -race -count=$((count - 1)) -exec "env -u GOTMPDIR" "$@"
fi
