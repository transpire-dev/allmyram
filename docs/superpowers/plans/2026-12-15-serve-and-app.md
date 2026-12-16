# `allmyram serve` and the Mac app: implementation plan

**Goal:** part 4 (`allmyram serve`) and part 5 (the Mac app) of
[Seeing the hoard](../specs/2026-12-14-hoard-app-design.md).

**Specs:** that design, sections 4 and 5, and
[the serve contract](../specs/2026-12-15-serve-api-design.md). The JSON
shapes are in `docs/reference/hoard-json.md`. Where this plan and a spec
disagree, the spec wins.

## Rules for every task

- Work only in the worktree you are given. Commit often; subjects are
  `subsystem: imperative summary`, never `feat:`/`fix:`. End each message
  with a `Co-Authored-By:` line naming your model. Never skip hooks. Push
  your branch to `origin` after each commit. Never touch `main`.
- Test first: write the failing test, watch it fail, then the code. Tests
  use real code paths; a fake stands in only for the network or the sink,
  never for the logic under test. Test output is clean.
- Tests never read or write the real `~/.config/allmyram`; use a temp dir.
- Nothing may cause a Touch ID or owner-key prompt.
- Change nothing on any other machine. No installs, no service restarts.
- The repo is mirrored publicly. Never write the owner's name, addresses,
  host names, tailnet name or real paths into it. Hosts in docs, tests and
  fixtures are `alpha`, `bravo`, `charlie` and the sink `collector`.
- Times are UTC with nine fractional digits, never truncated.
- Prefer a small established library to hand-rolled plumbing.
- No timers that fire when nothing is happening, beyond those a spec names.
- Do not harden against stacked faults or operator typos. A single plain
  fault that hangs, spins, leaks or loses data matters.
- After each commit read its roborev review (`roborev job wait HEAD`), fix
  what is right, and close the job. Run `just test` and `just vet` before
  reporting; run `just docs-build` if you touched `docs/`.
- You may not start subagents. Report: status (DONE, DONE_WITH_CONCERNS,
  BLOCKED), commits, one line of test evidence, concerns, and every decision
  you made that a spec did not settle.

## Part 4: `serve`

### Task 1: what `serve` answers from (first, alone)

Files: `internal/hoard/` (new `run.go`, `verdict.go`, tests),
`internal/serve/api.go`, `docs/reference/serve-api.md`,
`docs/reference/hoard-json.md`, `go.mod`.

- `func (h *Hoard) Run(ctx, id string) (Run, SinkStatus, bool)`: one run by
  `key` or `run_id` from the whole ledger, joined with the sink as `Runs`
  does. False when the ledger has no such run.
- `func (h *Hoard) Output(ctx, id string, stdout, stderr int64) (Output, error)`
  with `type Output struct { Frames []json.RawMessage; More bool }`, from the
  sink's `output` query for the run's `run_id`, each frame without `more`.
- `func (h *Hoard) Cancel(ctx, id string) error`: finds the run's runner in
  the ledger and cancels as `allmyram cancel` does, but never prompts: with
  no usable day key it returns the same busy or expiry error the queries
  give. Distinguish, with sentinel errors, "no such run", "never started"
  and "the runner is still stopping the sandbox".
- `Health` gains `verdict` (`ok`, `attention`, `wrong`) and `problems`, a
  list of `{"level","text"}` objects, worst first. `wrong`: a runner `lost`,
  a host certificate expired. `attention`: a host certificate within 7 days
  of expiry, the sink not answered. A `quiet` runner is not a problem (the
  design spec, section 2). The same fields appear in `watch`'s snapshots.
  Write them into `hoard-json.md`; `hoard`'s text output prints the
  problems first.
- `internal/serve/api.go`: the wire types of the contract (`Ready`,
  `ErrorBody`, `RunAnswer`, `OutputAnswer`, `CancelAnswer`) and the
  interface `Backend` that `*hoard.Hoard` satisfies: `Health`, `Runs`,
  `Run`, `Output`, `Cancel`, `Watch`.
- Add `github.com/coder/websocket` after reading its README and licence;
  prove it with one test that upgrades over `httptest` and echoes a message.
  If it is unfit, say why and pick another.
- `docs/reference/serve-api.md`: the contract as reference, one example of
  each answer, linked from the docs nav and from `hoard-json.md`.

### Task 2: requests (parallel with 3)

Files: `internal/serve/server.go`, `handlers.go`, their tests. Do not edit
`api.go` or `events.go`; Task 3 owns `events.go` and gives you
`func (s *Server) handleEvents(w, r)`: write a stub in `events_stub.go` that
Task 3's merge deletes.

- `func New(b Backend, version string) *Server`,
  `func (s *Server) Serve(ctx, ln net.Listener, ready io.Writer) error`
  which writes the ready line once listening and returns when ctx ends.
  `func Listen(addr string) (net.Listener, error)` refuses a non-loopback
  address.
- The token, `Host` and `Origin` checks of the contract, in one place, with
  a constant-time token compare. Every status in the contract has a test.
- The five JSON endpoints with their parameters; `since` parsed as `runs`
  parses it (reuse that code, move it if needed).
- Each request has the timeout its CLI command has.
- Tests: a fake `Backend` for statuses and parameters; one test with a real
  `Hoard` over a temp config and ledger for `/v1/runs?sink=0` and
  `/v1/runs/ID`.

### Task 3: events (parallel with 2)

Files: `internal/serve/events.go` and tests only.

- One `Backend.Watch` for all viewers, started by the first, as the contract
  says. `serve` keeps the last `Health` with runners replaced by later
  `runner` events, and the latest `disconnected` while it holds.
- A new viewer gets the snapshot, or with none yet the latest
  `disconnected` and is never held back waiting, then live events; the rules for late
  joiners, pings (15 s, closed at 30 s), a viewer 256 behind (closed 1013),
  16 viewers (503) are each pinned by a test with a real WebSocket client
  and a fake watch source. The watch goroutine never waits on a viewer.
- Nothing leaks when a viewer leaves or `serve` stops: a test counts
  goroutines before and after.

### Task 4: the command, docs and a trial (after 2 and 3)

- `allmyram serve` in `cmd/allmyram`: flags of the contract, the ready line,
  exit on stdin end of file and on signals, warnings on stderr. A test
  builds the binary, starts it with a temp config, reads the ready line,
  makes one request, closes stdin and sees exit 0 within 2 s.
- `docs/reference/cli.md`, `CHANGELOG.md`, the `using-allmyram` skill's list
  of commands (`runs`, `hoard`, `watch`, `serve`).
- A trial against the real hoard with a scratch build and the default
  config, reading only, except one short job on `alpha` that is cancelled
  through `POST …/cancel`: every endpoint, the events of that job over the
  WebSocket, two viewers at once, and `serve` gone within 2 s of its stdin
  closing. Write `docs/acceptance/serve.md` with what was seen, hosts
  renamed.

## Part 5: the Mac app

Starts when Task 1 is merged; codes against `docs/reference/serve-api.md`.

### Task A1: the app's core (alone first)

`app/macos/`, a Swift package (see `spike/mac-app` on `wip/mac-app-spike`
for the package shape, the `.app` wrapping and ad hoc signing).

- `HoardKit` library target: `Codable` models for every shape in the two
  reference pages, dates with full nanoseconds kept as strings beside the
  parsed `Date`; `ServeProcess` (finds `allmyram` on PATH or a set path,
  starts `serve` with a stdin pipe, reads the ready line, restarts it with
  backoff 1 to 30 s if it dies); `APIClient` (the endpoints, the token
  header, the WebSocket with reconnect and ping); `HoardStore`, an
  `@Observable` that applies events by key and follows "Rules for a viewer"
  in `hoard-json.md`; `Notifier` policy as a pure function: a failed run, a
  run that ended after more than five minutes, a change of verdict to
  `attention` or `wrong`, nothing for short passing runs, and each run at
  most once.
- Tests with fixtures written by hand in the documented shapes (never
  copied from a real machine), and one test that starts a real
  `allmyram serve` built from this checkout against a temp config.
- `just app-test`.

### Task A2: what the owner sees (after A1)

- The menu bar item and its menu as section 5 draws it: a symbol and a
  count for each of the three states, never colour alone; the first line
  says what is wrong in words.
- The window: Runs (list, filters for repo, runner, state; a detail pane
  with usage, output loaded in pages, Cancel while it runs) and Hoard (a row
  per runner, the sink, the laptop's keys).
- Notifications through `UNUserNotificationCenter`, asked for once.
- `just app` builds `build/Hoard.app`, signed ad hoc. `just app-previews`
  renders each view with fixture data to PNG files under
  `build/app-previews/` using `ImageRenderer`, light and dark, for the
  owner to judge the look: menu in each of the three states, Runs with a
  selection, Hoard.
- View models are tested; views hold no logic.

## After both parts

One whole-branch review, one fix wave, a scoped re-review. Nothing merges to
`main` without the owner.
