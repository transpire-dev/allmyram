---
search:
  exclude: true
---

# Design records

A dated archive of how allmyram was decided, kept apart from the living
documentation. Every record describes the system as it stood on its date
and is never updated afterwards. Where a record and the code disagree, the
code is right; the how-to guides, reference and explanation pages say how
allmyram works today.

Read a record for the reasoning behind a decision: the constraints in play,
the alternatives weighed, the evidence. Records are grouped by the work they
belong to, newest first. Implementation plans are deleted once their branch
merges, so none are listed; git history keeps them.

## Previewing a serving job from the laptop

- [Design](specs/2026-12-29-preview-forward-design.md) (2026-12-29)

## Host metrics and memory on a Mac runner

- [Host metrics design](specs/2026-12-24-mac-host-metrics-design.md) (2026-12-24)
- [A memory peak for a native macOS run: design](specs/2026-12-24-mac-run-memory-peak-design.md) (2026-12-24)

## Tagging a release after its build

- [Design](specs/2026-12-22-release-tag-after-build-design.md) (2026-12-22)

## Overdue runs

- [Design](specs/2026-12-22-overdue-runs-design.md) (2026-12-22; say when a run is far past its usual time)

## Fast Hoard UI tests, previews, and screenshots

- [Design](specs/2026-12-22-fast-hoard-ui-tests-design.md) (2026-12-22)

## Fast Go unit test suite

- [Design](specs/2026-12-21-fast-go-tests-design.md) (2026-12-21)

## The owner key in Hoard

- [Design](specs/2026-12-21-hoard-owner-key-design.md) (2026-12-21)
- [Acceptance: setting the laptop up from Hoard alone](../acceptance/hoard-owner-key.md)

## Agent guidelines and repo automation

- [Design](specs/2026-12-21-agent-guidelines-and-automation-design.md) (2026-12-21)

## Docs split by reader

- [Design](specs/2026-12-19-docs-audience-split-design.md) (2026-12-19; a using half and a developing half, Diátaxis inside each)

## Job artifacts

- [Design](specs/2026-12-17-job-artifacts-design.md) (2026-12-17)
- [Acceptance: job artifacts on a Linux runner, a Mac runner and a macOS guest](../acceptance/job-artifacts.md) (2026-12-18)

## Releasing the Mac app

- [Design](specs/2026-12-17-mac-app-release-design.md) (2026-12-17; Hoard in the release, signed and notarized, and the darwin `allmyram` signed; built)
- [Acceptance: the first signed rehearsal](../acceptance/mac-app-release.md) (2026-12-19)

## Ledger and runs

- [Design](specs/2026-12-14-hoard-app-design.md) (2026-12-14; part 1, the ledger, and part 2, the sink's queries and `allmyram hoard`, are built)
- [Live events design](specs/2026-12-15-hoard-events-design.md) (2026-12-15; the format of `follow` and `watch`, part 3; built)
- [Acceptance: the ledger and `allmyram runs` on a real runner](../acceptance/ledger-and-runs.md) (2026-12-14)
- [Acceptance: the sink's queries, `runs` and `hoard` on three runners and the sink](../acceptance/sink-queries-and-hoard.md) (2026-12-15)
- [Acceptance: `follow` and `allmyram watch` on three runners and the sink](../acceptance/follow-and-watch.md) (2026-12-15)
- [Acceptance: `allmyram serve` on the laptop, one runner and the sink](../acceptance/serve.md) (2026-12-16)
- [The API over HTTP: `allmyram serve`](specs/2026-12-15-serve-api-design.md) (2026-12-15; part 4)

## A job's environment and what it leaves behind

- [Acceptance: a job's proxy variables, accounts, workspace repository and probe](../acceptance/job-environment.md) (2026-12-07)
- [Acceptance: what a job left behind](../acceptance/job-probe.md) (2026-12-07)

## Client tunnel sharing

- [Design](specs/2026-12-07-client-tunnel-sharing-design.md) (2026-12-07, with the prototype results)
- [Acceptance: the laptop, smaug and a Mac mini](../acceptance/client-tunnel.md) (2026-12-07)
- The evidence is [experiment 38](../experiments/38-two-clients-one-tailcat-key.md).

## The cluster-integration head

- [Acceptance of the head on smaug and onyx](../acceptance/cluster-head.md) (2026-12-07)

## Releases

- [Design](specs/2026-12-04-release-design.md) (2026-12-04)
- [Acceptance: v0.1.0 and v0.1.1](../acceptance/release.md) (2026-12-05)

## Job slices

- [Design](specs/2026-12-03-job-slices-design.md) (2026-12-03)
- [Acceptance: smaug, onyx and the Mac image](../acceptance/job-slices.md) (2026-12-03)

## The Linux installer

- [Design](specs/2026-12-01-linux-installer-design.md) (2026-12-01)
- [Acceptance: Bazzite and smaug](../acceptance/linux-installer.md) (2026-12-02)

## Jobs from Compose

- [Design](specs/2026-11-30-compose-jobs-design.md) (2026-11-30)
- [Acceptance on smaug and a Mac mini](../acceptance/compose-jobs.md) (2026-12-01)
- [Acceptance: transpire's just check on smaug](../acceptance/transpire-check.md) (2026-12-05)
- [Data directory and free-space floor: to run](../acceptance/data-directory-and-floor.md) (2026-12-07)
- The measurements are experiments 27 to 30.

## The Mac runner

- [Plan 2 acceptance: jobs on a Mac mini](../acceptance/plan-2.md) (2026-11-25)
- The design is in [the fundamentals](specs/2026-11-22-allmyram-design.md),
  "macOS runtime"; the measurements are experiments 16 to 18 and 22 to 24.

## Scratch pads

- [Design](specs/2026-11-25-scratch-pads-design.md) (2026-11-25)
- [Acceptance on smaug](../acceptance/scratch-pads.md) (2026-11-25)

## Metrics and the sink

- [Design](specs/2026-11-24-metrics-and-sink-design.md) (2026-11-24)
- [Design and security review](specs/2026-11-24-metrics-and-sink-design-review.md) (2026-11-24)
- [Acceptance on smaug](../acceptance/metrics-and-sink.md) (2026-11-25)
- [Acceptance: the sink on a Mac that is also a runner](../acceptance/mac-sink.md) (2026-12-15)

## Joining by invite

- [Design](specs/2026-11-23-join-by-invite-design.md) (2026-11-23)
- [Security review](specs/2026-11-23-join-by-invite-design-review.md) (2026-11-23)
- [Follow-up recommendations](specs/2026-11-24-join-by-invite-recommendations.md) (2026-11-24)
- [The client revocation problem](specs/2026-11-24-revocation-problem.md) (2026-11-24)
  and [a response](specs/2026-11-24-revocation-problem-response.md) (2026-11-24)
- [Acceptance on smaug](../acceptance/join-by-invite.md) (2026-11-24)

## Docs site

- [Design](specs/2026-11-23-docs-site-design.md) (2026-11-23)

## Fundamentals

- [Design: the fundamentals](specs/2026-11-22-allmyram-design.md) (2026-11-22):
  where jobs run, how they're sandboxed and limited, what they can reach, and
  who holds privilege.
- [Plan 1 acceptance](../acceptance/plan-1.md) (2026-11-22 and 23)

## Spike experiments

[Spike experiments](../experiments/index.md): the measurements the designs rest
on, numbered and cited as "#n" throughout.

## Test-suite audit

- [Go test suite audit](../research/test-suite-audit.md)
- [Test deletions from the audit](../research/test-audit-deletions-record.md)
- [Review of the tests kept as "audit wrong"](../research/test-audit-kept-review.md)
