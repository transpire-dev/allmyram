---
name: commit-messages
description:
  Use when writing or amending a git commit message in this repo, or when
  reviewing one. Carries the subject-line prefix rules, body structure, and
  hook enforcement this repo uses — subsystem-first, never Conventional Commits.
---

# Commit messages

Write subjects as `subsystem: imperative summary`. Avoid Conventional Commits
(`feat:`, `fix:`, `chore:`, `type(scope):`, `type!:`).

Optimize for someone scanning `git log --oneline` and for a future reader
reading the body months later.

## Subject line

- Prefix with the changed subsystem and a colon, then an imperative verb:
  `serve: report day_key_ended on run errors`. Check recent prefixes for the
  files you touched with `git log --oneline -n 10 <files>` — common prefixes
  here include `app`, `docs`, `build`, `ci`, `scripts`, `runner`, `warden`,
  `client`, `serve`, `hoard`, `owner`, `trust`, `install`, `vmimage`, `sink`,
  `shipper`, `skills`, `cmd/allmyram`.
- Aim for ~50–72 characters where practical; never end with a period.
- Lowercase the first word after the prefix unless it is a proper noun,
  acronym (`HTTP`, `SPDX`, `VM`, `UI`), or code identifier.
- Use imperative mood ("add", "fix", "drop") — finishing "when applied, this
  change will ...".

## Body and trailers

- Separate the body from the subject with a blank line; wrap prose near 72
  columns (leave long URLs unwrapped).
- State the problem in present tense and explain why this change is the right
  fix; leave "how" to the diff.
- Trivial changes can be subject-only.
- Keep any trailers (`Fixes:`, `Refs:`, `Co-Authored-By:`) after a final blank
  line.

## Hook enforcement

`just install-hooks` installs `scripts/check_commit_msg.py` as the `commit-msg`
hook. It rejects Conventional Commits syntax, empty subjects, trailing periods,
and a missing blank second line, while accepting real subsystem prefixes such
as `docs:`, `build:`, and `ci:`.
