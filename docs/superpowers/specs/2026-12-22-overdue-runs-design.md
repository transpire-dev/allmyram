---
search:
  exclude: true
---

# Say when a run is far past its usual time

Date: 2026-12-22. Short design, for Gavin's approval.

Considered and set aside for the threshold: twice the median (ignores how
much the job varies); mean plus three standard deviations (one freak run in
the history makes it deaf); median plus three scaled median absolute
deviations (as robust as the fence, harder to explain).

## Why

On 2026-12-22 a UI test job that takes 1 to 4 minutes ran for 51 minutes, was
cancelled, was started again and ran 36 more, holding the Mac mini both
times. Nothing in `allmyram runs`, `allmyram hoard` or Hoard said anything
was unusual: a run that is `running` looks the same at two minutes as at
fifty. The laptop already knows how long this command usually takes, because
its ledger records every run.

Principle 2 is "say what happened, never a confident wrong answer". A run
shown as plainly `running` at twenty times its usual length is the tool
keeping quiet about something it knows.

## Goals

- A run that has lasted far longer than the same command usually does is
  marked as such wherever runs are shown, with both figures.
- Gavin is told once, without having to be looking.
- No false alarms for commands with no history, or for quick jobs that take
  a little longer.

## Advisory only

Gavin, 2026-12-22: "this should all be advisory". The mark is information
about a run, never a judgement that something is wrong. It raises no
verdict, changes no exit status, uses no warning colour or word, and stops
nothing. The notification says what is so ("has run 36m; it usually takes
2m") and no more.

## Non-goals

- Stopping the run. Gavin, asked whether allmyram should also stop it:
  "design better tasks". A job that must not run long says so with
  `--time-limit`.
- Noticing a run that prints nothing. The laptop has no reading of output
  activity for a running job; adding one changes what runners and the sink
  send, which is a different size of change. Left for later.
- Predicting how long a run will take, or showing progress.

## Anti-goal

A mark that cries wolf. If it trips on ordinary variation it will be
ignored, and then it is worse than nothing.

## Approaches considered

1. **A default time limit, lower than the runner's two hours.** Simple, and
   it stops the run. It needs a number that suits every job, there isn't one,
   and stopping is what Gavin declined.
2. **Compare with history on the laptop; mark and notify.** Chosen. The
   ledger has what is needed, nothing between machines changes, and it tells
   without acting.
3. **The runner or sink judges.** They see every client's runs, but they
   hold no history of commands (run records on a runner omit them), and it
   would change messages between machines.

## Design

**The usual time.** For a run, take earlier runs in the laptop's ledger with
the same repository, the same command (every argument equal, neither one
truncated), the same target (macOS or not) and the same runner, that ended
with exit status 0. The runner is part of the match because the same command
on two machines can have two normal speeds for no reason but the hardware;
the cost is that each runner needs its own five runs before a mark appears.
Use the newest ten. With fewer than five there is no usual time, and the
run is never marked. The usual time, the figure shown, is their median
duration.

**When a run is overdue.** The threshold is Tukey's upper fence over those
durations: the third quartile plus one and a half times the interquartile
range (Q3 + 1.5 x IQR), Gavin's choice. It follows the job's own spread, so
a job that swings between one and ten minutes gets more room than one that
always takes two, and one freak run in the history barely moves it: nine
runs of two minutes and one of fifty still give a fence near two minutes,
where a mean and standard deviation would give about fifty-two. Quartiles
are taken by linear interpolation between the sorted durations, the one
method used everywhere.

The fence has a floor: a run is overdue only when it is also more than five
minutes past its usual time. A job that takes the same time every run has
an interquartile range near zero, and without the floor one slow second
would trip it. So a job that always takes two minutes trips at seven. The
moment it becomes overdue is computed once, in Go, and given with
the run, so the CLI and Hoard apply one rule:

- `Run` gains `usual_seconds` (absent when there is no usual time) and
  `overdue_at` (absent likewise): the time after which the run, if still
  running, is overdue.

An ended run keeps `usual_seconds`, so a run that finished at twenty times
its usual length still shows it; `overdue_at` matters only while it runs.

**Where it shows.**

- `allmyram runs`: a running run past `overdue_at` shows its time as, for
  example, `36m (usually 2m)`. `--json` carries the two fields.
- `allmyram hoard`: a run past `overdue_at` gets a line of its own, such
  as `r-6510… on gavins-mac-mini has run 36m; it usually takes 2m`. It is
  advisory: it is not a problem, the verdict stays as it would be without
  it (`ok` when nothing else is wrong), and no exit status changes.
- Hoard's Runs tab: the row's duration shows the same words, as plain
  secondary text and not in a warning colour. The run's details say it in
  a line.
  It turns over by itself as the clock passes `overdue_at`; no re-read is
  needed.
- Hoard sends one notification when a run it is showing becomes overdue,
  with the command, the runner and both figures. Once per run, and none for
  a run that was already overdue when Hoard started showing it for the first
  time in a session (it marks the row instead), so opening Hoard doesn't
  raise a burst.

**Runs from elsewhere.** A run the laptop only knows from the sink has no
command in the ledger and so no usual time. It is never marked.

## Known limit: jobs with more than one normal speed

The fence assumes one cluster of durations. A job with two (a cold cache
and a warm one, say 20 minutes and 2) is judged badly in both directions:

- Evenly mixed history: the interquartile range spans both clusters, the
  fence lands far above the slow one, and a hung fast run is marked late.
- Mostly fast history: the fence sits near the fast cluster, and an
  ordinary slow run is marked overdue though nothing is wrong.

Gavin, 2026-12-22: "it fails fairly badly for multimodal... I guess we can
live with that for now". A density estimate would handle it and was judged
too much for ten samples. If it bites, the thing to try first is judging a
run against the cluster it is nearest to.

## What changes

- `internal/hoard` (the usual time, the two fields, the verdict line),
  `cmd/allmyram/runs.go` (the column), `internal/serve` (passes the fields
  through), the Hoard app (model wording, row, details, notifier), docs
  (`docs/reference/cli.md`, `hoard-json.md`, the Hoard guide), CHANGELOG.
- No change to runners, the sink, or any message between machines.

## Left to the builder

- Where the history lookup lives so that a list of many runs reads the
  ledger once, not once per run.
- The exact wording and the short forms for narrow columns.
- How `overdue_at` is refreshed for Hoard when the list is re-read (the
  usual time can move as more runs complete).

## Open, for Gavin

- The numbers: the newest ten successes, at least five, the fence's 1.5
  and the five-minute floor. They are to be tried, in one place in the
  code.
