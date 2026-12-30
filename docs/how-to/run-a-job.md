# How to run a job on a runner

You need a [set-up laptop](set-up-the-laptop.md) and at least one
[runner](add-a-linux-runner.md). The [command line](../reference/cli.md)
reference lists every flag and exit code.

## Run a command

From anywhere inside a git working tree:

```sh
allmyram run --runner smaug --image docker.io/library/golang:1.27 -- go test ./...
```

The job runs against your working tree as it is now: tracked changes, plus
untracked files that `.gitignore` doesn't exclude. The directory a job's
artifacts are fetched to (below) is left out. Output streams back to your terminal, and
`allmyram run` exits with the job's exit status.

- If the job needs more than 4 CPUs or 4 GiB, add `--cpus` and `--memory`.
- If it should run in a subdirectory, add `--workdir DIR`, relative to the
  repo's top level.
- If it needs environment variables, add `--env K=V` for each.
- If it may run longer than the runner's default (normally 2 hours), add
  `--time-limit`.

The image must be in a registry on the runner's allowlist and pullable
without credentials. A snapshot holding Git LFS files is refused, naming
the files. A snapshot is also refused when its files plus the `.git` directory the
runner stores beside them (its objects, index and the rest) exceed the runner's workspace limit (8 GiB unless
its owner set another); the refusal says how much is files and how much is
`.git`, unless the files alone are over.

If the job runs git, `/workspace` is a repository of one commit, the
snapshot, so `git status`, `git diff`, `git ls-files` and `git rev-parse
--show-toplevel` work. If the job needs history (`git log` beyond the
snapshot, `git describe` with tags, a diff against another branch), it can't
have it: the repository has no parents, tags or remotes. If the job commits,
give git an identity first (`user.name` and `user.email`): the repository
has none. The
[reference](../reference/cli.md#the-jobs-workspace) lists what git sees.

The command runs through the image's entrypoint, as `docker run IMAGE
COMMAND` does. Images without one, such as `golang`, run the command
itself. Before Compose support, allmyram replaced the image's entrypoint
with the command; if your image has an entrypoint and the command should
run without it, use `--entrypoint ""` to run the command directly, as with
`nerdctl run`, or give the job a Compose service with `entrypoint: []` (see
below).

If the repo has Compose files, `run` reads them first; see the next
section. Add `--no-compose` to ignore them.

## Run with your Compose services

If your repo already describes its services in Compose, a job can run with
them: allmyram starts the services your job depends on beside it, waits
for the ones it needs healthy, then runs your command.

Add a service named `job` for the job itself, in `compose.allmyram.yaml`
beside your `compose.yaml` (allmyram loads it last, and Docker doesn't read
it):

```yaml
services:
  job:
    image: docker.io/library/python:3.14
    profiles: [allmyram]   # keeps `docker compose up` from starting it
    depends_on:
      postgres: {condition: service_healthy}
    environment:
      DATABASE_URL: postgresql://app:app@postgres:5432/app
```

Then run from anywhere in the repo, without `--image`:

```sh
allmyram run --runner smaug --memory 8G -- just check
```

The job is the `job` service plus every service it depends on, as
`docker compose run job just check` would start; other services don't run.
Your command replaces the service's `command`. Containers reach each other
by service name. [Compose files](../reference/compose.md) lists what
allmyram does with every field.

- If you want to see what your Compose files became without running
  anything, add `--dry-run`; it prints the job as JSON and needs no
  `--runner`.
- If the job must wait until a service is ready, give that service a
  `healthcheck` and depend on it with `condition: service_healthy`. Set
  its timings: as in Docker, the first check runs one interval after the
  service starts, so a healthcheck that sets only `test` holds the job
  back 30 seconds. Check the way the job will connect: Postgres's image
  first runs a temporary server that listens only on its unix socket, so
  `pg_isready` without `-h localhost` can pass before the real server
  takes TCP connections. For example:

    ```yaml
    healthcheck:
      test: ["CMD", "pg_isready", "-h", "localhost", "-U", "app"]
      interval: 5s
      start_period: 60s
      start_interval: 1s
    ```

- If a service's image has no shell or no tool to check itself with, add
  a small probe service whose image does: have it sleep (`command:
  ["sleep", "infinity"]`), make it depend on the original service, and
  give it the healthcheck instead, reaching the original service by its
  name. Make the job (and anything else that waits) depend on the probe
  with `condition: service_healthy`, since the original service has no
  healthcheck and allmyram refuses waiting for it to be healthy. The
  probe's own `depends_on` is what brings the original service into the
  run; without it, nothing starts the service and the probe never passes.
- If allmyram refuses a field, or you need a value that differs on the
  runner, redefine it in `compose.allmyram.yaml`. Compose's `!reset` drops
  a field, such as `user: !reset null`.
- If your Compose files are named or placed differently, add
  `--compose-file FILE` for each, in order. `COMPOSE_FILE` in your
  environment works too; in `.env` it doesn't, as in nerdctl.
- If a `${VAR}` in your Compose files needs a value, set it in a tracked
  `.env` or write it into `compose.allmyram.yaml`: allmyram doesn't read
  your shell's environment, or a `.env` or Compose file that git ignores
  (see [Compose files](../reference/compose.md#which-files)). If the job's
  container needs a variable from your shell, pass it with
  `--env NAME=value`.
- If the job's service has another name, add `--service NAME`.
- If you want a cache volume kept between jobs, make it a pad on the
  top-level volume and mount it on the `job` service (see
  [Keep caches between jobs](#keep-caches-between-jobs)):

    ```yaml
    services:
      job:
        environment:
          UV_CACHE_DIR: /cache/uv
        volumes:
          - uv-cache:/cache/uv
    volumes:
      uv-cache:
        x-allmyram: {pad: {scope: global, max: 10G}}
    ```

- If two services listen on the same port, change one: every container
  shares one localhost. allmyram refuses ports the services declare twice.
- Services share the job's `--cpus` and `--memory`, so raise them to cover
  everything.
- If the image has an entrypoint you don't want the command to run
  through, set `entrypoint: []` on the `job` service.

`--image`, `--entrypoint`, `--env`, `--workdir`, `--pad` and `--global-pad`
apply on top of the `job` service. If the repo has Compose files but no
`job` service, `--image` runs your command alone and says so.

Every service in the files needs `image:` or `build:`, as in nerdctl and
Docker, and every service the job runs, the `job` service included, needs
`image:`, since allmyram doesn't build images. A service with only
`build:`, or a `provider:` service with neither, is fine as long as the
job doesn't depend on it. The Compose
files, and any file they read, must be inside the repo.

### While services start

Nothing more prints until the job's own command starts. Meanwhile
`allmyram status` shows the state `WaitingForServices` and, in
`waiting_for`, the services still being waited for. Ctrl-C and
`allmyram cancel` work as usual, and the time limit is already counting.

If a service exits, or fails its healthcheck `retries` times, the run ends
with exit status 125, and the message names the service with the last
check's output and the end of the service's log.

## Follow a run again

If the laptop sleeps or loses its network, `run` reconnects and carries on
where it left off. If the client was killed, the run keeps going; follow it
again with its run ID:

```sh
allmyram attach --runner smaug r-0dc462353afcf868
```

To check a run without following it:

```sh
allmyram status --runner smaug r-0dc462353afcf868
```

If the command may be killed before the run ends, as when it runs in the
background or under an agent's time limit, add `--detach`. `run` then
exits as soon as the runner has accepted the run, with the run ID alone on
stdout, and the run goes on whatever happens to the client:

```sh
id=$(allmyram run --runner smaug --detach \
  --image docker.io/library/golang:1.27 -- go test ./...) &&
  allmyram attach --runner smaug "$id"
```

`attach` prints the output, fetches the artifacts and exits with the job's
exit status; [Detached runs](../reference/cli.md#detached-runs) lists what
else moves to later commands.

## Show a web app running on a runner

If you want to open a web app in your laptop's browser while it runs on a
runner, make its server the job's command, declare its port with `--serve`,
and forward to it. The server must listen on `0.0.0.0`: one listening only
on `127.0.0.1` cannot be reached.

```sh
id=$(allmyram run --runner smaug --detach --serve 8000 \
  --image docker.io/library/python:3.14 -- python -m http.server 8000) &&
  allmyram forward --runner smaug "$id" 8000
```

`forward` waits until the server accepts a connection, saying what it is
waiting for, then prints the URL and stays running:

```
http://localhost:53124
```

Open it in a browser. Leave `forward` running while you use the app; Ctrl-C
ends the forward and leaves the run going. When you are done, stop the run:

```sh
allmyram cancel --runner smaug "$id"
```

- If you want the same URL every time, add `--local PORT` to `forward`.
- If the app takes a database or another service, describe it in Compose as
  [above](#run-with-your-compose-services); `--serve` and `--detach` work the
  same.
- If you have changed the code, cancel the run and send a new one: a run
  keeps the snapshot it started with.
- If the set-up is slow, run it first as a job without `--serve`, with the
  same [pads](#keep-caches-between-jobs). A preview starts from the pads that
  job published. A preview that is cancelled or stopped as unused publishes
  none of its own.
- If the run stops while you are still looking, read how it ended before you
  change anything. `Idle` means it sat unused for its idle length, 30 minutes
  unless you pass `--idle`: raise that. A new connection, and bytes moving on
  one, count as use; a `forward` with no browser talking to it does not.
  `TimedOut` means the time limit, normally 2 hours: raise `--time-limit`.
  `OOMKilled` means it went over its memory limit: raise `--memory`.
  `Completed` or `Error` means the server itself exited: read its output with
  `allmyram attach`.

`forward` says how the run ended and exits; for one stopped as unused the
status is 122, and Hoard shows the run as **stopped: unused**. The
[reference](../reference/cli.md#allmyram-forward) has the details.

## Get files back from a job

A job that has files to hand back, such as screenshots or test reports,
writes them into the directory `$ALLMYRAM_ARTIFACTS` names:

```sh
allmyram run --runner alpha --image docker.io/library/golang:1.27 -- \
  sh -c 'go test -json ./... > "$ALLMYRAM_ARTIFACTS/tests.json"'
```

When the run ends, `run` fetches them into
`./allmyram-artifacts/RUN` and says so; add `--artifacts-dir DIR` to put
them in `DIR/RUN` instead. `attach` does the same. If the fetch was
interrupted or failed, `run` prints the command that fetches them later,
such as:

```sh
allmyram artifacts r-0dc462353afcf868
```

Only this laptop can fetch them, and the runner keeps them for 24 times
the run's duration (at least an hour, at most a week). Over 1 GiB, none
are kept. `allmyram runs` shows what each run kept, in `ARTIFACTS`. The
[reference](../reference/cli.md#allmyram-artifacts) has the details.

### Example: the pictures in these docs

The pictures of Hoard, the Mac app, on this site are artifacts. A recipe in
allmyram's own repository, `just app-screenshots`, takes them on a Mac
runner that takes native macOS jobs.

The recipe generates the Xcode project and the made-up hoard in a temporary
copy of the repo, and submits a [native macOS
job](../reference/mac-runner.md#native-macos-jobs) from there. This is the
command it runs for you, with `alpha` as the runner and the clone in
`/src/allmyram`:

```sh
allmyram run --runner alpha --target macos \
  --artifacts-dir /src/allmyram/build/app-screenshots -- \
  /bin/bash app/macos/UITests/run-ui guest-screenshots
```

In the guest, `run-ui` runs the app's UI tests, which take over the guest's
screen and leave yours alone. Then it writes each picture the tests took to
the artifacts directory:

```sh
sips -s format png "$out/$file" --out "$ALLMYRAM_ARTIFACTS/$name.png"
```

When the run ends, `allmyram run` fetches them and says where they are:

```text
allmyram: run r-b9323f39f291d115's artifacts (10 files, 1.0 MiB) are in /src/allmyram/build/app-screenshots/r-b9323f39f291d115
```

![Hoard's window on the Runs tab, with a failed run selected](../images/hoard/runs-light.png#only-light){ width="1024" height="678" }
![Hoard's window on the Runs tab, with a failed run selected](../images/hoard/runs-dark.png#only-dark){ width="1024" height="678" }

A job can hand back files when it fails, too. If a test fails, `run-ui` copies
Xcode's result bundle to `$ALLMYRAM_ARTIFACTS` before it exits, and you can
open the bundle in Xcode to see what went wrong.

## If a command cannot reach the runner

Commands reach runners through a small background process, `allmyram
tunnel`, that they start themselves and that exits when nothing uses it (see
[the tunnel](../reference/cli.md#the-tunnel)). If a command says the tunnel
could not start or reach the runner, its error names the tunnel's log. If you want to
see what it did, run the command again with `--verbose`, which prints the
log's path, and read the file.

If you think the tunnel is stuck, kill it. It comes back by itself the next
time a command needs it:

```sh
pkill -f 'allmyram tunnel'
```

The commands running at that moment lose their connection; `run` and `attach`
reconnect. If a command says the tunnel holder is wedged, the error gives its
process ID: `kill -9` that process and run the command again.

## Stop a run

Press Ctrl-C in `run` or `attach`. allmyram cancels the run and waits for
the runner to confirm; press it again to stop waiting. From another
terminal:

```sh
allmyram cancel --runner smaug r-0dc462353afcf868
```

## Keep caches between jobs

If a job spends its time downloading dependencies or rebuilding, give it
scratch pads. A pad is a directory the runner keeps between jobs. Linux
runners have them; a Mac runner refuses jobs that ask for pads.

```sh
allmyram run --runner smaug --image docker.io/library/rust:1.91.0-slim \
  --pad target:/work/target --global-pad cargo-home:/cache/cargo \
  --env CARGO_TARGET_DIR=/work/target --env CARGO_HOME=/cache/cargo \
  -- cargo test
```

- Use `--pad` for caches that belong to this repo, like a build directory.
  A branch starts from its own latest version; a new branch starts from
  the repo's most recently written branch.
- Use `--global-pad` for caches every repo on the runner can share, like a
  package registry.
- If a cache has gone bad, add `:fresh` to start it empty once.
- If a job should read a cache without changing it, add `:ro`.
- If you want a warning when a cache grows past a size, add `:max=SIZE`.
- If a tool keeps its downloads under the home directory, point it at a
  pad with the tool's own setting, as `CARGO_HOME` does above. A job's home
  is `/tmp` unless the job sets `HOME`, and the job's own files are
  discarded when it ends, so such a tool downloads everything again on
  every run. In most images `/tmp` is held in memory, so what the tool
  keeps there also counts against the job's memory limit
  ([why](../explanation/how-allmyram-runs.md#where-a-containers-writes-go)). Some tools
  need more than one setting: rustup keeps its toolchains under
  `RUSTUP_HOME`, apart from `CARGO_HOME`.
- The job runs as an unprivileged user that the image's `/etc/passwd` does
  not name. allmyram adds it as `allmyram-job` (home `/tmp`) to a read-only
  copy of the image's `/etc/passwd` and `/etc/group`, so `ssh-keygen`,
  libpq and Python's `getpass` find a user name, whatever tools the image
  has ([details](../reference/compose.md#the-jobs-user-and-group)).

`allmyram status` shows what became of each pad. A run that was cancelled,
stopped as unused (see [Show a web
app](#show-a-web-app-running-on-a-runner)), failed to start, ended before its
job's own container started (while it waited for its services, say), lost its
sandbox, or was cut off by a runner restart publishes nothing. [How allmyram
runs](../explanation/how-allmyram-runs.md#scratch-pads)
explains how pads are cloned and published.

## See what a job used and threw away

When the job ends, `allmyram run` prints one line to stderr about what the
run used:

```
allmyram: run r-5a90512c06d06232 used 2.0 GiB of memory at its peak and 1m30s of CPU time; /tmp held at most 1.3 GiB in memory, and at most 30.0 MiB sat on disk outside /workspace and pads
```

It says the most memory the job used (its `/tmp` counts, because `/tmp` is
memory), the CPU time it used, the most its `/tmp` held, and the most that
sat on disk outside `/workspace` and your pads. Both of the last two are
discarded when the job ends. `allmyram status` shows the same figures as
JSON, under `usage`
([fields](../reference/cli.md#allmyram-status-output)), and while the job runs
it shows the figures so far.

Quiet runs print only that line. When `/tmp` held more than 256 MiB, or the
job wrote more than 256 MiB outside `/workspace` and pads, a second line
names where and says what to do:

```
allmyram: run r-5a90512c06d06232 held 1.3 GiB in /tmp (memory, counts against --memory), largest /tmp/.rustup 1.3 GiB; a cache there belongs in a pad (see --pad)
```

- If the line is about `/tmp`, that is memory. It counts against `--memory`,
  so a cache there can be what pushes a job over its limit, and it is gone
  at the end, so the next run downloads it again.
- If the line is about disk, the job wrote files that are gone at the end.
  Nothing caps them yet: they use the runner's disk while the job runs.
- Either way, a cache belongs in a pad. Point the tool's own setting at a
  pad, as [Keep caches between jobs](#keep-caches-between-jobs) shows.
  The `largest` directory is where to look. For `/tmp/.rustup`, that is
  `RUSTUP_HOME`.
- If the line says "at least", the runner could not look at every file in
  time, so a larger directory may exist.

The disk figure covers the container's root filesystem. A directory the
image declares as a `VOLUME`, such as `/var/lib/postgresql`, is a mount of
its own and is not counted. An image whose `/tmp` has files in it, or
declares it a `VOLUME`, has no memory `/tmp`: the first counts it as disk,
the second not at all.

The figures are samples taken while the job ran, every 10 seconds, so a job
that writes a lot only in its last seconds can be under-reported. A runner
that doesn't measure these, or a run it could not measure, prints nothing
about them. [How allmyram measures this](../explanation/how-allmyram-runs.md#what-a-job-left-behind)
says how, and the [reference](../reference/linux-runner.md#the-probe) says
what runs in your container to do it.

## Use the GPU (beta)

On a runner [with a GPU](give-a-runner-a-gpu.md), add `--gpu`. Only the
job's own container gets the GPU. Runners installed with
`allmyram-warden install` have no GPU set up yet, so they refuse `--gpu`.
