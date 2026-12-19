# Writing the docs

The documentation site (`docs/`, built with `just docs-build`) sorts its
pages twice: by reader, then by [Diátaxis](https://diataxis.fr) form.

## Who is it for?

Ask this before anything else: is the page for someone **using** allmyram,
or for someone **changing** it?

| Reader | Tab on the site | Lives in, under each half |
|---|---|---|
| Using allmyram: running jobs, adding runners, reading its output | Using allmyram | `docs/how-to/`, `docs/reference/`, `docs/explanation/` |
| Changing allmyram: its code, its docs, its releases | Developing allmyram | `docs/development/how-to/`, `docs/development/reference/`, `docs/development/explanation/` |

- A user's page never links to a page under `docs/development/`. A
  developer's page may link to a user's page, and any page may cite an
  archive record as evidence. `just docs-build` fails on a link that breaks
  this.
- A page both readers need is one file under the using half's folders,
  listed in both groups of the nav. Don't copy it.
- If a user's page grows a section only a developer needs, the section
  moves to a page of its own under `docs/development/`.

Then, within each half, every page serves exactly one of four needs, and a
page that mixes them serves none well.

## The four forms

| Form | Answers | Reader's situation | Lives in, under each half |
|---|---|---|---|
| Tutorial | "Teach me to…" | learning, guided, safe | none yet |
| How-to | "How do I…?" | working, has a goal | `how-to/` |
| Reference | "What is…?" | working, needs a fact | `reference/` |
| Explanation | "Why…?" | studying, wants understanding | `explanation/` |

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
  [design records](../../superpowers/index.md) index; records get no nav entry
  of their own.
- **The archive stays out of search.** A record describes allmyram on a
  past date, and the site's search can't rank a page lower, so a user's
  search must not find one. Every page under `docs/superpowers/`,
  `docs/acceptance/`, `docs/experiments/` and `docs/research/` starts with
  this front matter, which is settings and not part of the record:

    ```yaml
    ---
    search:
      exclude: true
    ---
    ```

    Without search, the index is the way in, so every record is linked from
    the [design records](../../superpowers/index.md) index or the
    [spike experiments](../../experiments/index.md) index. `just docs-build`
    fails on a record that is in search or in neither index.
- **Plans live only while their branch is open.** An implementation plan
  under `docs/superpowers/plans/` is committed on its branch as the work
  goes, and deleted once the branch merges; the archive doesn't list plans.
  Run `just drop-merged-plans` after the merge. `just docs-build` fails
  while a merged plan is still in the tree.
- **New pages need a nav entry.** Add every living page to `nav` in
  `zensical.toml`, under its reader's group, and run `just docs-build`,
  which fails on a broken link, a missing diagram, or a living page with no
  entry.
- **Diagrams change with the design.** The SVGs in `docs/diagrams/` and the
  Mermaid fences change in the same commit as the change they illustrate.
