---
name: writing-docs
description:
  Use before writing or editing documentation in this repo (docs/ or READMEs).
  Carries the Diátaxis compass, per-form rules, archive boundaries, and build
  checks from CONTRIBUTING.md.
---

# Writing documentation

Documentation under `docs/` follows [Diátaxis](https://diataxis.fr) and builds
into the site via `just docs-build` (`zensical build --clean --strict`). Full
human rules live in `CONTRIBUTING.md`.

## Classify first

Ask two questions about the page or section:

1. Does it inform **action** (doing) or **cognition** (thinking)?
2. Does it serve **study** (acquiring skill) or **work** (applying skill)?

| Answer | Form | Location |
|---|---|---|
| action + study | Tutorial | none yet — ask before creating a Tutorials section |
| action + work | How-to | `docs/how-to/` |
| cognition + work | Reference | `docs/reference/` |
| cognition + study | Explanation | `docs/explanation/` |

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
  pointers; move general build or product docs to `CONTRIBUTING.md` or `docs/`.
- **Design and acceptance records are dated archives.** Never edit existing
  files in `docs/superpowers/specs/` or `docs/acceptance/` to match new code;
  update living pages instead. List new design records in
  `docs/superpowers/index.md` (they get no sidebar `nav` entry).
- **Plans live only on open branches.** Commit plans under
  `docs/superpowers/plans/` while the branch is open and drop them after merge
  with `just drop-merged-plans` (`just docs-build` fails if a merged plan
  remains).
- **Nav and verification.** Add every new living page to `nav` in
  `zensical.toml`, update diagrams in the same commit as the change they
  illustrate, and run `just docs-build` before committing.
