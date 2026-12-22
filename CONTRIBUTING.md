# Contributing

## Report a problem

[Open an issue](https://github.com/transpire-dev/allmyram/issues/new/choose).
Issues are public, so take out host names, addresses and keys first. Report
a security problem privately instead, as [SECURITY.md](SECURITY.md) says.

`gh issue create` and the API skip the form. If you use them, or you are an
agent filing for someone, answer the questions in
[bug.yml](.github/ISSUE_TEMPLATE/bug.yml) in the issue's text, and have the
person read it before you post it.

## Code

Run `just --list` for the authoritative list of build, test, and development
recipes. Before opening a pull request, run the full local check (matching CI):

```sh
just check
```

Scoped checks are available when iterating on one area:

- `just check-go` — SPDX headers, `gofmt`, host and cross-OS `go vet`, and Go unit tests.
- `just check-app` — SPDX headers and Mac app tests (`HoardKit`, `HoardUI`, `fakeserve`; macOS only).
- `just check-docs` — strict Zensical build (`just docs-build`).
- `just check-fix` — formats tracked `.go` files with `gofmt` and prepends missing SPDX headers.

Install the repo's managed git hooks once per clone (`pre-commit`, `commit-msg`,
and `post-checkout`, leaving any existing `post-commit` / `post-rewrite` /
`pre-push` hooks untouched):

```sh
just install-hooks
```

Every `.go` and `.swift` file carries an SPDX header (`just license-add` prepends it to new files):

```go
// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0
```

Contributions are licensed under the [Apache License, Version 2.0](LICENSE).

## Where the tests run

- `just test` runs the Go unit tests on your machine; `just test-ansible` and
  `just test-scripts` run the Python stdlib unit tests for `development-ansible/`
  and `scripts/`.
- If you want the Go unit tests run on Linux, or off your laptop, run `just test-hoard RUNNER`.
  It runs them as an allmyram job on a runner in your client config, with the
  Go caches in scratch pads, so only the first run downloads and compiles
  everything. If you want other `go test` arguments, give them as one string:
  `just test-hoard smaug "-run TestRegistryAllowlist ./internal/warden"` (split on spaces, without quoting). It uses the
  `allmyram` on your PATH and its default config; set `ALLMYRAM_CLIENT` and
  `ALLMYRAM_CONFIG` to use another binary or config. A job is a gVisor sandbox
  with no `/proc/pressure`, no `adjtimex`, and block counts in /tmp that cannot show a hole, so a test that
  needs one of those checks for it and skips itself, with a reason that names
  it. Pass `-v` to see which. A Mac runner can't run it, because it refuses pads.
- `just test-race RUNNER` runs the Go unit tests under the race detector on a
  runner with DuckDB on PATH.
- If the tests need real containerd, cgroups or root (the `integration` tag),
  run `just test-linux HOST PKG USER` on an installed Linux host. A job can't
  run them.
- If you changed a package whose tests build only on Linux, such as
  `internal/warden`, `just test-linux-unit HOST PKG` runs them on a Linux host
  with no sandbox.
- For the Mac app (`app/macos`): `just app-test` tests `HoardKit`, `HoardUI`,
  and `fakeserve` locally; `just app-previews [--only SUBSTR] [--light|--dark]`
  renders views off-screen to `build/app-previews/` for visual checks (`--list`
  lists scene names); `just app` builds `build/Hoard.app`; `just app-e2e-fast`
  runs the 4 fast `fakeserve` UI tests, `just app-e2e` runs all 6 E2E tests,
  and `just app-screenshots [SHOTS...] [--light|--dark]` captures docs
  screenshots in an allmyram macOS VM (never run `just app-e2e-local` on a
  developer Mac).

## Development ops recipes

- `just fleet-status` — checks SSH reachability and installed `allmyram` /
  `allmyram-warden` versions across configured development runners (uses
  `development-ansible/hoard_inventory.py`).
- `just worktree-init` — symlinks local-only files (`.kata.toml`,
  `.roborev.toml`, `CLAUDE.local.md`, if present in the main checkout) into a
  worktree (run automatically on `git worktree add` when hooks are installed).
- `just worktree-status` / `just worktree-prune` — inspect and safely prune
  clean, merged repo-local worktrees under `.worktrees/` and `.claude/worktrees/`.
- `just transcript-census` — inspect repeated shell command patterns across
  local Claude Code sessions for this repo.

## Documentation

The documentation site (`docs/`, built with `just docs-build`) follows [Diátaxis](https://diataxis.fr): every page serves exactly
one of four needs, and a page that mixes them serves none well.

## The four forms

| Form | Answers | Reader's situation | Lives in |
|---|---|---|---|
| Tutorial | "Teach me to…" | learning, guided, safe | none yet |
| How-to | "How do I…?" | working, has a goal | `docs/how-to/` |
| Reference | "What is…?" | working, needs a fact | `docs/reference/` |
| Explanation | "Why…?" | studying, wants understanding | `docs/explanation/` |

There is deliberately no empty Tutorials section; add one when a real
tutorial needs it.

## Which form is it?

Ask two questions of any page, paragraph or sentence:

1. Does it inform **action** (doing) or **cognition** (thinking)?
2. Does it serve the reader's **study** (gaining skill) or **work**
   (applying skill)?

Action and study make a tutorial; action and work, a how-to; cognition and
work, reference; cognition and study, explanation.

## Each form's rules

- **How-to:** the title starts "How to". Write from the reader's goal, not
  the machinery's steps. Use conditional imperatives: "If you want x, do
  y." Leave out teaching; link to the explanation instead.
- **Reference:** austere, neutral facts, structured like the thing it
  describes: commands, flags, defaults, files. No instructions and no
  opinion.
- **Explanation:** readable away from the keyboard. Discuss why: context,
  alternatives, trade-offs. No step sequences; link to the how-to.

## House rules

- **The site is canonical.** READMEs in the repository orient and link
  here. More than a screenful of documentation in a README belongs in a
  site page.
- **Design records are an archive.** Specs, reviews and acceptance
  records under `docs/superpowers/` and `docs/acceptance/` describe the
  system on their date. Never update one to match the code; write or fix a
  living page instead. List each new record in the
  [design records](docs/superpowers/index.md) index; records get no nav entry
  of their own.
- **Plans live only while their branch is open.** An implementation plan
  under `docs/superpowers/plans/` is committed on its branch as the work
  goes, and deleted once the branch merges; the archive doesn't list plans.
  Run `just drop-merged-plans` after the merge. `just docs-build` fails
  while a merged plan is still in the tree.
- **New pages need a nav entry.** Add every living page to `nav` in
  `zensical.toml`, and run `just docs-build`, which fails on a broken link
  or a missing diagram.
- **Diagrams change with the design.** The SVGs in `docs/diagrams/` and the
  Mermaid fences change in the same commit as the change they illustrate.
