---
name: using-allmyram
description: Use when allmyram is installed and a task has slow, heavy or parallel work (a test suite, a compile, a full check, a bisect, a fan-out) that could run on the owner's other machines, when deciding whether or how to split such work, when writing a compose.allmyram.yaml, pads or run limits, when the user should try a web app running on a runner, or when an allmyram run was slow, was refused, or exited 122, 123, 124, 125, 126 or 130.
---

# Using allmyram

## Overview

`allmyram run` sends a snapshot of the git working tree to one of the owner's machines (a runner in their hoard) and runs a command there in a sandbox. Output streams back and `run` exits with the job's exit status.

Three judgments decide whether a run helps: **what to send**, **how to split it**, and **how to send it**. The CLI's help covers the flags. This skill covers what the help cannot tell you. Details and a worked example are in [reference.md](reference.md).

Core principle: **a job returns a verdict, a log, and only the files it puts in `$ALLMYRAM_ARTIFACTS`.** Send work whose result is "passed or failed, and here is why", with reports or screenshots alongside when they help.

## 1. What to send

A job gets: tracked and untracked-but-not-ignored files, an image, a command, limits. It runs as an unprivileged user with no root, no Docker, no secrets, and the internet only through an HTTP proxy. It gives back: output, an exit status, and the files it writes into the directory `$ALLMYRAM_ARTIFACTS` names, which land on the laptop in `./allmyram-artifacts/RUN` (section 3). Every other file it writes is discarded.

| Work | Send it? | Why |
|---|---|---|
| Test suite, compile, full check that takes minutes | Yes | The result is a verdict. This is what it is for. |
| Several suites, versions or commits at once | Yes | See section 2 before splitting. |
| A check that regenerates files and fails on a diff | Yes | `/workspace` is a one-commit git repository, so `git diff --exit-code` works. |
| Anything under about ten seconds locally | No | A trivial job costs 2 to 4 s before it starts, plus set-up. Run it here. |
| A report, screenshot, result bundle or binary from a slow job | Yes | Write it into `$ALLMYRAM_ARTIFACTS`; it comes back to `./allmyram-artifacts/RUN`. Over 1 GiB, nothing is kept. |
| Formatter or code generator meant to change your tree | No | Artifacts land beside the tree, not in it; you would copy them back. Run it here. |
| Needs credentials, a private registry or ignored files (`.env`) | No | Compose `secrets` are refused and there is no safe way to hand a job a credential; untracked ignored files are not in the snapshot. |
| Needs Docker, root, `apt-get`, real cgroups | No | Refused or impossible in the sandbox. |
| Interactive: a debugger, a shell, stdin | No | No stdin and no attach-to-shell. |
| Needs git history, tags or another branch | No | The job has one commit and no remotes. |
| GPU | Ask the owner | `--gpu` is beta and most runners refuse it. |
| A web app for the user to try in a browser ("does this do what you mean?") | Yes, as a preview | `--serve` and `allmyram forward`: see "Previews" in section 3. |
| A database or other non-web service you or other jobs use from outside the run | No | Previews are for the user's browser; runs cannot reach each other. |
| macOS-only work (`xcodebuild`, a macOS test) | Yes, on a Mac with native jobs | `--target macos`: see "macOS jobs" in section 3. |

Side effects outside the sandbox (deploys, pushes, writes to a real database) are a question for the user, wherever they would run.

## 2. How to split it

**Default: one job, with the parallelism inside it.** Do not fan one check out into many jobs.

Every job pays its own start, its own services, and its own tool set-up, and a cache (pad) is warm only on the runner that ran that job before. Six jobs pay that six times. One job that runs its recipes several at a time pays it once. A 20-recipe check that took about 25 minutes in sequence ran in about 11 to 14 minutes as one job this way.

Inside the job, use a driver script (see reference.md) that:

1. Runs anything that **rewrites files other steps read** first, one at a time.
2. Starts the **longest steps first**, a few at a time, so short ones fill the gaps.
3. Prints each step's name, exit code and seconds, and keeps going after a failure, so one run tells you everything that failed.
4. **Bounds every step's time** (`timeout`, and a per-test timeout). A hang otherwise runs to the job's time limit.
5. Divides the job's CPUs between the steps running together. Inside a job, `nproc` and Python's `os.process_cpu_count()` report the job's `--cpus` (at least 2), so every tool that sizes itself will take all of them at once. Give a serial step one or two and the parallel ones the rest.

Before adding CPUs or jobs, find what sets the wall time. It is usually the **longest single step**, and more cores do not shorten a step that is serial or waiting on a service. Doubling CPUs from 8 to 16 on that 20-recipe check saved 28 seconds. Compare the usage line's CPU time with wall time × CPUs: well under 100% means serial or waiting, not a slow machine.

Do **not** set a variable the project's recipes already read (`PYTEST_ADDOPTS`, `MAKEFLAGS`, …) without reading how the project uses it. Setting one for a timeout once replaced the project's own worker count and made every test recipe single-worker.

Separate jobs are right when the pieces are **independent and each is worth a job on its own**: a bisect, different branches, different projects. The snapshot is the working tree of the directory you run in, so to test another commit, check it out in its own `git worktree` and run from there. Then:

- **Bisect:** older commits lack your job files. Copy `compose.allmyram.yaml` and the job scripts into each worktree untracked; untracked files that are not ignored are sent. If a commit's own Compose file lacks a service yours builds on, or is missing, use a job file that defines every service itself and pass it with `--compose-file`. Have the job script exit with distinct codes for "set-up or build failed" and "the test failed" (codes of your own, below 120), so only the test's result becomes good or bad. Skip a commit that will not build, and stop on 123 to 126, 130 and 137: those say nothing about the commit. Several commits per round, one job each, beats one at a time.

- Runs do not coordinate. A runner takes every job it is sent (a Mac is the exception: see "macOS jobs" below), so you can overload one. Two or three heavy jobs on one runner is plenty; spread the rest or wait.
- Caches are per runner. Keep sending the same work to the same runner.
- Each `run` is a new run. Repeating the command starts another one; it does not resume.
- Tests that pass alone can fail under load (fixed sleeps, tight timeouts). That is a finding about the test, to report, not to tune away.

## 3. How to send it

### Before the first run

1. Find the runners. Flags go after the subcommand and before anything else; help is per subcommand (`allmyram run -h`).

   ```sh
   allmyram info --config ~/.config/allmyram/client.json
   ```

   That default config is often not the one in use. If `info` lists no runners, ask the user which config they use. Every command takes the flag (`run`, `status`, `attach`, `cancel`, `artifacts`, `runs`, `hoard`, `watch`, `serve`): pass it each time. `runs` lists the runs this laptop sent, `hoard` shows each runner's state and the sink's, `watch` prints the hoard's changes as JSON lines, and `serve` answers the same over HTTP for the Mac app.

   **`--runner NAME` is required; nothing picks one for you.** `allmyram hoard --config PATH` shows what to choose from:

   ```
   RUNNER   STATE  HEARTBEAT                       HOARDABLE  TOTAL     RUNS
   alpha    up     11:45:32                        9.6 GiB    41.2 GiB  2 running
   bravo    quiet  asleep or off, last seen 09:34  -          -         -
   ```

   Send only to a runner that is `up`. `quiet` means asleep or off; `lost` means it went quiet with a run in flight. `HOARDABLE` is the memory left there for new jobs at its last heartbeat, after the owner's reserve and what the jobs already running may still take of their limits (all of them on a runner without `jobs_cgroup`), so keep `--memory` under it; for a `quiet` runner it is an old figure. It is as of that heartbeat, and another agent may be sending to the same runner. The runner does not refuse a job that asks for more; if the jobs then grow into their limits, they eat into the owner's reserve or put the host under memory pressure. `TOTAL` is all the memory the runner offers, including what its jobs hold, so on a runner with `jobs_cgroup`, as an install sets it, it does not fall as they fill the host: never size a job by it. A Mac runner's `TOTAL` can fall while a job runs, as it does not count what its jobs hold. On a Mac a job cannot have more memory than the runner's VM has (8 GiB unless the owner set `vm_memory`; 6 GiB for a native macOS job), whatever `HOARDABLE` says. For a Linux job the runner accepts a larger `--memory` without saying so; a native macOS job takes no `--memory` at all, and `run` refuses one. `HOARDABLE` shows `-` when there is no reading, and also when the runner or the sink is older than this figure (`hoard` then lists a problem saying so while the runner is up and shows a `TOTAL`); ask the user before sending a big job there. `RUNS` is what is running there now. `hoard` does not say which runner is fast or which is a Mac: ask the user once and write the answer down. If the sink cannot answer, `hoard` says so and the states are unknown; then check a runner with a probe from a small git repository (one without Git LFS files):

   ```sh
   allmyram run --config PATH --runner NAME --no-compose --image docker.io/library/alpine:3.20 --cpus 1 --memory 1G --time-limit 1m -- uname -m
   ```

   It takes a few seconds and prints the architecture. It cannot show the machine's size: inside a job, `nproc` and `free` report the job's own limits. A runner that is asleep or off fails after about 20 seconds with exit 125 and `the tunnel could not reach the member` or `could not reach runner`, and nothing was submitted. A Mac runner refuses pads and GPU, runs arm64 images, and by default has a small VM, so it suits small jobs without caches. A Mac installed with `--macos-only` runs no Linux jobs: the probe exits 125 at once with `this runner accepts only native macOS jobs`. That answer is itself the probe's result; to check such a runner further, send a macOS job (below), which boots a VM. A runner without native jobs answers `--target macos` with exit 125 and `native macOS jobs are not enabled on this runner`.
2. Put the job in `compose.allmyram.yaml` as a service named `job`, beside the project's Compose file, with the services it needs under `depends_on`. Services share the job's localhost: reach them by service name or `localhost`.
3. `allmyram run --dry-run -- COMMAND` (no `--runner` needed) prints the job as JSON without sending it, and reports every Compose field allmyram refuses. Check the image, the command, that each service you need is listed, and that each pad is there. Fix refusals in `compose.allmyram.yaml` (reference.md), not in the project's own Compose file.
4. Point **every directory a tool writes** at a pad: each tool's home, its download cache, the virtualenv, the build output. One missed directory re-downloads on every run. See the table in reference.md.
5. Keep secrets out by hand. `${VAR}` and bare `environment:` entries never read your shell's environment, and a `.env` or `env_file` that git ignores is skipped or refused. But a tracked `.env` or `env_file` is read and sent with the job, and a tracked file is in the snapshot whatever `.gitignore` says, so do not track credentials. `--env K=V` sends exactly what you give it.
6. Leave the proxy variables alone. Never unset `NO_PROXY` in a job; use `localhost` or `127.0.0.1`, not `[::1]`.

### macOS jobs

`allmyram run --runner NAME --target macos --time-limit 30m -- COMMAND` runs COMMAND at the root of the snapshot in a fresh, offline macOS VM (4 virtual CPUs, 6 GiB) on a Mac whose runner has native jobs. Compose is skipped, and only `--time-limit` applies: `--image`, `--memory`, `--cpus`, `--env`, `--pad` and the other container flags are refused. The VM has no network and no environment of yours, so the base image must hold every tool. The time limit starts once the VM is ready. There is no queue: a native job fails to start (exit 125) while Linux jobs run on that Mac or another native job holds it, and while a native job holds the Mac, Linux jobs sent there fail to start too. Send one kind of work at a time to a Mac. `$ALLMYRAM_ARTIFACTS` works as in a container job, so an `.xcresult` bundle can come back. Probe one with:

```sh
allmyram run --config PATH --runner NAME --target macos --time-limit 5m -- uname -m
```

### Previews

A preview is a run whose command is a web server, opened on the laptop. Use it when the question is for the user's eyes and clicks. A question a test or a screenshot can answer is a normal job. It needs a client whose `allmyram run -h` lists `--serve`, a runner as new, and a Linux container job (not `--target macos`).

Two commands:

```sh
id=$(allmyram run --config PATH --runner NAME --detach --serve 8000 [the run's other flags] -- COMMAND)
[ -n "$id" ] && allmyram forward --config PATH --runner NAME "$id" 8000   # prints http://localhost:PORT, then stays running
```

- The server must listen on `0.0.0.0`. Many dev servers default to `127.0.0.1`; `forward` then says nothing is listening and keeps waiting.
- `forward` prints the URL alone on stdout once the port answers, and what it is waiting for on stderr. It must keep running for the URL to work: run it in the background and read its output. Stopping it does not stop the run. `--local PORT` keeps the URL the same between rounds.
- The run stops once nothing has used a forward for `--idle` (default 30m), and at its time limit (normally 2h) however busy it is. `forward` counts as use while it waits for the port; after that, a new connection, and bytes moving on one, count as use; a `forward` with no browser talking to it does not. If the user may be away longer, raise `--idle`.
- A preview starts from pads a batch job published. If the set-up is slow, send it once as a job without `--serve`. A preview that is cancelled or stops idle publishes no pads; one that reaches its time limit, or whose command exits, publishes as any run does.
- A run keeps the snapshot it started with. After changing code, cancel it and send a new one.
- When the user is done, `allmyram cancel --config PATH --runner NAME "$id"`. It holds the runner's memory until then.

### Limits

Defaults are 4 CPUs, 4G of memory and the runner's time limit (normally 2h). Memory covers the job, its services and `/tmp` together, so 4G is too small for most suites with a database.

- **First run:** if you know the local peak, ask for about twice that memory (services and `/tmp` are extra), 8 CPUs, and leave the time limit at its default. With no figure, start at 16G for a suite with a database. Either way, on a Mac runner ask for no more than its VM has (8 GiB unless the owner set `vm_memory`), and send a suite that needs more to a Linux runner. Expect it to be slow: pads are empty. Do not judge speed from it.
- The time limit counts from submit, so it includes services starting and set-up.
- **The verdict is the job's exit status, and nothing else.** `runs`, `hoard` and the user's app call a run passed when it exits 0. A script that runs several steps, prints a summary and exits 0 is recorded as passed even when steps failed: make it exit non-zero if any step did (reference.md's driver does).
- **A run the runner measured** ends with a usage line on stderr, printed when `run` in the foreground or `attach` sees it end (`--detach` returns before). A native macOS run's line has a sampled memory peak and no CPU time, and a very short native run may finish with no memory sample and no line. Read it:

  ```
  allmyram: run r-… used 12.7 GiB of memory at its peak and 1h5m of CPU time; /tmp held at most 187 MiB in memory, and at most 0 B sat on disk outside /workspace and pads
  ```

- **Next run:** set `--memory` to the peak plus headroom. If `/tmp` held hundreds of MiB, a cache is missing a pad: the line names the directory. Record the command and the figures where the next agent will find them (the Compose file's header is a good place).
- `--cpus` is a ceiling at idle priority: a busy machine gives the job less.

### Reading the result

| Exit | Meaning | Do |
|---|---|---|
| the job's own | The command ran and returned this | Read the output |
| 122 | A preview stopped because nothing used a forward (`status` says `Idle`) | Not a failure. Send it again if the user still wants to look |
| 123 | allmyram: the runner stopped the job because its disk was nearly full | Tell the user; do not retry blindly |
| 124 | The job hit its time limit | Find the hang; bound steps inside the job |
| 125 | allmyram failed, the job was refused, or it never started | Read stderr. If it names a run, `status` (below) gives `reason` and `detail` |
| 126 | Runner restarted, was unreachable for 10 minutes, or could not confirm a cancel | With a run ID, `status` first: still running, `attach`; finished, take its result; `RunnerRestarted`, rerun. With no run ID, the job may have started: tell the user before sending it again |
| 130 | Cancelled: Ctrl-C or SIGTERM to `run` or `attach`, or `allmyram cancel` | If you did not mean to, see "Long runs" below |
| 137 | The job was killed for exceeding `--memory` (`status` says `OOMKilled`) | Raise `--memory` from the usage line |

A job that itself exits with one of these numbers looks the same; `status` tells them apart by `reason`.

**Files back.** Anything the job (its own container, not its services) writes into `$ALLMYRAM_ARTIFACTS` is fetched when `run` or `attach` sees the run end, into `./allmyram-artifacts/RUN` (`--artifacts-dir DIR` for `DIR/RUN`), and stderr says where. Links and special files are left out. If the fetch failed or nothing fetched them, `allmyram artifacts --config PATH RUN` (`--dir DIR`) does it later, while the runner still has them. Only this laptop can fetch them; the runner keeps them for 24 times the run's duration (an hour to a week), or less if its disk runs low; over 1 GiB nothing is kept. Each `run` leaves out of its snapshot only the artifacts directory it was itself given (`./allmyram-artifacts` unless `--artifacts-dir` says otherwise), and a directory allmyram creates for artifacts is git-ignored. Fetched files ride along with the next job unless that run's artifacts directory holds them or git ignores them: an untracked file `git status` lists is sent, and so is anything you commit.

**Long runs.** Ctrl-C or SIGTERM to `run` or `attach` cancels the run, so do not leave either running in the background where your harness may kill it on a timeout or at cleanup. With a client whose `allmyram run -h` lists `--detach` (newer than v0.1.4), submit with it instead; with an older one, run `run` in the foreground with a time limit your harness allows. `--detach` prints the run ID alone on stdout and exits 0 as soon as the runner has accepted the run, and the run goes on whatever happens to your shell. A job still waiting for its services can yet fail to start, so take the verdict from `attach`, never from `--detach`'s 0.

```sh
id=$(allmyram run --config PATH --runner NAME --detach [the run's other flags] -- COMMAND)
[ -n "$id" ] && allmyram status --config PATH --runner NAME "$id"   # poll until state is Exited or Stopped
[ -n "$id" ] && allmyram attach --config PATH --runner NAME "$id" > check.log 2>&1   # then collect
```

Go on only with a non-empty ID. If `--detach` exits non-zero, read stderr, then check `allmyram runs` before sending the job again: a `no reply` row may be running, so ask the user first, and a `started` row for the job is a run you can follow by its ID. A run can go from `WaitingForServices` straight to `Stopped` if a service never becomes healthy. `attach` on an ended run replays the output the runner kept (it says so if it deleted it to free disk), prints the usage line when there are figures, fetches the artifacts (first waiting for the runner to finish archiving them, so give it time when they are large), records the end in `runs`, and exits with the job's status, so it gives you everything an attached `run` would have. If its fetch fails, `allmyram artifacts` retries it. `--detach` refuses `--artifacts-dir` (give it to `attach`) and `--dry-run`. `allmyram runs --config PATH` lists every job this laptop sent, newest first, with its run ID, runner, state, how long it took and its peak memory, so it gives you a running job's ID and tells you how an earlier one ended (`--since 3h`, `--repo`, `--runner`, `--state` narrow it; `--json` for a program). A row with no run ID and `no reply` is a submit whose answer was lost: it may be running, so tell the user before sending it again. With the ID, `allmyram status --config PATH --runner NAME RUN` (flags before the ID) shows state and usage so far, and `allmyram attach --config PATH --runner NAME RUN` replays the output from the start if the client died. A job outlives its client. Ctrl-C cancels the run, and a cancelled run saves no pads.

A failure before the job's command starts (exit 125) is almost always one of: a Compose field allmyram refuses, a service that never became healthy, an image that cannot be pulled without credentials, or a runner that is asleep.

## When a run is slow

Check in this order, and change one thing at a time:

1. Was it the first run on that runner? Pads were empty. Run it again.
2. Does the usage line say `/tmp` or disk held a lot? A cache is outside a pad.
3. Where did the time go? Print elapsed seconds between set-up phases and per step.
4. Is CPU time far below wall × CPUs? The work is serial or waiting; more CPUs will not help.
5. Is the runner busy with the owner's own work or other jobs? Ask.

## Not built: do not plan around these

Automatic runner choice, labels or job kinds, secrets, building an image from a Dockerfile, stdin or a shell in a job, long-lived services (a preview ends at its time limit or when unused), previews of macOS jobs, pads on a Mac runner. If a plan needs one of these, say so and choose another way.

## Common mistakes

| Mistake | What happens | Instead |
|---|---|---|
| One job per recipe or per language | Set-up and cold caches multiplied; slower than one job | One job, steps in parallel inside |
| Offloading a 2-second test | Slower than local | Keep it here |
| Writing a report or product anywhere but `$ALLMYRAM_ARTIFACTS` | Discarded with the sandbox | Write it into `$ALLMYRAM_ARTIFACTS` |
| Backgrounding `allmyram run` or `attach` under a harness that may kill it | The kill cancels the run | `run --detach`, then `status` and `attach` |
| Probing a `--macos-only` runner with a Linux job | Exit 125, `accepts only native macOS jobs` | `--target macos` |
| Guessing `--memory` | Killed (137), or far too much held | Size from the last usage line |
| Only the main cache in a pad | Gigabytes re-downloaded into memory each run | Every tool home, cache, venv, build dir |
| Virtualenv or build output in `/workspace` | Rebuilt every run | Put it in a pad |
| `env -u NO_PROXY` or setting proxy variables | Localhost and service traffic refused by the proxy | Leave them alone |
| No timeout inside the job | One hang burns the whole time limit | `timeout` per step and per test |
| Serving on `127.0.0.1` in a preview | `forward` never prints a URL | Listen on `0.0.0.0` |
| Leaving a preview running when the user is done | It holds the runner's memory until it idles out or hits its time limit | `allmyram cancel` |
| Treating 123 to 126 as test failures | Wrong diagnosis | Use the table above and `status` |
| Assuming a runner is up | About 20 s of dial timeouts, then exit 125, nothing submitted | `allmyram hoard` first |
| A driver script that always exits 0 | The run is recorded as passed with failed steps inside | Exit non-zero when any step fails |
| Running from a stale checkout or an old command | Failures that are not the code's | Send from the branch under test, with the repo's documented job command |
| Timing the first run | Measures empty caches | Time the second |
