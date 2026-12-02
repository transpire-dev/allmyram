# Linux installer, part 1: components, private containerd, install, migration, uninstall

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `sudo allmyram-warden install` sets up a Linux runner or sink on Debian 13 (smaug) and Bazzite from the two binaries alone, with allmyram's own containerd, replacing `deploy/linux/install.sh`; the Mac VM image is built from the same pinned components and rendered files.

**Architecture:** One TOML components file pins every third-party binary and every VM image's base. `allmyram-warden` embeds containerd, runc and the CNI plugins (fetched and checked at build time from that file), renders every config and unit from templates in `deploy/linux`, and installs them under allmyram's own paths so nothing the host's container tools use is touched. Install is Go in the Mac install's shape: read and check every input, plan, then apply.

**Tech Stack:** Go (stdlib, `github.com/BurntSushi/toml` (new), `github.com/klauspost/compress/zstd`, `github.com/google/renameio/v2`), systemd, containerd 2.x, gVisor, SELinux tooling on Bazzite.

**Spec:** `docs/superpowers/specs/2026-12-01-linux-installer-design.md` (approved by Gavin 2026-12-02). This plan covers the spec's first plan: Components file, Two binaries split by privilege, What the privileged binary carries, Files and units, SELinux, Install (both roles), Migrating a host from install.sh, Uninstall, and the Mac VM's move onto the components file and renderer. GPU (plan 2) and Versions, Releases, Update (plan 3) are out of scope; where this plan leaves a seam for them it says so. kata 0d5n.

## Global Constraints

- `allmyram` never runs as root on Linux; every network fetch runs in the unprivileged binary. Root verifies what it fetched only after copying it somewhere only root can write.
- Every path allmyram's containerd, shims, runsc and CNI use is under `/var/lib/allmyram`, `/etc/allmyram` or `/run/allmyram`. No host path the system containerd, Docker or Podman use is written (spec, "Every default path must move").
- Touch only allmyram's own things on a host: never restart, reconfigure or remove the owner's other containers or services, except the migration's restore of a config `install.sh` itself wrote.
- Degrade, don't refuse: a missing optional capability warns and carries on; refuse only for safety.
- Install reads and checks every input before changing anything (Mac install's shape, `cmd/allmyram/install_darwin.go`).
- Exit statuses: 0 when the egress self-check passed (or the sink is running); 1 on failure; 2 when everything is installed but the role awaits a join.
- Supported: Debian 13 and Bazzite, systemd, cgroup v2, linux/amd64 and linux/arm64.
- Every new `.go` file starts with the SPDX header (`just license-check`).
- Commit subjects are `subsystem: imperative summary` (e.g. `warden: render containerd's config`), never `feat:`/`fix:`. Push the work branch after each commit; never push main.
- Never skip, evade or disable a pre-commit hook. Read and answer each roborev review of your commits.
- Test output must be pristine; no tests of mocked behaviour. Host-changing code is proven on smaug and Bazzite, not with fakes.
- Write docs and messages plainly: no contrastive negation, none of "load-bearing", "wedge", "footgun", "blast radius".

## Review Focus

1. **Rerunning install on a host it already installed**, with no flags: same files, same join, units restarted once, exit 0. Task 9 tests the plan is identical; acceptance reruns on both hosts.
2. **A host whose system containerd, Docker or Podman is running containers:** they keep running and their files are byte-for-byte unchanged. Bazzite acceptance (Task 13) checksums `/etc/containerd`, `/var/lib/containerd`, `/run/containerd`, `/var/lib/cni`, `/etc/cni` before and after.
3. **Install interrupted part-way** (killed after unpacking, before units): a rerun finishes. Task 9 makes every apply step idempotent; acceptance kills one run on smaug.
4. **A host missing a tool** (`setfacl`, `nft`, `ip`, SELinux tools when enforcing): install refuses in its check step, before any change, naming the tool and the package. Task 7 tests each.
5. **Install without `sudo`** (root login, no `SUDO_USER`): the runner installs; the sink role skips adding a reader to its group and says how. Task 7 and Task 10 test it.

---

### Task 1: Spike: allmyram's containerd on Bazzite under SELinux

Throwaway spike, no tests (spec: "starting with a SELinux/libcni spike on bazzite"). It decides how labels are applied and proves the private paths work, before any product code depends on them.

**Files:**
- Create: `spike/private_containerd.sh` (run on Bazzite as root; `--undo` removes everything it made)
- Create: `docs/experiments/31-private-containerd-on-bazzite.md`
- Modify: `docs/experiments/index.md` (row 31), `zensical.toml` (nav entry, after experiment 30)

**Interfaces:**
- Produces: the experiment's findings, which Tasks 4, 5 and 8 consume as ledger rulings: (a) the label mechanism: `semanage fcontext -a -e` equivalences, or a CIL module through `semodule -i`; (b) the exact containerd 2.x config keys for root, state, gRPC/ttrpc/debug addresses, `opt` path, CNI `bin_dirs`/`conf_dir`, the runsc shim's state root, and `netns_mounts_under_state_dir`; (c) whether `loopback` is needed; (d) the host tools present on Bazzite (`ip`, `nft`, `setfacl`, `semanage`, `restorecon`, `useradd`).

- [ ] **Step 1: Write the spike script**

It downloads the latest containerd 2.x static release, runc and the CNI plugins (bridge, host-local, loopback) for amd64 into `/var/lib/allmyram/bin/spike/`, checks each against its published checksum, and gVisor `release-20261116.0` (sha512 from `deploy/linux/install.sh`). It writes a containerd config (version 3) with every path under `/var/lib/allmyram/containerd`, `/run/allmyram/containerd` and `/var/lib/allmyram/cni`; a runsc handler with `ConfigPath` pointing at a file setting `overlay2 = "root:self"`; the egress conflist from `deploy/linux` with `ipam.dataDir` under allmyram's paths. It runs containerd as a transient unit (`systemd-run --unit allmyram-spike-containerd -p BindPaths=/var/lib/allmyram/cni:/var/lib/cni -p Environment=PATH=…`). Before anything, it records `find /etc/containerd /var/lib/containerd /run/containerd /var/lib/cni /etc/cni -xdev -type f -exec sha256sum {} +` to a file.

- [ ] **Step 2: Run it on Bazzite with SELinux enforcing, labels first by equivalence**

Run: `sudo bash spike/private_containerd.sh --labels equivalence` then `crictl --runtime-endpoint unix:///run/allmyram/containerd/containerd.sock runp`/`create`/`start` an `alpine:3.20` pod under `runsc` on the egress network.
Expected: the pod runs; `ausearch -m AVC -ts recent` shows no denial for containerd, the shims, runsc or CNI. If `semanage` is missing or equivalence leaves denials, rerun with `--labels module` (a CIL module granting the same types) and record which worked.

- [ ] **Step 3: Check path isolation**

Run: the checksum command again and `diff` against Step 1's file; `ls /run/containerd /var/lib/cni/results`.
Expected: no difference; nothing of allmyram's in the host's directories. Then `--undo` and the same diff.

- [ ] **Step 4: Write experiment 31 and commit**

The write-up follows experiment 30's shape (Setup, Raw results, What we learned, What it changes) and states (a)–(d) above exactly, config keys included as a TOML block.

```bash
git add spike/private_containerd.sh docs/experiments/31-private-containerd-on-bazzite.md docs/experiments/index.md zensical.toml
git commit -m "spike: run allmyram's own containerd on Bazzite under SELinux"
```

Ledger the findings as `Task 1: Ruling: …` lines. If neither label mechanism works, stop and ask Gavin: every later task depends on it.

---

### Task 2: The components file

**Files:**
- Create: `deploy/components.toml`, `deploy/components.go`
- Create: `internal/components/components.go`, `internal/components/components_test.go`
- Create: `deploy/tools/components/main.go` (subcommand `get`; later tasks add `payload` and `render`)
- Modify: `go.mod`, `go.sum` (`github.com/BurntSushi/toml`)

**Interfaces:**
- Produces:
  - `deploy.Components []byte` (go:embed `components.toml`, every platform).
  - `components.Parse(b []byte) (File, error)`, `components.Load() (File, error)` (parses `deploy.Components`), `components.ID() string` (first 12 hex digits of sha256 of `deploy.Components`; names the unpacked binaries' directory).
  - `type File struct { Components map[string]Component; Images map[string]Image }`
  - `type Component struct { Version string; Artifacts map[string]Artifact }` keyed by Go arch (`amd64`, `arm64`)
  - `type Artifact struct { URL string; Checksum string }` where `Checksum` is `sha256:<hex>` or `sha512:<hex>`
  - `type Image struct { Arch string; Revision int; GardenLinuxTag, GardenLinuxCommit, Builder, BuildVMURL, BuildVMSHA512 string; Components []string }`
  - `go run ./deploy/tools/components get <component> {version|url|checksum} --arch A` and `get image <name> <field>` print one value.

Components: `containerd` (the containerd 2.x static release Task 1 used), `runc`, `cni-plugins`, `gvisor` (`release-20261116.0`, both sha512s copied from `deploy/linux/install.sh`). Image `mac`: arch `arm64`, revision `2`, Garden Linux `2150.15.0` / `fb5e4ef57273e647d3b9ae358aba80d97dc52150`, the builder and Debian build-VM pins copied from `deploy/vmimage/build.sh` and `build-vm.yaml`, components all four. Each pin carries a comment saying why it is that version.

- [ ] **Step 1: Write the failing tests**

```go
func TestEmbeddedFileParses(t *testing.T) // Load() succeeds; Components has containerd, runc, cni-plugins, gvisor; each has amd64 and arm64
func TestGVisorPinMatchesExperiments(t *testing.T) // gvisor Version == "release-20261116.0"; arm64 Checksum == "sha512:4f95f25e…" (full value from install.sh)
func TestParseRefuses(t *testing.T) // table: missing arch, checksum "md5:…", hex of wrong length, image naming an unknown component, image arch not in a component's artifacts, unknown TOML key
func TestIDIsStable(t *testing.T) // ID() has 12 lowercase hex digits and equals sha256(deploy.Components)[:12]
```

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/components/`
Expected: FAIL, package doesn't compile (`undefined: Load`).

- [ ] **Step 3: Write `deploy/components.toml`, `deploy/components.go` and `internal/components`**

Decode with `toml.Decode` and refuse undecoded keys (`MetaData.Undecoded()`), so a typo can't silently drop a pin.

- [ ] **Step 4: Run them to see them pass**

Run: `go test ./internal/components/`
Expected: PASS.

- [ ] **Step 5: Add `deploy/tools/components get` and try it**

Run: `go run ./deploy/tools/components get gvisor checksum --arch arm64`
Expected: `sha512:4f95f25e…` (the full value), exit 0. An unknown component exits 2 with usage on stderr.

- [ ] **Step 6: Commit**

```bash
git add deploy/components.toml deploy/components.go internal/components deploy/tools/components go.mod go.sum
git commit -m "deploy: pin third-party binaries and VM images in one components file"
```

---

### Task 3: The host payload

**Files:**
- Create: `deploy/hostpayload/linux-amd64/README`, `deploy/hostpayload/linux-arm64/README`
- Create: `deploy/hostpayload_linux_amd64.go`, `deploy/hostpayload_linux_arm64.go`, `deploy/hostpayload_other.go`
- Create: `internal/hostpayload/hostpayload.go`, `internal/hostpayload/hostpayload_test.go`
- Modify: `deploy/tools/components/main.go` (subcommand `payload`), `.gitignore`, `justfile` (`build-linux`, `build-linux-arm64`, `build-darwin`)

**Interfaces:**
- Consumes: `components.Load`, `components.ID` (Task 2).
- Produces:
  - `deploy.HostPayload embed.FS`: `hostpayload/linux-<arch>` (its README plus, after `just build-linux`, `payload.tar.zst`). Built only with `linux && <arch> && !nohostpayload`; empty otherwise.
  - Payload layout inside `payload.tar.zst`: `containerd`, `containerd-shim-runc-v2`, `runc`, `cni/bridge`, `cni/host-local`, `cni/loopback` (if Task 1 found it needed), and `MANIFEST.json`: `{"components_id": "...", "files": {"containerd": "<sha256>", ...}}`.
  - `hostpayload.Unpack(fsys fs.FS, arch, dir string) error`: reads `hostpayload/linux-<arch>/payload.tar.zst`, refuses one whose `components_id` isn't `components.ID()`, writes each file into `dir` (mode 0755, via a temp sibling and rename so `dir` is never half-written), and checks each against `MANIFEST.json`. When `dir` already exists (a rerun), it checks every file there against `MANIFEST.json`: all match → reuse it untouched; any missing or different → build a fresh temp sibling, rename the old `dir` aside, rename the new one in, then remove the old. Returns `hostpayload.ErrNoPayload` when the archive is absent.
  - `go run ./deploy/tools/components payload --arch A --out FILE` downloads each component's artifact into `dist/cache/`, checks its checksum, and writes the archive.

- [ ] **Step 1: Write the failing tests**

Build archives in the test with `archive/tar` and zstd into a `fstest.MapFS`.

```go
func TestUnpackWritesEveryFile(t *testing.T)     // all listed files land in dir, mode 0755, contents match
func TestUnpackRefusesOtherComponents(t *testing.T) // components_id "000000000000" → error naming both ids; dir not created
func TestUnpackRefusesTamperedFile(t *testing.T)   // a file whose sha256 differs from MANIFEST → error; dir not created
func TestUnpackRefusesPathEscape(t *testing.T)     // tar member "../x" or absolute → error
func TestUnpackWithoutPayload(t *testing.T)        // only README present → errors.Is(err, ErrNoPayload)
func TestUnpackReusesIntactDir(t *testing.T)       // Unpack twice → second returns nil and leaves file mtimes unchanged
func TestUnpackRepairsDamagedDir(t *testing.T)     // delete one file and change another, Unpack again → both restored, no temp or aside directory left
```

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/hostpayload/`
Expected: FAIL (`undefined: Unpack`).

- [ ] **Step 3: Implement `Unpack` and the embed files; add `payload` to the tool**

The tool extracts only the members listed above from each upstream archive (containerd's static tarball holds them under `bin/`; runc is a single file).

- [ ] **Step 4: Run them to see them pass**

Run: `go test ./internal/hostpayload/`
Expected: PASS.

- [ ] **Step 5: Wire the justfile and build**

`build-linux` and `build-linux-arm64` run the `payload` subcommand first, into `deploy/hostpayload/linux-<arch>/payload.tar.zst`. `build-darwin` builds the VM's linux/arm64 binaries with `-tags nohostpayload`: the VM image has the components baked in. `.gitignore` ignores `deploy/hostpayload/*/payload.tar.zst`.

Run: `just build-linux && ls -l dist/linux-amd64/`
Expected: `allmyram-warden` larger than before by about the archive's size; `just build-darwin` still succeeds and its embedded warden is not larger than before.

- [ ] **Step 6: Commit**

```bash
git add deploy/hostpayload deploy/hostpayload_*.go internal/hostpayload deploy/tools/components .gitignore justfile
git commit -m "deploy: embed containerd, runc and CNI in the Linux warden"
```

---

### Task 4: Templates and the renderer

**Files:**
- Create: `deploy/linux/allmyram-containerd.service`, `deploy/linux/containerd.toml` (containerd 2.x, config version 3)
- Move: `deploy/linux/containerd-cri-1.7.toml` → `deploy/linux/legacy/containerd-cri-1.7.toml` (the migration compares against it; Task 11)
- Modify to templates (Go `text/template`): `allmyram-warden.service`, `allmyram-runner.service`, `allmyram-proxy.service`, `allmyram-sink.service`, `allmyram-runsc.toml`, `05-allmyram-egress.conflist`
- Create: `deploy/linux.go` (go:embed of `linux/*.service`, `linux/*.slice`, `linux/*.toml`, `linux/*.conflist`, `linux/*.nft`, `linux/legacy`)
- Create: `internal/hostrender/hostrender.go`, `internal/hostrender/hostrender_test.go`, `internal/hostrender/testdata/{runner,sink,mac}/…` (golden files)

**Interfaces:**
- Consumes: Task 1's config keys (ruling); `components.ID`.
- Produces:
  - `type File struct { Path string; Mode fs.FileMode; Group string; Content []byte }` (owner root; `Group` empty means root).
  - `type RunnerValues struct { BinDir string; WardenGID, RunnerUID, RunnerGID int; Name string; Registries []string }`
  - `type SinkValues struct { Name string }`
  - `type ImageValues struct { BinDir string; WardenGID int; Registries []string }`
  - `hostrender.Runner(v RunnerValues) ([]File, error)`: `/etc/allmyram/containerd/config.toml`, `/etc/allmyram/containerd/runsc.toml`, `/etc/allmyram/cni/05-allmyram-egress.conflist`, `/etc/allmyram/egress.nft`, `/etc/allmyram/warden.json`, `/etc/allmyram/runner.json` (0640, group `allmyram-runner`), and `/etc/systemd/system/` `allmyram.slice`, `allmyram-containerd.service`, `allmyram-egress.service`, `allmyram-warden.service`, `allmyram-runner.service`.
  - `hostrender.Sink(v SinkValues) ([]File, error)`: `/etc/systemd/system/allmyram-sink.service` with `--name <Name>` in place of `%H`.
  - `hostrender.MacImage(v ImageValues) ([]File, error)`: paths relative to the image root: the containerd config, runsc file, conflist, `egress.nft`, and `usr/lib/systemd/system/` slice, containerd, egress, warden and proxy units, the proxy's share path filled in (`/var/lib/allmyram/share`).
  - `hostrender.ContainerdSocket = "/run/allmyram/containerd/containerd.sock"`.

Rendered values the spec fixes: containerd root `/var/lib/allmyram/containerd`, state `/run/allmyram/containerd`, socket group the warden's gid; CNI `conf_dir` `/etc/allmyram/cni`, `bin_dirs` `[BinDir + "/cni"]`; host-local `dataDir` `/var/lib/allmyram/cni/networks`; `allmyram-containerd.service` runs `BinDir/containerd --config /etc/allmyram/containerd/config.toml` as root in `allmyram.slice`, with `Environment=PATH=<BinDir>:/usr/sbin:/usr/bin:/sbin:/bin` and `BindPaths=/var/lib/allmyram/cni:/var/lib/cni /run/allmyram/containerd/shim-sockets:/run/containerd/s` (experiment 31; the second moves the runsc shim's sockets, which ignore `socket_dir`); the warden unit `Requires=`/`After=` `allmyram-containerd.service` (no longer `containerd.service`); `warden.json`'s `cri_socket` is `ContainerdSocket`; the proxy orders `After=` `allmyram-containerd.service` and its `InaccessiblePaths=` names `/run/allmyram/containerd`. Every other default path gets the key Task 1 recorded.

- [ ] **Step 1: Write the failing tests**

```go
func TestRunnerMatchesGolden(t *testing.T) // fixed RunnerValues (BinDir "/var/lib/allmyram/bin/0123456789ab", gids 990/991/992, Name "smaug", Registries ["ghcr.io"]) → each File equals testdata/runner/<base name>; -update rewrites them
func TestSinkMatchesGolden(t *testing.T)
func TestMacImageMatchesGolden(t *testing.T) // BinDir "/usr/libexec/allmyram/components", WardenGID 880
func TestNoHostPathInRendered(t *testing.T) // no rendered Content contains "/run/containerd", "/var/lib/containerd", "/etc/containerd", "/etc/cni", "/opt/cni" or "/usr/lib/cni", except the BindPaths= targets "/var/lib/cni" and "/run/containerd/s" in allmyram-containerd.service
func TestNoTemplateSyntaxLeft(t *testing.T) // no Content contains "{{" or "@SHARE@"
func TestUnitsNameOwnContainerd(t *testing.T) // no rendered unit, runner or Mac, contains "containerd.service" except as "allmyram-containerd.service"
func TestWardenJSONParses(t *testing.T) // warden.ParseConfig accepts the rendered warden.json; CRISocket == ContainerdSocket
```

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/hostrender/`
Expected: FAIL (`undefined: Runner`).

- [ ] **Step 3: Write the templates, `deploy/linux.go` and `hostrender`; generate the golden files with `-update` and read every one**

- [ ] **Step 4: Check the rendered containerd config with containerd itself, on smaug**

Run on smaug, with Task 3's binaries copied there: `containerd --config <rendered config.toml> config dump >/dev/null && echo ok`
Expected: `ok`.

- [ ] **Step 5: Run the tests to see them pass**

Run: `go test ./internal/hostrender/ ./internal/vmimage/`
Expected: hostrender PASS. `internal/vmimage`'s staged-sources test fails for the files that became templates; that is expected until Task 14 repins the image. Ledger it as a known failure owned by Task 14, and make Task 14's done check include it.

- [ ] **Step 6: Commit**

```bash
git add deploy/linux deploy/linux.go internal/hostrender
git commit -m "deploy: render every config and unit for allmyram's own containerd"
```

---

### Task 5: Shared install pieces: trust steps, self-check messages, `allmyram fetch`

**Files:**
- Create: `internal/hosttrust/hosttrust.go`, `internal/hosttrust/hosttrust_test.go` (moved from `cmd/allmyram/join.go` and its tests)
- Modify: `cmd/allmyram/join.go` (install-step calls `hosttrust`; `join --sink` also writes the trust bundle to stdout), `cmd/allmyram/join_sink_test.go`
- Modify: `internal/selfcheck` (export the verdict messages and `PassedLine`/`FailedLine` regexps), `cmd/allmyram/egresscheck.go`, `cmd/allmyram/install_darwin.go`
- Create: `cmd/allmyram/fetch.go`, `cmd/allmyram/fetch_test.go`; modify `cmd/allmyram/main.go` (usage and dispatch)

**Interfaces:**
- Produces:
  - `hosttrust.CheckInvite(r io.Reader) (join.Invite, error)`
  - `hosttrust.GenerateHostKey(out string) error`
  - `hosttrust.WriteTrust(etc, name string, hostKey ssh.PublicKey, inv join.Invite, bundle []byte, peer netip.Addr) error` (verifies with `join.VerifyBundle(…, trust.RoleRunner)`, writes `etc/trust.json` 0640 with group `gid`; the signature gains a trailing `gid int` so a rejoin keeps the runner able to read it, as install.sh's `chown root:allmyram-runner` did)
  - `hosttrust.SetTailnetPeer(etc string, peer netip.Addr, gid int) error` (same mode and group rule)
  - `hosttrust.SinkOwnerKey(inv join.Invite, bundle []byte, name string, hostKey ssh.PublicKey) (ssh.PublicKey, error)` (verifies with `trust.RoleSink`, returns the bundle's owner key)
  - `selfcheck.PassedLine`, `selfcheck.FailedLine *regexp.Regexp`
  - `allmyram fetch --url URL --out FILE --max-bytes N`: HTTPS GET only, 60 s connect and 10 min total timeout, writes `FILE` 0644 (temp sibling then rename), exits 1 on a non-200 status or an over-size body. No checksum: root checks after copying.

- [ ] **Step 1: Write the failing tests**

Move the existing install-step tests to `hosttrust` unchanged in what they assert. Add:

```go
func TestSinkJoinWritesBundleOnStdout(t *testing.T) // in join_sink_test.go: the existing sink join test's stdout now holds the bundle, and hosttrust.SinkOwnerKey on it returns the owner key from the test's laptop
func TestSinkOwnerKeyRefusesRunnerBundle(t *testing.T) // a runner-role bundle → error
func TestWriteTrustSetsGroup(t *testing.T) // written file has mode 0640 and the given gid (use os.Getgid() so it runs unprivileged)
func TestSetTailnetPeerKeepsTrust(t *testing.T) // owner key and allowed clients unchanged, peer replaced, mode and gid kept
func TestFetchWritesBody(t *testing.T)   // httptest TLS server; file has the body, mode 0644
func TestFetchRefusesHTTP(t *testing.T)  // http:// URL → exit 2, no file
func TestFetchRefusesOversize(t *testing.T) // body over --max-bytes → exit 1, no file, no temp file left
func TestFetchRefuses404(t *testing.T)
```

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/hosttrust/ ./cmd/allmyram/ -run 'Sink|Fetch|Trust|Invite|HostKey|Peer'`
Expected: FAIL (`undefined` symbols; the sink test finds empty stdout).

- [ ] **Step 3: Move the code, export the self-check regexps, add `fetch`**

- [ ] **Step 4: Run the whole suite**

Run: `go test ./...`
Expected: PASS, except the staged-sources failure Task 4 ledgered.

- [ ] **Step 5: Commit**

```bash
git add internal/hosttrust internal/selfcheck cmd/allmyram
git commit -m "allmyram: share the install's trust steps and add an unprivileged fetch"
```

---

### Task 6: install.json and the install inputs

**Files:**
- Create: `internal/hostinstall/record.go`, `internal/hostinstall/inputs.go`, `internal/hostinstall/record_test.go`, `internal/hostinstall/inputs_test.go`

**Interfaces:**
- Produces:
  - `type Role string` with `RoleRunner = "runner"`, `RoleSink = "sink"`
  - `type Record struct { Runner *RunnerRecord `json:"runner,omitempty"`; Sink *SinkRecord `json:"sink,omitempty"`; AutoUpdate bool `json:"auto_update"` }`
  - `type RunnerRecord struct { Name string `json:"name"`; GPU string `json:"gpu"` }` (registries stay in `/etc/allmyram/registries`, as today)
  - `type SinkRecord struct { Name string `json:"name"`; OwnerKey string `json:"owner_key,omitempty"` }` (authorized-key line)
  - `ReadRecord(path string) (Record, error)` (missing file → zero Record, nil); `WriteRecord(path string, r Record) error` (0644, renameio)
  - `RecordPath = "/etc/allmyram/install.json"`
  - `type Inputs struct { Role Role; Join bool; Name, HostKey, TailnetPeer, Registries, GPU, AutoUpdate string }`, `ParseInstallFlags(args []string, stderr io.Writer) (Inputs, int, bool)` (flag set `install`, help text from install.sh's header updated for the new flags; `--bin-dir`, `--ca-pub`, `--host-cert`, `--allowed`, `--vm` refused with install.sh's messages). `--gpu` accepts `auto|off` and is stored (plan 2 acts on it). `--auto-update` accepts `on|off` and is stored (plan 3 acts on it).

- [ ] **Step 1: Write the failing tests**

```go
func TestRecordRoundTrip(t *testing.T)
func TestReadRecordMissingIsEmpty(t *testing.T)
func TestRecordKeepsOtherRole(t *testing.T) // writing Runner keeps an existing Sink entry and vice versa (helper MergeRole)
func TestParseInstallFlags(t *testing.T) // table: defaults (RoleRunner, GPU "auto", AutoUpdate ""), --role sink, --role bogus → 2, --gpu bogus → 2, removed flags → 2 with the old message
func TestSinkRefusesRunnerFlags(t *testing.T) // --role sink with --host-key, --tailnet-peer, --registries or --gpu → 2, naming the flag
```

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/hostinstall/`
Expected: FAIL (package missing).

- [ ] **Step 3: Implement**

- [ ] **Step 4: Run them to see them pass**

Run: `go test ./internal/hostinstall/`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/hostinstall
git commit -m "warden: record what install was given in install.json"
```

---

### Task 7: The install plan (checks before any change)

**Files:**
- Create: `internal/hostinstall/plan.go`, `internal/hostinstall/facts.go`, `internal/hostinstall/facts_linux.go`, `internal/hostinstall/plan_test.go`

**Interfaces:**
- Consumes: `Inputs`, `Record` (Task 6); `hosttrust.CheckInvite` (Task 5).
- Produces:
  - `type Facts struct { EUID int; SudoUser, Hostname, Arch string; Systemd, CgroupV2, SELinuxEnforcing bool; Tools map[string]bool; Record Record; RunnerName string /* legacy /etc/allmyram/runner-name */; InstallShHost bool; HostKeyExists, Joined, SinkJoined bool; SinkUnitName string /* from a hand-installed unit's --name, "" if none */; HostPayload bool }`
  - `GatherFacts() (Facts, error)` (linux only; reads the files and runs `command -v`-equivalent `exec.LookPath`)
  - `type Plan struct { Role Role; Name string; Join bool; Invite *join.Invite; HostKeyIn []byte; HostKeyPubIn []byte; TailnetPeer netip.Addr; Registries []string; RegistriesFromFlag bool; Migrate bool; AdoptSink bool; Record Record; Warnings []string }`
  - `PlanInstall(in Inputs, f Facts, invite io.Reader) (Plan, error)`: pure. Reads the invite only when `in.Join`.

Checks, each an error naming what to do: not root; no systemd; not cgroup v2; arch not amd64/arm64; no host payload (runner role); missing tools (runner: `ip`, `nft`, `setfacl`, `useradd`, `groupadd`, `systemctl`, `journalctl`; with `--host-key`: `ssh-keygen`; SELinux enforcing: Task 1's tools); name not a DNS label (`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`, default the short hostname, then `Record`, then legacy `runner-name`); `--tailnet-peer` not an IP; `--tailnet-peer` without `--join` on an unjoined runner; host key pair mismatch (compare the public halves in Go with `ssh.ParsePrivateKey`, so install needs no `ssh-keygen`); registries file lines not `host[:port]`; invite malformed; a sink already joined under another name without `--join`; an `allmyram-helper` user or `/var/lib/allmyram/helper` left from before the warden's rename ("install.sh renamed these; rename them by hand: usermod -l allmyram-warden allmyram-helper …"). `SudoUser` empty: warning for the sink role ("add yourself to allmyram-sink to read telemetry: usermod -aG allmyram-sink USER").

- [ ] **Step 1: Write the failing tests**

Table-driven over `Facts` and `Inputs`, one case per check above, each asserting the error text names the fix, plus:

```go
func TestPlanRerunKeepsStoredSettings(t *testing.T) // Record{Runner:{Name:"smaug"}}, no flags → Plan.Name "smaug", Join false
func TestPlanIsDeterministic(t *testing.T)          // same inputs twice → reflect.DeepEqual plans
func TestPlanDetectsInstallSh(t *testing.T)         // InstallShHost → Migrate true, Name from RunnerName
func TestPlanAdoptsHandInstalledSink(t *testing.T)  // RoleSink, SinkUnitName "nas", SinkJoined, Record empty → AdoptSink, Name "nas", Warnings mention a rejoin for expected updates
func TestPlanWithoutSudoUser(t *testing.T)          // runner: no warning; sink: the usermod warning
```

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/hostinstall/ -run Plan`
Expected: FAIL (`undefined: PlanInstall`).

- [ ] **Step 3: Implement `PlanInstall`, `Facts`, `GatherFacts`**

`facts.go` holds the type; `facts_linux.go` the gathering. `InstallShHost` is true when any of `/etc/containerd/config.toml.before-allmyram-install`, allmyram's comment line in `/etc/containerd/config.toml`, or `/usr/local/bin/runsc` beside `/etc/containerd/allmyram-runsc.toml` exists.

- [ ] **Step 4: Run them to see them pass**

Run: `go test ./internal/hostinstall/ && GOOS=linux go vet ./internal/hostinstall/`
Expected: PASS; vet clean.

- [ ] **Step 5: Commit**

```bash
git add internal/hostinstall
git commit -m "warden: check every install input before changing anything"
```

---

### Task 8: Applying the runner role: users, directories, binaries, labels

**Files:**
- Create: `internal/hostinstall/users_linux.go`, `internal/hostinstall/dirs_linux.go`, `internal/hostinstall/gvisor.go`, `internal/hostinstall/gvisor_test.go`, `internal/hostinstall/asuser_linux.go`, `internal/hostinstall/selinux_linux.go`

**Interfaces:**
- Consumes: `hostpayload.Unpack`, `deploy.HostPayload` (Task 3); `components.Load`, `components.ID` (Task 2); Task 1's label ruling.
- Produces:
  - `ensureUsers(role Role) error`: runner: groups and users `allmyram-warden`, `allmyram-runner`, group `allmyram-stage`, and `allmyram-fetch` (system user, own group, no shell, home `/nonexistent`); takes `allmyram-runner` out of `allmyram-warden` if it is in it (as install.sh does). Sink: `allmyram-sink` and `allmyram-fetch`.
  - `ensureRunnerDirs() error`: install.sh's directories, modes, `chgrp`/`setgid` fix-ups and `setfacl` lines, exactly; plus `/var/lib/allmyram/containerd` (root 0711), `/var/lib/allmyram/cni` (root 0700), `/etc/allmyram/containerd`, `/etc/allmyram/cni` (root 0755), `/var/lib/allmyram/fetch` (allmyram-fetch 0700), `/var/lib/allmyram/runner/state/drain` (allmyram-runner 0700; plan 3's drain files live there, and root can write into it).
  - `BinDir() string` = `/var/lib/allmyram/bin/` + `components.ID()`
  - `installBinaries() error`: `hostpayload.Unpack` into `BinDir()`; fetch gVisor; copy `allmyram` and `allmyram-warden` from beside `os.Executable()` into `/usr/local/bin` with renameio; remove other directories under `/var/lib/allmyram/bin` only after the units restart cleanly (Task 9 calls `pruneBinDirs()`).
  - `fetchGVisor(arch string) error`: runs `/usr/local/bin/allmyram fetch` (on a first install, the `allmyram` beside the warden) as `allmyram-fetch` into `/var/lib/allmyram/fetch/gvisor.tar.zst`, copies it to a root-only temp dir under `/var/lib/allmyram/bin`, checks the components file's checksum on the copy, then unpacks `runsc`, `containerd-shim-runsc-v1` and `gvisor-bin/` into `BinDir()` in Go (zstd + `archive/tar`, refusing path escapes).
  - `runAs(username string, stdin io.Reader, stdout, stderr io.Writer, name string, args ...string) error`: `exec.Cmd` with `SysProcAttr.Credential` (uid, gid, supplementary groups from `user.LookupId`/`GroupIds`), env `PATH=/usr/sbin:/usr/bin:/sbin:/bin` and `HOME=<the user's home>`.
  - `applyLabels(binDir string) error` / `removeLabels() error`: Task 1's mechanism; a no-op when SELinux is not enforcing or permissive.

- [ ] **Step 1: Write the failing tests for the parts that run without root**

```go
func TestUnpackGVisorChecksCopy(t *testing.T)   // a tarball whose sha512 isn't the pin → error, nothing in binDir
func TestUnpackGVisorLayout(t *testing.T)       // a fixture tar.zst with runsc, containerd-shim-runsc-v1, gvisor-bin/x → those three in binDir, modes 0755
func TestUnpackGVisorRefusesEscape(t *testing.T)
```

These take the pin as a parameter (`unpackGVisor(tarball, wantChecksum, binDir string) error`) so a test fixture can be checked.

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/hostinstall/ -run GVisor`
Expected: FAIL (`undefined: unpackGVisor`).

- [ ] **Step 3: Implement this task's functions**

- [ ] **Step 4: Run the tests, then try the root parts on smaug**

Run: `go test ./internal/hostinstall/` then, on smaug, `just test-linux smaug ./internal/hostinstall`
Expected: PASS on both. The root functions are exercised by Task 9's first install on smaug.

- [ ] **Step 5: Commit**

```bash
git add internal/hostinstall
git commit -m "warden: make install's users, directories and binaries"
```

---

### Task 9: `allmyram-warden install` for the runner role

**Files:**
- Modify: `cmd/allmyram-warden/main.go` (subcommands; bare and `-config` still serve)
- Create: `cmd/allmyram-warden/install.go`, `internal/hostinstall/apply_runner_linux.go`, `internal/hostinstall/systemd_linux.go`, `internal/hostinstall/selfcheck_linux.go`
- Modify: `internal/devhost/devhost.go` (`CRISocket = hostrender.ContainerdSocket`), `deploy/linux/dev-host.sh` (text: "after allmyram-warden install")

**Interfaces:**
- Consumes: everything above.
- Produces:
  - `allmyram-warden [-config FILE]` serves (unchanged); `allmyram-warden install …`, `allmyram-warden uninstall …` (Task 12) dispatch on the first argument. Usage lists them.
  - `hostinstall.ApplyRunner(p Plan, f Facts, stdout, stderr io.Writer) (exit int)`
  - `writeRendered(files []hostrender.File) (changed bool, err error)`: renameio per file; content-equal files untouched.
  - `restartUnits(units []string) error`: `systemctl daemon-reload`, `enable`, one `systemctl restart` transaction; on failure prints the last 10 journal lines per unit.
  - `waitForSelfCheck(limit time.Duration) string`: the runner's `InvocationID`, its journal by `_SYSTEMD_INVOCATION_ID`, matched with `selfcheck.PassedLine`/`FailedLine`, as install.sh does, 5 minutes.

Order (spec, Install steps 1–8): checks (Task 7) → `ensureUsers`, `ensureRunnerDirs` → `installBinaries`, `applyLabels` → render (`hostrender.Runner`) and, before writing containerd's config, `BinDir()/containerd --config <new file> config dump` must succeed → host key, before any join (`hosttrust.GenerateHostKey` when absent, or the `--host-key` copy, dropping the stored certificate when the key changed, as install.sh does; then `root:allmyram-runner` 0640 for the private half and 0644 for the public, so the join and the runner can read it) → join (the spec's step 6: stop the runner; `runAs("allmyram-runner", invite, …, "/usr/local/bin/allmyram", "join", "--name", NAME, "--host-key", "/etc/allmyram/runner-host-key", "--state-dir", "/var/lib/allmyram/runner/state", "--trust-file", "/etc/allmyram/trust.json")` with the bundle captured; `hosttrust.WriteTrust` with the bundle, that same host public key, and the `allmyram-runner` gid; on failure restart a previously ready runner only if its host certificate is unchanged, with install.sh's three messages); without `--join` but with `--tailnet-peer` on a joined runner, `hosttrust.SetTailnetPeer` instead → `runner.json` only once joined → units in order `allmyram-containerd`, `allmyram-egress`, `allmyram-warden`, and `allmyram-runner` only when joined (an unjoined runner is disabled and stopped, as install.sh does, and install exits 2) → wait for the self-check → `pruneBinDirs()` → status lines (each unit's state, and the containerd, runc and gVisor versions from the components file) and the runner-in-warden-group check from install.sh → exit 0/1/2. Migration (Task 11) slots in after the checks and before users.

- [ ] **Step 1: Write the failing test**

```go
// cmd/allmyram-warden/install_test.go (linux): runs the binary's run(args) entry, not as root
func TestInstallRefusesWithoutRoot(t *testing.T) // exit 1, stderr "run with sudo"
func TestInstallHelpListsFlags(t *testing.T)    // -h → exit 0, mentions --role, --join, --gpu, --auto-update
func TestBareWardenStillServes(t *testing.T)    // run([]string{"-config", missing}) → exit 1 with the config path in the error, the existing behaviour
```

- [ ] **Step 2: Run it to see it fail**

Run: `just test-linux smaug ./cmd/allmyram-warden`
Expected: FAIL (no `install` subcommand).

- [ ] **Step 3: Implement**

- [ ] **Step 4: Run the tests to see them pass**

Run: `just test-linux smaug ./cmd/allmyram-warden`
Expected: PASS.

- [ ] **Step 5: First install on Bazzite (a fresh host)**

Copy `dist/linux-amd64/{allmyram,allmyram-warden}` to Bazzite. Take the Review Focus 2 checksums first. Run `sudo ./allmyram-warden install --join` with an invite from `allmyram invite` on the laptop.
Expected: exit 0, "egress self-check: passed"; `systemctl is-active allmyram-containerd allmyram-warden allmyram-runner` all active; the checksums unchanged; no AVC denials (`ausearch -m AVC -ts recent`); a job from the laptop (`allmyram run --runner <bazzite> -- uname -a`) prints gVisor's kernel.

- [ ] **Step 6: Rerun and interrupt (Review Focus 1 and 3)**

Run: `sudo allmyram-warden install` (no flags), then a run killed with `kill -9` after `== binaries`, then a rerun.
Expected: the first rerun exits 0 with the same name and join; the killed run leaves the host such that the final rerun exits 0.

- [ ] **Step 7: Commit**

```bash
git add cmd/allmyram-warden internal/hostinstall internal/devhost deploy/linux/dev-host.sh
git commit -m "warden: install a runner with allmyram's own containerd"
```

---

### Task 10: The sink role

**Files:**
- Create: `internal/hostinstall/apply_sink_linux.go`, `internal/hostinstall/sinkunit.go`, `internal/hostinstall/sinkunit_test.go`

**Interfaces:**
- Consumes: `hostrender.Sink`, `hosttrust.SinkOwnerKey`, `runAs`, `Record`.
- Produces:
  - `hostinstall.ApplySink(p Plan, f Facts, stdout, stderr io.Writer) (exit int)`
  - `sinkNameFromUnit(unit []byte, hostname string) (string, error)`: the `--name` value from a hand-installed unit's `ExecStart=`, `%H` meaning `hostname`.

Steps (spec, The sink role 1–5): checks → `ensureUsers(RoleSink)`; `/var/lib/allmyram-sink` 0750 `allmyram-sink`; `usermod -aG allmyram-sink $SUDO_USER` when set → copy the binaries into `/usr/local/bin` → with `--join`: `runAs("allmyram-sink", invite, …, "allmyram", "join", "--sink", "--name", NAME, "--state-dir", "/var/lib/allmyram-sink/state")`, capture the bundle from stdout, read the host public key from `/var/lib/allmyram-sink/state/host_key.pub`, `hosttrust.SinkOwnerKey`, store it in `Record.Sink.OwnerKey` → render the unit, `WriteRecord`, `daemon-reload`; when the sink is joined (its state has `trust.json` and `host-cert.pub`), `enable` and `restart allmyram-sink` and exit 0; otherwise leave it disabled and stopped and exit 2. Adoption keeps the state and data directories and replaces the unit.

- [ ] **Step 1: Write the failing tests**

```go
func TestSinkNameFromUnit(t *testing.T) // today's deploy/linux/allmyram-sink.service with hostname "nas" → "nas"; a unit with --name telemetry → "telemetry"; no ExecStart → error
```

- [ ] **Step 2: Run it to see it fail**

Run: `go test ./internal/hostinstall/ -run SinkName`
Expected: FAIL.

- [ ] **Step 3: Implement**

- [ ] **Step 4: Run the tests, then install a sink on a host that isn't a runner**

Run: `go test ./internal/hostinstall/`; then on a Debian or Bazzite host with no runner, `sudo allmyram-warden install --role sink --join` with an `allmyram invite --sink`, and `allmyram sync-sink` on the laptop.
Expected: PASS; install exits 0; `/var/lib/allmyram-sink/data` gains `logs-*.jsonl` within a few minutes; `install.json` has a `sink` entry with `owner_key` equal to the laptop's owner key (`allmyram info`).

- [ ] **Step 5: Commit**

```bash
git add internal/hostinstall
git commit -m "warden: install and adopt the sink"
```

---

### Task 11: Migrating a host from install.sh

**Files:**
- Create: `internal/hostinstall/migrate.go`, `internal/hostinstall/migrate_linux.go`, `internal/hostinstall/migrate_test.go`

**Interfaces:**
- Consumes: `deploy.Linux` (`linux/legacy/containerd-cri-1.7.toml`), `Plan.Migrate`.
- Produces:
  - `legacyConfigUnchanged(current []byte, wardenGID int) bool`: renders the legacy template with the gid (`@ALLMYRAM_WARDEN_GID@`) and compares bytes.
  - `migrateFromInstallSh(stdout io.Writer) error`, called by `ApplyRunner` after the checks, before users.

Steps (spec, Migrating a host from install.sh): stop `allmyram-runner` and `allmyram-warden`; remove pods in the system containerd that carry allmyram's labels (through its CRI socket, with the warden's CRI client, as root); leave images and print the command that removes them; restore `/etc/containerd/config.toml` only when `legacyConfigUnchanged` (put back `config.toml.before-allmyram-install`, or remove the file when there is none) and restart the system containerd only if it was active; when restored, remove `/usr/local/bin/{runsc,containerd-shim-runsc-v1,gvisor-bin}`, `/etc/containerd/allmyram-runsc.toml`, `/etc/cni/net.d/05-allmyram-egress.conflist`; when an edited config was left, leave those and list them, with the backup, in what to do by hand; print that the apt packages are no longer needed by allmyram; move `/etc/allmyram/runner-name` into `install.json`.

- [ ] **Step 1: Write the failing tests**

```go
func TestLegacyConfigUnchanged(t *testing.T) // the template rendered with 997 → true; the same with one comment line added → false; rendered with 998 → false
```

- [ ] **Step 2: Run it to see it fail**

Run: `go test ./internal/hostinstall/ -run Legacy`
Expected: FAIL.

- [ ] **Step 3: Implement**

- [ ] **Step 4: Migrate smaug**

Check smaug's installed binary first (memory: smaug's install dir is shared; check `vcs.revision`). Run: `sudo allmyram-warden install` on smaug.
Expected: exit 0, self-check passed; `systemctl status containerd` shows Debian's containerd on its restored config (or untouched and reported, if the config was edited); `/usr/local/bin/runsc` gone in the restored case; the runner keeps its join (a job from the laptop runs). `just test-linux smaug ./internal/warden` passes against the new socket.

- [ ] **Step 5: Commit**

```bash
git add internal/hostinstall
git commit -m "warden: migrate an install.sh host to allmyram's own containerd"
```

---

### Task 12: `allmyram-warden uninstall`

**Files:**
- Create: `cmd/allmyram-warden/uninstall.go`, `internal/hostinstall/uninstall_linux.go`, `internal/hostinstall/uninstall.go`, `internal/hostinstall/uninstall_test.go`

**Interfaces:**
- Produces:
  - `allmyram-warden uninstall [--role runner|sink] [--purge]`
  - `planUninstall(r Record, role Role, purge bool) (UninstallPlan, error)`: pure; `type UninstallPlan struct { Runner, Sink, Shared, PurgeRunner, PurgeSink, PurgeShared bool; Keep Record }`
  - `ApplyUninstall(p UninstallPlan, stdout io.Writer) error`

Spec, Uninstall: the runner first (stop the runner, remove pods left in allmyram's containerd, stop and disable warden, containerd, egress units and remove them, then the nft tables `inet allmyram_egress` and `bridge allmyram_isolate`, the bridge `allmyram-e0`, `/var/lib/allmyram/bin`, the containerd root, `/run/allmyram`, the labels); the sink (stop, disable, remove its unit; drop its entry); what the roles share (binaries, `allmyram-fetch`, and the update units once plan 3 adds them) only when no role is left. Keeps `/etc/allmyram` and the rest of `/var/lib/allmyram` and the users unless `--purge`; `--purge` keeps what a remaining role needs, `install.json` included.

- [ ] **Step 1: Write the failing tests**

```go
func TestUninstallBothRoles(t *testing.T)      // Record with both, role "" → Runner, Sink, Shared
func TestUninstallRunnerKeepsSink(t *testing.T) // role runner → Shared false, Keep.Sink set, Keep.Runner nil
func TestPurgeRunnerKeepsRecord(t *testing.T)  // role runner, purge → PurgeRunner, !PurgeShared
func TestUninstallUnknownRole(t *testing.T)    // role sink on a runner-only record → error "no sink installed"
```

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/hostinstall/ -run Uninstall`
Expected: FAIL.

- [ ] **Step 3: Implement**

- [ ] **Step 4: Uninstall and reinstall on Bazzite**

Run: `sudo allmyram-warden uninstall`, check the host (`ip link show allmyram-e0` fails, `nft list tables` has no allmyram table, no allmyram unit in `systemctl list-unit-files`, the Review Focus 2 checksums unchanged), then `sudo ./allmyram-warden install` without `--join`.
Expected: exit 0 with the runner's join kept (spec Testing: "uninstall then install on Bazzite keeps the runner's join").

- [ ] **Step 5: Commit**

```bash
git add cmd/allmyram-warden internal/hostinstall
git commit -m "warden: uninstall what install added, role by role"
```

---

### Task 13: Retire install.sh; docs and acceptance

**Files:**
- Delete: `deploy/linux/install.sh`, `deploy/linux/remove-spike.sh` if nothing else needs it (check first), the `install-step` subcommand in `cmd/allmyram` and its usage line (its code now lives in `hosttrust`; the Mac install never called it)
- Modify: every doc and comment Task recon listed as naming `install.sh`: `docs/index.md`, `docs/how-to/add-a-linux-runner.md`, `docs/how-to/give-a-runner-a-gpu.md` (point at install; GPU setup itself is plan 2), `docs/how-to/collect-telemetry-with-a-sink.md` (steps 1 and 5 become `install --role sink --join`), `docs/reference/linux-runner.md` (files, units, paths, the new containerd), `docs/reference/cli.md` (`allmyram fetch`; `install-step` gone; `allmyram-warden` subcommands), `deploy/linux/README.md`, unit-file and Go comments (`grep -rn 'install\.sh'` must leave only history in `docs/experiments`, `docs/acceptance` and `docs/superpowers`)
- Modify: the signing claim. `justfile` `build-darwin` comment and `deploy/deploy.go`'s package comment say the Mac binary is "signed and notarized"; until there's a Developer ID it is ad-hoc signed by Go's linker (spec, 83810f3). Fix both and any doc repeating it (`grep -rn -i notariz`).
- Create: `docs/acceptance/linux-installer.md`

- [ ] **Step 1: Delete, rewrite, grep**

Run: `grep -rn 'install\.sh' --exclude-dir=experiments --exclude-dir=acceptance --exclude-dir=superpowers . ; grep -rn -i 'notariz' . --exclude-dir=superpowers`
Expected: no output from the first; the second shows only text that says the binary isn't notarized yet.

- [ ] **Step 2: Build the docs and run everything**

Run: `just docs-build`, `go test ./...`, `just license-check`, `just test-linux smaug ./internal/hostinstall`
Expected: all pass, except the staged-sources failure Task 14 owns.

- [ ] **Step 3: Write the acceptance record**

`docs/acceptance/linux-installer.md` records, with commands and outputs: smaug migrated (Task 11); Bazzite fresh install, rerun, interrupted run, host checksums, podman containers started before install still running (`podman ps` before and after), uninstall and reinstall (Tasks 9, 12); the sink installed on a non-runner host and smaug's sink adopted if it has one, telemetry arriving (Task 10). Jobs, Compose jobs, pads and the egress self-check on both runners.

- [ ] **Step 4: Commit**

```bash
git add -A docs deploy cmd justfile   # after git status shows only intended files
git commit -m "docs: install Linux runners and sinks with allmyram-warden"
```

---

### Task 14: The Mac VM image from the components file and renderer

**Files:**
- Modify: `deploy/tools/components/main.go` (subcommand `render --image NAME --out DIR`, calling `hostrender.MacImage`)
- Modify: `deploy/vmimage/build.sh` (Garden Linux tag and commit, builder, build-VM pin and gVisor from `go run ./deploy/tools/components get image mac …` and `get <component> … --arch arm64`; stage the rendered files and the arm64 components into the feature: containerd, shims, runc and CNI into `usr/libexec/allmyram/components/`; print the component versions at the end), `deploy/vmimage/build-vm.yaml` (its sha512 now comes from the components file; leave the YAML's own digest line generated or checked against it), `deploy/vmimage/feature/allmyram/pkg.include` (drop `containerd`, `runc`, `containernetworking-plugins`), `exec.config` (enable `allmyram-containerd` in place of `containerd`; check the config with the baked containerd), `deploy/vmimage/check.sh` (drop the ExecStart= comparison; check `allmyram-containerd` is active and its socket is at `hostrender.ContainerdSocket`)
- Modify: `deploy/vmimage/feature/allmyram/file.include/usr/lib/tmpfiles.d/allmyram.conf` (adds `d /var/lib/allmyram/cni 0700 root root -`, the source `BindPaths=` mounts over `/var/lib/cni`, which must exist before `allmyram-containerd` starts; the boot-only rule that drops cached CNI results now names `/var/lib/allmyram/cni/results`)
- Delete: `deploy/vmimage/feature/allmyram/file.include/etc/containerd/config.toml`
- Modify: `internal/vmpayload/vmpayload.go` (`CRISocket: hostrender.ContainerdSocket`), its test
- Modify: `internal/vmimage/vmimage.go` (`stagedSources` lists the components file, the templates and the feature files; new constants `ComponentsDigest` and `RenderedDigest`: what the pinned image was built from), `internal/vmimage/vmimage_test.go`
- Modify: `docs/reference/mac-vm-image.md`, `docs/how-to/build-the-mac-vm-image.md`, `deploy/vmimage/README.md`

**Interfaces:**
- Consumes: `hostrender.MacImage`, `components.Load` (image `mac`).
- Produces: `vmimage.ComponentsDigest` (sha256 hex of `deploy.Components`) and `vmimage.RenderedDigest` (sha256 hex over `hostrender.MacImage`'s files, each path, NUL, mode in octal, NUL, group, NUL, content, NUL, in path order, so a change to permissions alone also needs a rebuild; `hostrender.Digest(files []File) string` computes it). `build.sh` prints both.

- [ ] **Step 1: Write the failing test**

```go
func TestImageBuiltFromCurrentInputs(t *testing.T) // ComponentsDigest == sha256(deploy.Components) and RenderedDigest == hostrender.Digest(MacImage(the image values)); fails now: both are empty
```

- [ ] **Step 2: Run it to see it fail**

Run: `go test ./internal/vmimage/`
Expected: FAIL (this test and the staged-sources test).

- [ ] **Step 3: Change the build, the feature, check.sh and vmpayload**

Set image `mac`'s revision to `3` in the components file first, so the image built and checked is the one published, under the digests the build prints.

- [ ] **Step 4: Build and check the image**

Run: `just vm-image` then `just vm-image-check`
Expected: the build prints both digests; `check.sh` passes, `allmyram-containerd`, the warden and the proxy all active on a fresh boot, with the idle footprint inside 771–789 MB (spec: a rise is a finding; if it rises, stop and report it before repinning).

- [ ] **Step 5: Publish the image, after asking Gavin**

Uploading the `vmimage-2150.15.0-3` release asset to `transpire-dev/allmyram` is outward-facing: ask Gavin first. Then set `File`, `URL`, `SHA512`, `stagedSources`, `ComponentsDigest`, `RenderedDigest` in `internal/vmimage`.

- [ ] **Step 6: Run the tests and the Mac acceptance**

Run: `go test ./...`; `just build-darwin`; on the Mac mini, `allmyram install` with the client config in `~/.config/allmyram-join`, then a job and a Compose job from the laptop.
Expected: all tests pass, the staged-sources failure from Task 4 included; both jobs run. Add a Mac section to `docs/acceptance/linux-installer.md`.

- [ ] **Step 7: Commit**

```bash
git add deploy/tools deploy/vmimage internal/vmpayload internal/vmimage docs
git commit -m "vmimage: build the Mac VM from the components file and the warden's renderer"
```

---

## Rulings this plan makes against the spec

- **Unpacked binaries live in `/var/lib/allmyram/bin/<components id>/`**, the spec's `<version>/`: there are no release versions until plan 3, and the components file's hash changes exactly when the binaries do. Plan 3 may keep it.
- **Install doesn't compare the two binaries' versions** (spec Install, step 1): versions arrive in plan 3, which adds the check.
- **The `allmyram-helper` rename in install.sh is dropped:** every host has been renamed since; a host that hasn't fails install's checks with a message saying so (Task 7).
- **`/etc/allmyram/runner-name` moves into `install.json`** during migration (Task 11); the spec puts the name there without saying what happens to the old file.
