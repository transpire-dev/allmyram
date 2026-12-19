---
search:
  exclude: true
---

# Docs split by reader Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Split the documentation site into a using half and a developing half, Diátaxis inside each, and make `CONTRIBUTING.md` the one entry for contributors.

**Architecture:** Two top-level nav groups shown as tabs. User pages stay at their addresses; the developing half's living pages live under `docs/development/`; the archive stays on disk and moves tabs. A check script run by `just docs-build` keeps the halves apart.

**Tech Stack:** Zensical (`zensical.toml`), Markdown, Python 3 standard library for the check, `just`.

**Spec:** `docs/superpowers/specs/2026-12-19-docs-audience-split-design.md`

## Global Constraints

- No user page changes address: nothing under `docs/how-to/`, `docs/reference/`, `docs/explanation/` is renamed except the four pages the spec moves.
- Text moves; it is reworded only where a split or a link needs it.
- Archive records (`docs/superpowers/`, `docs/acceptance/`, `docs/experiments/`, `docs/research/`) stay on disk; only a link target that moved is retargeted in them.
- `just docs-build` passes after every task.
- No real host names, addresses or tailnet names in docs or tests.
- Commit subjects are `subsystem: imperative summary`.

## Review Focus

- A link written as `../development/x.md`, `development/x.md` or with a `#fragment` or a title must all be caught; an `https://` link, a code span and a fenced block must not be.
- A page listed twice in the nav (shared pages) counts as listed, and is not an error.
- A page under an archive directory is never reported as missing from the nav.
- A relative link from `docs/index.md` (no `../`) into `development/` is caught.
- The check reads `zensical.toml` as TOML, so a nav entry nested three levels deep is found.

---

### Task 1: The check, and its place in the build

**Files:**
- Create: `scripts/docs_audience_check.py`, `scripts/test_docs_audience_check.py`
- Modify: `justfile` (`docs-build`, and a `test-docs-check` recipe beside `test-ansible`), `.github/workflows/ci.yml` only if `test-ansible` is run there

**Interfaces:**
- Produces: `python3 scripts/docs_audience_check.py [--docs docs] [--config zensical.toml]`, exit 0 and no output when clean; exit 1 with one line per finding on stderr: `PAGE:LINE: a using page links into the developing half: TARGET` or `PAGE: not in the nav`.
- `links_into_development(page_path: str, text: str) -> list[tuple[int, str]]`
- `nav_pages(config: dict) -> set[str]`
- `unlisted(docs_dir: str, listed: set[str]) -> list[str]`: living pages are `index.md` and every `.md` under `how-to/`, `reference/`, `explanation/`, `development/`.

- [ ] Write the failing tests: each Review Focus line above is one test, with inline strings and a temp directory.
- [ ] Run `python3 -m unittest discover -s scripts -p 'test_docs_*.py'`; expect failures for the missing module.
- [ ] Implement the three functions and `main`.
- [ ] Run the tests; expect pass.
- [ ] Add `test-docs-check` to the justfile, and call the script from `docs-build` before zensical.
- [ ] Run `just docs-build`; expect pass on the present tree (no `development/` yet; every living page is in the nav, or the finding is real and is fixed here).
- [ ] Commit: `docs: check that the two halves of the docs stay apart`

### Task 2: Move the four pages

**Files:**
- Move with `git mv`: the four rows of the spec's table that name whole files.
- Modify: every link to them (`zensical.toml`, `docs/index.md`, `CHANGELOG.md`, `deploy/vmimage/README.md`, `internal/vmpayload/vmpayload.go`, archive records, and the pages' own relative links).

- [ ] `git mv` the four files into `docs/development/how-to/` and `docs/development/reference/`.
- [ ] Fix the links out of them (one more `../`) and into them.
- [ ] Give the nav a temporary "Developing allmyram" group holding them, so Task 1's nav rule passes.
- [ ] Where a using page linked to one of them, reword so the sentence stands without the link, or cite the fact itself.
- [ ] Run `just docs-build`; expect pass.
- [ ] Commit: `docs: move the developer's pages into their own half`

### Task 3: Split the mixed pages and the contributing guide

**Files:**
- Create: `docs/development/index.md`, `docs/development/how-to/build-and-test-hoard.md`, `docs/development/how-to/run-the-tests.md`, `docs/development/reference/writing-the-docs.md`
- Modify: `docs/how-to/install-hoard.md`, `docs/how-to/add-a-mac-runner.md`, `docs/how-to/run-a-job.md` (its link to the UI tests section), `CONTRIBUTING.md`, `README.md`
- Create: `AGENTS.md`

- [ ] Move "Developing Hoard" and "Run Hoard UI tests in the VM" into `build-and-test-hoard.md`, titled "How to build and test Hoard".
- [ ] Move "Where the tests run" and the README's four commands into `run-the-tests.md`, titled "How to run the tests".
- [ ] Move the four forms, "Which form is it?", each form's rules and the house rules into `writing-the-docs.md`, with the reader question first.
- [ ] Write `development/index.md`: one paragraph on who the half is for, then its pages by form, then the archive.
- [ ] Cut `CONTRIBUTING.md` to: report a problem, the checks, the SPDX header and licence line, and links to the three new pages.
- [ ] Remove "Building and testing" from the README; write `AGENTS.md`.
- [ ] Run `just docs-build`; expect pass.
- [ ] Commit: `docs: gather the contributing guide in the developing half`

### Task 4: Tabs, the home page and shared pages

**Files:**
- Modify: `zensical.toml`, `docs/index.md`

- [ ] Turn on `navigation.tabs`; wrap the nav in "Using allmyram" and "Developing allmyram" as the spec lists, with Principles and How allmyram runs under both.
- [ ] Rewrite the nav's comment to name the two halves and `writing-the-docs.md`.
- [ ] Take the developer's pages out of the home page's lists; end it with one line pointing at the Developing tab.
- [ ] Run `just docs-build`; expect pass. Open the built site's home page, one moved page and one shared page and check the tab and sidebar of each.
- [ ] Commit: `docs: give each reader a tab`

### Task 5: Search

- [ ] Read Zensical's documentation and bundled settings for a way to exclude or down-rank pages in search.
- [ ] If there is one, apply it to the archive at least and say so in `writing-the-docs.md`; if not, record that in the spec's "Open" section is not possible, since records are not edited: say it in the final report instead.
- [ ] Commit if anything changed: `docs: keep the archive out of a user's search`
