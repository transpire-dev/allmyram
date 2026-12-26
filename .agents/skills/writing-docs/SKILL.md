---
name: writing-docs
description:
  Use before writing or editing documentation in this repo (docs/ or READMEs).
  Carries the reader question, the Diátaxis compass, per-form rules, archive boundaries, and build
  checks from docs/development/reference/writing-the-docs.md.
---

# Writing documentation

Documentation under `docs/` follows [Diátaxis](https://diataxis.fr) and builds
into the site via `just docs-build` (`zensical build --clean --strict`). Full
human rules live in `docs/development/reference/writing-the-docs.md`.

## Who is it for?

Ask this first. A page for someone **using** allmyram lives in `docs/how-to/`,
`docs/reference/` or `docs/explanation/`. A page for someone **changing** it
lives in the same folders under `docs/development/`. A using page never links
into `docs/development/`; a page both readers need is one using page listed in
both `nav` groups.

## Then classify

Ask two questions about the page or section:

1. Does it inform **action** (doing) or **cognition** (thinking)?
2. Does it serve **study** (acquiring skill) or **work** (applying skill)?

| Answer | Form | Location, in the reader's half |
|---|---|---|
| action + study | Tutorial | none yet — ask before creating a Tutorials section |
| action + work | How-to | `how-to/` |
| cognition + work | Reference | `reference/` |
| cognition + study | Explanation | `explanation/` |

## Per-form checks

- **How-to:** title starts "How to …". Write from the reader's goal with
  conditional imperatives ("If you want X, do Y"). Link to explanation instead
  of teaching inline.
- **Reference:** austere, neutral facts mirroring the code (commands, flags,
  defaults, formats, files). Keep out opinions and step-by-step tutorials.
- **Explanation:** readable away from the keyboard; covers why, context, and
  trade-offs. Link to how-to guides for procedures.

## House rules

- **The site is canonical.** Keep READMEs concise and link into `docs/`.
- **Keep agent docs thin.** `CLAUDE.md` carries agent workflow rules and
  pointers; move build and contributor docs to `docs/development/` and product
  docs to the using half.
- **Design and acceptance records are dated archives.** Never edit existing
  files in `docs/superpowers/specs/` or `docs/acceptance/` to match new code;
  update living pages instead. List new design records in
  `docs/superpowers/index.md` (they get no sidebar `nav` entry).
- **The archive stays out of search.** Every page under `docs/superpowers/`,
  `docs/acceptance/`, `docs/experiments/` and `docs/research/` starts with
  front matter setting `search.exclude: true`.
- **Plans live only on open branches.** Commit plans under
  `docs/superpowers/plans/` while the branch is open and drop them after merge
  with `just drop-merged-plans` (`just docs-build` fails if a merged plan
  remains).
- **Nav and verification.** Add every new living page to its reader's group of
  `nav` in `zensical.toml`, update diagrams in the same commit as the change they
  illustrate, and run `just docs-build` before committing.
