# Agent guidelines and repo automation Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Add public-clean agent and review guidelines (`CLAUDE.md`, `AGENTS.md`, `app/macos/CLAUDE.md`, `REVIEW.md`, `.agents/skills/`), unified CI-parity `just check` / `check-fix` recipes, lightweight managed git hooks (including automatic worktree local-file symlinking via `post-checkout`), and stdlib Python ops scripts for fleet status, worktree management, and transcript command census.

**Architecture:** All build/test/ops commands live in `justfile` and `CONTRIBUTING.md` for humans and agents alike; `CLAUDE.md` files stay thin and carry only repo orientation and agent-specific workflow rules. Tracked files stay public-clean for `transpire-dev/allmyram`, while local-only files (`.kata.toml`, `CLAUDE.local.md`) are symlinked from the main checkout into worktrees automatically on `git worktree add` (via the `post-checkout` hook) and on demand via `just worktree-init`. All new scripts live under `scripts/` using Python 3 stdlib only, with underscore module names so `python3 -m unittest discover -s scripts` imports and tests them directly.

**Tech Stack:** Go (`go vet`, `go test`, `gofmt`), Swift (`swift test`), Python 3 stdlib (`unittest`), `just`, `zensical` (via `uvx`), `roborev` (for mining `REVIEW.md`), GitHub Actions (`.github/workflows/ci.yml`).

**Spec:** `docs/superpowers/specs/2026-12-21-agent-guidelines-and-automation-design.md`

## Global Constraints

- **Public repository boundary:** Never commit private hostnames, personal remote URLs (such as Forgejo `origin`), or `.kata.toml` into tracked files. Keep `.kata.toml` in `.git/info/exclude`.
- **Zero new tool dependencies:** Use only `just`, `go`, `python3` (stdlib only), `uvx`, and `swift` (on macOS). Do not add `pre-commit`, Prettier, or a Python virtualenv.
- **Preserve `roborev` hooks:** `just install-hooks` touches only `pre-commit`, `commit-msg`, and `post-checkout` in `<common-git-dir>/hooks`, never modifying `post-commit`, `post-rewrite`, or `pre-push`.
- **Commit prefixes:** `docs:`, `build:`, and `ci:` are valid subsystem prefixes in `allmyram`. Reject Conventional Commits (`feat:`, `fix:`, `chore:`, `refactor:`, `perf:`, `style:`, `revert:`, `wip:`, `type(scope):`, `type!:`), empty subjects, trailing periods, and non-blank second lines. Keep ≤72-char length as soft guidance in `commit-messages`, not a hook error.
- **SPDX headers:** Every tracked `.go` and `.swift` file must pass `just license-check`. Every new `.py` script under `scripts/` carries `# Copyright 2026 Gavin Carothers` and `# SPDX-License-Identifier: Apache-2.0`.
- **Do not touch `skills/using-allmyram/`:** Repo development skills live under `.agents/skills/` with `.claude/skills/<name> -> ../../.agents/skills/<name>` symlinks.
- **Tests:** Never mock git in hook/worktree tests (use real temporary git repositories and real `git worktree add`). Keep test output pristine; capture expected error messages cleanly.
- **Docs site:** `just docs-build` must pass cleanly (`zensical build --clean --strict`).

## Review Focus

- **Partially staged `.go` files in `pre-commit`:** A file formatted in the working tree but unformatted in the git index (or vice versa) must be checked against the *staged blob* (`git show :<path>`), not the working-tree file, and must never mutate the working tree. (Pinned in Task 1.)
- **Existing unmanaged git hooks:** If a user already has a custom `pre-commit`, `commit-msg`, or `post-checkout` hook without `# allmyram-managed-hook`, `install_hooks.py` must refuse and exit non-zero without overwriting it unless `--force` is passed. (Pinned in Task 3.)
- **Checking out an older branch lacking new scripts:** The installed `post-checkout`, `pre-commit`, and `commit-msg` hooks live in `<common-git-dir>/hooks` and run across every branch/worktree. If a worktree checks out an older commit before `scripts/worktree_manage.py` existed, the `post-checkout` wrapper must exit 0 cleanly instead of failing `git checkout` / `git worktree add`. (Pinned in Task 3.)
- **External and detached-HEAD worktrees:** `worktree_manage.py prune --yes` must never touch worktrees outside `<main>/.worktrees/` and `<main>/.claude/worktrees/` (e.g., `~/.codex/worktrees/`), must never touch the main or current checkout, and must keep detached-HEAD worktrees unless `--detached` is explicitly given. (Pinned in Task 2.)
- **Offline/unreachable runners in `fleet_status.py`:** One unreachable host must report `unreachable` in the table without crashing or aborting the remaining hosts' SSH probes, and exit 0 by default (non-zero only with `--strict` or when inventory loading fails). (Pinned in Task 4.)

---

## File Structure

- Create `scripts/.gitignore` — ignore `__pycache__/` (matching `development-ansible/.gitignore`).
- Create `scripts/check_commit_msg.py` + `scripts/test_check_commit_msg.py` — commit-msg validator and unit tests.
- Create `scripts/pre_commit_check.py` + `scripts/test_pre_commit_check.py` — staged SPDX + `gofmt` checker and unit tests.
- Create `scripts/worktree_manage.py` + `scripts/test_worktree_manage.py` — `init` (local-only symlinks), `status`, and `prune` (dry-run default, repo-local only) with real-git tests.
- Create `scripts/install_hooks.py` + `scripts/test_install_hooks.py` — installs managed `pre-commit`, `commit-msg`, `post-checkout` wrappers into `<common-git-dir>/hooks` with real-git/worktree tests.
- Create `scripts/fleet_status.py` + `scripts/test_fleet_status.py` — parallel SSH runner version/status table backed by `development-ansible/hoard_inventory.py`.
- Create `scripts/transcript_command_census.py` + `scripts/test_transcript_command_census.py` — Claude Code transcript command census tuned to `allmyram`.
- Modify `justfile` — add `fmt-check`, `test-scripts`, `check`, `check-go`, `check-app`, `check-docs`, `check-fix`, `install-hooks`, `fleet-status`, `worktree-init`, `worktree-status`, `worktree-prune`, `transcript-census`.
- Modify `CONTRIBUTING.md` — document unified checks, Mac app tests/previews, hook installation, and ops recipes; point to `just --list`.
- Modify `.github/workflows/ci.yml` — add `fmt-check`, `just test-ansible`, and `just test-scripts` to the `go` job.
- Create `.agents/skills/commit-messages/SKILL.md` + symlink `.claude/skills/commit-messages`.
- Create `.agents/skills/writing-docs/SKILL.md` + symlink `.claude/skills/writing-docs`.
- Create `CLAUDE.md` + symlink `AGENTS.md -> CLAUDE.md` + create `app/macos/CLAUDE.md`.
- Create `REVIEW.md` — distilled from repo docs + 40+ sampled `roborev` reviews across `allmyram` branches.

---

### Task 1: Commit-message and pre-commit check scripts

**Files:**
- Create: `scripts/.gitignore`
- Create: `scripts/check_commit_msg.py`
- Create: `scripts/test_check_commit_msg.py`
- Create: `scripts/pre_commit_check.py`
- Create: `scripts/test_pre_commit_check.py`

**Interfaces:**
- Consumes: none.
- Produces:
  - `scripts/check_commit_msg.py`: `check_message(raw: str) -> list[str]` and CLI `python3 scripts/check_commit_msg.py <commit-msg-file>` (exit 0 ok, 1 rejected, 2 usage).
  - `scripts/pre_commit_check.py`: `check_staged(repo_root: Path) -> list[str]` and CLI `python3 scripts/pre_commit_check.py` (exit 0 ok, 1 rejected).

- [ ] **Step 1: Add `scripts/.gitignore` and write failing tests for `check_commit_msg.py`**

Create `scripts/.gitignore` containing `__pycache__/`.

Create `scripts/test_check_commit_msg.py` (`unittest.TestCase`) covering:
- valid subjects accepted: `"app: renew day key from Hoard"`, `"docs: wait a minute in check 18, and read liveness beside Runners"`, `"build: build the app's allmyram for the Mac before replacing the app"`, `"ci: add script unit tests"`, `"cmd/allmyram: report day key expiry"`, plus a >72-char valid subject (86 chars, accepted), plus valid multi-line message with blank second line and `#` git comment / scissors (`# ------------------------ >8 ------------------------`) stripped.
- git-generated subjects skipped: `"Merge branch 'wip/foo'"`, `"Revert \"app: foo\""`, `"fixup! app: foo"`, `"squash! app: foo"`, `"amend! app: foo"`.
- rejected subjects: empty/comment-only, `"feat: add picker"`, `"fix: handle nil"`, `"chore: bump deps"`, `"refactor: clean up"`, `"perf: cache lookup"`, `"style: format"`, `"revert: undo"`, `"wip: saving"`, `"fix(app): handle nil"`, `"app!: breaking"`, `"app: add trailing period."`, and missing blank second line (`"app: subject\nbody on line 2"`).

- [ ] **Step 2: Run tests to verify they fail**

Run: `python3 -m unittest scripts/test_check_commit_msg.py -v`
Expected: FAIL (`ModuleNotFoundError: No module named 'check_commit_msg'`).

- [ ] **Step 3: Implement `scripts/check_commit_msg.py`**

Implement `check_message(raw: str) -> list[str]` and `main(argv: list[str]) -> int` with Apache-2.0 SPDX header and `--help`. Strip comment lines (`#...`) and everything from git's scissors line onward; skip `Merge |Revert |fixup! |squash! |amend! `; reject `type(scope):`, `type!:`, bare `feat|fix|chore|refactor|perf|style|revert|wip:` (case-insensitive), trailing `.`, empty message, and non-blank line 2. On rejection, print actionable errors to stderr pointing to `commit-messages` skill / `CLAUDE.md`.

- [ ] **Step 4: Run commit-msg tests to verify they pass**

Run: `python3 -m unittest scripts/test_check_commit_msg.py -v`
Expected: PASS.

- [ ] **Step 5: Write failing tests for `pre_commit_check.py`**

Create `scripts/test_pre_commit_check.py` using real temporary git repositories (`tempfile.TemporaryDirectory`, `git init`, `git add`) testing:
- staged `.go` file with SPDX header and valid `gofmt` formatting passes (`check_staged(repo) == []`).
- staged `.go` file missing SPDX header fails with message naming the file and `just license-add`.
- staged `.swift` file with `// swift-tools-version: 6.2` on line 1 and `// SPDX-License-Identifier: Apache-2.0` on line 2 passes; staged `.swift` file missing SPDX fails naming `just license-add`.
- staged `.go` file with bad `gofmt` formatting fails naming the file and `just check-fix`.
- **Review Focus (partially staged `.go` file):** stage an unformatted `.go` blob, then format it in the working tree without re-staging; `check_staged(repo)` must still fail because it inspects the staged blob (`git show :<path>`). Conversely, stage a formatted `.go` blob, then break formatting only in the unstaged working tree; `check_staged(repo)` must pass and leave the unstaged file untouched.
- staged deleted `.go` file (`git rm`) is ignored (`--diff-filter=ACM`).

- [ ] **Step 6: Run pre-commit tests to verify they fail**

Run: `python3 -m unittest scripts/test_pre_commit_check.py -v`
Expected: FAIL (`ModuleNotFoundError: No module named 'pre_commit_check'`).

- [ ] **Step 7: Implement `scripts/pre_commit_check.py`**

Implement `check_staged(repo_root: Path) -> list[str]` and `main(argv: list[str] | None = None) -> int` with Apache-2.0 SPDX header and `--help`. Query `git diff --cached --name-only -z --diff-filter=ACM`. For each staged `.go` or `.swift` path, read its staged bytes with `git show :<path>`, verify `// SPDX-License-Identifier: Apache-2.0` appears in the first two lines, and for `.go` files pipe the staged bytes into `gofmt` (comparing output bytes to input bytes; if `gofmt` exits non-zero, report the syntax/gofmt error). Never modify working-tree files.

- [ ] **Step 8: Run all script tests so far and commit**

Run: `python3 -m unittest discover -s scripts -v`
Expected: PASS, clean output.

```bash
git add scripts/.gitignore scripts/check_commit_msg.py scripts/test_check_commit_msg.py scripts/pre_commit_check.py scripts/test_pre_commit_check.py
git commit -m "scripts: add commit-msg and staged pre-commit check scripts"
```

---

### Task 2: Worktree lifecycle manager (`init`, `status`, `prune`)

**Files:**
- Create: `scripts/worktree_manage.py`
- Create: `scripts/test_worktree_manage.py`

**Interfaces:**
- Consumes: none.
- Produces:
  - `scripts/worktree_manage.py`:
    - `LOCAL_FILES = (".kata.toml", "CLAUDE.local.md")`
    - `init_worktree(main_root: Path, target: Path) -> list[tuple[str, str]]` (returns `(filename, status)` where status is `"linked"`, `"already-linked"`, `"skipped-missing"`, or `"skipped-exists"`).
    - `classify_worktrees(main_root: Path, current_root: Path, base_ref: str = "main", include_detached: bool = False) -> list[WorktreeInfo]`
    - CLI: `python3 scripts/worktree_manage.py {init,status,prune}` (`init [--all] [--quiet]`, `status [--base main]`, `prune [--yes] [--detached] [--delete-branches] [--base main]`).

- [ ] **Step 1: Write failing tests for `worktree_manage.py`**

Create `scripts/test_worktree_manage.py` using real temporary git repositories (`git init -b main`, initial commit, `git worktree add`) testing:
- `init` in a worktree: when `.kata.toml` and `CLAUDE.local.md` exist in main checkout, creates symlinks pointing to main's files; running `init` again is idempotent (`already-linked`); missing files in main are skipped (`skipped-missing`); an existing regular file in the worktree is never overwritten (`skipped-exists`); running `init` in the main checkout itself is a no-op.
- `init --all`: symlinks local files into all repo-local worktrees under `<main>/.worktrees/` and `<main>/.claude/worktrees/` without touching external worktrees.
- `status` & `prune` classification:
  - clean branch merged into `main` inside `<main>/.worktrees/` -> classified `prunable`.
  - dirty branch merged into `main` inside `<main>/.worktrees/` -> classified `kept` (`dirty`).
  - clean unmerged branch inside `<main>/.worktrees/` -> classified `kept` (`unmerged`).
  - current checkout worktree -> classified `current` (never pruned).
  - **Review Focus (external worktree):** a clean merged worktree created in a sibling temp dir outside `<main>/.worktrees/` and `<main>/.claude/worktrees/` (simulating `~/.codex/worktrees/`) -> classified `external` and NEVER removed by `prune --yes`.
  - **Review Focus (detached HEAD):** a clean merged detached-HEAD worktree inside `<main>/.worktrees/` -> classified `kept` (`detached`) by default, and `prunable` only when `--detached` is passed.
- `prune` dry-run (default without `--yes`) leaves all worktrees intact and prints the `--yes` hint; `prune --yes` removes only `prunable` worktrees and leaves dirty/unmerged/detached/external/current/main intact; `prune --yes --delete-branches` deletes merged branches via `git branch -d`.

- [ ] **Step 2: Run tests to verify they fail**

Run: `python3 -m unittest scripts/test_worktree_manage.py -v`
Expected: FAIL (`ModuleNotFoundError: No module named 'worktree_manage'`).

- [ ] **Step 3: Implement `scripts/worktree_manage.py`**

Implement `worktree_manage.py` with Apache-2.0 SPDX header, `--help`, `WorktreeInfo` dataclass, `main_checkout(cwd)` (via `git rev-parse --git-common-dir`), `parse_porcelain(text)`, `is_repo_local(main_root, path)` (checks resolved path is inside `<main>/.worktrees` or `<main>/.claude/worktrees`), `init_worktree`, `classify_worktrees`, `prune_worktrees`, and `main`. Use `du -sk` (or stdlib recursive stat fallback) for human-readable sizes in `status`. Always use `git worktree remove` (never `--force`) and `git branch -d` (never `-D`).

- [ ] **Step 4: Run tests to verify they pass and commit**

Run: `python3 -m unittest scripts/test_worktree_manage.py -v`
Expected: PASS, clean output.

```bash
git add scripts/worktree_manage.py scripts/test_worktree_manage.py
git commit -m "scripts: add worktree init, status, and safe prune manager"
```

---

### Task 3: Managed git hook installer (`pre-commit`, `commit-msg`, `post-checkout`)

**Files:**
- Create: `scripts/install_hooks.py`
- Create: `scripts/test_install_hooks.py`

**Interfaces:**
- Consumes:
  - `scripts/pre_commit_check.py` (invoked by installed `pre-commit` wrapper)
  - `scripts/check_commit_msg.py` (invoked by installed `commit-msg` wrapper)
  - `scripts/worktree_manage.py` (invoked as `init --quiet` by installed `post-checkout` wrapper)
- Produces:
  - `scripts/install_hooks.py`: `MARKER = "# allmyram-managed-hook"`, `install_hooks(repo_root: Path, force: bool = False) -> list[tuple[str, str]]`, and CLI `python3 scripts/install_hooks.py [--force]`.

- [ ] **Step 1: Write failing tests for `install_hooks.py`**

Create `scripts/test_install_hooks.py` using real temporary git repositories (with the scripts from Tasks 1–2 copied into `<tmp>/scripts/` so the real hooks execute end to end):
- Installs executable `pre-commit`, `commit-msg`, and `post-checkout` into `<common-git-dir>/hooks`, each containing `# allmyram-managed-hook`; running again is idempotent.
- Leaves pre-existing `post-commit`, `post-rewrite`, and `pre-push` hooks completely untouched (verify exact byte content preserved).
- **Review Focus (unmanaged existing hook):** if `pre-commit` (or `commit-msg` / `post-checkout`) already exists without `# allmyram-managed-hook`, `install_hooks(repo, force=False)` raises/returns error without modifying any hook; with `force=True`, replaces it.
- Installing from inside a git worktree writes to `<main>/.git/hooks` (`--git-common-dir`).
- End-to-end `git commit` through installed hooks: rejects `"feat: bad"` and unformatted `.go` file; accepts `"app: valid"` with clean SPDX + `gofmt` `.go` file.
- End-to-end `git worktree add` through installed `post-checkout` hook: when main checkout has `.kata.toml` and `CLAUDE.local.md`, running `git worktree add .worktrees/wt1 -b wip/wt1` automatically creates symlinks to both files inside `.worktrees/wt1`.
- **Review Focus (older branch without scripts):** creating a worktree on an orphan/older commit that does not contain `scripts/worktree_manage.py` still succeeds (`git worktree add` exits 0) because the `post-checkout` wrapper checks `[ -f "$root/scripts/worktree_manage.py" ] || exit 0`.

- [ ] **Step 2: Run tests to verify they fail**

Run: `python3 -m unittest scripts/test_install_hooks.py -v`
Expected: FAIL (`ModuleNotFoundError: No module named 'install_hooks'`).

- [ ] **Step 3: Implement `scripts/install_hooks.py`**

Implement `install_hooks.py` with Apache-2.0 SPDX header and `--help`. Each wrapper resolves `root=$(git rev-parse --show-toplevel 2>/dev/null) || exit 0`:
- `pre-commit`: if `[ -f "$root/scripts/pre_commit_check.py" ]`, `exec python3 "$root/scripts/pre_commit_check.py"`.
- `commit-msg`: if `[ -f "$root/scripts/check_commit_msg.py" ]`, `exec python3 "$root/scripts/check_commit_msg.py" "$1"`.
- `post-checkout`: only when `$3 = 1` and `$1` is all zeroes (`0000000000000000000000000000000000000000` or 64 zeroes for SHA-256) and `[ -f "$root/scripts/worktree_manage.py" ]`, run `python3 "$root/scripts/worktree_manage.py" init --quiet`.
Check all three targets before writing any of them so a refusal on an unmanaged hook leaves the hooks directory unchanged. `chmod 0o755` every installed hook.

- [ ] **Step 4: Run tests to verify they pass and commit**

Run: `python3 -m unittest discover -s scripts -v`
Expected: PASS, clean output.

```bash
git add scripts/install_hooks.py scripts/test_install_hooks.py
git commit -m "scripts: add managed git hook installer with worktree post-checkout"
```

---

### Task 4: Fleet status and transcript command census scripts

**Files:**
- Create: `scripts/fleet_status.py`
- Create: `scripts/test_fleet_status.py`
- Create: `scripts/transcript_command_census.py`
- Create: `scripts/test_transcript_command_census.py`

**Interfaces:**
- Consumes: `development-ansible/hoard_inventory.py` (invoked via `--list` JSON output, inheriting `ALLMYRAM_CONFIG`, `ALLMYRAM_DEVELOPMENT_HOSTS`, `TAILSCALE`).
- Produces:
  - `scripts/fleet_status.py`: `HostStatus` dataclass, `probe_host(name: str, hostvars: dict, runner=...) -> HostStatus`, `format_table(statuses: list[HostStatus], local_head: str) -> str`, and CLI `python3 scripts/fleet_status.py [--host NAME] [--json] [--strict]`.
  - `scripts/transcript_command_census.py`: `SHAPES`, `census(files, shapes)`, `top_commands(files, limit)`, and CLI `python3 scripts/transcript_command_census.py [--since DAYS] [--top N] [--transcripts-dir DIR] [--include-subagents]`.

- [ ] **Step 1: Write failing tests for `fleet_status.py`**

Create `scripts/test_fleet_status.py` testing:
- Parses `hoard_inventory.py --list` JSON and builds SSH args honoring `ansible_host` and `ansible_ssh_common_args` (split with `shlex.split`), plus `-o BatchMode=yes -o ConnectTimeout=5`.
- Linux host parses both `allmyram version` and `allmyram-warden version`; Darwin host parses `allmyram version` and displays `-` for warden.
- **Review Focus (unreachable host):** when one host's SSH probe fails/times out while another succeeds, `probe_all` returns both statuses (`unreachable` with error note + `ok` with version), `format_table` renders both cleanly with local `HEAD` footer, and CLI exits 0 by default and 1 with `--strict`.
- `--host NAME` filters to a single host and exits 2 with a clear error if `NAME` is not in the inventory.
- `--json` emits valid JSON containing `local_head` and `hosts`.

- [ ] **Step 2: Run fleet-status tests to verify they fail**

Run: `python3 -m unittest scripts/test_fleet_status.py -v`
Expected: FAIL (`ModuleNotFoundError: No module named 'fleet_status'`).

- [ ] **Step 3: Implement `scripts/fleet_status.py`**

Implement `scripts/fleet_status.py` with Apache-2.0 SPDX header and `--help`. Uses `concurrent.futures.ThreadPoolExecutor` to probe hosts in parallel. Runs remote command via `bash -c` (safe against fish login shells like `smaug`, matching `justfile`'s comment) to fetch `allmyram version` (and `allmyram-warden version` on Linux). Reports stderr warnings from `hoard_inventory.py` only when inventory fails or `--verbose` is set.

- [ ] **Step 4: Run fleet-status tests to verify they pass**

Run: `python3 -m unittest scripts/test_fleet_status.py -v`
Expected: PASS.

- [ ] **Step 5: Write failing tests for `transcript_command_census.py`**

Create `scripts/test_transcript_command_census.py` using temporary JSONL transcript files (main + `subagents/*.jsonl`) testing:
- Counts all five `allmyram` named shapes (`roborev` sleep/poll loop -> `roborev job wait --job <id>`, runner `ssh` loop -> `just fleet-status`, manual `git worktree remove` -> `just worktree-prune`, manual `git rm docs/superpowers/plans` -> `just drop-merged-plans`, chained `go vet` + `go test` -> `just check` / `just check-go`).
- Top command prefix normalization strips leading env assignments and groups `<program> <verb>` (including `allmyram <subcmd>`, `roborev <subcmd>`, `just <recipe>`, `git <subcmd>`).
- `--include-subagents` includes `<session>/subagents/*.jsonl`; default scans top-level `*.jsonl` only.
- `--since DAYS` filters by file mtime; empty directory exits 1 with clear stderr message.

- [ ] **Step 6: Run transcript-census tests to verify they fail**

Run: `python3 -m unittest scripts/test_transcript_command_census.py -v`
Expected: FAIL (`ModuleNotFoundError: No module named 'transcript_command_census'`).

- [ ] **Step 7: Implement `scripts/transcript_command_census.py`**

Adapt `../transpire/scripts/transcript-command-census.py` to `allmyram` with Apache-2.0 SPDX header, `--help`, `--include-subagents`, and `allmyram`-specific `SHAPES` and `_VERB_PROGRAMS` (`git`, `just`, `allmyram`, `roborev`, `go`, `swift`, `gh`, `ssh`, `kata`, `python3`, `python`, `uv`).

- [ ] **Step 8: Run all script tests and commit**

Run: `python3 -m unittest discover -s scripts -v`
Expected: PASS, clean output.

```bash
git add scripts/fleet_status.py scripts/test_fleet_status.py scripts/transcript_command_census.py scripts/test_transcript_command_census.py
git commit -m "scripts: add fleet status and transcript command census scripts"
```

---

### Task 5: Unified `just` recipes, `CONTRIBUTING.md`, and CI parity

**Files:**
- Modify: `justfile`
- Modify: `CONTRIBUTING.md`
- Modify: `.github/workflows/ci.yml`

**Interfaces:**
- Consumes: all scripts from Tasks 1–4 (`scripts/install_hooks.py`, `scripts/fleet_status.py`, `scripts/worktree_manage.py`, `scripts/transcript_command_census.py`).
- Produces: `just` recipes `fmt-check`, `test-scripts`, `check`, `check-go`, `check-app`, `check-docs`, `check-fix`, `install-hooks`, `fleet-status`, `worktree-init`, `worktree-status`, `worktree-prune`, `transcript-census`.

- [ ] **Step 1: Add recipes to `justfile`**

Add with clear `[doc(...)]` annotations and clean groups (`[check]` and `[dev]` alongside existing `[app]`, `[docs]`, `[release]`, `[vm image]`):
- `fmt-check` (`[group('check')]`): checks `gofmt -l` over `git ls-files '*.go'` and fails listing any unformatted files (pointing to `just check-fix`).
- `test-scripts` (beside `test-ansible`): `python3 -m unittest discover -s scripts`.
- `check-go` (`[group('check')]`): `license-check`, `fmt-check`, host `go vet ./...`, cross-OS `go vet ./...` (`GOOS=linux GOARCH=amd64 CGO_ENABLED=0` on Darwin, `GOOS=darwin GOARCH=arm64 CGO_ENABLED=0` on Linux), `go test ./...`.
- `check-app` (`[group('check')]`): checks `uname -s == Darwin` (clear message otherwise), runs `license-check` and `app-test`.
- `check-docs` (`[group('check')]`): `docs-build`.
- `check` (`[group('check')]`): runs `check-go`, `test-ansible`, `test-scripts`, `app-test` (when `uname -s == Darwin`), and `docs-build` with clear section headers.
- `check-fix` (`[group('check')]`): runs `gofmt -w` on `git ls-files '*.go'` and `just license-add`.
- `install-hooks *ARGS` (`[group('dev')]`): `python3 scripts/install_hooks.py {{ARGS}}`.
- `fleet-status *ARGS` (`[group('dev')]`): `python3 scripts/fleet_status.py {{ARGS}}`.
- `worktree-init *ARGS` (`[group('dev')]`): `python3 scripts/worktree_manage.py init {{ARGS}}`.
- `worktree-status *ARGS` (`[group('dev')]`): `python3 scripts/worktree_manage.py status {{ARGS}}`.
- `worktree-prune *ARGS` (`[group('dev')]`): `python3 scripts/worktree_manage.py prune {{ARGS}}`.
- `transcript-census *ARGS` (`[group('dev')]`): `python3 scripts/transcript_command_census.py {{ARGS}}`.

- [ ] **Step 2: Update `.github/workflows/ci.yml`**

In the `go` job of `.github/workflows/ci.yml`, add steps after `Check SPDX license headers`:
- `Check Go formatting`: `just fmt-check`
- `Test Ansible inventory`: `just test-ansible`
- `Test repo scripts`: `just test-scripts`

- [ ] **Step 3: Update `CONTRIBUTING.md`**

Update the `## Code` and `## Where the tests run` sections of `CONTRIBUTING.md` so humans and agents alike see:
- `just check` (full local CI parity), `just check-go`, `just check-app`, `just check-docs`, `just check-fix`
- `just install-hooks` (installs `pre-commit`, `commit-msg`, and `post-checkout` hooks without disturbing existing `post-commit` hooks)
- Mac app workflow (`just app-test`, `just app-previews`, `just app`, `just app-e2e`, `just app-screenshots`)
- Development ops recipes (`just fleet-status`, `just worktree-status`, `just worktree-prune`, `just transcript-census`)
- Explicit note: `just --list` is the authoritative command reference.

- [ ] **Step 4: Verify recipes and CI YAML**

Run:
- `just --list` (verify every new recipe has clear doc text and clean grouping)
- `just fmt-check && just license-check && just test-ansible && just test-scripts && just check-docs`
- `python3 -c 'import yaml; yaml.safe_load(open(".github/workflows/ci.yml"))'` (or if PyYAML absent, check syntax cleanly)
Expected: all pass cleanly.

- [ ] **Step 5: Commit**

```bash
git add justfile CONTRIBUTING.md .github/workflows/ci.yml
git commit -m "build: add unified check recipes, dev ops recipes, and CI parity"
```

---

### Task 6: Project skills (`.agents/skills/` + `.claude/skills/`) and agent guidelines (`CLAUDE.md`, `AGENTS.md`, `app/macos/CLAUDE.md`)

**Files:**
- Create: `.agents/skills/commit-messages/SKILL.md`
- Create: `.claude/skills/commit-messages` (symlink `../../.agents/skills/commit-messages`)
- Create: `.agents/skills/writing-docs/SKILL.md`
- Create: `.claude/skills/writing-docs` (symlink `../../.agents/skills/writing-docs`)
- Create: `CLAUDE.md`
- Create: `AGENTS.md` (symlink `CLAUDE.md`)
- Create: `app/macos/CLAUDE.md`

**Interfaces:**
- Consumes: `justfile` recipes and `CONTRIBUTING.md` from Task 5; `docs/explanation/principles.md`; `docs/explanation/agentic-development.md`.
- Produces: thin, public-clean agent orientation and workflow instructions discoverable by Claude Code, Codex, and Antigravity.

- [ ] **Step 1: Create `.agents/skills/commit-messages/SKILL.md` and symlink**

Tailor from `../transpire/.agents/skills/commit-messages/SKILL.md` to `allmyram`:
- `subsystem: imperative summary` (explicitly NOT Conventional Commits).
- Real `allmyram` subsystem prefixes (`app`, `docs`, `build`, `runner`, `warden`, `client`, `serve`, `hoard`, `owner`, `trust`, `install`, `vmimage`, `ci`, `skills`, `scripts`, `cmd/allmyram`, etc.).
- Note soft ~50–72 char guidance and hard hook enforcement via `scripts/check_commit_msg.py` (`just install-hooks`).
- Create symlink `.claude/skills/commit-messages -> ../../.agents/skills/commit-messages`.

- [ ] **Step 2: Create `.agents/skills/writing-docs/SKILL.md` and symlink**

Tailor from `../transpire/.agents/skills/writing-docs/SKILL.md` to `allmyram`:
- Reference `CONTRIBUTING.md`, `docs/how-to/`, `docs/reference/`, `docs/explanation/`, `zensical.toml` `nav`, `docs/superpowers/index.md`, `just docs-build`, and `just drop-merged-plans`.
- State that `docs/superpowers/` and `docs/acceptance/` are dated archives (never edit to match current code).
- Create symlink `.claude/skills/writing-docs -> ../../.agents/skills/writing-docs`.

- [ ] **Step 3: Create root `CLAUDE.md` and `AGENTS.md -> CLAUDE.md` symlink**

Keep under ~120 lines, strictly public-clean (no private hostnames, no Forgejo URL, no `.kata.toml` tracked claim), and do not duplicate `just --list` or `CONTRIBUTING.md`:
- Compact repo map (`cmd/`, `internal/` grouped into ~6 clusters, `job/`, `app/macos/`, `deploy/`, `development-ansible/`, `docs/`, `skills/using-allmyram/`, `scripts/`, `spike/`).
- Design principles pointer (`docs/explanation/principles.md`) with the 4 core invariants (owner comes first, never a confident wrong answer, root once at install / warden stays small, closed unless deliberately opened).
- Verification & dogfooding pointer: point to `CONTRIBUTING.md` and `just --list`; keep fast checks local, dogfood `allmyram` (`test-hoard`, `test-race`, `app-e2e`) when work is slow or needs Linux/macOS VM isolation (`docs/explanation/agentic-development.md`).
- Conditional `roborev` tips (if installed): `roborev job wait --job <id>` (never hand-rolled `for`/`sleep` loops), `roborev job list --open`, `roborev job show --job <id>`, verify intermediate findings against `HEAD`.
- Worktrees & hooks: run `just install-hooks` once so `pre-commit`, `commit-msg`, and `post-checkout` (auto-linking local-only files such as `.kata.toml` / `CLAUDE.local.md` on `git worktree add`) are active; use `just worktree-status` / `just worktree-prune` to clean merged worktrees.
- Skills pointers: invoke `commit-messages` and `writing-docs` skills.

- [ ] **Step 4: Create `app/macos/CLAUDE.md`**

Keep under ~60 lines, focused strictly on Mac app agent rules:
- Targets (`HoardKit`, `HoardUI` — view models own all wording and state, `HoardFixtures`, `HoardPreviews`, `fakeserve` as its own Go module, `UITests` via `project.yml` not SwiftPM).
- Preview-first visual iteration: use `just app-test` and `just app-previews` (inspecting PNGs in `build/app-previews/`) while iterating; run `just app-screenshots` **once at the end of a branch**, only when a docs-pictured view in `docs/images/hoard/` changed, and after review settles.
- Isolation rules: never touch a running Hoard app, `~/.config/allmyram`, or `UserDefaults.standard` in tests; never run `just app-e2e-local` on a developer Mac (use `just app-e2e`).

- [ ] **Step 5: Verify symlinks, public cleanliness, and `just docs-build`, then commit**

Run:
- `ls -la AGENTS.md .claude/skills/` (verify symlinks resolve cleanly)
- `grep -rnE 'beagle-stork|smaug|onyx|gavins-mac-mini' CLAUDE.md app/macos/CLAUDE.md .agents/skills/ scripts/` (verify zero private hostnames in new tracked files — note `scripts/` should have none; `CONTRIBUTING.md` / `justfile` already have example `smaug` where appropriate)
- `just docs-build`
Expected: all symlinks valid, zero private leaks, `docs-build` passes cleanly.

```bash
git add CLAUDE.md AGENTS.md app/macos/CLAUDE.md .agents/skills/ .claude/skills/
git commit -m "docs: add CLAUDE.md, AGENTS.md, app/macos/CLAUDE.md, and repo skills"
```

---

### Task 7: Mine past `roborev` reviews and write `REVIEW.md`, then verify end to end

**Files:**
- Create: `REVIEW.md`

**Interfaces:**
- Consumes: `docs/explanation/principles.md`, `CONTRIBUTING.md`, `CLAUDE.md`, `app/macos/CLAUDE.md`, `.github/workflows/ci.yml`, `justfile`, and `roborev` history for `allmyram`.
- Produces: root `REVIEW.md` consumed natively by `roborev`.

- [ ] **Step 1: Sample at least 40 past `roborev` reviews for `allmyram`**

Run `roborev job list --all-branches --limit 60 --json` (or plain table) and read at least 40 completed jobs via `roborev job show --job <id>`, paying particular attention to:
- `FAIL` reviews closed with comments explaining why a finding was deliberate or not acted on (candidates for **Known non-issues**).
- Recurring real catches across Go (`warden`, `runner`, `egress`, `client`, `serve`, `owner`) and Swift (`HoardKit`, `HoardUI`, `UITests`).

Verify every candidate rule or non-issue against the current code or living docs before writing it into `REVIEW.md`.

- [ ] **Step 2: Write `REVIEW.md`**

Keep concise (2–3 minute read, ~100–160 lines, public-clean with zero private hostnames):
- **What matters most:** warden/root trust boundary, egress isolation (resolved IPs, never DNS names; never log full tailcat addresses), truthful run states (never a false "passed" or swallowed failure), owner-first resource bounds, Mac app test/process isolation (no Touch ID prompts, no real `UserDefaults.standard` or `~/.config/allmyram`).
- **Conventions a diff does not show:** single-owner v1 (no backward-compat shims between old clients and new runners; upgrade runners before clients), nerdctl parity, cross-OS build tags (`_linux`/`_darwin`/`nohostpayload`), dated design/acceptance archives (`docs/superpowers/`, `docs/acceptance/`), `HoardUI` view models owning wording/state, `fakeserve` as its own Go module.
- **Known non-issues:** only items verified from closed `roborev` reviews or living docs, each with its one-line reason.
- **Already enforced by machines:** `just check` / CI (`license-check`, `fmt-check`, host + cross-OS `go vet`, `go test`, `test-ansible`, `test-scripts`, `app-test`, `docs-build`) and managed git hooks (`pre-commit`, `commit-msg`).
- **Reporting:** concrete trigger sequence for Medium/High findings; mark unconfirmed external/host behavior explicitly; flag missing tests only when naming a concrete defect the test would catch.

- [ ] **Step 3: Install hooks and run full verification**

Run:
- `just install-hooks` (verify `.git/hooks/post-commit`, `post-rewrite`, `pre-push` are untouched and `pre-commit`, `commit-msg`, `post-checkout` are installed)
- `just check` (verifies `license-check`, `fmt-check`, host + cross-OS `go vet`, `go test ./...`, `test-ansible`, `test-scripts`, `app-test`, and `docs-build` end to end)
- `just worktree-status` (verify read-only classification of existing worktrees including external `~/.codex/worktrees/` and detached `.worktrees/docs-preview`)
- `just transcript-census --since 14 --top 15` (verify census runs cleanly)
- `git status -sb` (verify no stray untracked files)

Expected: every command exits 0 cleanly.

- [ ] **Step 4: Commit `REVIEW.md`**

```bash
git add REVIEW.md
git commit -m "docs: add REVIEW.md for roborev code reviews"
```
