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
untracked files that `.gitignore` doesn't exclude. Output streams back to your terminal, and
`allmyram run` exits with the job's exit status.

- If the job needs more than 4 CPUs or 4 GiB, add `--cpus` and `--memory`.
- If it should run in a subdirectory, add `--workdir DIR`, relative to the
  repo's top level.
- If it needs environment variables, add `--env K=V` for each.
- If it may run longer than the runner's default (normally 2 hours), add
  `--time-limit`.

The image must be in a registry on the runner's allowlist and pullable
without credentials. A snapshot holding Git LFS files is refused, naming
the files.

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

`allmyram status` shows what became of each pad. A run that was cancelled,
failed to start, or was cut off by a runner restart publishes nothing. [How allmyram runs](../explanation/how-allmyram-runs.md#scratch-pads)
explains how pads are cloned and published.

## Use the GPU (beta)

On a runner [with a GPU](give-a-runner-a-gpu.md), add `--gpu`. Only the
job's own container gets the GPU.
