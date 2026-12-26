# How to help with allmyram

## Report a problem

[Open an issue](https://github.com/transpire-dev/allmyram/issues/new/choose).
Issues are public, so take out host names, addresses and keys first. Report
a security problem privately instead, as
[SECURITY.md](https://github.com/transpire-dev/allmyram/blob/main/SECURITY.md)
says.

`gh issue create` and the API skip the form. If you use them, or you are an
agent filing for someone, answer the questions in
[bug.yml](https://github.com/transpire-dev/allmyram/blob/main/.github/ISSUE_TEMPLATE/bug.yml)
in the issue's text, and have the person read it before you post it.

## Offer a change

allmyram does not accept pull requests at the moment. If you have a change
to offer:

1. Fork the repository and make the change on a branch of your fork.
2. Run the checks below, and push the branch to your fork.
3. [Open an issue](https://github.com/transpire-dev/allmyram/issues/new/choose)
   that says what the change does and why, with a link to the branch.

An idea or a question needs no code: open an issue for that too.

## Before you offer a change

Install the repository's git hooks once per clone. They check Go
formatting, SPDX headers and commit messages, and leave any `post-commit`, `post-rewrite` and
`pre-push` hooks of yours alone:

```sh
just install-hooks
```

Then run the full local check from the root of your checkout:

```sh
just check
```

[How to run the tests](run-the-tests.md) has the check for one area alone,
and says where each kind of test can run. `just --list` lists every recipe. If you changed the documentation,
read [Writing the docs](../reference/writing-the-docs.md) first.

Every `.go` and `.swift` file carries an SPDX header (`just license-add`
prepends it to new files, once you have staged them with `git add`):

```go
// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0
```

Changes you offer are licensed under the
[Apache License, Version 2.0](https://github.com/transpire-dev/allmyram/blob/main/LICENSE).
