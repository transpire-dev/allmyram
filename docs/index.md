# allmyram

When Sam Altman
[said on Cheeky Pint](https://cheekypint.transistor.fm/39/transcript) "But from a global allocation perspective, actually, it's
quite terrible to have everybody have a bunch of the world's limited supply of
DRAM sitting in their own computer," he was very wrong. He also had something
of a point.

A few weeks later I ran out of memory on my 32 GB M5 laptop, running a few too
many VMs at once. That got me thinking about the other RAM around me: machines
I already own, sitting idle, doing me no good at that moment.

I don't want to take *your* RAM. I just want to make better use of…
`allmyram`.

## What it does

allmyram runs development jobs on machines you already own and aren't fully
using at the moment: a home server, a gaming desktop, a Mac mini. You'll use
them again soon, to do something else; until then, they can run your jobs.
Each job runs sandboxed, with its output streamed back as if it had run
locally. There's no control plane and no cluster to operate: your machines
talk to each other over [tailcat](https://github.com/tailscale/tailcat), and each one joins your hoard with a
certificate from one root key on your laptop.

[Principles](explanation/principles.md) are the rules the design keeps
returning to. [How allmyram runs](explanation/how-allmyram-runs.md) follows
one job from your laptop to a sandbox and back, in four drawings.

## Design records

- [Design](superpowers/specs/2026-11-22-allmyram-design.md): where jobs run,
  how they're sandboxed and limited, what they can reach, and who holds
  privilege.
- [Plan 1: one job on smaug](superpowers/plans/2026-11-22-plan-1-one-job-on-smaug.md)
  and its [acceptance record](acceptance/plan-1.md).
- [Metrics and the sink](superpowers/specs/2026-11-24-metrics-and-sink-design.md):
  what runners measure, how it reaches the tracker, and how the sink joins;
  its [plan](superpowers/plans/2026-11-25-metrics-and-sink.md) and
  [acceptance record](acceptance/metrics-and-sink.md).
- [Spike experiments](experiments/index.md): the measurements the design rests on.
- [Docs site design](superpowers/specs/2026-11-23-docs-site-design.md) and
  [plan](superpowers/plans/2026-11-23-docs-site.md).
