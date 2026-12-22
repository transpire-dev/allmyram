# Say when a run is far past its usual time

Date: 2026-12-22. Short design, for Gavin's approval.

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
truncated) and the same target (macOS or not), that ended with exit status 0.
Use the newest ten. With fewer than three there is no usual time, and the
run is never marked. The usual time is their median duration.

**When a run is overdue.** A running run is overdue once it has lasted more
than twice its usual time and more than its usual time plus five minutes.
Both must hold, so a ten-second job trips after five minutes and ten
seconds, a two-minute job after seven minutes, a thirty-minute job after an
hour. The moment it becomes overdue is computed once, in Go, and given with
the run, so the CLI and Hoard apply one rule:

- `Run` gains `usual_seconds` (absent when there is no usual time) and
  `overdue_at` (absent likewise): the time after which the run, if still
  running, is overdue.

An ended run keeps `usual_seconds`, so a run that finished at twenty times
its usual length still shows it; `overdue_at` matters only while it runs.

**Where it shows.**

- `allmyram runs`: a running run past `overdue_at` shows its time as, for
  example, `36m (usually 2m)`. `--json` carries the two fields.
- `allmyram hoard`: a run past `overdue_at` is an `attention` line, such as
  `r-6510… on gavins-mac-mini has run 36m; it usually takes 2m`.
- Hoard's Runs tab: the row's duration shows the same words, in the colour
  the tab already uses for attention. The run's details say it in a line.
  It turns over by itself as the clock passes `overdue_at`; no re-read is
  needed.
- Hoard sends one notification when a run it is showing becomes overdue,
  with the command, the runner and both figures. Once per run, and none for
  a run that was already overdue when Hoard started showing it for the first
  time in a session (it marks the row instead), so opening Hoard doesn't
  raise a burst.

**Runs from elsewhere.** A run the laptop only knows from the sink has no
command in the ledger and so no usual time. It is never marked.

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

- The numbers: the newest ten successes, at least three, twice the median
  and five minutes over. They are guesses to be tried, in one place in the
  code.
