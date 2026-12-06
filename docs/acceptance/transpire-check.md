# Transpire's `just check` as an allmyram job: smaug

These runs went from Gavin's laptop (macOS) over tailcat on 2026-12-05 and 6
(UTC), with the client config `~/.config/allmyram-join/client.json`, to smaug
(Debian 13, 12 threads, 27 GiB, shared with other sessions and the owner's own
services throughout) running allmyram v0.1.1 (397d806). The client was built from
5910d6c, which differs from 397d806 only in docs.

The workload is transpire at `origin/main` (cf1b75eff) plus a branch of ours,
`wip/allmyram-check` in the worktree
`~/Programing/transpire-wt-allmyram-check` (commits a9d4ac90d to the tip,
local only, not pushed): `compose.allmyram.yaml`, `ci/allmyram-check.sh`
(prepares the job) and `ci/allmyram-recipes.sh` (runs recipes one by one and
reports each). The job runs the stock
`docker.io/library/buildpack-deps:bookworm`; there is no custom image, no
registry credentials and no secret anywhere. kata 53ya asked for this.

## What ran

`just check` is `phloem-check` plus `check-root-only` plus a dozen component
checks, run in order. To get a result for each, the driver runs each recipe
on its own; `ci-lint` (needs a GitLab token) is left out. The best command:

```sh
allmyram run --runner smaug --memory 12G --cpus 8 \
  --env PARALLEL=4 --env VITEST_MAX_WORKERS=2 --env RECIPE_TIMEOUT=30m \
  -- bash ci/allmyram-check.sh bash ci/allmyram-recipes.sh
```

`ci/allmyram-check.sh`, before the recipes:

- installs mise into a global pad (`/cache/mise`) and `mise install just uv
  node bun opentofu rust` (all of `.mise.toml`), plus `jq@1.8.2` for
  `generate-check`;
- runs `git init && git add -A && git commit` in the workspace, because
  `generate-check` runs `git diff` and the workspace has no `.git` (kata jmyt);
- puts an `env` first on the PATH that ignores `-u NO_PROXY`: transpire's
  recipes run `env -u NO_PROXY -u no_proxy` so a Claude Code sandbox's proxy
  carries the emulator traffic, but in a job the proxy refuses loopback and
  NO_PROXY is what makes the emulator reachable;
- runs `uv sync --all-packages --all-groups`, then
  `scripts/setup-local-dev.py` with the proxy variables unset (it drops
  NO_PROXY itself), which creates the emulator's instance and databases.

`compose.allmyram.yaml` pads: mise (10G), mise-cache, uv (cache and the
project environment in one pad, so uv can hard-link), bun, cargo-home and
rustup-home. It pins the emulator image at 1.5.56 as `ci/validate.yml` does,
overrides the emulator's command (see gap 1) and the postgres healthcheck
(`pg_isready -h localhost`, the note at the top of
[the Compose acceptance](compose-jobs.md)).

## Results

Times are wall seconds. The first column is run 5 (2026-12-05, `--cpus 4`, one
recipe at a time, a warm tool pad), with `PYTEST_ADDOPTS="-n 4 --dist loadfile
--timeout=90"`. **Run 4, the first pass, set `PYTEST_ADDOPTS=--timeout=90`
alone, which replaces transpire's own worker settings, so its pytest recipes
ran on one worker; its times (scripts-test 842 s) are not the suite's speed.**
The second column is the last full run (`--cpus 8`, four recipes at a time).
smaug's load average was 4 to 12 from other work during it, so its times are
upper bounds.

| Recipe | Serial, `-n 4` (scripts-test: run 4, one worker; no four-worker time exists) | Parallel | Result | Cause of a failure |
|---|---|---|---|---|
| generate-check | 1 | 1 | pass | needs jq and a `.git`, both set up by the bootstrap |
| phloem-openapi-check | n/a | 19 | pass | |
| books-check | n/a | 4 | pass | |
| viewer-check | n/a | 30 | pass | |
| infra-fmt-check | n/a | 0 | pass | |
| scripts-lint | n/a | 1 | pass | |
| docstrings-lint | n/a | 1 | pass | |
| scripts-test | 842 (one worker) | not run | **fail**: 27 failed, 21 errors, 1671 passed | see below |
| stoma-check | 483 | 1065 | **fail**: 1 or 3 tests | see below |
| webhooks-check | 162 | 222 | pass | |
| xylem-check | 224 (with install) | 507 | pass serial, **fail parallel** | vitest under load, see below |
| demo-studio-check | 82 | 195 | pass | |
| meristem-check | 9 | 14 | pass | |
| cambium-check | 5 | 10 | pass | |
| graft-check | 7 | 11 | pass | |
| schema-tenant-check | 37 | 80 | pass | |
| schema-control-check | 29 | 121 | pass | |
| fake-gmail-server-check | 4 | 6 | pass | |
| inbound-mail-worker-check | 24 | 44 | pass | needs `bun ci` first, as CI does |
| phloem-check | 668 | 767 | pass (5927 passed, 41 skipped) | |
| phloem-test-demo, phloem-test-synthetic | 236, 335 | | pass | not in `just check`; CI runs them apart |
| ci-lint | not run | | | needs a GitLab token |

The xylem and inbound-mail-worker "fail" of the first pass were the driver's:
CI installs the JavaScript dependencies first and the driver did not yet.
fake-gmail-server-check failed in one run only because the `PYTEST_ADDOPTS`
override carried `-n`, which that project's pytest doesn't have.

### Failures

- **scripts-test, `test_add_secret_version.py` (7 tests)**: the pty tests hang
  until the timeout. The helper sets the pty to `VMIN=0, VTIME=0` and calls
  `os.read`; under gVisor that read blocks. Without a per-test timeout the
  recipe never ends (the first run sat 20 minutes). Allmyram gap, kata 77k9.
- **scripts-test, `test_postgres_mini_ssh_keys.py` (21 errors)**: `ssh-keygen`
  says `No user exists for uid 986`; the job's uid has no passwd entry.
  Allmyram gap, kata f0az.
- **scripts-test, `test_idle_tenant_fleet.py` (20 tests)**: the script refuses
  a session Postgres sees arriving from `::1`, taking it for a pooler. The
  job's services share one localhost with it, so the check misfires. A
  transpire problem (the check reads `inet_client_addr()`); not allmyram's.
- **stoma-check, `test_a_gmail_request_that_gets_no_answer_fails_after_the_clients_timeout`**:
  `httplib2.error.ProxiesUnavailableError: Proxy support missing but proxy
  use was requested`, for a request to `127.0.0.1` although `NO_PROXY` lists
  it. I did not find out why httplib2 doesn't bypass it. The same run's two
  `test_catch_all_hostile_mail` failures were 90 s timeouts under `-n 4` and
  did not recur under `-n 2`.
- **xylem-check, parallel only**: 1901 of 1901 tests pass, then vitest
  reports one unhandled `ReferenceError: window is not defined` from
  `tests/SyncStatus.test.tsx` and the recipe fails. It passed serially. This
  is the CPU-contention flakiness the root justfile warns of, with
  `VITEST_MAX_WORKERS=2` and three other suites running; not tuned away.

## Speed: what is slow

- The job's CPU limit was 4 for the serial runs and 8 for the parallel one
  (the default is 4). Watching the first full run, the job used under 2 of
  smaug's 12 threads: the Spanner emulator sat at about one core and the job
  at two thirds of one, so the suite was bound by the single-threaded emulator
  under gVisor, not by the host. This was because of the override above.
- With transpire's own workers (`-n 4`) phloem-check took 668 s serial
  (transpire's comment gives 278 s for 4 workers on a 4-CPU Docker VM; the
  emulator under gVisor is slower, and the host was shared).
  `scripts/emulator_pytest_workers.py` with `PYTEST_ADDOPTS` unset prints
  `docker not found; using 4 workers` in a job and falls back to 4. It should
  read the job's CPU limit; as it is, `--cpus 8` doesn't raise it.
- Serial recipe times sum to about 1500 s, plus set-up. Four at a time they
  finished in 20 min 31 s wall, bound by stoma-check (1065 s, `-n 2` by its
  justfile's default) and, behind it, phloem-check. No component speeds up
  with more cores alone: each xdist worker provisions its own emulator
  databases but all share one emulator process.
- No run hit the memory limit (10 and 12 GiB); I did not measure the peak.
  The first attempts at 2G and 6G failed for another reason (gap 1), so
  they say nothing about the emulator's needs.

## Set-up cost

Before the recipes (job time from the bootstrap's own stamps, warm pads):

| Step | First pad layout (run 5) | Rustup and uv environment in pads |
|---|---|---|
| pod, services | 7 s | 3 s (2 s to 3 s into the job) |
| mise and tools | 11 s, rust re-downloaded (1.3 GB in `/tmp/.rustup`) | 0 to 1 s |
| `uv sync` | 31 s, 220 packages copied | 13 s, 220 packages hard-linked (4.6 s of it) |
| emulator provisioning | 32 s | 33 s |
| total | 88 s | 49 s |

Rust re-downloaded because only `CARGO_HOME` was in a pad: mise's marker for
rust is a symlink into it, so mise reported "already installed" while rustup
fetched the toolchain into `/tmp/.rustup`, which is in the job's own root
filesystem (a file-backed overlay on the runner's disk, as experiment 30
found; I did not measure where those 1.3 GB landed). `RUSTUP_HOME=/cache/rustup`
in a pad fixes it. uv copied because its cache and `.venv` were on different
mounts; one pad holding both lets it link. The pad is a clone published at the
end of a job, so two jobs of one repo at once each work on their own copy and
the last to finish wins; a stale environment is corrected by `uv sync`, which
syncs exactly. `tools/fake-gmail-server` has its own `pyproject.toml` and
shares the environment's path while `UV_PROJECT_ENVIRONMENT` is set; its
check passed.

The first job on a runner with empty pads, before rust and the uv environment
were padded, ran the bootstrap and `just --version` in 2 min 26 s.

## Allmyram gaps found

1. **The Spanner emulator never opens REST port 9020 in a job** (kata k42d).
   Its gateway dials the emulator at `0.0.0.0:9010` through the pod's
   `HTTP_PROXY`; `NO_PROXY` lacks `0.0.0.0`; the egress proxy denies it
   (`not-global:0.0.0.0`, in the runner's journal) every 3 s; REST never
   opens and the health sidecar never passes. Environment can't be fixed
   from Compose (`NO_PROXY` is refused). Worked around with
   `command: ["./gateway_main", "--hostname", "127.0.0.1"]`.
2. **The job's uid has no passwd entry** (kata f0az).
3. **gVisor's pty `VMIN=0` read blocks** (kata 77k9).
4. **No way to see a service's log or the job's processes** while a run goes.
   Finding gap 1 took reading the runner's journal over ssh. The run's own
   output has only the end of a service's log, when it exits during
   start-up. Not filed separately.
5. **Pad publication of a cancelled run is lost**, as documented; a hang
   that must be cancelled costs the warm state of its run.

## Stock image: packages it lacked

| Package | Needed by | Result |
|---|---|---|
| jq | `generate-check` (scripts/generate-just-wrappers.sh) | installed with mise (`jq@1.8.2`); no root needed |
| libharfbuzz-subset0 | phloem `test-demo`, `test-synthetic` (CI's notes) | not needed: both passed on the stock image |
| a passwd entry for the job's uid | `ssh-keygen` (test_postgres_mini_ssh_keys.py, 21 tests) | no package fixes it; see gap 2 |

`libatomic1`, git, openssh-client, curl and Pango were present.

## What is not verified

- Memory the job needed, and what the 1.3 GB of rustup used before the pad.
- Whether the first `check` as one `just check` command (rather than recipe by
  recipe) passes: the driver is what ran, and its serial order differs from
  `just check`'s.
- `ci-lint`, and every recipe that needs a credential.
- That the pty and httplib2 failures are not also present on CI's runners.
