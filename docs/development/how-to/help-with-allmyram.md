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
2. Run the checks below.
3. [Open an issue](https://github.com/transpire-dev/allmyram/issues/new/choose)
   that says what the change does and why, with a link to the branch.

An idea or a question needs no code: open an issue for that too.

## Before you offer a change

Run the local checks from the root of your checkout:

```sh
just vet
just test
just license-check
just docs-build
```

[How to run the tests](run-the-tests.md) says where each kind of test can
run. If you changed the documentation, read [Writing the
docs](../reference/writing-the-docs.md) first.

Every `.go` file carries an SPDX header (`just license-add` prepends it to
new files):

```go
// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0
```

Changes you offer are licensed under the
[Apache License, Version 2.0](https://github.com/transpire-dev/allmyram/blob/main/LICENSE).
