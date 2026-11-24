# GPU Jobs (Beta), Runtime Half: Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A job can ask for a GPU; the warden runs it under a configured gVisor GPU handler with the GPU attached by CDI, but only while the host's NVIDIA driver is the one its configuration was checked against, and the client tells the user GPU support is beta.

**Architecture:** `job.Job` gains `GPU`. The warden's config gains an optional `gpu` section (handler, CDI device, checked driver) written by the install step. On a GPU Create the warden compares `/sys/module/nvidia/version` with the configured driver before pulling anything, then starts the pod on the GPU handler with the CDI device on the main container only. The install half (detecting the driver, pinning, the self-test, writing the `gpu` section) is out of scope: it belongs to the single-binary Linux installer (kata 0d5n), since today's `install.sh` is Debian-only and the only GPU host is Bazzite.

**Tech Stack:** Go 1.27, `k8s.io/cri-api` v0.37.2 (`ContainerConfig.CDIDevices`), containerd CRI with CDI, gVisor nvproxy.

**Spec:** `docs/superpowers/specs/2026-11-22-allmyram-design.md` ("GPU jobs are beta in v1", Install > "GPU (Linux, beta)", Open questions > "GPU jobs (beta)"); evidence in `docs/experiments.md` #19, #20.

## Global Constraints

- The runtime handler is never taken from a job: the warden picks `RuntimeHandler` ("runsc") or its config's `gpu.runtime_handler`.
- Never `runc` for a job: a `gpu.runtime_handler` of `runc` is a config error.
- The warden never starts a GPU pod on a driver other than the configured one (#19: a GPU sandbox that dies at boot takes 60 s to fail and leaves a shim `crictl` can't remove).
- Client-facing refusal text names nothing on the host (no paths); the raw error goes to the warden's log (existing `refuse(detail, err)` pattern).
- Only the main container gets the GPU; services never do.
- A job without `gpu` must marshal exactly as before (`omitempty`), so existing content hashes don't change.
- Commit subjects are `subsystem: imperative summary`; end each with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.
- `just test` and `just vet` pass after every task.

## Review Focus

- GPU job on a runner whose warden has no `gpu` section → refused with "this runner has no GPU", nothing pulled or started (Task 4 test).
- Driver changed since the check, or the nvidia module not loaded → refused naming both versions / "not loaded", `RunPod` never called (Task 4 tests).
- Version file with a trailing newline (it always has one) → compared trimmed (Task 4 test).
- A non-GPU job on a GPU runner → plain `runsc`, no CDI device (Task 3 and Task 4 tests).
- A `gpu` section missing a field, or naming `runc` → warden refuses to start (Task 2 test).

Known and accepted: an older runner or warden ignores an unknown `gpu` field (`job.UnmarshalJSON` doesn't refuse unknown fields) and would run the job without a GPU. Client, runner and warden ship together from this repo, so this only bites mixed versions.

---

### Task 1: `job.Job.GPU`

**Files:**
- Modify: `internal/job/job.go` (Job, jobWire, MarshalJSON, UnmarshalJSON)
- Test: `internal/job/job_test.go`

**Interfaces:**
- Produces: `Job.GPU bool`, wire name `"gpu"`, omitted when false.

- [ ] **Step 1: Write the failing tests**

```go
func TestGPURoundTrip(t *testing.T) {
	j := Job{Image: "docker.io/library/alpine:3.20", Command: []string{"true"},
		Limits: Limits{MemoryBytes: 1 << 20, CPUMillis: 100, Pids: 10}, GPU: true}
	b, _ := json.Marshal(j)
	if !strings.Contains(string(b), `"gpu":true`) { t.Fatalf("wire form %s lacks gpu", b) }
	var back Job
	if err := json.Unmarshal(b, &back); err != nil || !back.GPU { t.Fatalf("round trip: %v, GPU=%v", err, back.GPU) }
}

func TestNoGPUOmittedFromWireAndHash(t *testing.T) {
	j := Job{Image: "docker.io/library/alpine:3.20", Command: []string{"true"},
		Limits: Limits{MemoryBytes: 1 << 20, CPUMillis: 100, Pids: 10}}
	b, _ := json.Marshal(j)
	if strings.Contains(string(b), "gpu") { t.Fatalf("non-GPU job's wire form mentions gpu: %s", b) }
	g := j; g.GPU = true
	if j.ContentHash("abc") == g.ContentHash("abc") { t.Fatal("GPU does not change the content hash") }
}
```

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/job -run 'GPU' -v`
Expected: FAIL to compile (`unknown field GPU`).

- [ ] **Step 3: Add `GPU bool `json:"gpu,omitempty"`` to `Job` and `jobWire`, and carry it in `MarshalJSON` and `UnmarshalJSON`** (both use positional struct literals; switch them to keyed fields so the next field can't be misplaced). Doc comment: "GPU asks for the runner's GPU (beta); the warden refuses the job if it has none."

- [ ] **Step 4: Run the package tests**

Run: `go test ./internal/job -v`
Expected: PASS, including every existing test.

- [ ] **Step 5: Commit** — `job: let a job ask for the runner's GPU`

---

### Task 2: The warden's `gpu` config section

**Files:**
- Modify: `internal/warden/server.go` (ServerConfig, validateConfig)
- Test: `internal/warden/server_test.go` (extend `TestParseConfig`, `TestValidateConfig` tables)

**Interfaces:**
- Produces:
  ```go
  // GPUConfig is the host's GPU as the install step checked it.
  type GPUConfig struct {
  	RuntimeHandler string `json:"runtime_handler"` // CRI handler running runsc with nvproxy (and its pin)
  	CDIDevice      string `json:"cdi_device"`      // e.g. "nvidia.com/gpu=all"
  	Driver         string `json:"driver"`          // NVIDIA driver version the setup was checked against, e.g. "620.70.06"
  }
  ```
  and `ServerConfig.GPU *GPUConfig `json:"gpu,omitempty"`` (nil: no GPU).

- [ ] **Step 1: Write the failing tests** — `TestParseConfig` case: a config with `"gpu":{"runtime_handler":"runsc-gpu","cdi_device":"nvidia.com/gpu=all","driver":"620.70.06"}` parses into `cfg.GPU` with those values. `TestValidateConfig` cases, each a valid config plus a `GPU`:
  - all three set, handler `runsc-gpu` → no error;
  - `RuntimeHandler: ""` → error containing `gpu.runtime_handler`;
  - `CDIDevice: ""` → error containing `gpu.cdi_device`;
  - `Driver: ""` → error containing `gpu.driver`;
  - `RuntimeHandler: "runc"` → error containing `not runc`.

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/warden -run 'TestParseConfig|TestValidateConfig' -v`
Expected: FAIL to compile (`undefined: GPUConfig`).

- [ ] **Step 3: Add `GPUConfig`, the field, and the checks in `validateConfig`**: empty field → `warden: gpu.<name> is not configured`; `runc` → `warden: gpu.runtime_handler must be a gVisor handler, not runc`.

- [ ] **Step 4: Run the package tests**

Run: `go test ./internal/warden -v`
Expected: PASS.

- [ ] **Step 5: Commit** — `warden: add the gpu config section`

---

### Task 3: `BuildPodSpec` attaches the GPU to the main container

**Files:**
- Modify: `internal/warden/podspec.go` (`BuildPodSpec`), its caller in `internal/warden/server.go:526`
- Test: `internal/warden/podspec_test.go` (update the existing calls)

**Interfaces:**
- Produces: `func BuildPodSpec(runID string, j job.Job, cgroupParent, workspaceRoot, logDir, cdiDevice string, runAsUID, runAsGID int64) (PodSpec, error)`. `cdiDevice` is "" when the warden has no GPU; a GPU job with `cdiDevice == ""` is an error (`podspec: job asks for a GPU but none is configured`), a backstop for Task 4's refusal.

- [ ] **Step 1: Write the failing tests**
  - `TestPodSpecAttachesGPUToMainOnly`: a job with `GPU: true` and one service, `cdiDevice "nvidia.com/gpu=all"` → `spec.Main.CDIDevices` is exactly `[{Name: "nvidia.com/gpu=all"}]`; every `spec.Services[i].CDIDevices` is empty.
  - `TestPodSpecNoGPUWithoutAsking`: a job without `GPU`, `cdiDevice "nvidia.com/gpu=all"` → `spec.Main.CDIDevices` empty.
  - `TestPodSpecRefusesGPUWithoutDevice`: `GPU: true`, `cdiDevice ""` → error containing `asks for a GPU`.
  - Existing tests pass `""` for `cdiDevice`.

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/warden -run PodSpec -v`
Expected: FAIL to compile (too many arguments).

- [ ] **Step 3: Add the parameter**; set `Main.CDIDevices` (`[]*runtimeapi.CDIDevice{{Name: cdiDevice}}`) only when `j.GPU`. The server call passes `""` for now (Task 4 wires it).

- [ ] **Step 4: Run the package tests**

Run: `go test ./internal/warden -v`
Expected: PASS.

- [ ] **Step 5: Commit** — `warden: attach the GPU by CDI to a GPU job's main container`

---

### Task 4: The warden's GPU gate and handler choice

**Files:**
- Modify: `internal/warden/server.go` (`server` struct, `newServer`, `doCreate`)
- Test: `internal/warden/server_test.go` (fakeCRI records the handler)

**Interfaces:**
- Consumes: `ServerConfig.GPU` (Task 2), `BuildPodSpec(..., cdiDevice, ...)` (Task 3), `job.Job.GPU` (Task 1).
- Produces:
  - `const DriverVersionFile = "/sys/module/nvidia/version"`; field `server.driverVersionFile string`, set from it in `newServer` (tests point it at a temp file).
  - `func (s *server) runtimeFor(j job.Job) (handler, cdiDevice string, err error)`: non-GPU job → `RuntimeHandler, "", nil`; GPU job → `s.cfg.GPU.RuntimeHandler, s.cfg.GPU.CDIDevice, nil` after the checks below, otherwise a `refuse(...)` error.
  - `fakeCRI.handler atomic.Value` (string): the handler `RunPod` last got.

Refusals (client-facing `detail`, exact):
- no `GPU` config: `this runner has no GPU`
- version file unreadable: `this runner's GPU driver is not loaded`
- mismatch: `this runner's GPU driver is <live>, but its GPU setup was checked against <configured>; the runner's owner must rerun the install step`

- [ ] **Step 1: Write the failing tests** (use `testConfig`, `newFakeCRI(false)`, `startFakeServer`, `stageRun`, `simpleJob`; `tweak` sets `s.driverVersionFile`):
  - `TestGPUJobRefusedWithoutGPU`: no `cfg.GPU`; Create a GPU job → error; `resp.Detail == "this runner has no GPU"`; `fake.runPods.Load() == 0`.
  - `TestGPUJobRefusedOnDriverChange`: `cfg.GPU` with `Driver: "620.70.06"`, version file contains `"620.80.01\n"` → `Detail` is the mismatch sentence with `620.80.01` and `620.70.06`; `runPods == 0`.
  - `TestGPUJobRefusedWhenDriverNotLoaded`: version file path does not exist → `Detail == "this runner's GPU driver is not loaded"`; `runPods == 0`.
  - `TestGPUJobUsesGPUHandler`: `cfg.GPU{RuntimeHandler: "runsc-gpu", ...Driver: "620.70.06"}`, version file `"620.70.06\n"` → Create reaches `RunPod` (`runPods == 1`, it then fails with `errFake`), and `fake.handler` is `"runsc-gpu"`.
  - `TestNonGPUJobUsesRunscOnGPURunner`: same config, non-GPU job → `fake.handler == "runsc"`.

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/warden -run 'GPU' -v`
Expected: FAIL to compile (`driverVersionFile` undefined).

- [ ] **Step 3: Implement `runtimeFor`** (read the file, `strings.TrimSpace`, compare) and call it in `doCreate` right after `r.Job.Validate()`, before the registry check and any pull. Pass its handler to `RunPod` and its `cdiDevice` to `BuildPodSpec`. `fakeCRI.RunPod` stores its handler argument.

- [ ] **Step 4: Run the package tests and vet**

Run: `go test ./internal/warden -v && go vet ./...`
Expected: PASS.

- [ ] **Step 5: Commit** — `warden: run GPU jobs on the GPU handler only while the driver matches`

---

### Task 5: `allmyram run --gpu` and the beta notice

**Files:**
- Modify: `cmd/allmyram/run.go` (`parseRunFlags`, `runRun`, usage text)
- Test: `cmd/allmyram/run_test.go`

**Interfaces:**
- Consumes: `job.Job.GPU`.
- Produces: flag `--gpu` (bool, "ask for the runner's GPU (beta)"); `func printNotices(j job.Job, stderr io.Writer)`, called by `runRun` after parsing and before connecting.

Notice (exact, one line): `allmyram run: GPU support is beta: the runner pins gVisor's GPU proxy to an older NVIDIA driver interface, tested only with nvidia-smi, a CUDA sample and Ollama`

- [ ] **Step 1: Write the failing tests**
  - Extend `TestParseRunFlags`: `--gpu` sets `opts.job.GPU`; `TestParseRunFlagsDefaults`: `GPU` false.
  - `TestPrintNotices`: GPU job → stderr is exactly the notice plus `\n`; non-GPU job → stderr empty.

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./cmd/allmyram -run 'ParseRunFlags|PrintNotices' -v`
Expected: FAIL.

- [ ] **Step 3: Add the flag, `printNotices`, and the call in `runRun`.**

- [ ] **Step 4: Run all tests and vet**

Run: `just test && just vet`
Expected: PASS.

- [ ] **Step 5: Commit** — `client: add run --gpu and say GPU support is beta`

---

### Task 6: GPU integration test on the Bazzite desktop

**Files:**
- Create: `internal/warden/warden_gpu_integration_linux_test.go` (`//go:build integration && gpu`)
- Modify: `justfile` (recipe `test-gpu HOST`)

**Interfaces:**
- Consumes: `newServer(cfg, api)`, `(*server).create(ctx, CreateRequest) CreateResponse`, `(*server).status(ctx, runID) StatusResponse`, `(*server).stop(ctx, runID) StopResponse`, `cri.New(path)`, `GPUConfig`.

The desktop's setup is the spike's (`spike/install_bazzite_cri.sh`, `spike/install_bazzite_gpu.sh`): handler `runsc-gpu-pinned`, CDI device `nvidia.com/gpu=all`, delegated cgroup `/sys/fs/cgroup/allmyram` (gone after a reboot; rerun the CRI script). The CRI socket is root's, so the test runs as root via `sudo`; it calls `newServer` and its handlers directly (no socket, so `validateConfig`'s non-root `allowed_uid` rule doesn't apply) and runs the main container as `SUDO_UID`/`SUDO_GID`.

- [ ] **Step 1: Write `TestGPUJobRunsCUDASample`**: config with `CRISocket /run/containerd/containerd.sock`, `CgroupRoot /sys/fs/cgroup/allmyram`, staging/workspace/log roots under one `t.TempDir()`, `Registries: []string{"nvcr.io"}`, `GPU: &GPUConfig{"runsc-gpu-pinned", "nvidia.com/gpu=all", <contents of DriverVersionFile, trimmed>}`. Job: image `nvcr.io/nvidia/k8s/cuda-sample:vectoradd-cuda11.7.1-ubi8`, command `["/cuda-samples/sample"]`, `GPU: true`, limits 2 GiB / 2000 millicores / 512 pids. Create, poll Status until `StateExited` (limit 3 minutes), assert exit 0 and the main log contains `Test PASSED`; Stop in `t.Cleanup`. `t.Fatal` with a clear message if not root or `SUDO_UID` is unset.

- [ ] **Step 2: Write `TestGPUJobRefusedOnDriverMismatch`**: same config with `Driver: "0.0.0"` → Create refused with the mismatch detail, and no pod labelled with the run ID exists afterwards (`cri.PodsLabelled`).

- [ ] **Step 3: Add the `justfile` recipe** (documented like `test-smaug`): build with `-tags 'integration gpu'` for linux/amd64, copy to `HOST:allmyram-test/`, then `ssh -t HOST sudo ./allmyram-test/<binary> -test.run GPU -test.v` (interactive: the owner types the sudo password). Usage line: "Run the warden's GPU integration tests on HOST (the Bazzite desktop, set up by spike/install_bazzite_*.sh). Asks for sudo there."

- [ ] **Step 4: Verify it compiles everywhere it should**

Run: `GOOS=linux go vet -tags 'integration gpu' ./internal/warden && just test`
Expected: PASS (no GPU tests run locally).

- [ ] **Step 5: Ask Gavin to run `just test-gpu bazzite`**

Expected: both tests PASS. If the vectorAdd test fails, stop and debug from the warden log in the test output; don't weaken the assertions.

- [ ] **Step 6: Commit** — `warden: add GPU integration tests for the Bazzite desktop`

---

### Task 7: Docs

**Files:**
- Modify: `docs/superpowers/specs/2026-11-22-allmyram-design.md` (GPU bullets), `deploy/linux/README.md` (warden config: the optional `gpu` section and that `install.sh` doesn't write it)

- [ ] **Step 1: Spec**: "the runner advertises a GPU only while..." becomes what was built: the warden refuses a GPU job unless its `gpu` section's driver matches the live one, and the client prints the beta notice. Install > GPU: the install half lands with the single-binary installer (kata 0d5n); until then the `gpu` section is written by hand.

- [ ] **Step 2: README**: a short "GPU (beta)" section: the three `gpu` fields, an example, that `install.sh` doesn't write it (and a rerun rewrites `warden.json` without it), and that a driver update means re-checking the setup and updating `driver`.

- [ ] **Step 3: Build the docs site**

Run: `just docs-build`
Expected: no warnings.

- [ ] **Step 4: Commit** — `docs: describe GPU jobs as built`, and comment on kata 64my with what landed and that the install half is 0d5n's.
