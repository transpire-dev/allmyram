---
search:
  exclude: true
---

# Agent guidelines and repo automation

Status: design, 2026-12-21. Not built.

## Why

Simple tasks in `allmyram` have been taking longer than they should for coding
agents. Looking at the repository and scanning the last 14 days of Claude Code
sessions with a transcript command census turned up four concrete causes:

- **No repo-level agent map or standing workflow rules.** There is no
  `CLAUDE.md`, `AGENTS.md`, or `app/macos/CLAUDE.md`. Agents spend turns
  re-mapping 47 packages under `internal/`, running `roborev --help`
  repeatedly, and re-writing long standing instructions in subagent prompts.
  In addition, local-only files such as `.kata.toml` live only in the main
  checkout (via `.git/info/exclude`), so subagents working in `.worktrees/`
  do not see them.
- **No review guidelines for `roborev`.** `roborev` runs automatically on every
  commit at `xhigh` reasoning, and 34 of the last 40 reviews failed. Without a
  root `REVIEW.md`, the reviewer sees only generic instructions and has no list
  of project invariants, deliberate non-issues, or checks already enforced by
  CI.
- **No single local check command or commit-time hygiene.** Agents chain 5–8
  commands by hand (`go vet`, cross-OS `go vet`, `go test`, `license-check`,
  `app-test`, `docs-build`, `test-ansible`) and fix missing SPDX headers or
  commit-message issues after the fact.
- **Repeated manual plumbing.** Recent sessions show 41 hand-rolled `for` /
  `sleep` loops polling `roborev` (even though `roborev job wait` already
  exists), 80 ad-hoc `ssh` calls checking runner versions across `smaug` /
  `onyx` / `gavins-mac-mini` (even though `development-ansible/hoard_inventory.py`
  already knows the development fleet), and 55 `git worktree` calls that left
  31 worktrees (8.7 GiB) behind in `.worktrees/`.

This design covers **Project 1** of a three-part simplification sequence:
(1) agent guidelines and repo automation (this doc), (2) speeding up the slow
Go unit test packages, and (3) speeding up Hoard UI tests and screenshots.

## Goals

- A fresh agent working in `allmyram` (or `app/macos/`) finds the repo map,
  conventions, and workflow rules immediately without rediscovering them.
- Build, test, and ops commands live in `justfile` (`just --list`) and
  `CONTRIBUTING.md` for humans and agents alike; `CLAUDE.md` files stay thin
  and hold only agent-specific guidance.
- `roborev` receives a concise, evidence-backed `REVIEW.md` so reviews focus on
  real bugs and stop flagging known non-issues or machine-checked rules.
- One command (`just check`) mirrors CI locally, with scoped fast checks
  (`check-go`, `check-app`, `check-docs`) and `just check-fix` for safe
  auto-fixes.
- Repeated manual operations from the transcript census become small, tested
  scripts behind `just` recipes (`fleet-status`, `worktree-status`,
  `worktree-prune`, `transcript-census`), and commit-time hooks enforce SPDX
  headers, `gofmt`, and commit message format without adding external tool
  dependencies.

## Non-goals

- Speeding up the slow Go test packages (`internal/client`, `internal/runner`,
  `internal/selfcheck`, `cmd/allmyram`) — that is Project 2.
- Changing how `just app-e2e` or `just app-screenshots` build or run macOS VMs
  — that is Project 3. (This project documents the preview-first workflow so
  agents stop re-running `app-screenshots` mid-iteration.)
- Touching `skills/using-allmyram/`. That is the product skill shipped inside
  `allmyram` for end users, separate from repo development skills.
- Adding `pre-commit` (the Python framework), Prettier, or splitting `justfile`
  into generated wrapper modules.
- Modifying `~/.roborev/config.toml` or replacing `roborev`'s existing git hooks
  (`post-commit`, `post-rewrite`, `pre-push`).

## Anti-goals

- Duplicating `just --list` or `CONTRIBUTING.md` prose inside `CLAUDE.md`,
  where it drifts out of sync.
- A `REVIEW.md` padded with generic advice or unverified claims; every line must
  earn its place on every commit review.
- Git hooks that break or overwrite `roborev`'s hooks, fail in worktrees, or
  require installing a new package manager tool.
- Destructive worktree cleanup that deletes dirty or unmerged branches.

## Constraints

- **Public repository boundary:** `allmyram` is pushed to public GitHub
  (`transpire-dev/allmyram`). Tracked files (`CLAUDE.md`, `REVIEW.md`,
  `.agents/skills/`, `justfile`, `scripts/`) must contain no private hostnames,
  personal remote URLs, or private-only tracker config. `.kata.toml` stays in
  `.git/info/exclude`; optional personal instructions live in a local-only
  `CLAUDE.local.md` (also excluded in `.git/info/exclude`) and are symlinked
  into worktrees on demand by `just worktree-init`.
- **Tools already present:** `just`, `go`, `python3` (stdlib only for repo
  scripts), `uvx` (for `zensical` and `ansible-core`), `swift` (on macOS). Do
  not add a Python virtualenv or third-party Python dependencies to the repo.
- **Git hooks in worktrees:** `git worktree` checkouts share the main repo's
  hooks directory (`git rev-parse --git-common-dir`/hooks). Hook installation must
  target that common directory and touch only `pre-commit`, `commit-msg`, and
  `post-checkout`, leaving `post-commit`, `post-rewrite`, and `pre-push` untouched.
- **Real commit prefixes:** `allmyram` actively uses `docs:` and `build:` (and
  `ci:`) as subsystem prefixes. Commit-message validation must accept them while
  rejecting Conventional Commits (`feat:`, `fix:`, `chore:`, `refactor:`,
  `perf:`, `style:`, `revert:`, `wip:`, `type(scope):`, `type!:`).
- **Docs site checks:** `just docs-build` runs `zensical build --clean --strict`
  and fails on broken links or merged plans still in the tree. New design
  records must be listed in `docs/superpowers/index.md`.
- **SPDX headers:** Tracked `.go` and `.swift` files must pass
  `just license-check`. New `.py` scripts should carry the same Apache-2.0
  header as `development-ansible/hoard_inventory.py`.

## Approaches

Three ways to build this were considered:

1. **Lean, repo-native setup (chosen):** Add thin `CLAUDE.md` /
   `AGENTS.md` / `app/macos/CLAUDE.md`, evidence-backed `REVIEW.md`, project
   skills under `.agents/skills/` (symlinked from `.claude/skills/`), unified
   `just check` / `check-fix` + `CONTRIBUTING.md` updates, plain tracked git
   hooks installed by `just install-hooks`, and Python stdlib scripts behind
   `just` recipes for fleet status, worktree cleanup, and transcript census.
   Uses only tools already present, keeps one readable `justfile`, and leaves
   `roborev`'s hooks untouched. Trade-off: skips automatic YAML/JSON/Markdown
   reformatting on commit.
2. **Full `../transpire` mirror (`pre-commit` + modular `just/` files):** Same
   guidelines and scripts, plus `.pre-commit-config.yaml` (via `uvx pre-commit`
   with Prettier markdown wrapping and YAML/JSON/TOML checks) and splitting
   `justfile` into domain `.just` files. Trade-off: adds `pre-commit` bootstrap
   and Prettier markdown churn across existing docs, and splits a `justfile`
   covering only two codebases (Go and Swift).
3. **Guidelines and `just check` only (minimal):** Skip git hooks and ops
   scripts. Trade-off: smallest diff, but leaves SPDX/commit-msg enforcement
   manual and leaves the repeated SSH fleet checks, 31 stale worktrees, and
   transcript census unautomated.

Gavin chose **Approach 1**, with the explicit requirement to keep normal
build/test documentation in `justfile` and `CONTRIBUTING.md` rather than
putting it in agent-only instructions.

## Design

### 1. Normal developer & build guidance (`justfile`, `CONTRIBUTING.md`, `.github/workflows/ci.yml`)

Add unified and scoped check recipes directly to `justfile`:

- `just check` — local CI parity: runs `license-check`, `fmt-check`
  (`gofmt -l` over tracked `.go` files), host `go vet ./...`, cross-OS
  `go vet ./...` (`GOOS=linux GOARCH=amd64 CGO_ENABLED=0` on macOS;
  `GOOS=darwin GOARCH=arm64 CGO_ENABLED=0` on Linux), `go test ./...`,
  `test-ansible`, `test-scripts`, `app-test` (when running on macOS), and
  `docs-build`. Fails fast with clear section headers.
- `just check-go` — `license-check`, `fmt-check`, host + cross-OS
  `go vet ./...`, `go test ./...`.
- `just check-app` — `license-check` (Swift/Go) and `app-test` (macOS only;
  refuses with a clear message on non-macOS).
- `just check-docs` — `docs-build`.
- `just check-fix` — runs `gofmt -w` on tracked `.go` files and `just license-add`.
- `just test-scripts` — `python3 -m unittest discover -s scripts` (mirroring
  `just test-ansible`).
- `just install-hooks` — installs the tracked `pre-commit` and `commit-msg`
  hooks (section 5).
- `just fleet-status`, `just worktree-init`, `just worktree-status`,
  `just worktree-prune *ARGS`, and `just transcript-census *ARGS` (section 6).

*Our call:* include `gofmt` checking (`fmt-check`) in `just check`,
`just check-go`, and `.github/workflows/ci.yml`, and add `just test-ansible`
and `just test-scripts` to the `go` job in `.github/workflows/ci.yml` so local
`just check`, the `pre-commit` hook, `just check-fix`, and CI enforce the exact
same checks (all tracked `.go` files are already `gofmt`-clean).

Update `CONTRIBUTING.md` so the local checks, Mac app tests/previews, hook
installation, and ops recipes are documented concisely for humans and agents
alike, pointing to `just --list` as the authoritative command list.

### 2. Agent guidelines (`CLAUDE.md`, `AGENTS.md`, `app/macos/CLAUDE.md`)

Keep both files short and strictly focused on orientation and agent-specific
rules — never duplicating `just --list` or `CONTRIBUTING.md`.

**Root `CLAUDE.md`** (with `AGENTS.md -> CLAUDE.md` symlink):

- **Repo map:** One compact table/list covering `cmd/` (`allmyram`,
  `allmyram-warden`, `allmyram-probe`), `internal/` grouped into ~6 functional
  areas (client/hoard/ledger/serve, runner/warden/egress/selfcheck,
  macOS runners `limavm`/`tartvm`/`vmimage`, auth/trust `owner`/`trust`/`join`,
  transport/tunnel/snapshot/artifacts, telemetry/sink/shipper), `job/`,
  `app/macos/`, `deploy/`, `development-ansible/`, `docs/`, `skills/`, `spike/`.
- **Design principles:** Link to `docs/explanation/principles.md` and highlight
  the four invariants that govern code changes (owner comes first, never a
  confident wrong answer, root once at install / warden stays small, closed
  unless deliberately opened).
- **Build, test, and dogfood boundary:** Point to `CONTRIBUTING.md` and
  `just --list`. State the dogfooding rule from
  `docs/explanation/agentic-development.md`: keep fast checks local; offload
  slow/full/race/Linux suites (`just test-hoard`, `just test-race`,
  `just test-linux*`) and macOS VM UI jobs (`just app-e2e`) to `allmyram`
  runners when it pays off.
- **Agent tooling conventions (public-clean):**
  - `roborev` (if installed): wait for reviews with `roborev job wait --job <id>`
    (never `for`/`sleep` loops); list open items with `roborev job list --open`;
    read with `roborev job show --job <id>`; always check intermediate-commit
    findings against `HEAD` before acting.
  - Git & worktrees: use a worktree branch when `main` is active; run
    `just worktree-init` in a new worktree to link any local-only config files
    (such as `.kata.toml` or `CLAUDE.local.md`) from the main checkout; clean
    up merged repo-local worktrees via `just worktree-prune`; invoke
    `commit-messages` skill for commit subjects.
  - Docs: invoke `writing-docs` skill; `docs/superpowers/` and
    `docs/acceptance/` are dated archives (never edit to match new code); drop
    merged plans with `just drop-merged-plans`.

**`app/macos/CLAUDE.md`** (auto-loaded when working under `app/macos/`):

- **Structure:** `HoardKit` (JSON, `serve` process, API/WebSocket client,
  `HoardStore`), `HoardUI` (view models own all user-facing wording/state;
  SwiftUI views stay thin), `HoardFixtures`, `HoardPreviews`, `fakeserve` (own
  Go module), and `UITests` (XcodeGen `project.yml` target, not built by
  SwiftPM).
- **Preview-first loop:** Iterate on views locally with `just app-test` and
  `just app-previews` (inspecting rendered PNGs in `build/app-previews/`). Run
  `just app-screenshots` **once at the end of a branch**, only when a view
  pictured in `docs/images/hoard/` changed, and after code review settles.
- **Test isolation:** Never touch a running Hoard app, `~/.config/allmyram`, or
  real `UserDefaults.standard` in tests; never run `just app-e2e-local` on a
  developer Mac (use `just app-e2e`).

### 3. Review guidelines (`REVIEW.md`)

Create `REVIEW.md` at the repo root, consumed natively by `roborev`.

Before drafting, the builder must mine:
1. `docs/explanation/principles.md`, `CONTRIBUTING.md`, `CLAUDE.md`,
   `app/macos/CLAUDE.md`, `.github/workflows/ci.yml`, and `justfile`.
2. At least 40 past `roborev` reviews across `allmyram` branches
   (`roborev job list --all-branches --limit 60` + `roborev job show --job ID`),
   specifically tallying (a) `FAIL` reviews closed with comments explaining why
   a finding was not acted on (verified known non-issues) and (b) recurring real
   catches.

Structure `REVIEW.md` so another model reads it in 2–3 minutes:
- **What matters most:** warden/root trust boundary, egress isolation (resolved
  IPs, never DNS names; never log full tailcat addresses), truthful run states
  (never a false "passed", never silent data/error loss), owner-first resource
  bounds, and Mac app isolation (never prompting Touch ID or mutating real user
  state in tests).
- **Conventions a diff does not show:** single-owner v1 (no compatibility shims
  between old clients and new runners; upgrade runners before clients), nerdctl
  parity, cross-OS build tags (`_linux`/`_darwin`/`nohostpayload`), `docs/superpowers/`
  and `docs/acceptance/` as dated archives, `HoardUI` view models owning wording
  and state, and `fakeserve` as its own Go module.
- **Known non-issues:** only items verified from closed `roborev` reviews or
  living docs, with a one-line reason each.
- **Already enforced by machines:** what `just check`, CI (`ci.yml`), and the
  git hooks already guarantee so `roborev` does not waste attention on them.
- **Reporting:** concrete trigger sequence for Medium/High findings; mark
  unconfirmed external/host behavior explicitly.

### 4. Project-local skills (`.agents/skills/` + `.claude/skills/`)

Store repo development skills canonically under `.agents/skills/` and symlink
each into `.claude/skills/<name> -> ../../.agents/skills/<name>` (matching
`../transpire`), leaving `skills/using-allmyram/` untouched:

- `commit-messages`: `subsystem: imperative summary` rules tailored to
  `allmyram`'s real prefixes (`app`, `docs`, `build`, `runner`, `warden`,
  `client`, `serve`, `hoard`, `owner`, `trust`, `install`, `vmimage`, `ci`,
  `skills`, etc.), body structure, trailers, and hook enforcement.
- `writing-docs`: Diátaxis compass and per-form checklists referencing
  `CONTRIBUTING.md`, `zensical.toml`, `docs/superpowers/index.md`,
  `just docs-build`, and `just drop-merged-plans`.

Personal/local-only tooling skills (such as `kata` work tracking when
`.kata.toml` stays excluded from public git) are intentionally not tracked
here; if needed locally, they belong in user-level skills or local-only
`CLAUDE.local.md` (symlinked into worktrees by `just worktree-init`).

### 5. Lightweight git hooks (`scripts/` + `just install-hooks`)

- **`scripts/check_commit_msg.py`** (plus `scripts/test_check_commit_msg.py`):
  - Rejects: empty subject; Conventional Commits (`type(scope):`, `type!:`, or
    bare `feat|fix|chore|refactor|perf|style|revert|wip:`); trailing period on
    subject; non-blank second line when a body is present.
  - Skips git-generated subjects (`Merge `, `Revert `, `fixup! `, `squash! `,
    `amend! `).
  - Allows `docs:`, `build:`, `ci:`, and all `allmyram` subsystem prefixes.
  - *Our call:* keep subject length guidance (≤72 chars ideal) in the
    `commit-messages` skill rather than failing the hook, since recent
    `allmyram` commits routinely run 75–86 characters.
- **`scripts/pre_commit_check.py`** (plus `scripts/test_pre_commit_check.py`):
  - Inspects staged added/modified files (`git diff --cached --name-only --diff-filter=ACM`).
  - For staged `.go` and `.swift` files: checks the first two lines contain
    `// SPDX-License-Identifier: Apache-2.0` (pointing to `just license-add`).
  - For staged `.go` files: runs `gofmt -l` on the staged content (via
    `git show :<path>` piped to `gofmt` or checking clean worktree files, so
    partially staged files are checked accurately without mutating the tree),
    pointing to `just check-fix` on failure.
  - Fast (sub-second on typical commits) and never touches unstaged files.
- **`scripts/install_hooks.py`** (plus `scripts/test_install_hooks.py`), invoked
  by `just install-hooks`:
  - Resolves `<common-git-dir>/hooks` via `git rev-parse --git-common-dir` so it
    works from both the main checkout and any worktree.
  - Installs thin wrapper scripts for `pre-commit`, `commit-msg`, and
    `post-checkout` marked with a recognizable `# allmyram-managed-hook` header
    that call the repo's scripts from the checkout's own root
    (`git rev-parse --show-toplevel`), so each worktree runs its own branch's
    script version.
  - The `post-checkout` wrapper runs `scripts/worktree_manage.py init --quiet`
    when a branch checkout starts from the null ref (`0000...`, flag `1`) —
    which `git worktree add` invokes automatically (per `githooks(5)`), so new
    agent worktrees receive `.kata.toml` and `CLAUDE.local.md` symlinks without
    needing a manual `just worktree-init` step. It exits 0 if the script is
    absent on an older branch.
  - Never modifies `post-commit`, `post-rewrite`, or `pre-push`.
  - Refuses to overwrite an existing `pre-commit`, `commit-msg`, or
    `post-checkout` hook that lacks the `# allmyram-managed-hook` marker unless
    `--force` is given.

### 6. Ops scripts and recipes (`scripts/` + `justfile`)

All three scripts use Python 3 stdlib only (with underscore module names matching
`development-ansible/hoard_inventory.py` so `python3 -m unittest discover -s
scripts` imports them directly), have `--help`, print compact agent-friendly
output, and have `unittest` coverage under `scripts/` run by
`just test-scripts`.

- **`scripts/transcript_command_census.py`** (`just transcript-census *ARGS`):
  - Adapted from `../transpire/scripts/transcript-command-census.py`, scanning
    Claude Code transcripts for this repo (with `--since`, `--top`,
    `--transcripts-dir`, and `--include-subagents` optional flag).
  - Named shapes tailored to `allmyram`:
    - hand-rolled `roborev` polling loops -> `roborev job wait --job <id>`
    - hand-rolled runner `ssh` version/status loops -> `just fleet-status`
    - manual `git worktree remove` / cleanup -> `just worktree-prune`
    - `git rm docs/superpowers/plans` -> `just drop-merged-plans`
    - chained `go vet` + `go test` + `license-check` -> `just check` / `just check-go`
- **`scripts/fleet_status.py`** (`just fleet-status *ARGS`):
  - Invokes `development-ansible/hoard_inventory.py --list` (inheriting
    `ALLMYRAM_CONFIG`, `ALLMYRAM_DEVELOPMENT_HOSTS`, `TAILSCALE`) to get the
    configured development runners and their `ansible_host`, `allmyram_os`, and
    `ansible_ssh_common_args`.
  - Queries all inventory hosts concurrently (`ThreadPoolExecutor`) via SSH
    (`-o BatchMode=yes -o ConnectTimeout=5`) for `allmyram version` (plus
    `allmyram-warden version` on Linux hosts).
  - Prints a compact aligned table: runner, OS, reachability, installed version
    (short), and warden version (on Linux), plus a footer showing local `HEAD`
    short SHA so mismatches stand out immediately.
  - Supports `--host NAME` to check a single host and `--json` for scripts.
  - Never fails mid-table if one runner is asleep/offline; reports it as
    `unreachable` and exits 0 unless `--strict` is passed (or inventory loading
    itself fails).
- **`scripts/worktree_manage.py`** (`just worktree-init`,
  `just worktree-status`, `just worktree-prune *ARGS`):
  - `init` (for worktrees): symlinks existing local-only files from the main
    checkout (`.kata.toml`, `CLAUDE.local.md` — skipped silently if absent in
    the main checkout, never overwriting a real file in the worktree) into the
    current worktree (or all repo-local worktrees with `--all`). This lets
    subagents in worktrees see local-only rules without tracking private files
    in public git.
  - *Our call on scoping and detached HEAD:* `status` and `prune` manage only
    repo-local worktrees under `<main>/.worktrees/` and
    `<main>/.claude/worktrees/`. External tool-managed worktrees (such as
    `~/.codex/worktrees/`) are reported in a separate read-only "external
    (untouched)" section in `status` and are never pruned. Detached-HEAD
    worktrees (such as `.worktrees/docs-preview`) are kept by default unless
    `--detached` is explicitly passed.
  - Parses `git worktree list --porcelain` (excluding the main checkout and the
    current checkout).
  - For each repo-local worktree, checks: branch name (or detached SHA), clean
    vs dirty (`git status --porcelain`), whether `HEAD` is an ancestor of
    `main` (`git merge-base --is-ancestor <sha> main`), and disk size
    (human-readable, shown in `status`).
  - `status` prints a grouped summary: safe to prune (clean + merged into
    `main`, non-detached), kept (unmerged, dirty, or detached, with reason),
    external (untouched), and total reclaimable space.
  - `prune` defaults to dry-run (lists what would be removed and prints the
    exact command with `--yes` to execute). With `--yes`, removes only clean,
    merged, repo-local worktrees (`git worktree remove`) and optionally deletes
    their merged local branches (`--delete-branches`, using safe `git branch -d`,
    never `-D`). Never removes dirty, unmerged, external, main, or current
    worktrees.

## What's left to the builder

- Exact phrasing and section order of `CLAUDE.md`, `app/macos/CLAUDE.md`, and
  the two `.agents/skills/` files (`commit-messages`, `writing-docs`).
- Mining the 40+ past `roborev` reviews and distilling the verified findings and
  known non-issues into `REVIEW.md`.
- Exact CLI flags, output column widths, and `unittest` fixtures for the Python
  scripts under `scripts/`.
- Choosing `justfile` group names (`[check]`, `[dev]`, or ungrouped) consistent
  with the existing `justfile`.
- Running `just install-hooks`, `just check`, and `just docs-build` to verify
  everything end to end before finishing.
