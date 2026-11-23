# allmyram

allmyram runs development jobs on machines you already own and aren't fully
using: a home server, a gaming desktop, a Mac mini. Each job runs sandboxed,
with its output streamed back as if it had run locally. There's no control
plane and no cluster to operate: allmyram is a thin layer over tailcat, and
every machine joins your hoard with a certificate from one root key on your
laptop.

[How allmyram runs](explanation/how-allmyram-runs.md) follows one job from
your laptop to a sandbox and back, in four drawings.

## Design records

- [Design](superpowers/specs/2026-11-22-allmyram-design.md): where jobs run,
  how they're sandboxed and limited, what they can reach, and who holds
  privilege.
- [Plan 1: one job on smaug](superpowers/plans/2026-11-22-plan-1-one-job-on-smaug.md)
  and its [acceptance record](acceptance/plan-1.md).
- [Spike experiments](experiments.md): the measurements the design rests on.
- [Docs site design](superpowers/specs/2026-11-23-docs-site-design.md) and
  [plan](superpowers/plans/2026-11-23-docs-site.md).
