# allmyram reference for agents

Details behind [SKILL.md](SKILL.md). Check flags against `allmyram run --help`; this file says what the help does not.

## Contents

- A worked job: Compose file, bootstrap, driver
- Pads: what to put in them
- What the job's environment is
- Services and healthchecks
- The proxy
- Failures seen in real runs
- Measured costs

## A worked job

A monorepo check with Python (uv), Rust (cargo) and JavaScript (bun) tools installed by mise, needing Postgres and an emulator. Names, ports and recipe names here are examples: take the pattern, not the values. Run as:

```sh
allmyram run --config PATH --runner NAME --memory 16G --cpus 8 -- bash ci/job-setup.sh bash ci/job-steps.sh
```

`compose.allmyram.yaml`, beside the project's `compose.yaml` (allmyram reads it last; Docker does not read it). A base Compose file must exist in the same directory for allmyram to find it; without one the error is a misleading `--image is required`. A file that defines every service itself can be passed alone with `--compose-file`; this one adds to the project's services, so it needs the base file.

```yaml
# Record the command that worked and what it used, for the next agent:
#   allmyram run --config PATH --runner NAME --memory 16G --cpus 8 -- bash ci/job-setup.sh bash ci/job-steps.sh
#   warm: about 12 min, 12.7 GiB peak.
services:
  job:
    image: docker.io/library/buildpack-deps:bookworm
    profiles: [allmyram]            # keeps `docker compose up` from starting it
    depends_on:
      postgres: {condition: service_healthy}
      emulator-health: {condition: service_healthy}
    environment:
      DATABASE_URL: postgresql://app:app@postgres:5432/app
      EMULATOR_HOST: emulator:9010
      MISE_DATA_DIR: /cache/mise
      MISE_CACHE_DIR: /cache/mise-cache
      # One pad holds uv's cache AND the environment: hard links cannot cross mounts.
      UV_CACHE_DIR: /cache/uv/cache
      UV_PROJECT_ENVIRONMENT: /cache/uv/venv
      BUN_INSTALL_CACHE_DIR: /cache/bun
      CARGO_HOME: /cache/cargo
      RUSTUP_HOME: /cache/rustup
      CARGO_TARGET_DIR: /cache/cargo-target
    volumes:
      - mise:/cache/mise
      - mise-cache:/cache/mise-cache
      - uv:/cache/uv
      - bun:/cache/bun
      - cargo-home:/cache/cargo
      - rustup-home:/cache/rustup
      - cargo-target:/cache/cargo-target

  postgres:
    healthcheck:                     # over TCP: the image's first, temporary server has no TCP port
      test: ["CMD", "pg_isready", "-h", "localhost", "-U", "app"]
      interval: 5s
      timeout: 3s
      retries: 5
      start_period: 60s
      start_interval: 1s

  # `postgres` and `emulator` are defined in the project's own compose.yaml; this file only adds to them.
  # An image with no shell cannot run its own healthcheck. A sidecar carries it.
  emulator-health:
    image: docker.io/curlimages/curl
    command: [sleep, infinity]
    depends_on: [emulator]
    healthcheck:
      test: ["CMD", "curl", "-fsS", "http://emulator:9020/"]
      interval: 2s
      retries: 30

volumes:
  mise:         {x-allmyram: {pad: {scope: global, max: 10G}}}
  mise-cache:   {x-allmyram: {pad: {scope: global, max: 5G}}}
  uv:           {x-allmyram: {pad: {scope: global, max: 15G}}}
  bun:          {x-allmyram: {pad: {scope: global, max: 5G}}}
  cargo-home:   {x-allmyram: {pad: {scope: global, max: 5G}}}
  rustup-home:  {x-allmyram: {pad: {scope: global, max: 5G}}}
  cargo-target: {x-allmyram: {pad: {max: 10G}}}
```

`ci/job-setup.sh` installs tools into the pads, then runs whatever follows it. The elapsed-seconds stamps are what let you see where set-up time goes.

```sh
#!/usr/bin/env bash
set -euo pipefail
stamp() { echo "--- set-up: $1 (${SECONDS}s into the job)"; }
stamp "pod and services up"
# The tool manager itself lives in a pad, so only a runner's first job downloads it.
[ -x "$MISE_DATA_DIR/bin/mise" ] || curl -fsSL https://mise.run | MISE_INSTALL_PATH="$MISE_DATA_DIR/bin/mise" sh
export PATH="$MISE_DATA_DIR/bin:$MISE_DATA_DIR/shims:$PATH"
mise install;            stamp "tools"
uv sync --frozen;        stamp "python environment"
exec "$@"
```

`ci/job-steps.sh` is the driver: writers first and alone, then the rest longest first, several at a time, each bounded, each reported.

```sh
#!/usr/bin/env bash
set -uo pipefail
WRITERS=(generate-check)                       # rewrite files other steps read: first, one at a time
STEPS=(integration-test unit-test web-test rust-check lint typecheck)   # longest first
PARALLEL=${PARALLEL:-$(( $(nproc) / 2 > 0 ? $(nproc) / 2 : 1 ))}
STEP_TIMEOUT=${STEP_TIMEOUT:-20m}
out=$(mktemp -d /var/tmp/steps.XXXXXX)         # /var/tmp is on disk; /tmp is memory

run_one() {
  local name=$1 start=$SECONDS code=0
  timeout "$STEP_TIMEOUT" just "$name" >"$out/$name.log" 2>&1 || code=$?
  local line="--- $name exit $code $((SECONDS - start))s"
  # Under a lock, so two steps finishing together do not interleave.
  flock "$out/lock" sh -c 'echo "=== $1"; cat "$2"; echo "$3"; echo "$3" >>"$4"' sh "$name" "$out/$name.log" "$line" "$out/results"
}

for s in "${WRITERS[@]}"; do run_one "$s"; done
for s in "${STEPS[@]}"; do
  while (( $(jobs -rp | wc -l) >= PARALLEL )); do wait -n; done
  run_one "$s" &
done
wait

# The verdict comes from the results file, not from wait: every step must have
# reported, and every one must have exited 0.
echo "=== summary"; cat "$out/results"
want=$(( ${#WRITERS[@]} + ${#STEPS[@]} ))
[ "$(wc -l <"$out/results")" -eq "$want" ] && ! grep -qv ' exit 0 ' "$out/results"
```

Adapt it: this is a shape, not a library. It needs bash 4.3 or later for `wait -n` and `flock` from util-linux, which the image has. A writer step changes `/workspace`. If later steps must see the original tree, record the commit before the writers (`git rev-parse HEAD`) and restore to it afterwards, taking care not to delete ignored files your set-up created there. `nproc` in a job follows `--cpus` (it reported 2 for `--cpus 1`, and 8 and 16 for those). An even split is `nproc / PARALLEL` workers per step; better is to pass each step its own count (few for a serial or service-bound step, more for one that scales), through whatever variable that tool reads. Check how the project already sets that variable before you set it.

## Pads: what to put in them

A pad is a cache directory the runner keeps between jobs: `--pad NAME:PATH` (this repo) or `--global-pad NAME:PATH` (every repo on that runner), or a Compose volume marked `x-allmyram: {pad: …}`. At most 8 per job. Not at or under `/workspace`, `/proc`, `/sys`, `/dev`, `/.allmyram-probe` or `/.allmyram-artifacts` (where the job sees its artifacts directory), and not at `/` or `/tmp` itself.

For each tool, list **every** directory it writes and point each at a pad.

| Tool | Variables to point at pads |
|---|---|
| mise | `MISE_DATA_DIR`, `MISE_CACHE_DIR` (and install mise itself there) |
| uv | `UV_CACHE_DIR` and `UV_PROJECT_ENVIRONMENT`, both under one pad |
| Rust | `CARGO_HOME`, `RUSTUP_HOME`, `CARGO_TARGET_DIR` |
| bun | `BUN_INSTALL_CACHE_DIR` |
| Go | `GOMODCACHE`, `GOCACHE`, and `GOBIN` if the job installs tools (then add it to `PATH`) |
| Linters and other tools | their own cache variable (for example `GOLANGCI_LINT_CACHE`); look for one |

Rules that cost real time when missed:

- **`HOME` is `/tmp`, and `/tmp` is memory.** A tool that falls back to `~/.something` downloads into the job's memory limit every run, and it is discarded. The usage line warns when `/tmp` held over 256 MiB and names the directory.
- **`/workspace` is a fresh copy every run.** A virtualenv, `node_modules` or `target/` there is rebuilt every time.
- **Hard links do not cross mounts.** A package cache and the environment it installs into belong in one pad.
- **Tools shared across repos go in global pads; build output tied to this repo's code goes in a repo pad.**
- **Two jobs using one pad at once** each get their own copy; the last to finish becomes the saved version.
- **Concurrent steps sharing one environment race** if they have different lockfiles. Give a step with its own lockfile its own environment.
- A pad that went bad: add `:fresh` once to start it empty.
- A cancelled run, or one that never started, saves no pads.
- Pads are per runner. A different runner starts cold.
- A pad's `max` is soft: over it, or when the runner's disk runs low, old versions are deleted, so a pad can come back empty. A job must work from an empty pad.

## What the job's environment is

- User: an unprivileged uid with a passwd entry named `allmyram-job`, so tools that look up the user's name work. No root, no capabilities. No `apt-get`. Install with a user-level tool (mise, uv, cargo) into a pad, or pick a stock image that has the package. Images must come from a registry the runner allows (by default docker.io, ghcr.io, gcr.io, quay.io, registry.k8s.io and us-docker.pkg.dev) and be pullable without credentials; allmyram does not build images.
- `/workspace`: the snapshot as a git repository with exactly one commit, on the laptop's branch name, owned by the job's user. `git status` and `git diff` work with no extra configuration. No parents, tags or remotes. The job must set `user.name` and `user.email` before committing.
- The snapshot is taken from the git working tree you run `allmyram` in. Another commit means another checkout (a `git worktree`), and that commit must contain the job's files (`compose.allmyram.yaml`, scripts) or you pass `--no-compose --image` and an inline command.
- Not in the snapshot: anything `.gitignore` excludes. Git LFS files and very large trees are refused. Large untracked files that are not ignored are uploaded every run: ignore them.
- `/tmp` and `HOME`: memory, counted against `--memory`. Big scratch files go in `/var/tmp`, which is on disk. All of it is discarded at the end.
- `$ALLMYRAM_ARTIFACTS`: set in the job's own container only (services do not get it), naming an empty directory, `/.allmyram-artifacts`. What the job leaves there is archived when the run ends, however it ended, encrypted to this laptop's key, and fetched by `run` or `attach` into `./allmyram-artifacts/RUN`, or later by `allmyram artifacts RUN`. Links, special files and unreadable files are left out and counted. Over 1 GiB of content nothing is kept, and the run says why. A run that never started keeps none.
- Terminals: a pty under the sandbox ignores `VMIN`/`VTIME`. A read of an empty pty with `VMIN=0` blocks forever. Code that polls a pty must `select` or `poll` first. Give tests a timeout.
- The kernel is gVisor's. Tests that need host kernel features (`/proc/pressure`, real cgroups) fail only there.
- No Docker. A tool that asks `docker info` for anything gets "not found" and needs a fallback.

## Services and healthchecks

- The job is the `job` service plus everything it `depends_on`, transitively. Other services in the file do not run.
- All containers share one network namespace and one set of limits. Two services on the same port are refused.
- allmyram waits for `condition: service_healthy`. A healthcheck with only `test:` uses Docker's 30 s interval and delays the job at least 30 s: set `interval` and `start_interval`.
- Refused fields stop the run before sending, all listed at once, and `--dry-run` reports them too: `privileged`, `cap_add`, `devices`, `user`, `platform`, `network_mode`, `pid`, `ipc`, `extra_hosts`, `secrets`, `configs`, bind mounts, non-default networks, `build` without `image`, and `HTTP_PROXY`, `HTTPS_PROXY`, `NO_PROXY` or `ALLMYRAM_ARTIFACTS` in `environment`: the runner sets them. `--env` refuses those names too, one at a time, and a pad at or under `/.allmyram-artifacts` is refused (see Pads). Drop one for allmyram only with `!reset` in `compose.allmyram.yaml`, for example `user: !reset null`.
- Accepted and harmless: `ports` (the published side is ignored; to reach a port from the laptop use `--serve`, SKILL.md "Previews"), `expose`, `container_name`, `restart: "no"`. Warned and ignored: `mem_limit`, `cpus`, `deploy`, other `restart` policies. A named volume that is not a pad is per-run disk storage, gone with the run.
- You cannot read a service's log while the job runs. A service that fails to start shows the end of its log in `status` under `detail`.

## The proxy

Every container gets `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY` in both cases. `NO_PROXY` already holds `localhost`, `127.0.0.1`, `::1`, `0.0.0.0`, `::`, the run ID and every service name. The proxy reaches only public internet addresses.

- A recipe that unsets `NO_PROXY` (some projects do, to suit another sandbox) sends localhost and service traffic to the proxy, which refuses it. Make that unsetting conditional on the other sandbox.
- Use `localhost` or `127.0.0.1` in URLs. Some clients do not match `[::1]` against `NO_PROXY`.
- A tool that ignores proxy variables has no way out to the internet.
- Some HTTP libraries fail on any configured proxy if an optional dependency is missing (httplib2 without PySocks), whatever `NO_PROXY` says. A test that talks to its own loopback server may need to clear the proxy variables itself.
- Before blaming the platform for a proxy failure, print the variables at each layer (shell, tool manager, task runner) inside the job.

## Failures seen in real runs

| Symptom | Cause |
|---|---|
| `--image is required` with a `compose.allmyram.yaml` present | No base Compose file beside it |
| Tool says "already installed" but downloads every run | Its marker is in a pad and its payload is not |
| Dependencies reinstall every run | Environment in `/workspace`, or cache and environment on different mounts |
| A test passes alone and fails in the parallel run | Fixed sleep or tight timeout under load; report it |
| `403` from a request to localhost or a service | `NO_PROXY` was unset or overridden |
| Every test recipe runs single-worker | A variable you set replaced the project's own |
| A step hangs until the limit | pty read, or no timeout; bound it |
| `the tunnel could not reach the member`, or `could not reach runner` | Runner asleep or off; nothing was submitted |
| Exit 125 right after submit | A service never became healthy: `status` shows `StartFailed` and which |

## Measured costs

From one project's runs; use them for scale, not as promises.

- Trivial job, warm, same network: 2 to 4 s end to end.
- Set-up before the first step of the worked job above: 49 s with warm pads; a cold first run of the whole check took about 14 minutes against 11 to 12 warm.
- A Rust check: 147 s without a build-output pad, 17 to 19 s with one.
- Syncing 220 Python packages: 31 s copied across mounts, 13 s hard-linked within one pad.
- The same check, same flags: about 21 minutes on a busy 12-thread machine, about 14 on an idle 16-core one.
- A Mac runner stops its VM after 5 idle minutes; the next job waits for it to start.
