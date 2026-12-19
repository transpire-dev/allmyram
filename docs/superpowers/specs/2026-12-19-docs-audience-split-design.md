---
search:
  exclude: true
---

# Docs split by reader: using and developing

2026-12-19. A short design: the change is a reorganisation of pages that
exist, with two new rules to keep it that way.

## Why

The site sorts pages by Diátaxis form and not by reader. Someone installing
allmyram, or an agent helping them, meets pages that matter only to someone
changing allmyram: cutting a release, building the VM image, upgrading
development hosts, forty spike experiments. The contributing guide is in
three places: the README, `CONTRIBUTING.md`, and sections at the end of
user guides.

Gavin: the development pages stay public, and should not be in a user's
face. A top-level navigation by reader, with Diátaxis inside each half.

## Goals

- A reader of the "using" half meets nothing about building allmyram.
- A contributor, human or agent, finds everything about working on allmyram
  in one half, in Diátaxis form.
- `CONTRIBUTING.md` is the one entry for contributors, and the README stops
  carrying part of it.

## Not goals

- Rewriting pages. Text moves; it changes only where a split or a link
  needs it.
- Changing a user page's address. They are public, and v0.1.4's notes and
  the README link to them.
- A tutorial section. None exists yet in either half.

## Approaches

1. **Top-level tabs, Diátaxis inside each (chosen).** Two tabs in the
   header, "Using allmyram" and "Developing allmyram". Each has its own
   sidebar. The user sidebar is clean, and the development half keeps real
   navigation for its sixty-odd pages. Cost: the word "Developing" is always
   in the header.
2. **One collapsed group at the foot of the sidebar.** Quieter, but opening
   it unfolds every development page into the user's sidebar.
3. **Out of the navigation, behind one link.** Quietest, but development
   pages lose their sidebar, which costs the readers who use them most.

Gavin chose the first. A throwaway build with `navigation.tabs` on and the
nav wrapped in two groups built clean under `--strict` and rendered two
tabs.

## The design

### Where pages live

The using half stays where it is: `docs/index.md`, `docs/how-to/`,
`docs/reference/`, `docs/explanation/`.

The developing half's living pages go under `docs/development/`, with its
own `index.md`, `how-to/`, `reference/` and `explanation/`.

The archive (`docs/superpowers/`, `docs/experiments/`, `docs/acceptance/`,
`docs/research/`) stays where it is on disk and moves to the Developing tab
in the navigation only. Records link to each other in hundreds of places,
the plan tooling names `docs/superpowers/plans/`, and a record is never
edited to match the present; moving the files would buy nothing a reader
sees.

### Which page goes where

Moves to `docs/development/`:

| Now | Becomes |
|---|---|
| `how-to/upgrade-runners-with-ansible.md` | `development/how-to/upgrade-runners-with-ansible.md` |
| `how-to/build-the-mac-vm-image.md` | `development/how-to/build-the-mac-vm-image.md` |
| `how-to/cut-a-release.md` | `development/how-to/cut-a-release.md` |
| `reference/mac-vm-image.md` | `development/reference/mac-vm-image.md` |
| "Developing Hoard" in `how-to/install-hoard.md`, and "Run Hoard UI tests in the VM" in `how-to/add-a-mac-runner.md` | `development/how-to/build-and-test-hoard.md` |
| "Where the tests run" in `CONTRIBUTING.md`, and "Building and testing" in the README | `development/how-to/run-the-tests.md` |
| The Diátaxis forms, each form's rules and the house rules in `CONTRIBUTING.md` | `development/reference/writing-the-docs.md` |

Everything else in `how-to/`, `reference/` and `explanation/` is a user's
page and stays. That includes `reference/link-cli.md` and
`reference/serve-api.md`, which describe interfaces a user's own tools can
call.

The four moved pages leave no redirect behind. Their old addresses were
public for two weeks and are linked from the changelog, which is fixed in
the same change; released tags keep their own copies.

### A page for both readers

Gavin: there are two sets of documentation, and one document might live in
both. Such a page is one file at one address, listed in both halves'
navigation. It lives in the using half's folders, so the rule below about
links still holds, and the using half never depends on the development
folder. `explanation/principles.md` and
`explanation/how-allmyram-runs.md` are the first two: a user reads them to
understand allmyram, a contributor to change it without breaking what they
promise.

A throwaway build with Principles listed under both tabs built clean under
`--strict`. One wrinkle: the page itself highlights the tab that lists it
first, so a contributor who opens Principles from the Developing tab lands
with the Using tab lit. That is accepted; a copy of the page would drift.

### Navigation

`zensical.toml` turns on `navigation.tabs` and wraps the nav in two groups:

- **Using allmyram**: Home, How-to guides, Reference, Explanation.
- **Developing allmyram**: its index, How-to guides, Reference, Explanation
  (the shared pages), then Design records with the spike experiments
  beneath, as now.

The home page lists only the using half, and ends with one line that points
contributors at the Developing tab.

### The repository's own files

- `CONTRIBUTING.md` keeps what GitHub shows a first-time contributor:
  reporting a problem, the checks before a pull request, the SPDX header and
  licence line, and a link to the development half for the rest.
- `README.md` loses "Building and testing" and keeps its link to
  `CONTRIBUTING.md`.
- A new `AGENTS.md` at the root says, in a few lines, which half to read:
  the using half to run allmyram for someone, `CONTRIBUTING.md` and the
  development half to change it.

### Two rules, checked by the build

`just docs-build` gains a check, a small script in `scripts/` with its own
tests, that fails the build when:

1. a page in the using half links to a page under `docs/development/`. A
   development page may link to a user page, and a user page may still cite
   an archive record as evidence, as `reference/` does today;
2. a page under `docs/development/` or the using half is missing from the
   nav. This is today's "new pages need a nav entry" rule, which nothing
   checks yet.

The writing rules gain the reader question ahead of the form question:
"who is this for: someone using allmyram, or someone changing it?"

## Calls I made

- The archive stays put on disk (above).
- `reference/mac-vm-image.md` is a developer's page: a user never chooses
  or builds the image, and `reference/mac-runner.md` covers what a runner's
  owner sees.
- No redirects for the four moved pages.
- A user page may link to an archive record.
- A page for both readers lives in the using half and is listed twice,
  rather than copied or moved.

## Search

Search covers the whole site, and Zensical can only take a page out of it,
one page at a time, with `search.exclude: true` in the page's front matter;
it cannot rank a page lower or search one tab. Gavin: a user's search must
not include the records. So every archive page carries that front matter,
and the build's check fails on one that does not, and on a record that
neither archive index links to, since the index is then the way in. The
developing half's living pages stay in search.

## Left to the builder

The wording of the new index and `AGENTS.md`, how the two Hoard sections
join into one page, and the check's implementation.
