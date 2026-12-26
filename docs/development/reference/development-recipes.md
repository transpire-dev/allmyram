# Development recipes

Recipes for looking after a checkout and the development runners. `just
--list` lists every recipe; [How to run the tests](../how-to/run-the-tests.md)
covers the checks.

| Recipe | What it does |
|---|---|
| `just install-hooks` | Installs the managed `pre-commit`, `commit-msg` and `post-checkout` git hooks. Existing `post-commit`, `post-rewrite` and `pre-push` hooks are untouched. |
| `just fleet-status` | Checks SSH reachability and the installed `allmyram` and `allmyram-warden` versions on the configured development runners, which it reads through `development-ansible/hoard_inventory.py`. |
| `just worktree-init` | Links local-only files (`.kata.toml`, `.roborev.toml`, `CLAUDE.local.md`) from the main checkout, where present, into a worktree. The `post-checkout` hook runs it on `git worktree add`. |
| `just worktree-status` | Lists the worktrees under `.worktrees/` and `.claude/worktrees/`, sorted by whether they are safe to prune: clean and merged. |
| `just worktree-prune` | Shows which of those worktrees it would remove; `--yes` removes them. |
| `just transcript-census` | Counts repeated shell command patterns in this repository's local Claude Code sessions. |
