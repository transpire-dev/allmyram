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

The documentation follows [Diátaxis](https://diataxis.fr): how-to guides
for tasks, reference for facts, explanation for understanding.

## Start here

[How allmyram runs](explanation/how-allmyram-runs.md) follows one job from
your laptop to a sandbox and back. Then [set up the
laptop](how-to/set-up-the-laptop.md), add a [Linux](how-to/add-a-linux-runner.md)
or [Mac](how-to/add-a-mac-runner.md) runner, and [run a job](how-to/run-a-job.md).
On the Mac, [Hoard](how-to/install-hoard.md) is the app that shows your
runners and runs, and the easiest way to install the `allmyram` command.

The laptop is an Apple-silicon Mac. Runners are Debian 13 or
Bazzite hosts (amd64) and Apple-silicon Macs.

## How-to guides

- [How to set up the laptop](how-to/set-up-the-laptop.md): the owner key,
  which Hoard makes in the Mac's Secure Enclave, and `allmyram init`.
- [How to install Hoard](how-to/install-hoard.md): the Mac app, and the
  `allmyram` command from its Settings.
- [How to add a Linux runner](how-to/add-a-linux-runner.md): install,
  join, upgrade, rejoin and remove.
- [How to add a Mac runner](how-to/add-a-mac-runner.md): install, join,
  upgrade, rejoin and remove, with no root.
- [How to run a job on a runner](how-to/run-a-job.md): run, run with
  your Compose services, follow, stop, and keep caches between jobs with
  scratch pads.
- [How to collect telemetry with a sink](how-to/collect-telemetry-with-a-sink.md):
  add, read, renew and retire the sink.
- [How to give a runner a GPU (beta)](how-to/give-a-runner-a-gpu.md).
- [How to look after keys and machines](how-to/look-after-keys-and-machines.md):
  expired certificates, leaked or lost keys, clock trouble.
- [How to build the Mac VM image](how-to/build-the-mac-vm-image.md): build,
  check and pin the image a Mac runner's VM boots.

## Reference

- [Command line](reference/cli.md): every command, `run`'s flags, exit
  codes, `status` output and `client.json`.
- [link-cli](reference/link-cli.md): the command behind Hoard's Install
  Command-Line Tool button, and its JSON.
- [Compose files](reference/compose.md): which files and services a job
  reads, and what happens to every service field.
- [Linux runner](reference/linux-runner.md): services, files, constraints,
  `allmyram-warden install` and `uninstall`, `runner.json` and logs.
- [Mac runner](reference/mac-runner.md): files, the VM, how the Linux setup
  inside it differs, `allmyram install` and the Mac's `runner.json`.
- [Mac VM image](reference/mac-vm-image.md): contents, pins, the feature,
  boot, the job data disk and the idle footprint.

## Explanation

- [Agentic development](explanation/agentic-development.md): why modern
  agent-driven work outgrows one laptop, why the cloud isn't the whole answer,
  and how measuring tasks lets slower work move to your hoard.
- [Principles](explanation/principles.md): the rules the design keeps
  returning to.
- [How allmyram runs](explanation/how-allmyram-runs.md): the hoard, one job
  end to end, what keeps a job boxed in, a Mac runner, jobs with services,
  scratch pads, the sink, and how a run ends.

## Design records

The [design records](superpowers/index.md) are a dated archive of how
allmyram was decided: designs, reviews, acceptance runs and the
spike experiments the design rests on.
