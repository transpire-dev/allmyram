# Jobs from Compose

## Intent

A repo that already describes its services in Compose should be able to run
its checks on the hoard without describing them again. Transpire is the
first user: most of `just check` needs the Spanner emulator and Postgres,
which its `docker-compose.yml` already defines, and today an allmyram job
has no way to ask for them. `job.Job` has had `Services` since Plan 1, but
nothing outside the runner's tests can set it.

The callers are mostly agents, so the interface is the CLI, kept pleasant
for a person (kata's CLI is the model). Behind the CLI sits a Go API shaped
to be published: the CLI is a thin layer over it.

This design settles the job spec format question of the
[design](2026-11-22-allmyram-design.md) ('Follow-up designs', kata sqg7) for
jobs with services: a job's environment is described in Compose.

## Goals

- `allmyram run -- just check`, run in transpire, gets the emulator and
  Postgres it needs from transpire's own Compose files, with no allmyram
  configuration beyond a small Compose override file.
- What the repo's Compose file says is used as written. Where allmyram needs
  something different, the repo redefines it in Compose, using Compose's own
  override rules.
- Whatever an agent or a person knows about Compose holds: merging, profiles,
  `${VAR}` interpolation and `.env` behave as `docker compose` does.
- A job's containers find each other by service name.
- A job's command starts once the services it depends on are healthy.
- The Go API describes a job, and builds one from Compose, in packages that
  can be published.

## Non-goals

- Building images (`build:`). The job and its services use published images.
- Real networking between a job's containers. They share one pod and one
  localhost; see Limits.
- Secrets. Values in a job's environment travel in the job request like any
  other setting.
- A stable wire protocol. Client and runner versions must match (kata vqjz).
- Per-service resource limits. The job's limits cover the whole pod, as
  today.
- The toolchain image transpire's job needs, and the `.git` directory
  `generate-check` needs. Both are separate work.
- Agent output conventions for the CLI as a whole (a kata-style `--agent`
  status line). This design adds only `--dry-run`.

## Anti-goals

- Accepting a Compose field and quietly doing something other than what
  Compose means by it. A field allmyram can't honour is refused, naming the
  service and the field.
- An allmyram config file that repeats what the Compose file already says.
- Needing Docker on the machine that submits the job.

## Constraints

- The runner never parses Compose. The client loads Compose and submits a
  `job.Job`; the runner and warden see only that type, as today.
- No cgo.
- A job's containers share one pod: one network namespace, one cgroup
  (`--cpus` and `--memory` bound the sum), gVisor, and the runner's egress
  proxy as the only way out.
- The job's own container runs as the runner's uid with no capabilities and
  `HOME=/tmp`. Services run as their image's user with containerd's default
  capabilities, inside gVisor (`internal/warden/podspec.go`).
- Every image is checked against the runner's registry allowlist and must be
  pullable without credentials.
- A Mac runner refuses jobs with pads.
- The module path is `allmyram` and everything is under `internal/` today.
  Publication renames the module once (Gavin); the packages here are shaped
  for that and live outside `internal/` so the rename is all that's left.

## Approaches

Gavin chose A.

- **A. `compose-spec/compose-go/v2` (chosen).** It loads, merges, interpolates
  and applies profiles exactly as `docker compose`. allmyram translates its
  project model into `job.Job` and refuses what it doesn't support. Cost: a
  dozen modest dependencies (v2.17.0: YAML, JSON schema, mapstructure,
  logrus, go-shellwords, distribution/reference), and a long but simple list
  of refused fields.
- **B. Parse a subset of Compose ourselves.** Small and explicit, but we would
  reimplement merging, profiles and interpolation, and every difference from
  Docker is a surprise someone hits later.
- **C. Shell out to `docker compose config --format json`.** Exact semantics
  for no code, but every machine that submits a job would need Docker.

## The model: `allmyram run` is `docker compose run`

A job is one Compose service, the **job service**, run with the command given
after `--`, plus every service it depends on. This is what `docker compose
run SERVICE CMD` does: it starts the target's dependencies and nothing else,
whatever profiles say. Services the job doesn't depend on are not loaded into
the job and not checked, so transpire's fake Gmail server (which has
`build:`) doesn't get in the way of a job that never asks for it.

For transpire, the override file is the only new configuration:

```yaml
# compose.allmyram.yaml
services:
  job:
    image: registry.example/transpire-dev:2026-11
    profiles: [allmyram]          # keeps `docker compose up` from starting it
    depends_on:
      spanner-emulator-health: {condition: service_healthy}
      postgres: {condition: service_healthy}
    environment:
      SPANNER_EMULATOR_HOST: spanner-emulator:9010
      POSTGRES_SERVER_URL: postgresql+psycopg://transpire:transpire@postgres:5432
      UV_CACHE_DIR: /cache/uv
    volumes:
      - uv-cache:/cache/uv

  spanner-emulator:
    image: gcr.io/cloud-spanner-emulator/emulator:1.5.56

volumes:
  uv-cache:
    x-allmyram: {pad: {scope: global, max: 10G}}
```

```sh
allmyram run --runner smaug --cpus 8 --memory 12G -- just check
```

The existing `spanner-emulator-health` service (curl, `sleep infinity`, a
healthcheck against `spanner-emulator:9020`) works unchanged once names
resolve; that is how transpire already gets readiness for a distroless image.

## Finding the Compose files

- With no `--compose-file`, the client looks the way `docker compose` does:
  from the current directory upward for `compose.yaml`, `compose.yml`,
  `docker-compose.yaml` or `docker-compose.yml`, plus the matching override
  file, using compose-go's own discovery. It stops at the repo's top level.
  If it finds them and a `compose.allmyram.yaml` (or `.yml`) sits beside
  them, that is loaded last.
- `--compose-file FILE` (repeatable) replaces discovery, in order, as
  `docker compose -f` does.
- `--no-compose` skips Compose entirely.
- Interpolation reads the laptop's environment and the project's `.env`, as
  Docker does. Those values end up in the job request.
- The project directory must be inside the repo, so paths Compose resolves
  relative to it (`env_file`) are files the client can read; `env_file`
  contents are read on the laptop and become environment.

## Choosing the job service

- `--service NAME` names it; the default is `job`.
- Compose found and the job service exists: the job is that service plus its
  dependencies, followed through `depends_on` transitively.
- Compose found, no job service, and `--image` given: the job runs as today
  with no services, and the client says on stderr that it found Compose
  files but no service named `job`.
- Compose found, no job service, no `--image`: refused, naming the service it
  looked for and the files it read.
- No Compose: as today; `--image` is required.

Flags apply on top of the job service, the way `docker compose run` flags do:
`--image` replaces its image, `--env` adds or replaces variables, `--workdir`
sets its working directory, `--pad` and `--global-pad` add pads. `--cpus`,
`--memory` and `--time-limit` are the pod's, as today.

## Translating a service

Every service field is in exactly one of three lists. The lists are the
contract; the reference page documents them.

**Used:**

| Field | Becomes |
|---|---|
| `image` | the container's image; checked against the allowlist |
| `command`, `entrypoint` | CRI `Args` and `Command`, with Compose's meaning: `entrypoint` replaces the image's entrypoint, `command` replaces only its default args, and an unset field keeps the image's. The job service's `command` is replaced by the command after `--`, and its entrypoint is kept, as `docker compose run` does. `job.Job` and `job.Service` therefore carry `Entrypoint` and `Command` separately; today the warden puts `Command` in CRI `Command`, which drops the image's entrypoint. |
| `environment`, `env_file` | the container's environment |
| `working_dir` | the container's working directory; for the job service it must be inside the workspace |
| `healthcheck` | the readiness check (below) |
| `depends_on` | which services the job needs, and when its command may start (below) |
| `hostname`, `container_name`, network `aliases` on the default network | extra names in the pod's hosts file |
| `ports` (container side), `expose` | the ports the service listens on, for the clash check |
| `volumes`, named volumes only | per-run storage, or a pad when the volume says so (below) |
| `profiles` | nothing: selection follows `depends_on` |

**Ignored, and documented as ignored** (they have no meaning in a pod that
lives exactly as long as its run): the published side of `ports`, `labels`,
`restart`, `logging`, `stop_grace_period`, `x-*` fields other than
`x-allmyram`.

**Refused**, naming the service and field: everything else. In particular
`build` (without an `image` allmyram can pull), bind mounts and `tmpfs`
volumes, `privileged`, `cap_add`, `devices`, `network_mode`, `networks`
other than the default, `pid`, `ipc`, `user`, `platform`, `mem_limit`,
`cpus` and `deploy.resources`, `extra_hosts`, `secrets`, `configs`, and
`depends_on` with `condition: service_completed_successfully`.

`--gpu` stays a flag; Compose's GPU syntax is refused.

## Readiness

`job.Service` gains a healthcheck (test, interval, timeout, retries,
start period, start interval), `depends_on` with a condition per
dependency, and its extra names. `job.Job` gains the same `depends_on` and
extra names for the job's own container. `ReadyTCPPort`, reserved and
refused since Plan 1, is removed. `depends_on: service_healthy` on a service
with no Compose healthcheck is refused; an image's own `HEALTHCHECK` is not
read.

Service names must pass `job.Validate` (lowercase DNS labels, `main`
reserved). A Compose service name that doesn't is refused by name; Compose
allows underscores and capitals, allmyram doesn't map them.

The warden starts services in dependency order. A service whose dependents
need it `service_healthy` must pass its healthcheck before they start; the
warden runs the check with CRI `ExecSync` in that service's container,
following Docker's rules: `CMD` runs the argv, `CMD-SHELL` runs it under
`/bin/sh -c`, `NONE` disables the check, and Docker's defaults apply to
unset timings. `service_started` waits only for the container to start.

The job's command starts when its own dependencies are satisfied. While it
waits, the run is in its starting state: cancel works, the time limit runs,
and `allmyram status` says which services it is waiting for. A service that
exits, or fails its check `retries` times after its start period, ends the
run with a start failure that names the service and gives the last check's
output and the tail of the service's log.

A dependency whose healthcheck can't run in its image (no shell for
`CMD-SHELL`, no `curl`) fails that way too; the fix is the repo's, in
Compose, as transpire's health sidecar already shows.

## Names

The warden writes a hosts file for each run and mounts it read-only at
`/etc/hosts` in every container of the pod, as the kubelet does. It maps
`localhost`, the pod's hostname, and every service's name, `hostname`,
`container_name` and aliases to `127.0.0.1` and `::1`. All of them are
already, or become, entries in the job's `NO_PROXY`, so connections to them
skip the egress proxy.

## Limits of one shared localhost

- Two containers can't listen on one port. The client refuses a job whose
  declared ports (`ports` container side and `expose`, by protocol) overlap,
  naming both services. Clashes on undeclared ports show up as a start
  failure.
- Services and the job share the job's memory and CPU limits. The default
  4 GiB will be too little for transpire's check; the job sets `--memory`.
- Real networking between containers (a pod per service, experiment 6) is
  possible later and nothing here rules it out.

## Volumes and pads

A named volume used by any selected service is per-run storage by default:
the path is writable and empty at start, and its contents go with the run.
This is the closest a run can come to Docker's named volume without sharing
data between runs, and it lets transpire's `postgres-data` and
`spanner-omni-data` volumes stand unchanged.

A volume becomes a pad when the top-level volume says so:

```yaml
volumes:
  uv-cache:
    x-allmyram:
      pad: {scope: global, max: 10G}   # scope: repo (default) or global
```

The pad's name is the volume's name. `ro` is the mount's own Compose option
(`uv-cache:/cache/uv:ro`). `fresh` is a one-off, so it stays on the command
line: a `--pad` or `--global-pad` naming a Compose pad replaces that pad's
settings for this run (`--global-pad uv-cache:/cache/uv:fresh`). Pads are
mounted only into
the job service; a pad volume used by another service is refused. A Mac
runner refuses pads, as today.

## `--dry-run`

`allmyram run --dry-run [flags] -- CMD` loads Compose, applies the flags,
validates, and prints the resolved `job.Job` as JSON on stdout without
contacting a runner. It is how an agent or a person sees what their Compose
files became, and the tests' main surface for the translation.

## The Go API

- `internal/job` moves to `job/`, outside `internal/`, and is documented as
  a public package: `Job`, `Service`, `Healthcheck`, `Pad`, `Limits` and
  `Validate`. Its JSON form stays the wire form.
- `job/compose` holds the loader, so `job` itself stays free of compose-go:

  ```go
  // Load builds the job for service from the Compose files opts finds or
  // names, with command as the job service's command.
  func Load(ctx context.Context, opts Options) (job.Job, error)

  type Options struct {
      Dir     string   // where discovery starts; the client's working directory
      RepoTop string   // discovery stops here
      Files   []string // replaces discovery when set
      Service string   // default "job"
      Command []string
      Env     map[string]string // interpolation environment; nil means os.Environ
  }
  ```

  Refusals are a typed error listing every problem found, so a caller sees
  all of them at once.
- The CLI's `run` calls `compose.Load`, applies its flags to the result and
  submits it. Submitting and attaching from Go stay in `internal/client` for
  now.

## Experiments first

Before the plan's code tasks, on smaug and in the Mac runner's VM, through
the warden's CRI path:

1. A mount at `/etc/hosts` in the container config replaces containerd's
   default under runsc, and names in it resolve for glibc and musl images.
2. `ExecSync` runs a healthcheck in a service container under runsc, with a
   timeout that works.
3. `postgres:18` and the Spanner emulator start in one pod under runsc as
   services, with a named volume's path writable in Postgres's image, and
   transpire's `scripts-test` reaches Postgres by name.

The experiments gate the tasks that depend on them. If one fails, the plan
stops there and the design comes back to Gavin. The fallbacks in view:
for names, the job's environment uses `localhost` and service names don't
resolve (Compose files that rely on names need an override); for
readiness, the healthcheck runs in a small probe container the warden adds
to the pod instead of in the service's own.

## Changes to other documents

- Design doc, 'Follow-up designs': the job spec format points here.
- `docs/how-to/run-a-job.md` gains a section on jobs with Compose services.
- `docs/reference/cli.md` documents the new `run` flags.
- A new reference page lists the used, ignored and refused Compose fields.
- `docs/explanation/how-allmyram-runs.md`: services share the pod's
  localhost, readiness, and the hosts file.

## Left to the builder

- How the warden's wait for readiness fits its Create and the runner's
  state machine, within the rules above.
- Where per-run volume storage lives (the container's writable layer or a
  directory beside the workspace), and whether it counts against memory
  under gVisor's overlay; experiment 3 says which.
- The exact discovery calls in compose-go, and how its errors are reworded
  into allmyram's.
- Whether service logs reach the client during a run; today each service
  writes `<name>.log` beside the job's.

## Left open

- `build:`: building images on a runner, or with a registry the runner can
  pull from.
- Bind mounts of paths inside the repo (transpire's fake Gmail server mounts
  test fixtures).
- Secrets, and credentials for private registries.
- `service_completed_successfully`, for one-shot setup services.
- Per-service limits.
- Real networking between a job's containers.
