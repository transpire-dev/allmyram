---
search:
  exclude: true
---

# Preview a serving job from the laptop

Date: 2026-12-29. Design, for Gavin's approval. Kata issue 74yb; the
smallest slice of "Plan 4: service jobs and leases" (1n1t).

## Why

An agent changes a web app in its worktree and wants Gavin to look: "does
this do what you mean?" Gavin clicks around in a browser on the laptop and
says what is wrong; the agent changes the code and shows him again. Several
agents may each have something to show at once.

The first case is Frappe Books (repo `transpire-dev/frappe-books`): `bench
serve` on port 8000 with MariaDB and Postgres beside it. Its bench takes
5 to 7 GiB and tens of minutes of CPU to set up, which is work for a runner
and not for the laptop. Today a job on a runner can serve, but nothing on
the laptop can reach it: a job's published `ports` are ignored, and the
runner's SSH server carries commands only.

## Goals

- A job that serves can be opened in a browser on the laptop, at a
  `localhost` URL, by the client that submitted it and by nobody else.
- A preview nobody is using stops by itself, and says that is why it
  stopped.
- One path for Linux runners and Mac runners.
- No new way into a sandbox beyond ports the job declared at submit.

## Non-goals

- A stack with no job of its own (stock images only, started as their
  images' users). That is the service-only pod mode in 1n1t.
- A service that other jobs reach. Spanner Omni on demand needs that, and
  Omni does not start under gVisor (experiment 36, issue 7t28).
- Updating a running preview with changed code. Each round is a new run
  from a new snapshot; pads keep the set-up warm. Gavin, 2026-12-29: quicker
  rounds belong with building a job's image on the runner (axxm) and with
  immutable, stacked builds such as Nix.
- A tailcat address per preview, or reaching one from a phone or a second
  machine.
- A preview of a native macOS job (`--target macos`).
- Showing or holding previews in Hoard.app. `status` carries what Hoard
  would need; the app work is later. (My call, to keep this small.)
- A clean shutdown for the server and its databases. A preview stops as
  any Linux job does today, with no TERM; issue 448y covers that for every
  job, and a preview's state is thrown away in any case.

## Anti-goals

- A batch job stopped for being idle. Only a run that declared ports to
  serve has an idle clock.
- A preview that holds a runner's memory because someone forgot it.
- Anything on the runner host, the LAN or the tailnet becoming reachable
  through a forward. A forward ends inside the run's own pod.
- A run that vanishes without saying why.

## Approaches

**A. A job that serves, plus a forward. Chosen.** The batch job stays as it
is; its command is the server. One new client command carries laptop
connections to a declared port of the run. Gavin, 2026-12-29: "A sounds
pretty good." It needs one new mechanism, and that mechanism (a dial into a
run through the warden) is what B and C would also need.

**B. The whole of Plan 4.** A pod with no main container, image-default
users, every container watched, `allmyram up` and `hold`, a lease on its own
channel. About three times the work, and the bench needs none of it: it
already runs as an ordinary user.

**C. A tailcat endpoint per preview, held by the runner.** What the
principles describe for services in the end. The heaviest: a key per run,
and a browser still needs a local forward to open a tailcat address.

## How it works

### Declaring it: `allmyram run --serve PORT`

`--serve PORT` (repeatable, TCP, at most 8) marks a run as one that serves
and names the ports that may be forwarded. It changes two things and
nothing else: the runner accepts forwards to those ports, and the run has
an idle clock. `--idle DURATION` sets the clock's length (default `30m`).

A preview is normally sent with `--detach`:

```
id=$(allmyram run --runner onyx --detach --serve 8000 --memory 10G \
       -- bash ci/bench-setup.sh sqlite -- bash ci/serve.sh)
allmyram forward --runner onyx "$id" 8000
```

`--serve` with `--target macos` is refused. The ports and the idle length
are recorded with the run. A runner too old to know them must refuse the
submit, not run it without an idle clock. So they travel as a new top-level
field of the submit request, which an old runner refuses (`submit` decodes
with `DisallowUnknownFields`, `internal/runner/commands.go`), and not inside
the job, whose decoder drops fields it does not know (`job/job.go`,
`UnmarshalJSON`). They are part of what makes two submits the same run, so
they go into the content hash too. (My call.)

The server must listen on all interfaces (`0.0.0.0`), not only on
loopback: a forward arrives at the pod's own address.

### Reaching it: `allmyram forward --runner NAME RUN PORT`

`forward` listens on `127.0.0.1` only, on a free port it picks (`--local
PORT` asks for one, and fails if it is taken). Before it prints anything it
waits until the run's port accepts a connection, saying on stderr what it
waits for (`waiting for services`, `waiting for port 8000`). Then it prints
the URL alone on stdout and stays in the foreground:

```
http://localhost:53124
```

Any `*.localhost` name reaches the same port, which is what Frappe's
per-site host names need (`http://books-sqlite.localhost:53124`).

Each connection to the local port becomes one stream to the runner over the
client's existing tailcat session, as every other command does (the tunnel
holder already multiplexes them). `forward` ends when the run ends, saying
how it ended in the words `status` uses, and exits with the code `attach`
would. Ctrl-C ends the forward and leaves the run alone.

### On the runner: a `forward RUN PORT` command

A new command beside `attach` and `cancel`, on an ordinary session channel:
the session's stdin and stdout are the TCP stream. (The 2026-12-19 note on
1n1t and an earlier message of mine spoke of a new SSH channel type; none is
needed, since `git-receive-pack` already carries a byte stream this way.)

The runner refuses, with a reason on stderr, unless:

- the session's client key owns the run: `ownsRun`, the check `artifacts`
  uses. `cancel` and `attach` have no such check today (any admitted client
  may use them on any run), so they are not the model. A run with no client
  key on record has no owner and cannot be forwarded;
- the run declared PORT with `--serve`;
- the run has not ended.

While the run waits for its services, and while nothing listens on the port
yet, the command fails with a reason the client can tell apart from a
refusal, so `forward` can keep waiting and a browser gets a closed
connection.

### Into the pod: the warden's `Dial`

The runner never dials a pod itself. It asks the warden, with a new
operation `Dial{RunID, Port}` on the warden's socket. The warden finds the
run's pod address from its own state (it takes no address from the runner),
connects to `ADDRESS:PORT`, answers one JSON line saying whether that
worked, and then carries bytes both ways on the same socket connection
until either side closes.

This is the one path for both platforms. On Linux the warden is on the host
and the pod's bridge already admits replies to connections the host opened
(`deploy/linux/egress.nft`, `ct state established,related`). On a Mac the
pod network is inside the VM and so is the warden, whose socket is already
shared with the Mac. No firewall rule or port forward changes on either.

One setting does change. The warden's unit allows only unix and netlink
sockets today (`RestrictAddressFamilies=AF_UNIX AF_NETLINK`,
`deploy/linux/allmyram-warden.service`, and the same in the Mac VM's unit),
so it cannot open a TCP connection. The unit gains `AF_INET`, with
`IPAddressDeny=any` and `IPAddressAllow=10.78.0.0/24`, so the pod network is
the only place the warden can connect. Gavin, 2026-12-29, chose this over
keeping the warden unix-only and having the runner dial: one path for both
platforms, and the client-facing runner never connects into a pod. The
costs: the process that holds containerd's socket gains a network ability,
and every Linux runner's unit is reinstalled with root (the upgrade path
already does that for unit changes; builder: confirm).

Untested, and the first thing the plan must check, on a Bazzite host, a
Debian host and in the Mac VM image: that `IPAddressAllow` is enforced
there (it needs cgroup v2 and BPF), by showing the warden's unit can
connect to a pod and cannot connect to the host's gateway or the bridge's
own address. If a host cannot enforce it, the runner must not serve
previews there and must say so; it does not fall back to an unrestricted
warden.

The warden's part stays small: one lookup, one connect, one copy loop. It
dials only a pod it made, for a run the runner names, and only the pod's
own address; it does not check the port against `--serve` (the runner does),
because the pod is already something the run's owner controls.

### Staying up: the idle clock

A run with `--serve` is stopped when nothing has used a forward for the
idle length. "Used" means either of:

- bytes moved, in either direction, on a forwarded connection;
- the run's owner asked for a forward, whether or not it connected. This
  is what keeps a preview alive while `forward` waits out a long set-up.

The clock starts when the runner accepts the run. An attached `forward`
that carries nothing does not count: Gavin, 2026-12-29, "attachment
requires some sort of activity". A tab that polls in the background does
count; the time limit bounds that.

The time limit (`--time-limit`, the runner's default 2h) is still the
ceiling. Preemption under memory pressure is not built, so the idle clock
and the time limit are all that free a forgotten preview's memory.

A run stopped by the clock ends with a reason of its own, `Idle`, with the
detail `nothing used a forward for 30m`. `run`, `attach` and `forward` exit
122 for it, a new code in the table beside 123 and 124. It is not a
failure of the job and not a cancel, and the ledger records it as itself.

### Pads

An `Idle` run does not publish its pads, as a cancelled run does not: a
preview's writes (a seeded demo company, a served site) are not a build
product, and publishing them would put demo data into the pad the checks
start from. A preview is normally ended with `allmyram cancel`, which does
not publish either. So a preview never warms a pad; it starts from pads a
batch job published. For Frappe Books that is the checks job, which sets up
the same bench. A project with no such job sends the set-up once as a batch
job before its first preview. (My call. A preview that reaches its time
limit still publishes, as every `TimedOut` run does; that is unchanged.)

`allmyram status` shows, for a serving run, the ports it serves and when
the idle clock will stop it; its JSON carries the same.

The clock lives in the runner's memory. A runner that restarts stops its
runs today, so nothing needs to survive.

## Honest reporting

- A forward to a port nothing listens on says so (`run RUN: nothing is
  listening on port 8000; a server must listen on 0.0.0.0, not 127.0.0.1`)
  once `forward` has waited 30 seconds after the job's command started, and
  keeps waiting.
- `forward` to a run that has ended prints how it ended and exits; it never
  prints a URL that cannot work.
- The runner logs each forward's start and end with the run, the port and
  the client's key ID, and no tailcat address.

## Constraints

- Principles: the owner comes first (the idle clock, the unchanged limits);
  closed unless deliberately opened (declared ports, the run's owner only,
  loopback on the laptop); root once (the warden stays unprivileged and
  small; its unit changes at install or upgrade, not at run time).
- "A job or service is reachable only over tailcat, by the keys on its
  allow list" holds: the only way in is the owner's authenticated session.
- Nothing changes for a run without `--serve`.
- No Docker daemon, no host firewall change, nothing that touches other
  containers on a runner.

## Left to the builder

- Names inside the code, the wire shape of `Dial`'s answer, and how the
  warden's connection handler hands a socket over to a copy loop (today it
  reads the connection to notice a hang-up, which a stream must not do).
- Half-close handling, and a bound on concurrent forwards per run (a
  browser opens six or more connections per host; allow at least 64).
- Where the last-used time is kept and how the watch loop reads it.
- The living docs: `reference/cli.md` (the two flags, `forward`, exit 122,
  `status`), `reference/compose.md` (a job's `ports` are still ignored;
  point to `--serve`), `how-to/run-a-job.md` (a short "show a web app"
  section), `explanation/how-allmyram-runs.md` and `principles.md` (the
  line "services have a lease" now has a first case), and the
  `using-allmyram` skill.
- Tests: the runner's refusals; the idle clock with a fake clock; the
  warden's `Dial` against a real pod in the Linux integration tests; one
  end-to-end run on a Linux runner and one on a Mac runner that serve a page
  and fetch it through `forward`, written up under `docs/acceptance/`.

## Acceptance

On onyx and on a Mac runner: a detached run with `--serve 8000` serving a
page; `forward` prints a URL; `curl` on the laptop gets the page; a second
client key is refused; a port not declared is refused; with `--idle 2m` and
no traffic the run ends `Idle` and `forward` exits 122 saying so; a batch
job without `--serve` left alone for longer than that is untouched. Then the
Frappe Books bench, opened in a browser; that needs a serve script in the
frappe-books repo (the steps are in its `compose.yaml` today), which is
work there and not here.
