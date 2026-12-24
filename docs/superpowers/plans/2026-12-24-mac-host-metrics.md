# Host Metrics on a Mac Runner Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A Mac runner's heartbeat carries the Mac's memory, CPU and pressure level, so HOARDABLE and TOTAL fill in for Mac runners.

**Architecture:** `internal/hostmetrics` gains a macOS `Read` built from sysctls and two libSystem calls made without cgo. The heartbeat gains one metric, the Mac's pressure level, which travels to the sink and out through the same rows that carry Linux's pressure percentages.

**Tech Stack:** Go, `golang.org/x/sys/unix` (already a dependency), `github.com/ebitengine/purego` (new).

**Spec:** `docs/superpowers/specs/2026-12-24-mac-host-metrics-design.md`

## Global Constraints

- The macOS build stays `CGO_ENABLED=0`. Check with `CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build ./...` and `GOOS=linux go vet ./...`.
- `MemAvailable` on macOS is exactly `(vm.page_free_count + vm.page_speculative_count + vm.page_pageable_external_count) * hw.pagesize`.
- `kern.memorystatus_vm_pressure_level` maps 1 to normal, 2 to warn, 4 to critical. Any other value is an error from `Read`.
- `mach_host_self()` is called once per process and its port kept.
- A failed sysctl or Mach call makes `Read` return the error; the runner then sends a `NoHost` heartbeat as it does today. No reading is sent as zero in place of a failure.
- Linux behaviour does not change: its heartbeat sends the same metrics as before and never sends the level.
- A Mac heartbeat does not send `allmyram.host.memory.pressure` or `allmyram.host.cpu.pressure`: it has no stall percentages, and a zero would be a wrong answer.
- A Mac heartbeat does not send `allmyram.warden.memory` either: the warden runs inside the VM, so the host has no reading of it. Linux sends it as before.
- Where the design and the code differ, the code's existing meaning stands:
  - The design's "total memory" is `Sample.MemTotal`, which caps `Hoardable`. No heartbeat metric carries physical memory on Linux, and none is added for a Mac. The TOTAL column stays what the runner lends to jobs.
  - The design says `allmyram hoard` shows the level "in the place it shows a Linux runner's memory pressure". That place is the sink's rows (`memory_pressure_some` in the `runners` query and the follow stream); `hoard.RunnerHealth` and the hoard table carry no pressure for Linux, and gain none here.
- macOS can return the same CPU tick counters from `host_statistics` to two reads less than about a second apart (measured in Task 1: 9 of 15 reads repeated at 50 ms, 0 of 15 at 1 s). `hostmetrics.IdleCores` then finds no idle time and would report 0 idle cores. A heartbeat whose CPU ticks did not advance since the previous sample sends no `allmyram.host.cpu.idle_cores` point and adds nothing to `allmyram.host.cpu.idle_core_minutes`, on either platform; the sink's row then has `idle_cores` null, as it already is for a first heartbeat's missing reading.
- New metric: `allmyram.host.memory.pressure_level`, a gauge with unit `{level}` and integer value 1, 2 or 4, sent only when the host reports a level.
- New JSON field beside every `memory_pressure_some`: `memory_pressure_level`, a string `normal`, `warn` or `critical`, null when the heartbeat had none.
- The new metric is additive, so an older sink ignores it. Say so in the changelog entry under `## Unreleased`.
- Never edit a dated file under `docs/superpowers/specs/` or `docs/acceptance/`.
- Commit subjects are `subsystem: imperative summary`. Follow `.agents/skills/commit-messages/SKILL.md`, and `.agents/skills/writing-docs/SKILL.md` for docs.

## Review Focus

- A sysctl missing on some macOS version: `Read` returns an error naming the sysctl, and heartbeats go on without host numbers.
- A pressure level outside 1, 2, 4: an error naming the value, never a guess.
- CPU tick counters are 32-bit in `host_cpu_load_info` and wrap: `IdleCores` already drops a term whose counter went backwards; the reader must widen without sign extension.
- A Mac heartbeat reaching a sink row: `memory_pressure_some` is null and `memory_pressure_level` is set; for a Linux heartbeat the reverse.
- A long-running runner: the Mach host port count does not grow with heartbeats.

---

### Task 1: The macOS host reader

**Files:**
- Create: `internal/hostmetrics/read_darwin.go`, `internal/hostmetrics/read_darwin_test.go`
- Modify: `internal/hostmetrics/read_other.go` (build tag: neither linux nor darwin), `internal/hostmetrics/hostmetrics.go`, `internal/hostmetrics/hostmetrics_test.go`, `go.mod`, `go.sum`

**Interfaces:**
- Produces, in `hostmetrics.go` (all platforms):
  - `type PressureLevel int` with `PressureUnknown PressureLevel = 0`, `PressureNormal = 1`, `PressureWarn = 2`, `PressureCritical = 4`
  - `func (l PressureLevel) String() string` giving `""`, `"normal"`, `"warn"`, `"critical"`
  - `Sample.PressureLevel PressureLevel`, zero on Linux
- Produces, in `read_darwin.go`:
  - `func Read(Paths) (Sample, error)`, ignoring `Paths`
  - `func availableBytes(free, speculative, external, pageSize uint64) int64`
  - `func pressureLevel(raw uint32) (PressureLevel, error)`

- [ ] **Step 1: Write the failing tests** in `read_darwin_test.go` (file build-tagged darwin):

```go
func TestAvailableBytesCountsFreeSpeculativeAndFileBacked(t *testing.T) {
	if got := availableBytes(4574, 324, 295927, 16384); got != (4574+324+295927)*16384 {
		t.Fatalf("availableBytes = %d", got)
	}
}

func TestPressureLevelMapsTheKernelsValues(t *testing.T) {
	for raw, want := range map[uint32]PressureLevel{1: PressureNormal, 2: PressureWarn, 4: PressureCritical} {
		if got, err := pressureLevel(raw); err != nil || got != want {
			t.Errorf("pressureLevel(%d) = %v, %v", raw, got, err)
		}
	}
	for _, raw := range []uint32{0, 3, 8} {
		if _, err := pressureLevel(raw); err == nil || !strings.Contains(err.Error(), strconv.Itoa(int(raw))) {
			t.Errorf("pressureLevel(%d) error = %v, want one naming the value", raw, err)
		}
	}
}

func TestReadGivesPlausibleNumbersOnThisMac(t *testing.T) {
	s, err := Read(Paths{})
	if err != nil {
		t.Fatal(err)
	}
	if s.MemTotal < 1<<30 || s.MemAvailable <= 0 || s.MemAvailable > s.MemTotal {
		t.Errorf("memory: total %d available %d", s.MemTotal, s.MemAvailable)
	}
	if s.Cores != runtime.NumCPU() {
		t.Errorf("Cores = %d, want %d", s.Cores, runtime.NumCPU())
	}
	if s.CPUTotal == 0 || s.CPUIdle > s.CPUTotal {
		t.Errorf("cpu: idle %d total %d", s.CPUIdle, s.CPUTotal)
	}
	if s.SelfRSS < 1<<20 {
		t.Errorf("SelfRSS = %d", s.SelfRSS)
	}
	if s.PressureLevel.String() == "" {
		t.Errorf("PressureLevel = %d", s.PressureLevel)
	}
}

func TestReadKeepsOneHostPort(t *testing.T) {
	// 1,000 reads must not fail: a port right leaked per read would not
	// show here, so also compare hostPort() across calls.
	first := hostPort()
	for range 1000 {
		if _, err := Read(Paths{}); err != nil {
			t.Fatal(err)
		}
	}
	if hostPort() != first {
		t.Fatal("mach_host_self was called again")
	}
}

func TestIdleCoresMovesWithLoad(t *testing.T) {
	// Two reads 300 ms apart with every core spinning between them give
	// fewer idle cores than two reads 300 ms apart at rest would allow:
	// under half the core count.
}
```

  Write `TestIdleCoresMovesWithLoad` fully: spin `runtime.NumCPU()` goroutines for 300 ms between two `Read`s, compute `IdleCores(prev, cur, elapsed)`, and require it under half of `Cores`. In `hostmetrics_test.go` add a test of `PressureLevel.String()` for all four values.

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/hostmetrics/`
Expected: build failure, `availableBytes` undefined.

- [ ] **Step 3: Implement.** `go get github.com/ebitengine/purego@latest`. In `read_darwin.go`:
  - sysctls through `unix.SysctlUint64` / `unix.SysctlUint32`, wrapping each error with the sysctl's name;
  - `hostPort()` loads `mach_host_self` once with `sync.Once`;
  - `host_statistics(port, HOST_CPU_LOAD_INFO = 3, *[4]uint32, *count)` where the four counters are user, system, idle, nice in that order (`CPU_STATE_USER 0, SYSTEM 1, IDLE 2, NICE 3`); `CPUIdle` is the idle counter and `CPUTotal` the sum, each widened from `uint32` to `uint64`; a non-zero `kern_return_t` is an error naming it;
  - `proc_pid_rusage(getpid, RUSAGE_INFO_V2 = 2, *buf)` and read `ri_phys_footprint`, the `uint64` at byte offset 72 of `struct rusage_info_v2` (after the 16-byte uuid and seven `uint64` fields: user_time, system_time, pkg_idle_wkups, interrupt_wkups, pageins, wired_size, resident_size). Confirm the offset against `<sys/resource.h>` in the SDK (`xcrun --show-sdk-path`) before relying on it, and say in the report what you found;
  - gopsutil's `internal/common/common_darwin.go` (v4) is the reference for calling both through purego; do not depend on gopsutil.

- [ ] **Step 4: Run the tests and the cross builds**

Run: `go test -count=1 ./internal/hostmetrics/ && CGO_ENABLED=0 go build ./... && GOOS=linux go vet ./internal/hostmetrics/ ./cmd/...`
Expected: PASS, and both builds clean.

- [ ] **Step 5: Commit** as `hostmetrics: read a Mac's memory, CPU and pressure level`.

### Task 2: The pressure level in the heartbeat, the sink and the hoard

**Files:**
- Modify: `internal/telemetry/records.go`, `internal/telemetry/heartbeat.go` and their tests; `internal/sink/follow.go`, `deploy/linux/sink.sql` and their tests; `internal/sinkquery/sinkquery.go`, `internal/sinkquery/follow.go`; `internal/hoard/picture.go` and its test; `cmd/allmyram/telemetry_test.go` if it pins the heartbeat's metric list
- Docs: `docs/reference/sink-queries.md`, `docs/reference/linux-runner.md` (Heartbeat metrics), `docs/reference/mac-runner.md` (the "Host readings in heartbeats" item near line 165), `docs/reference/hoard-json.md` if it lists the runner row's fields, `CHANGELOG.md`

**Interfaces:**
- Consumes: `hostmetrics.PressureLevel`, `Sample.PressureLevel` from Task 1.
- Produces:
  - `telemetry.Heartbeat.PressureLevel hostmetrics.PressureLevel`
  - `sinkquery.Heartbeat.MemoryPressureLevel *string` and `sinkquery.Runner.MemoryPressureLevel *string`, both `json:"memory_pressure_level"`

- [ ] **Step 1: Write the failing tests.** In `internal/telemetry`:
  - a heartbeat with `PressureLevel: hostmetrics.PressureWarn` yields a metric named `allmyram.host.memory.pressure_level` with unit `{level}` and int value 2, and no metric named `allmyram.host.memory.pressure` or `allmyram.host.cpu.pressure`;
  - a heartbeat with `PressureLevel` zero yields both percentage metrics and no `pressure_level` metric (today's Linux list, unchanged);
  - the same two heartbeats: the Mac one has no `allmyram.warden.memory` metric, the Linux one has it;
  - `HeartbeatSource.Next` given two samples with the same `CPUTotal` yields a heartbeat marked as having no idle-cores reading (a new bool field on `Heartbeat`, named after `NoHost`), and `HeartbeatMetrics` of it has no `allmyram.host.cpu.idle_cores` metric and an `idle_core_minutes` of 0; two samples whose ticks advanced behave as today. Look first at how the first heartbeat, which has no previous sample, is sent today, and treat the two cases the same way if that is already honest; say in the report what you found;
  - `HeartbeatSource.Next` copies `Sample.PressureLevel` into the heartbeat.

  In `internal/sink`: `readHeartbeat` of a batch holding `pressure_level` 2 gives `MemoryPressureLevel` pointing at `"warn"` and `MemoryPressureSome` nil; a value other than 1, 2, 4 leaves it nil. The `runners` query in `sink.sql` returns `memory_pressure_level` (extend the existing query test's fixture and expectation). In `internal/hoard`: the picture's runner row carries the level through.

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/telemetry/ ./internal/sink/ ./internal/hoard/`
Expected: FAIL, unknown field `PressureLevel` / `MemoryPressureLevel`.

- [ ] **Step 3: Implement.** In `HeartbeatMetrics`, inside the `!h.NoHost` branch, send the two percentage gauges and the warden memory gauge only when `h.PressureLevel == hostmetrics.PressureUnknown`, and the level gauge otherwise. Thread the level through every place `memory_pressure_some` goes: grep for `MemoryPressureSome` and `memory_pressure_some` and give each a sibling. In `sink.sql`, follow how the query reads `allmyram.host.memory.pressure` and map 1, 2, 4 to the three words there.

- [ ] **Step 4: Update the docs** named above: the metric in the heartbeat table with which platform sends it, the `memory_pressure_level` field wherever `memory_pressure_some` is documented, the Mac runner's note changed to say what a Mac now sends and what it still does not (the VM's footprint, warden memory, stall percentages), a sentence there saying that on a Mac hoardable memory (TOTAL) does not add back what running jobs hold, since the host cannot yet measure the VM, so it falls while a job runs, and one changelog line under `## Unreleased`.

- [ ] **Step 5: Run everything**

Run: `go vet ./... && go test -count=1 ./internal/... ./cmd/... && just docs-build`
Expected: PASS, docs build clean. `internal/sink` tests that need a database may skip locally; say in the report which ran.

- [ ] **Step 6: Commit** as `telemetry: carry a Mac's memory pressure level to the sink and the hoard`.
