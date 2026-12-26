# allmyram

Run sandboxed development jobs on machines you already own over tailcat, with
no control plane or cluster. Build, test, and ops commands live in `justfile`
(`just --list` is the source of truth) and `docs/development/`.

## Repo map

- `cmd/` — binaries: `allmyram` (client, runner, sink, `serve`),
  `allmyram-warden` (Linux containerd/gVisor warden), `allmyram-probe`
  (in-container helper binary).
- `internal/` — Go packages grouped by area:
  - Client & UI API: `client`, `hoard`, `ledger`, `serve`, `clilink`, `skilllink`, `laptopdir`.
  - Linux runner & isolation: `runner`, `warden`, `cri`, `crilog`, `egress`, `selfcheck`, `jobslice`, `hostinstall`, `hostmetrics`, `hostpayload`, `hostrender`, `hosttrust`, `preflight`, `probe`, `probebin`, `registries`, `sdnotify`, `filelock`.
  - macOS runner & VMs: `limavm`, `tartvm`, `vmimage`, `vmpayload`, `components`.
  - Auth & trust: `owner`, `trust`, `join`, `skew`.
  - Transport & job data: `transport`, `tunnel`, `sshsrv`, `snapshot`, `artifacts`.
  - Telemetry & sink: `telemetry`, `shipper`, `sink`, `sinkquery`, `otlplink`, `version`.
- `job/` — job specification and Compose loading (matching `nerdctl`).
- `app/macos/` — Hoard macOS menu bar app (`app/macos/CLAUDE.md` loads when
  working there).
- `deploy/` — Linux installer templates, component pins (`components.toml`),
  and Mac VM image builder (`vmimage/`).
- `development-ansible/` — Ansible inventory (`hoard_inventory.py`) and
  upgrade/rollback playbooks for development runners.
- `docs/` — Zensical documentation site (`zensical.toml`).
- `skills/using-allmyram/` — the **product** skill bundled into `allmyram` for
  end users (`allmyram link-skill`); separate from `.agents/skills/`.
- `scripts/` — repo helper and git-hook scripts (Python 3 stdlib, tested by
  `just test-scripts`).
- `spike/` — numbered exploratory prototypes behind `docs/experiments/`.

## Which docs to read

The documentation has two halves. Read the one that fits the job:

- **Using allmyram for someone** (installing it, adding a runner, running a
  job): start at [docs/index.md](docs/index.md). Nothing under
  `docs/development/` is needed.
- **Changing allmyram** (code, docs, releases): start at
  [docs/development/index.md](docs/development/index.md).

`docs/superpowers/`, `docs/acceptance/`, `docs/experiments/` and
`docs/research/` are a dated archive: why something was decided on its date,
not how allmyram works today.

## Core principles

Read [docs/explanation/principles.md](docs/explanation/principles.md) before
changing isolation, scheduling, trust, or reporting behavior. Four invariants
govern every change:

1. **The machine's owner comes first:** idle CPU/IO priority, bounded memory
   and time limits, zero access to owner files, LAN, or tailnet.
2. **Say what happened, never a confident wrong answer:** report timeouts,
   preemptions, cancellations, and unreachable states truthfully; refuse when
   inputs are invalid (e.g. Git LFS pointers).
3. **Root once, at install:** nothing runs as root after Linux install; keep
   `allmyram-warden` small enough to audit in one sitting.
4. **Closed unless deliberately opened:** egress proxy decides on resolved IPs
   (never hostnames), blocks private/link-local/tailnet/host addresses, and
   never logs full tailcat addresses.

## Verification and dogfooding

See [How to run the tests](docs/development/how-to/run-the-tests.md) and
`just --list` for exact recipes (`just check`,
`just check-go`, `just check-app`, `just check-docs`, `just check-fix`).

Follow [docs/explanation/agentic-development.md](docs/explanation/agentic-development.md)
for local vs runner execution:

- Keep fast checks local (`go vet`, single-package tests, `just app-test`,
  `just app-previews`, `just docs-build`, `just test-scripts`).
- Dogfood `allmyram` when work is slow or needs Linux/macOS VM isolation:
  `just test-hoard`, `just test-race`, `just test-linux*`, `just app-e2e`.

## Agent workflow rules

- **Hooks and worktrees:** run `just install-hooks` once per clone. It installs
  managed `pre-commit`, `commit-msg`, and `post-checkout` wrappers in the
  common git hooks directory without touching `post-commit`, `post-rewrite`, or
  `pre-push`. `post-checkout` runs `just worktree-init` automatically on
  `git worktree add` so local-only files (`.kata.toml`, `.roborev.toml`,
  `CLAUDE.local.md`) stay linked into worktrees. Clean up merged repo-local
  worktrees with `just worktree-status` and `just worktree-prune`.
- **Code review (`roborev`, if installed):** wait for background reviews with
  `roborev job wait --job <id>` (never write `for`/`sleep` polling loops). List
  open reviews with `roborev job list --open` and inspect with
  `roborev job show --job <id>`. Verify intermediate-commit findings against
  `HEAD` before acting.
- **Commit messages:** invoke the `commit-messages` skill (`.agents/skills/commit-messages/SKILL.md`).
- **Documentation:** invoke the `writing-docs` skill (`.agents/skills/writing-docs/SKILL.md`).
  Never edit dated archive records under `docs/superpowers/specs/` or
  `docs/acceptance/` to match new code; drop merged plans with
  `just drop-merged-plans`.
