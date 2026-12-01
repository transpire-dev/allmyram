# Agentic development on your hoard

This page describes the use case allmyram is being built for: one developer
running modern, agent-driven workflows across the machines they already own.
Some of the pieces it assumes—multi-service Compose jobs, capacity-based
admission, and the routing layer that chooses where a task runs—are in progress
or not built yet. The point here is *why* those pieces are worth building.

## What breaks on one laptop

A single developer used to edit one branch, run one build, and wait for one
test suite. Coding agents change the shape of that work. One person routinely
drives three, four, or five worktrees—separate checkouts of the same repository,
each on its own branch—at once: agents waiting on compile steps, waiting on
test suites, bringing up services to run integration checks, or running the
same suite several times to compare a few versions of a solution.

A laptop is fine for one of those at a time. Under several of them at once,
three things go wrong:

- **Agents sit idle behind each other.** A compile step or full test suite
  holds the machine while other worktrees wait for their turn.
- **A noisy laptop produces bad diagnoses.** When builds and tests fight over
  the same CPU and memory, timeouts and timing-sensitive failures look like
  code bugs. An agent reading a failure from an overloaded machine makes bad
  assumptions about why the test failed and spends turns chasing contention
  that isn't in the code.
- **You stop running experiments.** Trying two or three implementations side by
  side—or re-running a suite across variations—is one of the best ways to use
  agents, but not when each extra run crowds out whatever you're doing next.

## Why not run everything in the cloud?

The obvious reflex is to push all of that work to CI or cloud workers. In
practice, that runs into its own wall:

- **Renting someone else's computer adds up fast.** Every offloaded build or
  test run in the cloud adds direct compute cost on top of the agents
  themselves. Because everyone is shifting agent workloads to the cloud at once,
  CI bills have started to outrun agent costs, and some cloud zones have even
  run out of CPU capacity.
- **CI wants commits, not worktrees.** Pushing speculative or half-finished
  changes through a remote branch and a CI queue adds ceremony and latency
  right where you want a tight loop.
- **You already paid for idle machines.** A home server, a gaming desktop, or a
  spare Mac sitting idle at home or under your desk—those are the original
  author's examples, but a company has its own version of the same thing:
  underused workstations, lab machines, and other computers sitting idle most
  of the day. Putting them to work adds parallel capacity with no cluster to
  operate and no per-minute bill.

Improving resource utilization across existing hardware is something
hyperscalers have spent years engineering. With the same underlying software
tools—sandboxes, cgroups, container runtimes, and idle-priority scheduling—we
can do the same on the machines we already own.

## Keep fast tasks local, move slow ones off

Moving *every* task off the laptop is the wrong answer too. Sub-second checks—a
linter, a quick typecheck, a single unit test—belong locally, where there is no
snapshot, network hop, or container startup to pay for.

The boundary is duration and weight. Short tasks stay local and never even
enter the conversation as offload candidates; only tasks that take long enough
to matter (say, ten seconds or more)—full compiles, integration suites,
multi-service stacks, repeated experiment runs—are worth moving to another
machine you own whenever one has room. That frees the laptop to stay responsive
for the next task, or lets you fan out more parallel versions of the task at
hand without starving the machine you're typing on. And when your other
machines are busy or you're offline, the same tasks can still run locally; the
hoard is extra capacity, not a hard dependency.

## Measuring first, routing second

Deciding what should stay local and what should move requires two things:
knowing how long a task typically takes, and knowing which machines have
capacity right now.

allmyram focuses on the foundation that makes those decisions possible:

- **Run realistic development tasks faithfully.** A job runs against a snapshot
  of an uncommitted working tree, keeps build and package caches warm in
  [scratch pads](how-allmyram-runs.md#scratch-pads), brings up the services it
  needs, and reports what actually happened—never a confident wrong answer
  ([Principles](principles.md)).
- **Collect the numbers needed to decide.** Runners already ship run durations,
  outcomes, and host headroom to the [sink](how-allmyram-runs.md#what-the-sink-sees),
  building a record of how long tasks take and what each machine can absorb.

The routing layer on top doesn't exist yet, and it doesn't have to be a rigid
scheduler. The hard part comes first: making remote runs feel local, keeping
them safe on machines you care about, and measuring enough to know when moving
a task is worth it.

## How skill-based dispatch works (and degrades)

Rather than building a central scheduler, the envisioned dispatch layer is a
lightweight skill and hook—just a few lines injected into an agent's context,
backed by `allmyram` for the plumbing:

1. **Surface only what is slow.** A session hook or skill gives the agent a
   short list of tasks in the project that typically take ten seconds or more,
   their measured durations, and how to check which runners currently have
   capacity. Fast tasks never appear on the list and stay local with zero extra
   thought or latency.
2. **Let the agent decide.** When the agent is about to run one of those slower
   tasks—or wants to fan out several implementations or test runs in
   parallel—it has both the numbers and the context a static heuristic lacks.
   If a runner has room, it dispatches the command through `allmyram` and keeps
   the laptop free for the next step.
3. **Let the runner be the backstop.** Capacity changes between planning and
   submission. If a runner is busy by the time a job arrives, or its owner
   needs the machine back mid-run, the runner refuses or preempts the job and
   reports that faithfully.

Just as important is what happens when dispatch *doesn't* fire—because a
harness doesn't support hooks, an agent forgets or chooses to run locally, no
runner has capacity, a job is preempted, or you're offline on a plane. Nothing
breaks: the exact same command still runs locally on the laptop. You lose the
extra headroom and parallelism for that run, never the ability to get the work
done. And because a failed or preempted remote run always says what happened
rather than returning a false result, an agent can simply retry on another
runner or fall back to running locally.
