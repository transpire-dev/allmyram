---
search:
  exclude: true
---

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

**Update, 2026-12-07 (PST) and after:** kata jmyt, f0az, k42d and waxm are
fixed in allmyram, and the branch has dropped the workarounds for them and
fixed the transpire-side causes; every recipe now passes. The sections from
"What ran" to "Allmyram gaps found" are the first pass (smaug, v0.1.1) and keep
their numbers; [The second pass](#the-second-pass-the-current-branch) at the
end has the current state, runs on smaug and onyx, and where the time goes.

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

## The second pass: the current branch

The branch is `wip/allmyram-check` at 85ad2e25a: 31 commits over transpire's
`origin/main` (24 commits behind it), local only, never pushed. What changed
since the first pass:

- Transpire-side causes fixed: the idle-fleet harness judges a relayed session
  by the address libpq dialed (Gavin approved it, kata 53ya); emulator worker
  count from the usable CPUs where docker is not installed; stoma's
  loopback-server test clears the ambient proxy variables; the pty test helper
  asks `select` before it reads; the xylem loading test finishes its pending
  sync; a script-watch test waits for its start to merge into the run, not
  half a second; the phloem recipe test's fake `uv` passes the wrapper.
- Workarounds dropped now that allmyram fixes the gaps: the bootstrap's
  `git init` (jmyt), the emulator gateway's `--hostname 127.0.0.1` (k42d). The
  `env` shim went earlier: `scripts/claude_sandbox_env.py` unsets `NO_PROXY`
  only under Claude Code (`CLAUDECODE=1`), so a job keeps it. Nothing needed
  the missing passwd entry beyond `test_postgres_mini_ssh_keys.py`, which now
  passes (23 tests).
- Added: a cargo target pad, the driver's scheduling and sizing, a private uv
  environment for `fake-gmail-server` (below).

### The cause of the stoma failure was not `no_proxy`

The first pass blamed an empty lowercase `no_proxy`. No layer sets one: in a
job (onyx, runner and client `v0.1.2-0.20261206051134-69f4887efe1e`, 2026-12-07, before the lowercase variables existed), bare shell, bootstrap, `mise exec`, `uv run`,
`just` and `claude_sandbox_env.py` each show only `HTTP_PROXY`, `HTTPS_PROXY`
and `NO_PROXY`. The failing test fails with `ProxiesUnavailableError` even with
`NO_PROXY` and `no_proxy` both listing 127.0.0.1: transpire's environment has
httplib2 0.31.2 and no PySocks, and `HTTPConnectionWithTimeout.connect` raises
for any configured proxy before it looks at the bypass list. The test now
clears the proxy variables for its loopback server. (waxm's lowercase
variables, which the later builds add, are still right for curl and similar
clients, but are not what failed here; kata waxm has the evidence.)

One regression met on the way: with the first merged build,
`NO_PROXY` carried `[::1]` and `[::]`, and `httpx.Client()` raised
`InvalidURL: Invalid port: ':1]'` (httpx 0.28.1) in `setup-local-dev.py`.
Both bracketed entries were removed from the next build; the runs below are
on it.

### Runs on smaug and onyx

All with a warm tool pad. smaug and onyx ran
`v0.1.2-0.20261208031953-1b19cfbe6d95` for the onyx runs; the smaug column ran
`v0.1.2-0.20261208020729-ba2f781b74c6`. Times are the driver's, in seconds.

| | smaug, 8 CPUs, 12G, 4 at once | onyx A, same flags | onyx B, 16 CPUs, 32G, 8 at once | onyx, new defaults, 16 CPUs, 32G | onyx, new defaults, 8 CPUs, 16G |
|---|---|---|---|---|---|
| wall (client) | about 1260 | 848 | 693 | 678 | 706 |
| memory peak | 7.6 GiB | 12.0 GiB (the limit) | 13.8 GiB | 16.7 GiB | 12.7 GiB |
| CPU time | 6220 s | 4526 s | 5054 s | 4484 s | 3914 s |
| CPU time / (wall x CPUs) | 62% | 67% | 46% | 41% | 69% |
| stoma-check | 1107 | 682 | 614 | 585 | 622 |
| scripts-test | 744 | 581 | 575 | 549 | 590 |
| phloem-check | 616 | 398 | 435 | 445 | 560 |
| xylem-check | 463 | 310 | 244 | 340 | 321 |
| webhooks-check | 197 | 147 | 126 | 18 | 19 |
| demo-studio-check | 160 | 95 | 137 | 125 | 96 |
| schema-control-check | 129 | 74 | 118 | 109 | 65 |
| schema-tenant-check | 81 | 74 | 83 | 69 | 63 |
| inbound-mail-worker-check | 35 | 25 | 40 | 38 | 24 |
| viewer-check | 29 | 18 | 25 | 24 | 16 |
| the other ten, each (phloem-openapi, generate, meristem, graft, books, cambium, fake-gmail, infra-fmt, scripts-lint, docstrings-lint) | 0 to 13 | 0 to 10 | 0 to 16 (fake-gmail failed, below) | 1 to 13 | 0 to 9 |
| result | 20 of 20 | 20 of 20 | 19 of 20 | 20 of 20 | 20 of 20 |

The smaug wall is read from the log's stamps (about 21 minutes), not timed by
the client. The warm-up run on cold onyx pads took 13 min 57 s. onyx has 16
cores and 62 GiB; its 16 and 8 CPU shapes are both the job's limit. The
cargo pad is in place from the fourth column. The "new defaults" columns use
no `PARALLEL`, `VITEST_MAX_WORKERS` or `PYTEST_ADDOPTS`: the driver picks half
the job's CPUs recipes at once, `phloem-check` gets half the CPUs as workers
(2 to 8: 8 and 4 here, the log shows `created: 8/8 workers` and `4/4`) and
vitest gets `CPUs / recipes at once` (2). A 16-CPU run with the previous
driver ordering had one error, a Postgres `CREATE TABLE` in
`test_apply_control_postgres.py` past phloem's 10 s test timeout (a pytest
setup error, 5927 passed); its rerun on the same code passed. That is the
intermittent 10 s timeout the smaug parallel run also showed once; it recurs
under load and is not fixed.

The `onyx B` column's failure and the fix are next.

### The `fake-gmail-server` environment race

`tools/fake-gmail-server` has its own lockfile, pinning ten packages (pytest
among them) differently from the workspace's. `UV_PROJECT_ENVIRONMENT` shares
one environment between every recipe, so `uv run` there uninstalled and
reinstalled the ten packages under whatever else was running; `phloem-check`
swapped them back. In a PARALLEL=8 run its own pytest failed with
`ImportError: cannot import name 'nodes' from '_pytest'`. The justfile of that
project now works in a sibling environment (`$UV_PROJECT_ENVIRONMENT-fake-gmail`)
when the variable is set, so `fake-gmail-server-check`, its `-ci` form and
`just check` under the bootstrap are covered; without the variable uv keeps
the directory's own `.venv`. It is the only recipe with a lockfile of its own
(`uv.lock` exists at the root and there). `books-check` runs
`uv run --only-group`, which did not uninstall anything in any run.

### Where the time goes

Per-container CPU came from `crictl stats` on onyx, read-only, every 15 s;
gVisor reports each container (main, postgres, spanner-emulator, the health
sidecar) separately. CPU is in percent of one core.

- **Full run, onyx A (8 CPUs, 4 at once):** for the first 8 minutes (scripts-test,
  stoma, xylem, webhooks, demo-studio) the job's container averaged 3 to 6 cores
  and the emulator 0.9 to 1.5 cores (60 s windows: 93, 109, 147, 125, 75, 118%).
  Once phloem's workers ran, the emulator averaged 3 to 5 cores (322, 446, 494%).
  The emulator is not capped at one core; the job's CPUs are in use but not all
  of them (67% of 8 CPUs over the whole run: 4526 CPU seconds in 848 s).
- **Run B (16 CPUs):** main 1028 to 1307% in the second and third minutes, the
  emulator 516 to 575% from 180 to 300 s; after 540 s only stoma and scripts-test
  were left (main 77 to 276%).
- **stoma-check alone (8 CPUs, nothing else running):** 349 s against 682 s in
  run A. The job container used 55 to 160% (about one core), the emulator 144 to
  146% for the first two minutes and 73 to 82% after, out of 800%. It is
  latency, not CPU: many small emulator round trips from two workers.
  transpire's own comment in `stoma/justfile` measures one worker at 375 to 385
  s, two at 273 to 395 s and four at 266 to 333 s, with one file,
  `test_catch_all_hostile_mail.py`, at 230 to 275 s on a single worker under
  `--dist loadfile`: that file is the floor. Where the number comes from:
  `export PYTEST_ADDOPTS := env("PYTEST_ADDOPTS", "-n 2 --dist loadfile")` in
  that justfile (an inherited value wins; CI sets two).
- **scripts-test alone:** 346 s against 581 s in run A. The emulator is idle
  (1 to 4% after the first minute), the job container uses 0.2 to 1.4 cores,
  postgres 10 to 80%. It excludes the emulator-marked tests and runs one worker
  by design: the root `justfile` says "single worker: no pytest-xdist in the
  root dev group". `--durations` shows the 15 slowest tests (mostly
  `test_idle_tenant_fleet.py`, 5 to 14 s each) add up to about 130 s of the
  343; the rest is a long tail.
- **schema-control-check alone:** 38 s against 74 s in A.

The gap between alone and together (stoma 349 s to 682 s, scripts-test 346 to
581, schema-control 38 to 74) is a slowdown under concurrent load. Its cause
is not established for each recipe: the emulator is busy during stoma and
phloem, but scripts-test barely touches it, so a shared emulator cannot be the
whole story (shared disk, the job's own CPU contention or gVisor overhead are
open). Run B changed CPUs (8 to 16), memory (12G to 32G) and recipes at once (4 to 8)
together: stoma-check fell from 682 s to 614 s and scripts-test from 581 s to
575 s, still well above their 349 s and 346 s alone. What CPUs alone would do
is open.

### The cargo target pad

`CARGO_TARGET_DIR=/cache/cargo-target` on a new global pad (10G soft limit) so
`webhooks-check` stops recompiling every dependency. First run with the pad empty
172 s (beside phloem-check); then 18 s, 17 s, 19 s. The pad holds 3.18 GiB after
the last run (`allmyram status` lists each pad's bytes). The other pads, same
run: mise 0.64 GiB, mise-cache 0.15, uv 1.21, bun 1.15, cargo-home 0.22, rustup
1.21.

### The driver

`ci/allmyram-recipes.sh` now:

- runs `generate-check` and `phloem-openapi-check` first, one after the other
  (they rewrite files other recipes read), then the rest in parallel, longest
  first by an ordered list with its measured seconds;
- when `PARALLEL` is unset, runs half the job's CPUs recipes at once; `phloem-check`
  gets half the CPUs as workers (2 to 8) and vitest `CPUs / PARALLEL`; an
  explicit `PARALLEL`, `VITEST_MAX_WORKERS` or `PYTEST_ADDOPTS` wins, and
  `PYTEST_ADDOPTS` reaches `phloem-check` only (stoma's and fake-gmail's pytest
  have their own, or no, `-n`);
- includes `scripts-test`, which passes now.

`ci/allmyram-recipes.sh --sizing CPUS` prints the numbers; `scripts/test_allmyram_recipes.py`
tests them. Compared with run A's 848 s, the default on 16 CPUs (32G) finishes
in 678 s and on 8 CPUs (16G) in 706 s: a 28 s difference with CPUs, memory and
the sizing derived from them all changing together, so this does not isolate
the CPUs' effect. After about 400 s only stoma-check, scripts-test and a few
others run, and the job is bound by stoma-check (585 to 622 s), then
scripts-test (549 to 590 s).

### What would shorten it, by seconds saved

1. Ease the slowdown under concurrent load: stoma-check takes 349 s alone and
   585 to 682 s in a full run, scripts-test 346 s against 549 to 590 s. A
   phase split that keeps them apart from phloem's workers might save up to
   about 250 s if the cause is the shared emulator; that is a hypothesis, to
   be measured by a trial of total wall time, and transpire's design choice.
2. `webhooks-check` with a cargo target pad: about 130 s, done.
3. Splitting `test_catch_all_hostile_mail.py`: 100 to 150 s of stoma's floor.
4. xdist for scripts-test (or marking its slowest tests): up to 200 s; also a
   transpire choice.
5. Vitest's import and environment time (169 s and 123 s in run B's xylem
   report): memory for more workers, not CPU.

### Not verified

- The smaug wall time is read from stamps, not timed by the client.
- The per-container samples are not split by recipe within the full runs; the
  recipe-level CPU picture comes from the stoma-check and scripts-test runs
  alone.
- Runs under the final driver (85ad2e25a): one at 16 CPUs (678 s, 20 of 20) and
  one at 8 CPUs (706 s, 20 of 20). The Postgres timeout above came from the
  earlier ordering of the same driver (before the generators were serialised)
  in the first 16-CPU run (669 s); the rerun of that same code at 16 CPUs
  (663 s) passed. The intermittent 10 s timeout in phloem-check under load is
  not fixed.
- Whether `just check` as one command (not the driver) hits the shared-uv race
  or the generator-rewrite race: the driver serialises the generators, `just
  check` is serial.
- The cargo pad above 10G, and that a warm pad's webhooks result holds across
  runs of different commits.
- `ci-lint` and every recipe that needs a credential.
- The `onyx` runs overlapped one other agent's GPU test at most briefly; no run
  looked disturbed except the single Postgres timeout above.
- Status calls during a run: one of three on onyx timed out
  (`allmyram status: could not reach runner "onyx": connect over tailcat:
  connect tcp [fd7a:115c:a1e0:b706:53f5:f723:97fa:2776]:22: operation timed
  out`, 2026-12-07 19:45 PST) while another client was attached; the run was
  unaffected.
