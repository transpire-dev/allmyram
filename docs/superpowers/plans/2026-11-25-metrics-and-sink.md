# Metrics and the Sink Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Every runner measures its jobs, its host and itself, holds the records in a small RAM buffer that spills to disk only when behind, and an `allmyram sink` that joins the hoard in its own role dials each runner and appends what they send to OTLP JSON-lines files.

**Architecture:** The warden reports each job cgroup's usage; the runner adds host readings from `/proc` and cgroup files, builds OTLP protobuf records directly from `go.opentelemetry.io/proto/otlp`, and keeps them in `internal/shipper`'s buffer. The sink dials the runner's telemetry port over tailcat; on that connection the runner is the HTTP/2 client and sends plain OTLP/HTTP `POST`s (`internal/otlplink`). The sink's role, its owner-signed record and the runner list it pulls from ride on join by invite and `sshsrv`.

**Tech Stack:** Go 1.27.1, `go.opentelemetry.io/proto/otlp` v1.11.1 (new), `google.golang.org/protobuf` (`proto`, `protojson`), `net/http` h2c (`Protocols.SetUnencryptedHTTP2`), `github.com/tailscale/tailcat` v0.7.0, `golang.org/x/crypto/ssh`, `github.com/google/renameio/v2`.

**Spec:** `docs/superpowers/specs/2026-11-24-metrics-and-sink-design.md`. Read it before any task; it holds the reasons this plan does not repeat. The join-by-invite spec and plan (`2026-11-23-join-by-invite-design.md`, `2026-11-24-join-by-invite.md`) describe the trust code Tasks 8, 11, 12 and 15 extend.

## Running tasks in parallel

Tasks come in waves. Every task in a wave depends only on earlier waves, and tasks in one wave touch disjoint files except where noted, so a wave's tasks can run at once, each in its own worktree branched from the wave's base, merged back (in task order) before the next wave starts. `just test` and `just vet` pass after each merge.

| Wave | Tasks | Notes |
|---|---|---|
| 1 | 1, 2, 3, 4, 5, 6, 7, 8 | Fully independent. Task 1 and Task 5 both touch `cmd/allmyram`, in different files (`runner_test.go` fakes vs `runner.go`). |
| 2 | 9, 10, 11 | 9 needs 3, 4, 7; 10 needs 1, 2, 3; 11 needs 8. 10 and 11 both edit `internal/runner`, in different files. |
| 3 | 12, 13 | 12 needs 8, 11; 13 needs 5, 9, 10, 11. Both edit `internal/runner` (`truststore.go` vs `runner.go`) and `cmd/allmyram` (`join.go` vs `runner.go`). |
| 4 | 14, 15 | 14 needs 5, 6, 7, 12; 15 needs 11, 12. Both add one `case` to `cmd/allmyram/main.go`'s dispatch: merge by hand. |
| 5 | 16 | Deploy files and the acceptance run on smaug. |

## Global Constraints

- Work in `/Users/gavin/Programing/allmyram/.claude/worktrees/metrics-design`, branch `wip/metrics-design` (per-task worktrees branch from it). Merge `main` in before Wave 3: other branches change `internal/trust`, `sshsrv` and `join`.
- Commit subjects are `subsystem: imperative summary` (e.g. `shipper: spill to two files past the RAM buffer`). Never `feat:`/`fix:`. Never `git add -A` without `git status` first. Push the branch after each commit.
- `CGO_ENABLED=0` everywhere. Linux-only readers live in `_linux.go` files with a stub for other systems that returns `errors.ErrUnsupported`.
- OTLP types: import only `go.opentelemetry.io/proto/otlp/{common,resource,logs,metrics}/v1`, never `collector/...` (those packages link grpc-gateway). A marshalled `LogsData`/`MetricsData` is byte-for-byte the matching `Export*ServiceRequest`, and two marshalled messages of one type concatenated parse as one message holding both: batches are built by concatenation, with no re-encoding.
- Constants, from the spec: heartbeat every 30 s; RAM buffer 1 MiB; spill when a record is unconfirmed 30 s after it was added; spill cap 64 MiB in two files; batch and request limit 4 MiB (`413` above); ZFS cache share 0.5 of `size − c_min`; telemetry port 4318; sink retention 30 days.
- Plan's own constants: owner reserve default **4 GiB** (runner config `owner_reserve`); job-output read positions checkpointed every 5 s and at run end; sink files rotate hourly (UTC); sink redial backoff 1 s doubling to 60 s; long-lived connection pings: `SendPingTimeout` 15 s, `PingTimeout` 15 s.
- Names: role `RoleSink = "sink"`; sink-record domain tag `"allmyram-sink-record-v1\x00"`; built-in runner command `sink-record`; sink command `runner-list`.
- Metric names (gauges unless marked *sum*, which are delta sums with `AggregationTemporality` DELTA): `allmyram.runner.uptime` (s), `allmyram.host.memory.pressure` and `allmyram.host.cpu.pressure` (PSI avg10, attribute `window`=`some`|`full`), `allmyram.host.memory.hoardable` (By), `allmyram.host.cpu.idle_cores`, `allmyram.host.memory.hoardable_gib_minutes` (*sum*), `allmyram.host.cpu.idle_core_minutes` (*sum*), `allmyram.runner.memory` (By), `allmyram.warden.memory` (By), `allmyram.shipper.ram` (By), `allmyram.shipper.spill` (By), `allmyram.shipper.oldest_age` (s), `allmyram.shipper.dropped` (*sum*), `allmyram.run.memory` (By, attribute `run_id`), `allmyram.run.cpu_time` (s, attribute `run_id`).
- Resource attributes on every record: `service.name` = `allmyram-runner`, `service.version`, `host.name` = runner name, `os.type`. The sink adds `allmyram.runner` = the name it dialed, overriding anything the runner sent.
- Log records: run end has `event.name` = `allmyram.run.end`; job output has attributes `run_id`, `stream`, `offset`, body a string when valid UTF-8, otherwise bytes.
- Files. Runner state dir: `sink-record`, `telemetry/spill.0`, `telemetry/spill.1`, `telemetry/positions.json`. Sink state dir: `host_key` (+`.pub`), `host-cert.pub`, `revocations`, `trust.json`, `tailcat-key.json` (server), `tailcat-client.json` (client), `runners.json`; all 0600. Laptop: `sink-record` beside `client.json`; `client.json` gains `sinks`.
- No compatibility with older binaries: one owner upgrades every member (Principles).
- Tests use real files in `t.TempDir()`, `/proc` and cgroup fixtures written by the test, real `Exporter`/`Collector`/`Store` over loopback TCP, and the in-process ssh agent from `internal/trust/trusttest`. No mocks of code under test. Test output stays clean. Linux cgroup behaviour is checked with `just test-smaug`.
- Out of scope: Mac readers (follow-up plan after Plan 2 merges), admission using hoardable memory (admission isn't built), the tracker UI, edits to the main design doc.

## Review Focus

1. **A job prints bytes that aren't UTF-8** (binary output, a truncated multi-byte character). Go's protobuf refuses to marshal an invalid UTF-8 `string`, so a naive record loses the batch. The body must become `bytes_value`. Test in Task 3 (`TestJobOutputInvalidUTF8UsesBytes`).
2. **The sink is away for hours while jobs run.** The disk never holds more than 64 MiB of spill, the oldest records go first and are counted, and the count reaches the next heartbeat. Test in Task 4 (`TestCapDropsOldestFile`).
3. **The runner restarts with spill files on disk and a job's output half sent.** Spill drains after the restart; job output resumes from the saved position with at most 5 s of repeats; a CRI log that has gone drops its position. Tests in Task 4 (`TestReopenDrainsLeftoverSpill`) and Task 9 (`TestJobOutputResumesFromPosition`, `TestJobOutputLogGoneDropsPosition`).
4. **The sink is retired or moved.** The runner refuses the old sink's connections at once, without a restart, and a "no sink" record deletes the spill files. Tests in Task 11 (`TestSinkRecordKeepsNewer`) and Task 13 (`TestNoSinkRecordClearsTelemetry`, `TestOnlySinkKeyAttaches`).
5. **The laptop's config is restored from an older backup.** Runners hold a newer sink record than the laptop; they keep it, and the laptop adopts it rather than pushing the old one. Test in Task 11 (`TestLaptopAdoptsNewerSinkRecord`).

---

## Wave 1

### Task 1: warden — each job's usage, through `Stop` too

**Files:**
- Modify: `internal/cgroup/cgroup_linux.go` (replace `Peak`), `internal/cgroup/cgroup_linux_test.go`
- Modify: `internal/warden/protocol.go`, `internal/warden/server.go` (`status` ~line 799, `doStop` line 709), `internal/warden/server_test.go`, `internal/warden/protocol_test.go`
- Modify: `internal/runner/runner.go:36` (`Backend.Stop`), `internal/runner/lifecycle.go` (`stopOnce`), `internal/selfcheck/selfcheck.go:33`, fakes in `internal/runner/runner_test.go:171` and `internal/client/client_test.go:99`

**Interfaces:**
- Produces:
  - `cgroup.Usage struct { MemoryPeak, MemoryCurrent, CPUUsec int64 }` and `func cgroup.ReadUsage(path string) (Usage, error)`: `memory.peak`, `memory.current`, and `usage_usec` from `cpu.stat`; a missing file leaves its field 0 with no error.
  - `warden.Usage struct { MemoryPeak, MemoryCurrent, CPUUsec int64 }` in `protocol.go` (cross-platform; the Mac runner imports it).
  - `StatusResponse` embeds `Usage` in place of its `MemoryPeak` field, so the JSON keys stay at the top level (`MemoryPeak`, `MemoryCurrent`, `CPUUsec`). `StopResponse { Usage; Error string }`.
  - `func (c Client) Stop(ctx context.Context, runID string) (Usage, error)`; `runner.Backend.Stop` and `selfcheck.Backend.Stop` take the same signature (selfcheck ignores the usage).

- [ ] **Step 1: Write the failing tests**

```go
func TestReadUsage(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "memory.peak", "1000\n")
	write(t, dir, "memory.current", "500\n")
	write(t, dir, "cpu.stat", "usage_usec 1234\nuser_usec 1000\nsystem_usec 234\n")
	u, err := ReadUsage(dir)
	if err != nil || u != (Usage{MemoryPeak: 1000, MemoryCurrent: 500, CPUUsec: 1234}) {
		t.Fatalf("ReadUsage = %+v, %v", u, err)
	}
}
func TestReadUsageMissingFiles(t *testing.T) // empty dir: Usage{} and nil error
```

In `internal/warden/server_test.go`, `TestStopReturnsFinalUsage`: with the fake cgroup root the existing tests use, write the three files under `<CgroupRoot>/<runID>`, call `Stop`, and assert the returned `Usage` matches and the cgroup directory is gone afterwards. `TestStopWithoutCgroup`: no cgroup directory gives `Usage{}` and no error. In `protocol_test.go`, `TestStatusJSONKeys`: marshalling a `StatusResponse` yields top-level `"MemoryPeak"`, `"MemoryCurrent"` and `"CPUUsec"`.

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/cgroup ./internal/warden`
Expected: FAIL (`ReadUsage` undefined; `Stop` returns one value).

- [ ] **Step 3: Implement**

`doStop` returns `(Usage, error)`: read `cgroup.ReadUsage` after `removePods` and before `cgroup.Remove`. `status` fills `resp.Usage` from `ReadUsage`. Update every `Stop` caller and fake. `stopOnce` returns the usage to its caller; Task 10 uses it, so here just pass it up and discard it at `stopSandbox`.

- [ ] **Step 4: Run the tests and the Linux integration test**

Run: `just test && just vet`, then `just test-smaug ./internal/warden`
Expected: PASS; the integration test's existing peak assertion still holds.

- [ ] **Step 5: Commit**: `warden: report each job's memory and CPU, and its final usage on Stop`

---

### Task 2: hostmetrics — Linux host readings and hoardable memory

**Files:**
- Create: `internal/hostmetrics/hostmetrics.go` (types, `Hoardable`, `IdleCores`), `internal/hostmetrics/read_linux.go`, `internal/hostmetrics/read_other.go`, `internal/hostmetrics/hostmetrics_test.go`, `internal/hostmetrics/read_linux_test.go`

**Interfaces:**
- Produces:
  - `type Paths struct { Proc, JobsCgroup, WardenCgroup string }` (`Proc` defaults to `/proc`; an empty cgroup path leaves its readings 0)
  - `type Pressure struct { SomeAvg10, FullAvg10 float64 }`
  - `type Sample struct { MemTotal, MemAvailable, ARCSize, ARCMin, JobsUnreclaimable, JobsCPUUsec, WardenMemory, SelfRSS int64; MemPressure, CPUPressure Pressure; CPUIdle, CPUTotal uint64; Cores int }`
  - `func Read(p Paths) (Sample, error)`: Linux reads `meminfo`, `spl/kstat/zfs/arcstats` (absent means no ZFS: zeros), `pressure/memory`, `pressure/cpu`, `stat` (aggregate `cpu` line; idle is `idle + iowait`; `Cores` counts `cpuN` lines), `self/status` (`VmRSS`), `<JobsCgroup>/memory.stat` (`anon + shmem + kernel + sock`), `<JobsCgroup>/cpu.stat` (`usage_usec`), `<WardenCgroup>/memory.current`. Other systems return `errors.ErrUnsupported`.
  - `func Hoardable(s Sample, reserve int64, arcShare float64) int64`
  - `func IdleCores(prev, cur Sample, elapsed time.Duration) float64`

- [ ] **Step 1: Write the failing tests**

```go
func TestHoardableCountsUnreclaimableJobMemoryOnce(t *testing.T) {
	// The spec review's case: 64 GiB host, 8 GiB reserve, a job holding 4 GiB
	// of anon memory and 24 GiB of clean page cache. MemAvailable already
	// counts the cache, so hoardable is 52 + 4 - 8 = 48 GiB, never 72.
	s := Sample{MemTotal: 64 * gib, MemAvailable: 52 * gib, JobsUnreclaimable: 4 * gib}
	if got := Hoardable(s, 8*gib, 0.5); got != 48*gib {
		t.Fatalf("Hoardable = %d GiB, want 48", got/gib)
	}
}
func TestHoardableARCAboveFloorOnly(t *testing.T)   // ARCSize 10 GiB, ARCMin 2 GiB, share 0.5 adds 4 GiB; ARCSize < ARCMin adds 0
func TestHoardableClampedToTotalMinusReserve(t *testing.T) // huge ARC: result == MemTotal - reserve
func TestHoardableNeverNegative(t *testing.T)       // MemAvailable < reserve: 0
func TestIdleCores(t *testing.T) {
	// 8 cores, half the jiffies idle, jobs used 2 cores' worth of CPU time.
	prev := Sample{CPUIdle: 1000, CPUTotal: 2000, Cores: 8, JobsCPUUsec: 0}
	cur := Sample{CPUIdle: 1500, CPUTotal: 3000, Cores: 8, JobsCPUUsec: 20_000_000}
	if got := IdleCores(prev, cur, 10*time.Second); math.Abs(got-6) > 1e-9 {
		t.Fatalf("IdleCores = %v, want 6 (4 idle + 2 ours)", got)
	}
}
```

`read_linux_test.go`, `TestReadFixture`: write a fake `proc` tree and cgroup directories (real `meminfo`, `arcstats` and PSI lines copied from smaug's format) and assert every `Sample` field. `TestReadWithoutZFS`: no `arcstats` gives zero ARC fields and no error.

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/hostmetrics`
Expected: FAIL (package doesn't exist).

- [ ] **Step 3: Implement**

`Hoardable` = `min(MemAvailable + arcShare·max(0, ARCSize−ARCMin) + JobsUnreclaimable − reserve, MemTotal − reserve)`, floored at 0. `IdleCores` = `Cores · Δidle/Δtotal + ΔJobsCPUUsec / elapsed` (both 0 when `Δtotal` is 0). `meminfo` values are kB.

- [ ] **Step 4: Run the tests**

Run: `just test && just vet`
Expected: PASS.

- [ ] **Step 5: Commit**: `hostmetrics: read Linux memory, pressure and CPU, and compute hoardable memory`

---

### Task 3: telemetry — OTLP records

**Files:**
- Modify: `go.mod`, `go.sum` (add `go.opentelemetry.io/proto/otlp v1.11.1`)
- Create: `internal/telemetry/records.go`, `internal/telemetry/records_test.go`

**Interfaces:**
- Produces:
  - `type Resource struct { Runner, Version, Platform string }`
  - `type ShipperStats struct { RAMBytes, SpillBytes int64; OldestAge time.Duration; Dropped int64 }`
  - `type RunGauge struct { RunID string; Memory int64; CPU time.Duration }`
  - `type Heartbeat struct { At, PrevAt time.Time; Uptime time.Duration; MemPressureSome, MemPressureFull, CPUPressureSome float64; Hoardable int64; IdleCores, HoardableGiBMinutes, IdleCoreMinutes float64; RunnerMemory, WardenMemory int64; Shipper ShipperStats; Runs []RunGauge }`
  - `type RunEnd struct { RunID, Reason string; ExitCode int; Created, Finished time.Time; MemoryPeak, MemoryLimit int64; UsedGiBMinutes, ReservedGiBMinutes, CoreMinutes float64 }`
  - `func HeartbeatMetrics(r Resource, h Heartbeat) []byte` (a marshalled `MetricsData`; delta sums run from `PrevAt` to `At`)
  - `func RunEndLog(r Resource, e RunEnd) []byte` (a marshalled `LogsData`, attributes named after the fields in snake_case)
  - `func JobOutputLog(r Resource, runID string, f crilog.Frame, at time.Time) []byte`
  - `func RunnerLog(r Resource, rec slog.Record) []byte` (severity from the slog level, attributes from the record)

- [ ] **Step 1: Write the failing tests**

Each test unmarshals the bytes into the `logs/v1` or `metrics/v1` type and checks it.

```go
func TestJobOutputInvalidUTF8UsesBytes(t *testing.T) {
	b := JobOutputLog(res, "r-0123456789abcdef", crilog.Frame{Stream: "stdout", Offset: 7, Data: []byte{0xff, 'h', 'i'}}, now)
	var ld logspb.LogsData
	must(t, proto.Unmarshal(b, &ld))
	body := ld.ResourceLogs[0].ScopeLogs[0].LogRecords[0].Body
	if got := body.GetBytesValue(); !bytes.Equal(got, []byte{0xff, 'h', 'i'}) {
		t.Fatalf("body = %v, want bytes", body)
	}
}
func TestJobOutputUTF8UsesString(t *testing.T)       // "hello\n" lands in StringValue; attributes run_id, stream, offset
func TestHeartbeatNamesAndValues(t *testing.T)       // every metric name in Global Constraints is present once; hoardable value and units match; the two *_minutes and dropped are Sum with DELTA temporality, StartTimeUnixNano == PrevAt
func TestHeartbeatRunGauges(t *testing.T)            // two runs give two data points each for allmyram.run.memory / cpu_time, labelled run_id
func TestRunEndLog(t *testing.T)                     // event.name == "allmyram.run.end", every RunEnd field present as an attribute
func TestResourceAttributes(t *testing.T)            // service.name, service.version, host.name, os.type on every record kind
func TestConcatenatedRecordsParseAsOne(t *testing.T) {
	b := append(RunEndLog(res, e1), RunEndLog(res, e2)...)
	var ld logspb.LogsData
	must(t, proto.Unmarshal(b, &ld))
	if len(ld.ResourceLogs) != 2 {
		t.Fatalf("got %d ResourceLogs, want 2: batches are built by concatenation", len(ld.ResourceLogs))
	}
}
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/telemetry`
Expected: FAIL (package doesn't exist).

- [ ] **Step 3: Implement**

Build the messages directly; no OpenTelemetry SDK. One `ResourceLogs`/`ResourceMetrics` per call, with scope name `allmyram`.

- [ ] **Step 4: Run the tests**

Run: `just test && just vet && go mod tidy && git diff --exit-code go.mod`
Expected: PASS, and `go.mod` lists no `grpc-gateway`.

- [ ] **Step 5: Commit**: `telemetry: build heartbeat, run-end and log records as OTLP`

---

### Task 4: shipper — the RAM buffer and its two spill files

**Files:**
- Create: `internal/shipper/buffer.go`, `internal/shipper/buffer_test.go`

**Interfaces:**
- Produces:
  - `type Kind uint8` with `const ( Logs Kind = 1; Metrics Kind = 2 )` and `func (k Kind) Path() string` (`"logs"`, `"metrics"`)
  - `type BufferOptions struct { Dir string; RAMBytes int64; SpillAfter time.Duration; SpillCap int64; Now func() time.Time }` (defaults 1 MiB, 30 s, 64 MiB, `time.Now`)
  - `func OpenBuffer(o BufferOptions) (*Buffer, error)`: creates `Dir`; spill files left by a previous process are loaded, oldest first, as records to send.
  - `func (b *Buffer) Add(k Kind, rec []byte)`
  - `type Batch struct { Kind Kind; Body []byte }` (plus unexported bookkeeping)
  - `func (b *Buffer) Next(maxBytes int) (Batch, bool)`: the oldest run of same-kind records, concatenated, at most `maxBytes` (one larger record goes alone). It removes nothing. One batch is outstanding at a time.
  - `func (b *Buffer) Confirm(Batch)`: removes the batch's records (also used to discard a rejected batch).
  - `func (b *Buffer) Ready() <-chan struct{}`: receives after an `Add`.
  - `type Stats struct { RAMBytes, SpillBytes int64; OldestAge time.Duration; Dropped int64 }` and `func (b *Buffer) Stats() Stats` (`Dropped` is the count since the last `TakeDropped`; Task 13 converts it to `telemetry.ShipperStats`, so this task doesn't import Task 3's package) and `func (b *Buffer) TakeDropped() int64`
  - `func (b *Buffer) Clear() error`: drops everything and deletes both spill files.

- [ ] **Step 1: Write the failing tests**

```go
func TestCapDropsOldestFile(t *testing.T) {
	b := open(t, BufferOptions{RAMBytes: 1 << 10, SpillCap: 8 << 10})
	for i := 0; i < 200; i++ { // 200 KiB, nothing confirmed
		b.Add(Logs, bytes.Repeat([]byte{byte(i)}, 1<<10))
	}
	if n := dirBytes(t, b.dir); n > 8<<10 {
		t.Fatalf("spill holds %d bytes, cap is 8 KiB", n)
	}
	if b.Stats().Dropped == 0 {
		t.Fatal("dropped records not counted")
	}
	first, _ := b.Next(1 << 20)
	if first.Body[0] < 150 { // only the newest survive
		t.Fatalf("oldest surviving record is #%d", first.Body[0])
	}
}
func TestRAMModeNoDisk(t *testing.T)            // small adds confirmed promptly: no file ever appears in Dir
func TestSpillOnSize(t *testing.T)              // passing RAMBytes writes spill.0; Next/Confirm still return records in order
func TestSpillOnAge(t *testing.T)               // fake clock: one record unconfirmed past SpillAfter triggers the spill
func TestSpillKeepsOrder(t *testing.T)          // records added before, during and after the spill come out in add order
func TestDrainWhileAdding(t *testing.T)         // confirming all of the draining file deletes it while adds continue to the other; both empty returns to RAM mode
func TestReopenDrainsLeftoverSpill(t *testing.T) // spill, then OpenBuffer on the same Dir yields the spilled records first
func TestNextGroupsByKind(t *testing.T)         // L L M L gives batches [L L], [M], [L]
func TestNextRespectsMaxBytes(t *testing.T)     // and a single oversized record is returned alone
func TestClearDeletesSpill(t *testing.T)
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/shipper`
Expected: FAIL (package doesn't exist).

- [ ] **Step 3: Implement**

A spilled record is `[kind byte][uvarint length][bytes]`, appended to `spill.0` or `spill.1`. The spill check runs on every `Add` and `Next`. The cap is kept per file: when the active file reaches `SpillCap/2` and the draining file still holds records, the draining file's records are dropped and counted, it is deleted, and the files swap. So the disk never holds more than `SpillCap`, and what goes is always the oldest. Files are written with plain appends; no fsync (Principles: anything can be interrupted).

- [ ] **Step 4: Run the tests**

Run: `just test && just vet`
Expected: PASS.

- [ ] **Step 5: Commit**: `shipper: keep telemetry in RAM and spill to two capped files when behind`

---

### Task 5: transport — the telemetry port

**Files:**
- Modify: `internal/transport/tailcat.go` (`Listen`, `Dial`), `internal/transport/tailcat_test.go`, `internal/transport/tailcat_integration_test.go`, `cmd/allmyram/runner.go:126` (call site only)

**Interfaces:**
- Produces:
  - `const TelemetryPort uint16 = 4318`
  - `type Listener struct { Addr tailcat.Addr }` (wraps the `*tailcat.Server`)
  - `func Listen(ctx context.Context, keyFile string, allowed []key.NodePublic, handlers map[uint16]func(net.Conn)) (*Listener, error)`: serves each port in `handlers` (each connection on its own goroutine); still refuses an empty allow list.
  - `func (l *Listener) AllowClient(k key.NodePublic)` (`tailcat.Server.AddAllowedClient`)
  - `func DialPort(ctx context.Context, addr tailcat.Addr, port uint16, clientKeyPath string, logOut io.Writer) (net.Conn, error)`; `Dial` becomes `DialPort(..., SSHPort, ...)`.
  - `func PeerIs(c net.Conn, k key.NodePublic) bool`: the connection's remote IP is `NodeAddr(k)`.

- [ ] **Step 1: Write the failing tests**

`TestPeerIs` (unit): a `net.Conn` stub whose `RemoteAddr` is `NodeAddr(k1)` matches `k1` and not `k2`. Integration (tag `integration`, reaches DERP), `TestTelemetryPortServed`: `Listen` with handlers on `SSHPort` and `TelemetryPort`, each echoing a different greeting; `DialPort` to each gets its own greeting; a key added with `AllowClient` after start can then dial.

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/transport`, then `go test -tags integration -run TestTelemetryPortServed ./internal/transport`
Expected: FAIL.

- [ ] **Step 3: Implement**, and update `serveRunner` to pass `map[uint16]func(net.Conn){transport.SSHPort: ...}`.

- [ ] **Step 4: Run the tests**

Run: `just test && just vet && go test -tags integration ./internal/transport`
Expected: PASS.

- [ ] **Step 5: Commit**: `transport: serve more than one port and dial any of them`

---

### Task 6: sink — the OTLP JSON-lines store

**Files:**
- Create: `internal/sink/store.go`, `internal/sink/store_test.go`

**Interfaces:**
- Produces:
  - `var ErrMalformed = errors.New("sink: malformed OTLP body")`
  - `type StoreOptions struct { Dir string; Retention time.Duration; MaxBytes int64; Now func() time.Time }` (Retention default 30 days; MaxBytes 0 means no size budget)
  - `func OpenStore(o StoreOptions) (*Store, error)`
  - `func (s *Store) Append(runner, kind string, body []byte) error`: `kind` is `"logs"` or `"metrics"`; an unparseable body wraps `ErrMalformed`; a write failure is any other error. Sets the resource attribute `allmyram.runner` = `runner` on every resource, then writes one line of OTLP JSON to `<kind>-<YYYYMMDDTHH>.jsonl` (UTC hour).
  - `func (s *Store) Prune() error`: deletes files older than `Retention`, then the oldest files until the directory is within `MaxBytes`.

- [ ] **Step 1: Write the failing tests**

```go
func TestJSONFollowsOTLPRules(t *testing.T) {
	s := open(t)
	must(t, s.Append("smaug", "metrics", telemetry.HeartbeatMetrics(res, hb)))
	line := onlyLine(t, s.dir, "metrics-")
	for _, want := range []string{`"resourceMetrics"`, `"timeUnixNano"`, `"aggregationTemporality":1`} {
		if !strings.Contains(line, want) {
			t.Errorf("line lacks %s: %s", want, line)
		}
	}
}
func TestRunnerAttributeOverrides(t *testing.T)   // a body claiming allmyram.runner=other is stored as the dialed name
func TestAppendMalformed(t *testing.T)            // garbage body: errors.Is(err, ErrMalformed), nothing written
func TestRotatesHourly(t *testing.T)              // fake clock across an hour boundary: two files
func TestPruneRetention(t *testing.T)             // a file older than Retention is deleted, a newer one kept
func TestPruneMaxBytes(t *testing.T)              // oldest files go until the directory fits
func TestLogBytesBodyIsBase64(t *testing.T)       // a bytes_value body appears as base64 under "bytesValue"
```

(`telemetry` here is Task 3's package; if Wave 1 runs in parallel, build the test bodies with the `logs/v1`/`metrics/v1` types directly instead.)

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/sink`
Expected: FAIL.

- [ ] **Step 3: Implement**

`protojson.MarshalOptions{UseEnumNumbers: true}` gives OTLP's JSON: lowerCamelCase keys, integer enums, 64-bit integers as strings. Trace and span IDs (hex in OTLP JSON) are never set by runners; the tests check they stay absent.

- [ ] **Step 4: Run the tests**

Run: `just test && just vet`
Expected: PASS.

- [ ] **Step 5: Commit**: `sink: append OTLP batches as JSON lines, rotated and pruned`

---

### Task 7: otlplink — OTLP/HTTP on a connection the sink opened

**Files:**
- Create: `internal/otlplink/exporter.go`, `internal/otlplink/collector.go`, `internal/otlplink/link_test.go`

**Interfaces:**
- Produces, runner side:
  - `var ErrNotConnected = errors.New("otlplink: no sink connected")` and `var ErrMalformed = errors.New("otlplink: malformed OTLP body")`
  - `type RetryError struct { After time.Duration }` (for 429, 502, 503, 504; `After` from `Retry-After`, default 1 s) and `type RejectedError struct { Status int }` (any other non-200)
  - `func NewExporter() *Exporter`
  - `func (e *Exporter) Attach(c net.Conn)`: makes `c` the one connection the exporter sends on, closing the previous one.
  - `func (e *Exporter) Detach()`
  - `func (e *Exporter) Send(ctx context.Context, kind string, body []byte) error`: `POST /v1/<kind>`, `Content-Type: application/x-protobuf`; `nil` on 200. A transport failure detaches and returns `ErrNotConnected`.
- Produces, sink side:
  - `type Collector struct { Runner string; Dial func(ctx context.Context) (net.Conn, error); Handle func(runner, kind string, body []byte) error; MaxBody int64; Log *slog.Logger }` (`MaxBody` default 4 MiB)
  - `func (c *Collector) Run(ctx context.Context)`: dials, serves h2c on the connection until it breaks, redials with backoff 1 s doubling to 60 s, until `ctx` is done.
  - Handler: `POST /v1/logs` and `/v1/metrics` only (404 otherwise); `Content-Type` other than `application/x-protobuf` gives 415; a body over `MaxBody` gives 413; `Handle` returning an error that `errors.Is(err, otlplink.ErrMalformed)` gives 400 (Task 14's wiring maps `sink.ErrMalformed` to it), any other error 503; success gives 200 with an empty body.

- [ ] **Step 1: Write the failing tests**

All over loopback TCP: the test listens like a runner and hands each accepted connection to `Exporter.Attach`; the `Collector` dials that listener.

```go
func TestSendConfirmed(t *testing.T) {
	got := make(chan string, 1)
	exp := link(t, func(runner, kind string, body []byte) error { got <- runner + "/" + kind + "/" + string(body); return nil })
	if err := exp.Send(ctx, "metrics", []byte("x")); err != nil {
		t.Fatal(err)
	}
	if g := <-got; g != "smaug/metrics/x" {
		t.Fatalf("collector got %q", g)
	}
}
func TestSendBeforeConnect(t *testing.T)      // ErrNotConnected
func TestTooLarge(t *testing.T)               // body over MaxBody: *RejectedError{413}
func TestHandleBusyRetries(t *testing.T)      // Handle returns a write error: *RetryError
func TestMalformedRejected(t *testing.T)      // *RejectedError{400}
func TestReconnectAfterBreak(t *testing.T)    // close the conn from the runner side: Send returns ErrNotConnected, then succeeds once the Collector redials
func TestAttachReplaces(t *testing.T)         // a second Attach closes the first connection and sends on the new one
func TestHTTP2(t *testing.T)                  // the collector's handler sees r.ProtoMajor == 2
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/otlplink`
Expected: FAIL.

- [ ] **Step 3: Implement**

Each `Attach` builds a fresh `http.Transport` with `Protocols` set to unencrypted HTTP/2 only, `HTTP2: &http.HTTP2Config{SendPingTimeout: 15 * time.Second, PingTimeout: 15 * time.Second}`, and a `DialContext` that returns the attached connection the first time and `ErrNotConnected` after; it closes the previous transport. The collector serves one `http.Server` (h2c only, `HTTP2Config.MaxReceiveBufferPerConnection` 4 MiB) over a `net.Listener` that yields the dialed connection once, then blocks until the server is closed. Use the standard library only; `x/net/http2`'s `NewClientConn` is deprecated.

- [ ] **Step 4: Run the tests**

Run: `just test && just vet`
Expected: PASS.

- [ ] **Step 5: Commit**: `otlplink: send OTLP/HTTP over a connection the collector dialed`

---

### Task 8: trust — the sink role and the sink record

**Files:**
- Modify: `internal/trust/daykey.go` (add `RoleSink` beside `RoleRunner` at line 105), `internal/trust/signed.go`, `internal/trust/signed_test.go`

**Interfaces:**
- Produces:
  - `const RoleSink Role = "sink"`
  - `const SinkRecordTag = "allmyram-sink-record-v1\x00"`
  - `type SinkRecord struct { Signed time.Time; NodeKey key.NodePublic; Sig *ssh.Signature }`: `NodeKey` zero means "no sink"; `Signed` has whole-second precision.
  - `func SignSinkRecord(owner ssh.Signer, signed time.Time, nodeKey key.NodePublic) (SinkRecord, error)`
  - `func (r SinkRecord) Verify(owner ssh.PublicKey) error`
  - `func (r SinkRecord) Marshal() []byte` and `func ParseSinkRecord(b []byte) (SinkRecord, error)`
  - `func (r SinkRecord) NewerThan(o SinkRecord) bool` (`Signed` strictly later)

- [ ] **Step 1: Write the failing tests**

```go
func TestSinkRecordRoundTrip(t *testing.T) {
	owner := p256Signer(t)
	k := key.NewNode().Public()
	r, err := SignSinkRecord(owner, time.Unix(1764000000, 0), k)
	must(t, err)
	p, err := ParseSinkRecord(r.Marshal())
	must(t, err)
	must(t, p.Verify(owner.PublicKey()))
	if p.NodeKey != k || !p.Signed.Equal(time.Unix(1764000000, 0)) {
		t.Fatalf("round trip changed the record: %+v", p)
	}
}
func TestNoSinkRecordRoundTrip(t *testing.T)          // zero NodeKey survives and verifies
func TestSinkRecordWrongOwner(t *testing.T)          // ErrBadSignature
func TestSinkRecordTamperedTime(t *testing.T)        // changing Signed after signing fails Verify
func TestSinkRecordTamperedKey(t *testing.T)
func TestSinkRecordNewerThan(t *testing.T)
func TestSinkCertNotARunner(t *testing.T)            // a host cert signed with RoleSink fails CheckHostCert expecting RoleRunner, and the reverse
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/trust`
Expected: FAIL.

- [ ] **Step 3: Implement**

The signed message is `SinkRecordTag + ssh.Marshal(struct{ Owner []byte; Signed uint64; NodeKey []byte }{owner.Marshal(), unix seconds, 32 raw key bytes or empty})`, signed and self-verified the way `sign` does (with `CheckOwnerKeyType`). `Marshal` is `ssh.Marshal(struct{ Signed uint64; NodeKey, Sig []byte })`.

- [ ] **Step 4: Run the tests**

Run: `just test && just vet`
Expected: PASS.

- [ ] **Step 5: Commit**: `trust: add the sink role and the owner-signed sink record`

---

## Wave 2

### Task 9: shipper — sending, and job output from the CRI logs

**Files:**
- Create: `internal/shipper/shipper.go`, `internal/shipper/joboutput.go`, `internal/shipper/shipper_test.go`

**Interfaces:**
- Consumes: Task 4's `Buffer`; Task 3's `JobOutputLog`, `Resource`; Task 7's `Exporter` (through `Sender`); `crilog.ReadFrames(ctx, criLog, from map[string]int64, follow func() bool, emit func(crilog.Frame) error) error`.
- Produces:
  - `type Sender interface { Send(ctx context.Context, kind string, body []byte) error }` (`*otlplink.Exporter` satisfies it)
  - `type Shipper struct { Buffer *Buffer; Sender Sender; Resource telemetry.Resource; PositionsFile string; Log *slog.Logger }`
  - `func (s *Shipper) Run(ctx context.Context)`: sends `Buffer.Next(4 MiB)` batches in order; `nil` confirms; `*RetryError` waits `After`; `ErrNotConnected` waits for `Buffer.Ready()` or 1 s; `*RejectedError` logs once and discards the batch. It also resumes job output for every run in the positions file whose log still exists.
  - `func (s *Shipper) FollowRun(ctx context.Context, runID, logPath string, active func() bool)`: tails the log from the saved position on its own goroutine, sending each frame (not buffered: the CRI log is the buffer) with the same retry rules, and stops once `active` is false and the end of the file is read. Positions are checkpointed every 5 s and when the run's output ends; a finished run's entry is removed. A log that is gone drops the entry.

- [ ] **Step 1: Write the failing tests**

Real chain: `Exporter` + `Collector` + `sink.Store` over loopback, as in Task 7's tests.

```go
func TestShipsBufferedRecordsToSink(t *testing.T)       // records added before the collector connects arrive after it does, in order, as lines in metrics-*.jsonl
func TestRejectedBatchDiscarded(t *testing.T)           // a 413 batch is dropped and the next one still goes
func TestJobOutputShipped(t *testing.T)                 // a CRI log fixture with F and P lines arrives as log records with the right run_id, stream and offset
func TestJobOutputResumesFromPosition(t *testing.T) {
	// Ship half, stop the shipper, start a new one on the same positions file:
	// the sink ends with every byte, and no frame earlier than the checkpoint
	// is sent twice.
}
func TestJobOutputLogGoneDropsPosition(t *testing.T)    // positions file names a run whose log was deleted: Run drops it without error
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/shipper`
Expected: FAIL.

- [ ] **Step 3: Implement.** `positions.json` is `map[runID]{LogPath string; From map[string]int64}`, written with `renameio`.

- [ ] **Step 4: Run the tests**

Run: `just test && just vet`
Expected: PASS.

- [ ] **Step 5: Commit**: `shipper: send buffered telemetry and job output to the sink`

---

### Task 10: runner — per-run usage, run-end records and the heartbeat

**Files:**
- Modify: `internal/runner/lifecycle.go` (`watch` 704, `endStep` 535, `endUnstarted` 470, `stopOnce` 585, `recordLogPath` 789), `internal/runner/runner.go` (`Config` fields), `internal/runner/lifecycle_test.go`
- Create: `internal/runner/usage.go`, `internal/telemetry/heartbeat.go`, `internal/telemetry/heartbeat_test.go`

**Interfaces:**
- Consumes: Task 1's `warden.Usage` and `Stop`; Task 2's `hostmetrics`; Task 3's types.
- Produces:
  - `runner.Config` gains `OwnerReserve int64` (`owner_reserve`, default 4 GiB), `ZFSCacheShare float64` (`zfs_cache_share`, default 0.5), `JobsCgroup` (`jobs_cgroup`), `WardenCgroup` (`warden_cgroup`), `HeartbeatInterval time.Duration` (`heartbeat_interval`, default 30 s), `TelemetrySpillCap int64` (`telemetry_spill_cap`, default 64 MiB).
  - `func (r *Runner) OnRunEnd(f func(telemetry.RunEnd))` and `func (r *Runner) OnLogPath(f func(runID, logPath string))`, set before `Reconcile`. `OnRunEnd` is called once per run, after its final `recordEnd`, never for egress probes or damaged records; `OnLogPath` is called the first time a run's log path is recorded.
  - `func (r *Runner) RunGauges() []telemetry.RunGauge`
  - `type HeartbeatSource struct { Read func() (hostmetrics.Sample, error); Runs func() []RunGauge; Shipper func() ShipperStats; Reserve int64; ARCShare float64; Started time.Time }` and `func (h *HeartbeatSource) Next(now time.Time) (Heartbeat, error)`

- [ ] **Step 1: Write the failing tests**

In `lifecycle_test.go`, using the existing `fakeBackend` (it stands in for the warden; the code under test is the runner):

```go
func TestUsedGiBMinutesFromPolls(t *testing.T)   // Status reports MemoryCurrent 1 GiB for 3 polls then exits; used GiB-minutes == 1 GiB × the polls' elapsed time / 1 min (within one poll)
func TestRunEndUsesStopUsage(t *testing.T)       // a cancelled run: Stop returns MemoryPeak 3 GiB, CPUUsec 120e6; RunEnd.MemoryPeak == 3 GiB, CoreMinutes == 2
func TestRunEndReserved(t *testing.T)            // limit 2 GiB, Created→Finished 30 s: ReservedGiBMinutes == 1
func TestNoRunEndForProbe(t *testing.T)
func TestRunEndForStartFailed(t *testing.T)      // reason StartFailed, zero usage
func TestOnLogPathOnce(t *testing.T)
```

In `heartbeat_test.go`:

```go
func TestHeartbeatIntegratesPreviousSample(t *testing.T) // samples of 10 GiB hoardable 30 s apart: HoardableGiBMinutes == 5 on the second heartbeat
func TestFirstHeartbeatHasNoMinutes(t *testing.T)
func TestHeartbeatUsesMonotonicElapsed(t *testing.T)     // wall clock jumps an hour between two readings with 30 s monotonic: 30 s counted
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/runner ./internal/telemetry`
Expected: FAIL.

- [ ] **Step 3: Implement**

Per run, keep the previous poll's `MemoryCurrent` and time; on each poll add `prevMemory/GiB × Δt/min` to used GiB-minutes, and keep the highest `MemoryPeak` and latest `CPUUsec`. A successful `Stop` merges its final usage. Reserved GiB-minutes = `Job.Limits.MemoryBytes/GiB × (Finished − Created)/min`; core-minutes = `CPUUsec / 60e6`. The heartbeat integrates the previous sample's hoardable memory and idle cores over the monotonic time since it (Linux's monotonic clock stops in suspend, so sleep isn't counted). `RunnerMemory` is `SelfRSS`.

- [ ] **Step 4: Run the tests**

Run: `just test && just vet`
Expected: PASS.

- [ ] **Step 5: Commit**: `runner: account each run's memory and CPU, and assemble heartbeats`

---

### Task 11: the sink record — from the laptop to every runner

**Files:**
- Modify: `internal/sshsrv/server.go` (`Config`, `Store` interface line 44, built-ins line 157), `internal/sshsrv/trust.go`, `internal/sshsrv/trust_test.go`, `internal/sshsrv/server_test.go:80` (`memStore`)
- Modify: `internal/runner/truststore.go` (`SinkRecordFile`, `FileStore.SaveSinkRecord`, `LoadSinkRecord`), `internal/runner/truststore_test.go`
- Modify: `internal/laptopdir/laptopdir.go` (file name constant, read/write), `internal/client/trust.go` (`exchangeTrust` line 73), `internal/client/trust_test.go`, `internal/client/client_test.go:302` (`recordingStore`)
- Modify: `internal/owner/manage.go`, `internal/owner/manage_test.go` (`savedTrust` at 176)

**Interfaces:**
- Consumes: Task 8's `SinkRecord`.
- Produces:
  - `sshsrv.Store` gains `SaveSinkRecord(trust.SinkRecord) error`.
  - `sshsrv.Config` gains `SinkRecord *trust.SinkRecord` (held at start, may be nil) and `OnSinkRecord func(trust.SinkRecord)` (called, holding the server's lock, when a newer record is accepted; must not block). The built-in `sink-record` is registered only when `OnSinkRecord` is non-nil.
  - `sink-record`: stdin is a marshalled record or empty (at most 64 KiB). A record that verifies under the owner and is newer than the held one is saved, held and passed to `OnSinkRecord`. Stdout is the held record, marshalled, or empty.
  - `runner.Config.SinkRecordFile()` = `<StateDir>/sink-record`; `func LoadSinkRecord(cfg Config) (*trust.SinkRecord, error)` (missing file: nil, nil; verified under `cfg.Owner`).
  - `laptopdir.SinkRecordFile = "sink-record"`; `func (d Dir) ReadSinkRecord(owner ssh.PublicKey) (*trust.SinkRecord, error)` and `func (d Dir) WriteSinkRecord(trust.SinkRecord) error`.
  - Client: after syncing revocations, `exchangeTrust` runs `sink-record` with the laptop's record (or empty). If the reply verifies and is newer than the laptop's, the laptop saves it. Exit status 127 (a member without the command, such as a sink) is skipped silently.
  - `func (l *Laptop) SetSink(ctx context.Context, nodeKey key.NodePublic) (PushReport, error)`: one owner signature (one Touch ID prompt) of a record signed now, saved, then pushed to every runner through `push` (manage.go:96). A zero key retires the sink.

- [ ] **Step 1: Write the failing tests**

```go
func TestSinkRecordKeepsNewer(t *testing.T)            // sshsrv: newer accepted, saved and passed to OnSinkRecord; older or equal ignored; the reply is always the held record
func TestSinkRecordOtherOwnerRefused(t *testing.T)     // exit status 1, nothing saved
func TestSinkRecordNotOfferedWithoutCallback(t *testing.T) // exit 127
func TestLoadSinkRecordMissing(t *testing.T)           // runner: nil, nil
func TestExchangeDeliversSinkRecord(t *testing.T)      // client against an in-process sshsrv: the runner ends up holding the laptop's record
func TestLaptopAdoptsNewerSinkRecord(t *testing.T)     // the runner holds a later record than the laptop: the laptop's file is replaced by the runner's, and the runner keeps its own
func TestSetSinkPushes(t *testing.T)                   // owner: SetSink with two runners reachable saves the record and reports both pushed
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/sshsrv ./internal/runner ./internal/client ./internal/owner`
Expected: FAIL.

- [ ] **Step 3: Implement**, with `FileStore` writing `sink-record` atomically at 0600 like `SaveRevocations`.

- [ ] **Step 4: Run the tests**

Run: `just test && just vet`
Expected: PASS.

- [ ] **Step 5: Commit**: `trust sync: deliver the owner-signed sink record to runners`

---

## Wave 3

### Task 12: join — a sink joins in its own role

**Files:**
- Modify: `internal/join/wire.go` (`runnerHelloBody` line 117), `internal/join/runner.go` (`RunnerParams` 23, `checkFinish` 224), `internal/join/laptop.go` (`Pending` 25, `RunLaptop` 87, bundle at 190), `internal/join/bundle.go` (`checkBundle` 76), tests in `internal/join`
- Modify: `internal/runner/truststore.go` (`TrustFile.ValidateSink`)
- Modify: `internal/sshsrv/server.go:164`, `internal/sshsrv/trust.go:160` (role from `Config.Role`)
- Modify: `internal/client/client.go` (`Options.SignHost` 78, `Load` 166, handshake 561), `cmd/allmyram/run.go:81`, `internal/owner/manage.go:277`
- Modify: `internal/laptopdir/laptopdir.go` (`SinkEntry`, `Config.Sinks`), `internal/owner/invite.go` (`InviteOptions`, hooks at 224–293)
- Modify: `cmd/allmyram/join.go` (`--sink`), `cmd/allmyram/owner.go` (`invite --sink`, wording), tests beside each

**Interfaces:**
- Consumes: Task 8's `RoleSink`; Task 11's `SetSink`.
- Produces:
  - `runnerHelloBody`, `RunnerParams` and `join.Pending` gain `Role trust.Role` and `ClientNodeKey key.NodePublic` (set for sinks: the sink's lasting client key, not the throwaway invite key; zero for runners).
  - `RunLaptop` refuses a hello whose `Role` differs from the invite's. A sink's bundle has an empty `EgressCheckTailnetPeer`; `checkBundle` uses `TrustFile.Validate` for runners and `TrustFile.ValidateSink` (no egress peer) for sinks; `checkFinish` checks the host cert with the hello's role.
  - `sshsrv.Config` gains `Role trust.Role` (required; `NewServer` errors when empty).
  - `client.Options.SignHost func(hostKey ssh.PublicKey, name string, role trust.Role) (*ssh.Certificate, error)`; `client.Load` finds `name` in `Runners` or `Sinks` and checks the host cert with that role.
  - `laptopdir.SinkEntry { Address string "address"; HostKey string "host_key"; ClientNodeKey string "client_node_key" }`, `Config.Sinks map[string]SinkEntry "sinks,omitempty"`. A name may be a runner or a sink, never both.
  - `owner.InviteOptions` gains `Role trust.Role` (default `RoleRunner`). Committing a sink writes `Sinks[name]` and calls `SetSink(ClientNodeKey)`.
  - `allmyram invite --sink`; `allmyram join --sink --name NAME --state-dir DIR`: creates the sink's `host_key` if missing, `tailcat-key.json` (via `transport.ServerAddress`) and `tailcat-client.json` (via `transport.ClientPublicKey`), runs the join with `RoleSink`, verifies the bundle with `join.VerifyBundle` and writes it as `DIR/trust.json` (0600) itself: a sink has no root install step.

- [ ] **Step 1: Write the failing tests**

```go
func TestSinkJoin(t *testing.T)                    // join package, both sides in process: Pending.Role == RoleSink, ClientNodeKey is the sink's lasting key, the host cert carries role sink
func TestRoleMismatchRefused(t *testing.T)         // a runner answering a --sink invite is refused, and nothing is written on either side
func TestSinkBundleNeedsNoEgressPeer(t *testing.T)
func TestRunnerBundleStillNeedsEgressPeer(t *testing.T)
func TestClientLoadsSinkWithSinkRole(t *testing.T) // client against an sshsrv with Role sink: connects; the same server with a runner cert entry is refused
func TestNameIsRunnerOrSink(t *testing.T)          // laptopdir: a sink named like an existing runner is refused at commit
func TestCommitSinkSignsRecord(t *testing.T)       // owner: committing a sink saves Sinks[name] and a sink record naming its client key
func TestJoinSinkWritesTrustFile(t *testing.T)     // cmd: --sink writes DIR/trust.json 0600 and the three key files
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/join ./internal/client ./internal/owner ./internal/laptopdir ./internal/sshsrv ./cmd/allmyram`
Expected: FAIL.

- [ ] **Step 3: Implement.** Every hard-coded `trust.RoleRunner` (the eight places in `owner/invite.go:282`, `owner/manage.go:277`, `cmd/allmyram/run.go:81`, `join/runner.go:235`, `sshsrv/server.go:164`, `sshsrv/trust.go:160`, `client/client.go:561`, plus the definition) takes the role from context. Laptop output says "sink" for sinks.

- [ ] **Step 4: Run the tests**

Run: `just test && just vet`
Expected: PASS, including the existing runner join tests unchanged.

- [ ] **Step 5: Commit**: `join: let a sink join the hoard in its own role`

---

### Task 13: runner — telemetry wired into the service

**Files:**
- Create: `cmd/allmyram/telemetry.go`, `cmd/allmyram/telemetry_test.go`
- Modify: `cmd/allmyram/runner.go` (`serveRunner`), `internal/runner/runner.go` (`LoadConfig` defaults)

**Interfaces:**
- Consumes: Tasks 4, 5, 7, 9, 10, 11.
- Produces:
  - `type runnerTelemetry struct` with `func startTelemetry(ctx context.Context, cfg runner.Config, r *runner.Runner, rec *trust.SinkRecord, version string) (*runnerTelemetry, error)`
  - `func (t *runnerTelemetry) SetListener(l *transport.Listener)`: called once `transport.Listen` returns, so `Apply` can allow a new sink's key.
  - `func (t *runnerTelemetry) Accept(c net.Conn)`: the telemetry port's handler; attaches `c` to the exporter only if a sink record with a non-zero key is held and `t.peerIs(c, key)` (default `transport.PeerIs`); otherwise closes `c`.
  - `func (t *runnerTelemetry) Apply(rec trust.SinkRecord)`: `sshsrv`'s `OnSinkRecord`. A new key is passed to `Listener.AllowClient` and detaches the old sink's connection; a zero key detaches, calls `Buffer.Clear` and stops collecting.
  - `func (t *runnerTelemetry) Handler(h slog.Handler) slog.Handler`: tees records at Info and above into the buffer as `RunnerLog` while a sink is set.
  - With no sink record, nothing is collected and the spill directory stays empty.

- [ ] **Step 1: Write the failing tests**

Using a real `Collector` and `sink.Store`, with `peerIs` replaced by a check on a loopback address (tailcat is exercised in Task 16):

```go
func TestNoSinkRecordCollectsNothing(t *testing.T)
func TestHeartbeatReachesSink(t *testing.T)        // HeartbeatInterval 50ms: a metrics line with allmyram.host.memory.hoardable arrives (hostmetrics.Read is Linux-only: on other systems the heartbeat carries runner and shipper metrics only)
func TestRunEndReachesSink(t *testing.T)
func TestOnlySinkKeyAttaches(t *testing.T)         // a connection from another peer is closed and nothing is sent on it
func TestNewSinkRecordSwitchesSink(t *testing.T)   // Apply with a new key: the old connection is closed, a connection from the new key attaches
func TestNoSinkRecordClearsTelemetry(t *testing.T) // Apply with a zero key: spill files deleted, collection stops
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./cmd/allmyram`
Expected: FAIL.

- [ ] **Step 3: Implement**, and in `serveRunner`: load the sink record (`runner.LoadSinkRecord`), start telemetry before `transport.Listen`, serve `TelemetryPort` with `Accept`, pass `OnSinkRecord: t.Apply` and `SinkRecord` to `sshsrv`, allow the held record's key, set `r.OnRunEnd` and `r.OnLogPath` (to `Shipper.FollowRun` with `active` reading the run record), and wrap `slog.Default()`'s handler.

- [ ] **Step 4: Run the tests**

Run: `just test && just vet`
Expected: PASS.

- [ ] **Step 5: Commit**: `runner: collect telemetry and serve it to the sink`

---

## Wave 4

### Task 14: `allmyram sink`

**Files:**
- Create: `cmd/allmyram/sink.go`, `cmd/allmyram/sink_test.go`, `internal/sink/runners.go`, `internal/sink/runners_test.go`
- Modify: `cmd/allmyram/main.go` (dispatch, usage)

**Interfaces:**
- Consumes: Tasks 5, 6, 7, 12.
- Produces:
  - `type RunnerEntry struct { Name string "name"; Address string "address" }`; `func LoadRunners(path string) ([]RunnerEntry, error)` (missing file: empty) and `func SaveRunners(path string, rs []RunnerEntry) error` (0600; addresses are secrets).
  - `type Pool struct { Dial func(ctx context.Context, addr tailcat.Addr) (net.Conn, error); Handle func(runner, kind string, body []byte) error; Log *slog.Logger }` and `func (p *Pool) Set(ctx context.Context, rs []RunnerEntry)`: one `Collector` per runner; runners not in `rs` have their collectors stopped and connections closed.
  - The `runner-list` command (sink `sshsrv` only): stdin is the JSON list (at most 64 KiB); every address must parse; it is saved, then `Pool.Set`. Stdout empty.
  - `allmyram sink --name NAME --state-dir DIR --dir DATA [--max-bytes N] [--retention 720h]`: loads `DIR/trust.json` (`ValidateSink`), `host_key`, `host-cert.pub` and `revocations` (through `runner.FileStore{Config: runner.Config{StateDir: DIR}}`), serves `sshsrv` with `Role: trust.RoleSink` on `SSHPort` to the laptop keys in `trust.json`, dials runners with `transport.DialPort(..., TelemetryPort, DIR/tailcat-client.json, ...)`, stores into `sink.Store`, and prunes hourly.

- [ ] **Step 1: Write the failing tests**

```go
func TestPoolSetStartsAndStops(t *testing.T)     // two loopback "runners"; Set with both: both connected; Set with one: the other's connection closes
func TestRunnerListApplied(t *testing.T)         // sshsrv in process with the runner-list command: the file is saved and the pool updated
func TestRunnerListBadAddressRefused(t *testing.T)
func TestSinkRefusesRunnerTrustFile(t *testing.T) // a trust.json with an egress peer still loads (ValidateSink ignores it); a missing owner key fails at start
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/sink ./cmd/allmyram`
Expected: FAIL.

- [ ] **Step 3: Implement.**

- [ ] **Step 4: Run the tests**

Run: `just test && just vet`
Expected: PASS.

- [ ] **Step 5: Commit**: `sink: add the allmyram sink command`

---

### Task 15: laptop — managing the sink

**Files:**
- Modify: `internal/owner/manage.go` (`Remove` 282, `Renew` 256), `internal/owner/info.go:110`, `internal/owner/init.go:152,166`, `internal/owner/invite.go` (after commit), tests beside each
- Modify: `cmd/allmyram/owner.go` (`remove`, `renew`, `info`, `invite`), `cmd/allmyram/main.go` (`sync-sink`)

**Interfaces:**
- Consumes: Tasks 11, 12, 14's `runner-list` command.
- Produces:
  - `func (l *Laptop) SyncSink(ctx context.Context) error`: connects to the sink in `client.json` (renewal and revocations happen in `exchangeTrust`), then runs `runner-list` with every runner's name and address. No sink: nil.
  - Joining or removing a runner calls `SyncSink` afterwards; a failure is a warning, never a failed join or remove.
  - After committing a sink, `allmyram invite` retries `SyncSink` every 5 s for up to 2 minutes (the sink service starts after `join` returns), then tells the owner to run `allmyram sync-sink`.
  - `allmyram remove SINK` calls `SetSink` with a zero key (one prompt), pushes it, then deletes the entry. `allmyram renew SINK` and `allmyram info` handle sinks; `init` with a new owner drops sinks as it drops runners.
  - `allmyram sync-sink` runs `SyncSink`.

- [ ] **Step 1: Write the failing tests**

```go
func TestSyncSinkPushesRunnerList(t *testing.T) // in-process sink sshsrv: it receives every runner in client.json
func TestRunnerJoinSyncsSink(t *testing.T)
func TestRemoveSinkRetires(t *testing.T)        // a zero-key record is signed and pushed to runners; Sinks no longer holds it
func TestSyncSinkFailureWarns(t *testing.T)     // sink unreachable: Remove of a runner still succeeds, with one warning
func TestInfoListsSinks(t *testing.T)
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/owner ./cmd/allmyram`
Expected: FAIL.

- [ ] **Step 3: Implement.**

- [ ] **Step 4: Run the tests**

Run: `just test && just vet`
Expected: PASS.

- [ ] **Step 5: Commit**: `owner: keep the sink's runner list and record current`

---

## Wave 5

### Task 16: deploy, and acceptance on smaug

**Files:**
- Modify: `deploy/linux/install.sh` (runner.json at ~line 435: add `"jobs_cgroup": "$service_cgroup/jobs"` and `"warden_cgroup": "$service_cgroup/warden"`), `deploy/linux/README.md`
- Create: `deploy/linux/allmyram-sink.service`, `docs/acceptance/metrics-and-sink.md`
- Modify: `zensical.toml` (nav entry for the acceptance page), `docs/index.md`

**Interfaces:**
- Consumes: everything above.
- Produces: a systemd unit running `allmyram sink --name %H --state-dir /var/lib/allmyram-sink/state --dir /var/lib/allmyram-sink/data --max-bytes 10737418240` as user `allmyram-sink` (`StateDirectory=allmyram-sink`, `ProtectSystem=strict`), with README steps: create the user, `allmyram join --sink` as that user, install the unit.

- [ ] **Step 1: Run the integration suites on smaug**

Run: `just test-smaug ./internal/warden`, `just test-smaug ./internal/cgroup`
Expected: PASS.

- [ ] **Step 2: Acceptance, recorded in `docs/acceptance/metrics-and-sink.md`** with the commands and what each showed:
  1. Reinstall smaug's runner from this branch; `runner.json` has both cgroup paths.
  2. `allmyram invite --sink` on the laptop; the sink joins on smaug as `allmyram-sink`; the invite reports the runner list synced.
  3. Run three jobs, one cancelled. `metrics-*.jsonl` has heartbeats every 30 s with a hoardable figure within 10% of `MemAvailable + ½·(ARC size − c_min) − reserve`; `logs-*.jsonl` has three run-end records, the cancelled one with a non-zero peak, and each job's output.
  4. Stop the sink for 3 minutes while a job prints: spill files appear under the runner's `telemetry/` and stay under 64 MiB; start the sink: they drain and are deleted; no output line is missing.
  5. `allmyram remove` the sink: the runner deletes its spill files and refuses telemetry connections.
  6. `ps -o rss` of the runner idle, before and after: record the shipper's cost against the spec's ~10 MiB.

- [ ] **Step 3: Build the docs and commit**

Run: `just docs-build`
Expected: no warnings.
Commit: `docs: record the metrics and sink acceptance run on smaug`
