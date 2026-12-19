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

Before opening a pull request, run the local checks:

```sh
just vet
just test
just license-check
just docs-build
```

Every `.go` file carries an SPDX header (`just license-add` prepends it to new files):

```go
// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0
```

Contributions are licensed under the [Apache License, Version 2.0](LICENSE).

## The rest

The [Developing allmyram](docs/development/index.md) half of the
documentation has everything else, and is on the site under the same name:

- [How to run the tests](docs/development/how-to/run-the-tests.md): where
  each kind of test can run.
- [How to build and test Hoard](docs/development/how-to/build-and-test-hoard.md),
  the Mac app.
- [Writing the docs](docs/development/reference/writing-the-docs.md): which
  half a page belongs in, the Diátaxis forms and the house rules.
- [How to cut a release](docs/development/how-to/cut-a-release.md).
