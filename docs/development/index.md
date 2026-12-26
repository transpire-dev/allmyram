# Developing allmyram

These pages are for people, and agents, changing allmyram: its code, its
documentation and its releases. To run allmyram, start at the
[home page](../index.md) instead.

To report a problem or offer a change, start with [How to help with
allmyram](how-to/help-with-allmyram.md). allmyram does not accept pull
requests at the moment; an issue with a link to a branch of your fork is
the way to offer one.

## How-to guides

- [How to help with allmyram](how-to/help-with-allmyram.md): report a
  problem, offer a change, and the checks to run first.
- [How to run the tests](how-to/run-the-tests.md): the local checks, and
  where each kind of test can run.
- [How to build and test Hoard](how-to/build-and-test-hoard.md): the Mac
  app, its unit tests, and its UI tests in a disposable VM.
- [How to upgrade runners with Ansible](how-to/upgrade-runners-with-ansible.md):
  put a build of your checkout on a runner, and roll it back.
- [How to build the Mac VM image](how-to/build-the-mac-vm-image.md): build,
  check and pin the image a Mac runner's VM boots.
- [How to cut a release](how-to/cut-a-release.md).

## Reference

- [Writing the docs](reference/writing-the-docs.md): the two readers, the
  Diátaxis forms and the house rules.
- [Development recipes](reference/development-recipes.md): hooks, worktrees
  and the development runners.
- [Mac VM image](reference/mac-vm-image.md): contents, pins, the feature,
  boot, the job data disk and the idle footprint.

## Explanation

Two pages serve both readers, and are worth reading before changing
anything:

- [Principles](../explanation/principles.md): the rules the design keeps
  returning to.
- [How allmyram runs](../explanation/how-allmyram-runs.md): one job end to
  end.

## Design records

The [design records](../superpowers/index.md) are a dated archive of how
allmyram was decided: designs, reviews, acceptance runs and the
[spike experiments](../experiments/index.md) the design rests on. A record
describes the system on its date; where it and the code disagree, the code
is right.
