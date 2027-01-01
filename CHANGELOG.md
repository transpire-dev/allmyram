# Changelog

What changed in each release of allmyram, newest first. Versions follow the
rule in [How to cut a release](docs/development/how-to/cut-a-release.md): while the
version is 0.x, a new minor number means a message between machines changed in
a way an older node cannot read, so every runner, sink and laptop must be
upgraded together; a new patch
number means anything else.

## v0.2.0-beta.1

### Here be dragons

**This is a beta because hybrid SSH support depends on a
[fork of Go's crypto module](https://github.com/transpire-dev/crypto/tree/3aa0f403a066)
carrying [Go change 868638](https://go-review.googlesource.com/c/crypto/+/868638).**
The Go SSH implementation can still change before a stable release.

**This release breaks compatibility with v0.1.x hoards.** Try it on a
fresh hoard first. Older clients and hosts use Ed25519 identities that
this release will refuse. Upgrade the laptop, every runner and the sink
together.

Before replacing an existing hoard:

1. Let jobs finish and fetch any artifacts you want to keep with your
   current client. The new setup cannot decrypt the old job archives.
2. Use the new binary's [`allmyram archive`](docs/how-to/collect-telemetry-with-a-sink.md#query-an-archive-offline)
   to save laptop run history and sink telemetry. Check the copy with
   DuckDB and the included `sink.sql`. This export excludes job artifacts.
3. Keep private rollback copies of the old binaries, configuration and
   identities. [Set up the laptop afresh](docs/how-to/set-up-the-laptop.md#check-existing-client-and-host-keys)
   and join each runner and sink with a fresh host key and its own invite.
   Runner upgrades and rejoins refuse a stored Ed25519 key before
   replacing the binary. Supply the new pair with `--host-key FILE --join`.

### Keys and artifacts

- The laptop and all hosts now use `ssh-mldsa87-p384` keys and
  certificates. Owners can use P-384 or a hybrid key through an SSH
  agent. Hoard's built-in owner key still works. A hybrid owner also
  gets hybrid day keys.
- A run stops before sending the snapshot if Git would send an exact
  copy of the configured SSH or tailcat private key, even under a
  different filename in an earlier commit.
- Runners encrypt job artifacts to separate hybrid age keys held by
  the laptop. It rotates keys on submission after a week and keeps up to three.
  Each key expires after 21 days. A runner may remove artifacts sooner.

### Security

- **A job's limits have upper bounds**: memory at most 1 PiB, CPU at most
  100000 CPUs and pids at most 4194304. The client, the runner and the
  warden each refuse a job outside them. A job asking for more pids than
  the kernel's maximum used to run with no pids limit at all, because
  systemd left `pids.max` at `max`; and a CPU limit large enough
  overflowed when converted for systemd.
- **The egress proxy refuses the networks of the machine it runs on**,
  even where their addresses are globally routable. On a network with an
  ISP's IPv6 prefix, the host, its router and every machine on the LAN
  have such addresses, and a job on a Linux runner could reach their
  services through the proxy. On a Linux host with a public IPv4 subnet,
  such as a VPS, a job can no longer reach the other machines on that
  subnet or its routers. The proxy reads the interface addresses, on-link
  routes and next hops for each request; if it cannot read them, it
  refuses the request and logs `local-networks-unknown`. An interface
  prefix shorter than /8 (IPv4) or /32 (IPv6) counts as the address alone,
  and a route that short is ignored, as is a route into the NAT64
  prefix, whose IPv4 is judged instead. On a Mac runner the proxy runs in
  the VM and refuses the Mac's networks too: the runner lists the Mac's
  interface prefixes in the share's `host-networks`, checks them every 2
  seconds, and removes the file when it can't read them; the proxy reads it
  for each request and refuses every request while it can't. `allmyram
  proxy` takes the new required flag `--host-networks`. The VM has no IPv6
  route out, but over IPv4 it reaches the Mac's LAN, so a Mac on a public
  IPv4 subnet needed this: see
  [Inside the VM](docs/reference/mac-runner.md#inside-the-vm).
- **The egress self-check asks the proxy for each of the host's
  addresses** (all but loopback and link-local) on its canary port, and
  fails if the proxy opens a tunnel to any of them. It used to try them
  only directly, and only the first 8.
- **Each container in a job's pod runs in its own PID namespace.** A
  Compose service often runs as its image's root, and in the pod's shared
  PID namespace it could reach the job's workspace, scratch pads and
  artifacts through `/proc/<pid>/root`, leaving root-owned files on a
  Linux host that the runner could not remove. Containers still share the
  pod's network (`localhost`) and SysV IPC: see
  [One pod, one localhost](docs/explanation/how-allmyram-runs.md#one-pod-one-localhost).
- **A Linux runner's `containerd` pulls images through the egress
  proxy**, through a new systemd drop-in
  (`allmyram-containerd.service.d/50-egress-proxy.conf`) that sets
  `HTTP_PROXY` and `HTTPS_PROXY` and unsets `NO_PROXY`, so registry
  redirects and layer URLs go through the same address checks as a job's
  requests (loopback aside, which Go never sends to a proxy). A registry
  on a private address is now refused. The Mac runner's VM image, now
  revision 5, carries the same drop-in, so the VM's containerd pulls through
  the proxy in the VM: see
  [Services](docs/reference/linux-runner.md#services) and
  [Inside the VM](docs/reference/mac-runner.md#inside-the-vm).
- **Mac and Linux runners read the registry allowlist (`--registries`)
  with one parser**, following the stricter Linux rules (`host[:port]`
  with ASCII letters, digits, dots and hyphens starting and ending with a
  letter or digit, and a port of at most five digits; errors name the line
  number alone). A Mac runner whose saved `registries` file has a line
  outside those rules refuses to start until the line is fixed.
- **Compose jobs no longer read the laptop's environment or gitignored
  env files.** Variable interpolation reads nothing from your shell's
  environment (`COMPOSE_FILE` and `COMPOSE_PATH_SEPARATOR` still choose
  which files load); pass a variable from your shell explicitly with
  `--env NAME=value`, or set it in a tracked `.env` or
  `compose.allmyram.yaml`. A project `.env` that git ignores is skipped
  with a warning, and a service or `include` `env_file` (or an `include`'s
  unnamed `.env`) that git ignores is refused: see
  [Compose files](docs/reference/compose.md#which-files).
- **Compose files that git ignores are no longer read**, so a local
  override's inline `environment:` values stay on the laptop. A discovered
  file that git ignores, such as an ignored `compose.override.yml` or
  `compose.allmyram.yaml`, is skipped with a warning; one named with
  `--compose-file`, in `COMPOSE_FILE`, by `include` or by `extends.file`
  is refused. If the job service was only in a skipped file, the error
  says so. To use such a file, take out any secrets and then track it or
  stop git ignoring it.
- **Run records on a runner omit the job's and its services'
  environments**, and a runner rewrites older records without them when it
  starts.

### Runners

- **A Mac runner's heartbeats carry the host's memory, CPU and memory
  pressure level**, so `HOARDABLE` and `TOTAL` fill in for Mac runners.
  The level is a new metric, `allmyram.host.memory.pressure_level`, which
  the sink's `runners` query and `follow` heartbeats give as
  `memory_pressure_level` (`normal`, `warn` or `critical`). A Mac sends no pressure stall
  percentages and no warden memory, rather than zeros. On either platform
  a heartbeat whose CPU tick counters did not advance, and a runner's
  first heartbeat, leave out `allmyram.host.cpu.idle_cores` rather than
  reporting 0 idle cores.
- **Jobs on a Linux runner now yield the CPU to the host's own work.**
  Each job's slice had `cpu.idle`, but the kernel ranks an idle cgroup
  against its siblings only, the other jobs, so jobs as a group shared the
  CPU evenly with everything else on the machine. `allmyram.slice` now
  has `CPUWeight=idle` and `IOWeight=1` itself, from the drop-in
  `allmyram.slice.d/50-yield-to-host.conf`. The warden and containerd
  are in that slice and yield with the jobs. The disk weight has an
  effect only where a disk uses the BFQ scheduler or `io.cost` is on;
  `allmyram-warden install` prints a note when neither is so. Install
  restarts the warden when the drop-in changes, which is when systemd
  applies it. That restart alone leaves running jobs alone; an upgrade
  also replaces the runner's binary, and the runner's restart ends them
  as before.
- **A runner whose disk filled with logs gets going again by itself.**
  Below the [free-space floor](docs/reference/linux-runner.md#the-free-space-floor),
  once deleting unfetched artifacts is not enough, the runner deletes
  finished runs' logs, oldest finished first, until it is back above the
  floor. It used to refuse every run until someone deleted files by hand.
  `allmyram attach` to such a run prints no output, warns that the runner
  deleted it to free disk space, and exits as it would have by how the run
  ended. Output the sink had not yet received is not sent, even if the
  delete then fails. On Linux the warden deletes them, through a new
  operation; with an older warden the runner logs an error for each run
  and the logs stay. A Mac runner deletes them itself.
- **The egress self-check asks the warden to delete its probe's logs**
  once a check has passed (a failure to is logged); they used to stay, one
  directory per check. A failed check's are kept.
- **A runner indexes idempotency keys on disk, per client key**, in
  `runs/idempotency/`, and backfills earlier runs' keys when it starts.
  Submitting with an idempotency key reads only that key's entry and its
  run record, so unrelated unreadable records and long run histories no
  longer block or slow a submit.
- **`HOARDABLE` is the memory left for new jobs.** It used to be the
  total a runner lends, which counts what running jobs hold and so stayed
  level as they filled the host: three 16 GiB jobs on a 64 GiB host left
  it near 56 GiB. Heartbeats now also carry
  `allmyram.host.memory.available_for_jobs`: what the host could free,
  less `owner_reserve`, less what running jobs may still take (their
  memory limits less the memory they hold that can't be reclaimed). A job
  reserves its limit as soon as the runner records it, so jobs submitted
  together don't count the same memory twice, and gives it up once its
  sandbox is stopped. `allmyram hoard`'s `HOARDABLE` column and Hoard.app
  show it, and a new `TOTAL` column shows the total, which keeps its meaning
  in `allmyram.host.memory.hoardable`, `hoardable_bytes` and the `usage`
  query. The sink's `runners` query, `follow` heartbeats, `hoard --json`
  and `serve` gain `available_for_jobs_bytes`. When that figure is
  missing, `HOARDABLE` shows `-`, and while that
  runner is up and reports its total, `hoard` lists an `attention`
  problem saying so. The runner still does not refuse a job for memory.
- **A native macOS run reports its memory.** It used to record a peak of
  0, which `allmyram runs` and Hoard showed as `0 B`. The runner now
  samples the guest once a second while the job runs, summing the resident
  memory of the processes that were not running just before the job
  started, so the run has a peak, used GiB-minutes and a live memory
  reading. It is a sampled sum: see the
  [Mac runner reference](docs/reference/mac-runner.md#native-macos-jobs).
  A native run still measures no CPU. A run whose peak is 0, such as a
  native run recorded before this, shows `-` in `runs` and Hoard, and
  `run`'s usage line and Hoard's run details leave out a CPU figure or
  peak of 0 rather than show one that was not measured; a live memory of
  0, before a run's first sample, shows as `-` too.

### The client

- **`allmyram init` with no `--owner-key` uses Hoard's key.** It asks
  Hoard's ssh-agent for its key and saves Hoard's socket as the owner key's
  agent. With no key there it says to open Hoard and choose Set Up, or to
  pass `--owner-key`. `--owner-key` and `--agent-socket` work as before, so
  a laptop without Hoard, such as one set up from the release tarball alone,
  keeps bringing its own ssh-agent. `init --new-owner` with no `--owner-key`
  refuses when the key Hoard offers is already the laptop's owner key, and
  `init --json` prints the result as one JSON object. New
  [`allmyram setup-state`](docs/reference/setup-state.md) prints, as JSON,
  whether the laptop is set up, for Hoard.
- **A command that needs the owner key starts Hoard** when the laptop's
  owner key is in Hoard and Hoard isn't running, and waits a few seconds for
  its agent. That includes commands run from scripts or over ssh with an
  expired day key (`cancel`, `status`, `attach`), which can therefore open
  an app on the Mac. `runs`, `hoard`, `watch` and `serve` never ask for the
  owner key and start nothing. When Hoard can't be started, the
  command fails with `Hoard holds the owner key and isn't running; open
  Hoard and try again`. `info`'s `agent:` line says so, and says when
  Hoard's key is lost.
- **Help and error texts no longer assume Secretive or Touch ID**:
  `init`, `info`, `renew-day-key`, `revoke`, the lost-key hint, and the
  day-key-busy error, which now ends `which may be waiting for you to
  approve a signature`.
- **The tunnel replaces a dead connection to a runner at once after a
  sleep or a runner restart.** A connection attempt that timed out while
  another command's connection (an `attach`, a git push, the Mac app's sink
  follow) was still open used to leave every new command to that runner
  refused until the old connection's keepalive gave up: 35 s, or up to 5
  minutes 20 s behind a push. Now, if nothing has come from the runner for
  20 s, the tunnel closes its tailcat client, cutting the old connections,
  and the same command connects on a new one. `run` and `attach`
  reattach where they were while following a run; a `run` cut while it
  pushes its snapshot fails before submitting and has to be run again. A
  runner heard from within 20 s keeps its connections, and is replaced if
  it then stays silent for 20 s. See
  [the tunnel](docs/reference/cli.md#the-tunnel).
- **The tunnel's log is capped.** At 4 MiB it moves to `log.1`, replacing
  the one there, and starts again, so a tunnel the Mac app keeps up all day
  no longer grows its log without bound. Each line now starts with the date
  and time in UTC to the nanosecond, where it had the local time of day to
  the microsecond.
- **`allmyram run --detach`** exits 0 as soon as the runner has accepted
  the run, with the run ID alone on stdout, and leaves the run going. A
  backgrounded `run` that an agent's harness later sends SIGTERM used to
  cancel a healthy run. Follow a detached run with `attach`, which prints
  its output, fetches its artifacts and exits with its status; `status`
  and `runs` show it too. Not with `--dry-run` or `--artifacts-dir`. See
  [Detached runs](docs/reference/cli.md#detached-runs).
- **`allmyram runs` and `allmyram hoard` say when a run is well past its
  usual time.** The usual time is the median duration of the newest ten
  runs of the same command, in the same repository, on the same runner and
  target, that were submitted in the 30 days before it and passed; a
  command with fewer than five has none. A run is well past it after
  Q3 + 1.5 × (Q3 − Q1) of those durations, and at least five minutes more
  than the median. While the sink says such a run is running, the TIME
  column of `runs` reads `36m (usually 2m)`. `hoard` prints
  `r-… on alpha has run 36m; it usually takes 2m` under the runners for
  such a run of this laptop's, sent in the last 8 days, on an up runner,
  when it could read the ledger to compare; when it could not, it says so
  in a line of its own. It is information only: the verdict, the problems
  and the exit status are what they would be without it, and nothing
  stops the run. `runs --json` and `serve`'s runs and run events carry
  `usual_seconds` and `overdue_at`; `hoard --json` carries the lines in
  `notes`. See
  [Usual time](docs/reference/hoard-json.md#usual-time).

### Hoard, the Mac app

- **Hoard says when a run is well past its usual time**, as `allmyram
  runs` does: while the picture is live, the row's duration, and its
  line under Running now in the menu, reads "36m (usually 2m)" once the
  clock passes the run's `overdue_at`, and the run's details end "; it
  usually takes 2m"; while it is not, a run is judged by its last
  reading. The details give the usual time of any run that has one.
  Hoard sends at most one notification for each such run, in `allmyram
  hoard`'s words and with no sound, with no window open. It sends none
  for a run already past its usual time when Hoard first shows it with
  one, as when Hoard starts, and none unless its runner's heartbeat has
  listed it within the last minute since Hoard last lost the stream, so
  a run that ended while the laptop slept or the stream was lost gets
  none. The words are plain, with no warning colour or mark.
- **Hoard makes the laptop's owner key in the Secure Enclave and sets the
  laptop up.** A laptop with no `client.json` shows a setup screen in
  Hoard's window; its Set Up button makes the key, runs `allmyram init` and
  shows the owner key's and client key's fingerprints, so a new laptop needs
  no Secretive and no finger on its Touch ID sensor. Hoard serves the key to
  `allmyram` through an ssh-agent of its own, at
  `~/Library/Application Support/Hoard/agent.sock`, which answers only
  listing the key and signing with it. The key is made so macOS asks for
  your password, Touch ID or Apple Watch each time it signs (a build-time
  option, on in this build; a key keeps the policy it was made with for
  life). macOS accepts the account password alone for this prompt, so a
  closed lid with an external keyboard needs no fingerprint. The dialog says
  what is signed, such as "Hoard is trying to renew allmyram's day key, good
  from 2026-12-21 14:00 until 2026-12-22 14:05." (local times); its words
  can be trusted only for a request that came through Hoard's agent. The key can't
  be copied off the Mac. `owner-key` in that directory is the key's handle
  and works only on this Mac: losing it loses the key, and the recovery is
  Settings' Make a New Owner Key… and rejoining every runner and the sink.
  Settings has an Owner Key section that says where the key is (in Hoard,
  lost, or in another ssh-agent) and offers Make a New Owner Key… or, for a
  key in another agent, Move to Hoard…, each of which runs `init
  --new-owner`. A laptop already set up with Secretive keeps working
  untouched until you choose Move to Hoard…. A second client config
  (`--config`) that shares Hoard's key needs its own `init --new-owner`
  after Hoard replaces the key. See [Set up the
  laptop](docs/how-to/set-up-the-laptop.md).
- **Renew the day key from Hoard.** The Hoard tab has Renew Day Key on the
  day key's row; the menu offers it once the day key has under 8 hours left
  or has ended; and once it has ended the Runs tab says so, once, with the
  same button, in place of the two notices that told you to run a command
  at a terminal. It runs `allmyram renew-day-key`, whichever agent holds
  the owner key, and says why when it fails; when `client.json` saves no
  socket for the owner key's agent, a failed renewal says the agent macOS
  gave Hoard may not be the one that holds the key. A day key that is
  missing, or whose certificate fails its check, is said the same way,
  with the same button; a certificate that can't be parsed at all still
  stops `allmyram serve` before it reaches the sink. Hoard renews nothing
  by itself. `allmyram serve` marks a sink query stopped by a day key that
  has ended, is missing or can't be used with `day_key_problem` in the
  sink's status
  (see [hoard --json](docs/reference/hoard-json.md)); the CLI's words are
  unchanged. `allmyram renew-day-key` exits 0 whenever the renewal worked,
  with a warning if the new day key's end can't be read back.
- **Hoard's Runs tab can look further back than a day.** A pop-up, first
  in the Runs tab's filters, lists the runs of the last 24 hours, 7 days
  or 30 days, or all of them; Hoard remembers the choice, and with no run
  in the last 24 hours, 7 days or 30 days the empty list says which. Runs
  this laptop sends while Hoard watches still appear whatever the range.
  The Repository filter is now called Repo, as its column is. `allmyram
  runs --since all` and `GET /v1/runs?since=all` list every run the
  ledger holds.
- **Hoard's Runs tab shows the list at once and the sink's figures as
  they come.** The list is this laptop's ledger first, read in
  milliseconds; endings, live readings and runs from elsewhere fill in
  when the sink answers. Until then the count says "so far", and a list
  with no runs at all says it is the ledger that has none. If the sink takes longer than a moment, the
  filter bar shows a spinner and "Waiting for the sink…", with the
  seconds counting up once one has passed (where the window is narrow,
  the spinner and the seconds alone). The wait starts when Hoard asks
  the sink. Once the sink's figures come, a wait of a second or more is
  said beside the count, or in its tooltip where there is no room. Since
  Hoard shows the ledger's list without waiting, `GET /v1/runs` gives the
  sink 30 seconds, up from 10; `allmyram runs` keeps 10. A sink that does
  not answer is said as "Without the sink's figures" and why; if serve
  itself fails to give the list with them, the warning says "The sink's
  figures could not be read" and why. Either way the runs on show stay. `GET /v1/runs?sink=0` on a laptop with no sink says `the laptop
  has no sink`, so a viewer knows there is nothing more to ask.
- **A native macOS run shows its target, not a blank image and zero
  limits.** The laptop's ledger records a job's `target`, `allmyram
  serve` sends it in the run's `submit`, and Hoard's details of a
  `--target macos` run say "Target: macOS VM" with only its time limit,
  and its usage leaves out the sink's memory limit and reservation, which
  come from a container limit a VM does not have. Runs recorded before
  this have no target and show as before.
- **Hoard's relative times and running durations move on by themselves.**
  "just now", "40s ago" and a running run's "for 12m so far" used to stay
  as they were until `serve` sent a change. Views now redraw each second
  while a run is running, and every 15 seconds otherwise. While the
  picture is not live, a running run's details, like its row, give how
  long it had run when last heard from, as "11m+", rather than counting
  on.
- **Hoard follows a running run's output.** The run's details, and its
  own window, read newer output every 2 seconds while the run may still
  run, with no need to press Load newer output, and stop when another run
  is selected or the view closes. Once a run followed this way ends, the
  rest of its output is read 2 seconds later, every page of it, so the
  last lines, which can reach the sink after the ending, appear too.
  After a failed read, as on a laptop with no sink, nothing more is read
  until Try again succeeds.

- **A page of a run's output costs less.** `allmyram serve` keeps what it
  read of the ledger for a run's output, or a cancel, and reads it again
  when a ledger file has changed, or after a read that missed a file: with
  a year of ledger weeks, the laptop's part of a page went from 37 ms to
  under 1 ms. The sink is asked to read only the hourly files from an hour
  before the run's submit to now, in place of every file it keeps; a run
  with no usable submit time in the ledger, such as one this laptop only
  attached to or one whose start is recorded before its submit, is still
  read from every file. Every sink with the `output` query takes
  this window.

### The agent skill

- **`allmyram link-skill` installs the `using-allmyram` skill** for coding
  agents, which the binary now carries, so a release user no longer needs
  a checkout to get it. It writes it to `~/.claude/skills` and
  `~/.agents/skills`, each when the directory `~/.claude` or `~/.agents`
  exists. When neither is there, and neither path gave an error when it
  was looked at, it writes to `~/.agents/skills` alone. A path it cannot
  inspect, such as a link to something gone, is reported, and then there
  is no such fallback. It replaces only a copy it
  wrote itself and nobody changed since; a link is left alone, and
  anything else is refused with an `mv` command to move it aside. See
  [`allmyram link-skill`](docs/reference/link-skill.md).
- **Hoard's Settings has an Install Agent Skill button**, under the
  command-line tool, which runs `link-skill` with the `allmyram` inside
  Hoard and shows what is installed where. The skill is a copy: after an
  upgrade whose skill differs, Settings offers to replace a copy you have
  not changed.

### For people working on allmyram

- **A release is tagged only after you accept its files.** `just release`
  starts the release workflow with the version instead of pushing a tag,
  and the run stops a third time, at `publish`, with the notarized files
  that will ship as its `final` artifact. Approving `publish` pushes the
  tag and publishes; a run that fails or is cancelled before then leaves
  no tag, so the version can be tried again. `just release-tag` copies the
  tag to `origin` afterwards. The rehearsal run is gone. [How to cut a
  release](docs/development/how-to/cut-a-release.md) has the steps, and the one-time
  setup of the `publish` environment.

## v0.1.4 (2026-12-19)

v0.1.3 was tagged but never released, so everything since v0.1.2 is here.

No message between machines changed in a way an older node cannot read.
Upgrade runners and the sink first, then the laptop. A laptop on this
version still runs Linux jobs on an older runner, which keeps no artifacts
and refuses native macOS jobs. With an older sink, `runs` and `hoard` show
what they know without it.

### Before you upgrade

- **Let running jobs finish first.** Installing the new binary restarts
  the runner, which ends its jobs as `RunnerRestarted`.
- **The darwin `allmyram` is now signed**, as `org.allmyram.allmyram` with
  Transpire LLC's Developer ID. macOS ties the Local Network allowance to
  the signing identity, so a Mac runner or sink may need it granted again
  once after upgrading to the first signed release: System Settings >
  Privacy & Security > Local Network. Whether the allowance then survives
  signed upgrades has not been confirmed.
  [Experiment 39](docs/experiments/39-mac-runner-local-network.md) has the
  evidence; [Upgrade a Mac runner](docs/how-to/add-a-mac-runner.md#upgrade-a-mac-runner)
  says what to check.
- **On a Mac runner with native macOS jobs, use Tart 2.42.0.** Tart 2.43.0
  drops the connection while a workspace of more than a few hundred files
  is copied into the guest
  ([tart#1492](https://github.com/cirruslabs/tart/issues/1492)), and the
  run ends `Stopped (Error)`.

### Hoard, the Mac app

- **A Mac app, Hoard**, in `app/macos`: a menu bar item that shows the
  hoard's state and what is running, and a window with the runs, each
  run's details and output, and the runners. It can cancel a run, copy a
  run as JSON, copy or save its output, open the output in a window of
  its own with find, and notify when a run fails or a long one ends. It
  starts `allmyram serve` and shows only what `serve` tells it. Build it
  with `just app`; that build is signed ad hoc. Releases carry it too, as
  below.
- **Hoard's icon is a ram**, for all my RAM, on circuit-board green; the menu
  bar shows its face in one colour. The drawing is from Google's Noto
  Emoji, under the Apache License 2.0.
- **The Hoard tab ends with Hoard's own version**, before `allmyram serve`'s,
  in a line that can be selected and copied into a report.
- **Hoard is released**, as `Hoard-vX.Y.Z.zip` beside the tarballs, signed
  with Transpire LLC's Developer ID and notarized by Apple. It carries its
  own `allmyram` and runs it unless Settings names another. Its Settings has
  a Command-Line Tool section with an Install Command-Line Tool button, which
  runs `allmyram link-cli`, and reports an older `allmyram` earlier on the
  PATH with the command to remove it. Opened from Downloads, where macOS
  runs it from a temporary location, it asks to be moved to Applications
  and does not start the `allmyram` inside it. [How to install
  Hoard](docs/how-to/install-hoard.md) has the steps.

### Files back from a job

- **`run` and `attach` bring a job's artifacts back**: when the run ends
  they fetch, decrypt and unpack the files the job left in
  `$ALLMYRAM_ARTIFACTS` into `./allmyram-artifacts/RUN`, or `DIR/RUN`
  with `--artifacts-dir DIR`, and say where, without changing the exit
  status. An existing `RUN` directory is never overwritten, and a fetch
  that fails leaves nothing there. A directory the client makes gets a
  `.gitignore` that ignores everything in it, and each run's snapshot
  leaves out the artifacts directory that run uses, tracked files included.
  If you fetch into a directory of your own inside the repo, use the same
  one each time, or have git ignore it and never add its files; otherwise a
  later run that uses another directory sends them with its snapshot. `run`
  refuses an
  `--artifacts-dir` that is the repo's top level or holds it.
  **`allmyram artifacts RUN`** fetches them later, until they expire, from
  the runner the ledger records for the run or the one `--runner` names.
  `runs` shows them in a new `ARTIFACTS` column, and `runs --json` and
  `watch` in `end.artifacts`.
- **The runner keeps a run's artifacts** when the run ends, whatever its
  outcome, unless it never started: the warden (or, for a native macOS
  job, the Mac) archives the directory encrypted to the client key of the
  laptop that submitted the run, and the runner moves the archive into its
  artifacts store (`artifacts_root` in `runner.json`; install writes
  `<data dir>/runner/artifacts` on Linux, and a Mac runner uses
  `artifacts/` in its state directory). The run records the file count,
  the archive's size and when it expires, 24 times the run's duration, at
  least an hour and at most a week; or why none were kept: over 1 GiB,
  lost with the sandbox or a restart, or a failure whose details are only
  in the runner's log. No artifact failure changes the job's result.
- **The runner serves a run's artifacts to the laptop that submitted it,
  and to no other**, through two new SSH commands: `artifacts RUN` sends
  the encrypted archive, and `artifacts-done RUN` confirms the fetch, after
  which the runner deletes it. Any other laptop's request is answered as
  for a run with none. `status` and `attach`'s final line show that laptop
  what became of the artifacts, and `attach` waits for the archive to be
  made, up to ten and a half minutes, before it says they are still to
  come. A cancel no longer reports a run whose job is stopped and whose
  artifacts are being archived as still stopping.
- **The runner deletes kept artifacts it no longer needs**: at expiry
  (checked each minute, and at every fetch); below the free-space floor,
  unfetched archives nearest their expiry first, before it refuses a new
  run or stops a running one; and, when it learns a client key was
  revoked, the archives of that key's runs, including runs that end
  later. The run records why and when, and a later fetch by the
  submitting laptop reports it (a revoked laptop can no longer ask). At
  start it removes any archive no run record keeps, such as one a crash
  left half stored, and leaves other files in the store alone.
- **`ALLMYRAM_ARTIFACTS` is reserved**: a job or service that sets it, in
  any case, is refused, as one that sets a proxy variable is, and no pad
  can be mounted at or under `/.allmyram-artifacts`. The runner sets it in
  the job's own container, naming the directory for the job's artifacts:
  files the job writes there come back to the laptop when the run ends
  (below).
  A native macOS job finds it in its command's environment, naming a
  directory beside its workspace in the guest; before the guest is deleted
  the Mac reads it as a tar stream and writes it only encrypted, under
  `macos-staging/`.
- [Get files back from a
  job](docs/how-to/run-a-job.md#get-files-back-from-a-job) shows how, with
  the job that takes the docs' pictures of Hoard as its example.

### Native macOS jobs

- **`allmyram run --runner NAME --target macos -- COMMAND`** runs a command
  on the Mac runner NAME, at the root of the snapshot in a fresh macOS VM,
  which is deleted when the run ends.
  It needs an Apple-silicon Mac runner set up for it, with Tart and a base
  VM you choose, such as one with Xcode. Linux stays the default target.
- **The guest is offline.** It has no network, host mount, clipboard or
  signing identity, so the base must hold every tool and dependency the job
  needs. It has 4 virtual CPUs and 6 GiB of memory.
- **`allmyram install --tart PATH`** turns native jobs on for a Mac runner,
  and `--tart=` turns them off on one that also runs Linux jobs. The runner
  keeps its VMs in a Tart home of its own, apart from yours.
- **`allmyram install --macos-only`** sets up a Mac runner for native jobs
  alone, with no Lima and no Linux image.
- [Native macOS jobs](docs/reference/mac-runner.md#native-macos-jobs) has
  the rules, and [Enable offline macOS
  jobs](docs/how-to/add-a-mac-runner.md#enable-offline-macos-jobs-on-an-existing-runner)
  the steps.

### The client

- **`allmyram runs` lists the jobs this laptop submitted**, from a ledger
  the client now keeps in its config directory.
- **`run` and `attach` now keep a record of every job on the laptop**, in
  `ledger/` in the config directory, which only you can read: `run` keeps
  each job's command line, repo path and origin, and `run` and `attach`
  keep how the runs they saw ended. The job's and its services' environment
  maps are not kept, but a value Compose put into a kept field, such as an
  image name, is. Nothing prunes the ledger; delete old weeks yourself if
  you want them gone.
- **`runs` asks the sink about each run**: it shows how long each took and
  its peak memory, whether it is still running (or `unknown since` a time,
  when its runner went quiet), and the runs sent from another machine that
  are running now or were when their runner went quiet. It writes the
  sink's endings to the ledger, and does not ask again about a run whose
  ending it holds from the sink. When the sink cannot answer, `runs` lists
  the ledger alone and says why; `--no-sink` makes no connection.
- **`runs --json` prints one object.** The runs are
  in its `runs` list, beside what of the ledger and the sink could not be
  used; [Runs and hoard JSON](docs/reference/hoard-json.md) has every field.
  Every time in it, and in `hoard --json`, is UTC with nanoseconds, such
  as `2026-12-15T14:07:00.250000000Z`. A run's `peak_memory_bytes` is an ended
  run's peak; a running run's memory is in `live`. A sink that was not
  asked says why in `sink.skipped`, and `sink.error` is only for one that
  was asked and failed.
- **`allmyram hoard`** shows each runner as `up`, `quiet` (asleep or off)
  or `lost` (quiet with a run in flight), with its last heartbeat, the
  memory it could lend and its runs in flight, and the sink's and the
  laptop's certificates. `--json` prints it as one object.
- **`hoard` gives a verdict**: its first line says whether the hoard is
  `ok`, needs `attention` (a host certificate ends within 7 days, or the
  sink did not answer, or could not be asked because the day key was busy;
  a laptop with no sink is not asked) or is `wrong` (a runner lost, a host certificate
  ended), then each problem, worst first. `hoard --json` and `watch`'s
  snapshots carry the same as `verdict` and `problems`, each problem a
  `level` and a sentence; [Runs and hoard
  JSON](docs/reference/hoard-json.md#verdict) has the rules.
- **`allmyram watch`** prints the hoard as it changes, one JSON event a
  line: each runner's state, and each run as it starts, runs and ends, so a
  viewer keeps its picture current without asking again. It reads this
  laptop's own ledger as it grows, so the laptop's runs show with any sink,
  and takes the sink's half (the runners' heartbeats and the runs of other
  laptops) from a sink upgraded to this version. It never prompts for Touch
  ID, keeps trying while the sink cannot be reached, and keeps running until
  you interrupt it. When it loses the sink, its `disconnected` event
  carries the sink's status in the shape of `runs --json`'s `sink`, so a
  viewer can tell a busy day key, no sink and a sink too old to follow
  from other failures without reading words. That status, in `runs --json`
  and `hoard --json` too, has `too_old` true for a sink too old for what
  was asked of it. [Runs and hoard
  JSON](docs/reference/hoard-json.md) has the events.
- **`allmyram serve`** answers the hoard's questions over HTTP on loopback,
  for the Mac app: the health, the runs, one run by key or run ID, its
  output in pages, cancel, and `watch`'s events over a WebSocket, each
  viewer on its own and one watch inside `serve` feeding them all. Each start prints a new token that every request must
  carry; it refuses an address that is not loopback, a request naming
  another `Host`, and any request from a browser page. It exits when its
  standard input closes, so it stops with the viewer that started it.
  [The hoard over HTTP](docs/reference/serve-api.md) is its contract.
- **`allmyram sink-query`** runs one of the sink's named queries and prints
  its rows, for checking the sink by hand.
- **`allmyram link-cli` makes `~/.local/bin/allmyram` a link to the running
  binary** and reports whether the login shell's PATH finds it and whether
  another `allmyram` comes first. `--check` only reports; `--json` is
  described in [link-cli](docs/reference/link-cli.md).
- **`--version` replaces the `version` command**, in `allmyram` and
  `allmyram-warden`. A script that runs `allmyram version` needs changing.
  `info` now starts with the same details: version, commit and Go.
- `runs`, `hoard` and `sink-query` never prompt for Touch ID. When an
  expired day key stops them asking the sink, `runs` and `hoard` leave the
  sink out and `sink-query` exits 1, each naming `allmyram renew-day-key`.
- After a runner or the sink restarts, the tunnel no longer keeps a
  connection a command has closed: once it sees the close, it releases the
  connection when the other end has sent nothing for 5 s. A write to the
  other end that has not finished in 60 s ends the connection too, since
  while it waits the tunnel cannot see the command close. A tailcat Client
  still marked stale (a dial through it failed and nothing has come back
  through it since) is then closed when its last connection ends, and the
  next dial makes a new one. Before, the tunnel could refuse that runner
  or sink for minutes, by estimate about 18 when an upload had filled the
  buffers.
  [The tunnel's acceptance record](docs/acceptance/client-tunnel.md) has
  the details.

### The sink

- **The sink answers the laptop's named queries** over its telemetry. It
  needs the DuckDB CLI on its PATH for that (`--duckdb` names another
  place), and collects as before without it.
- An older sink keeps working: the laptop says it cannot answer queries
  and shows what it knows without it.
- **The sink streams what it hears with `follow`**, for `allmyram watch`:
  a snapshot of the runners, then each heartbeat and run ending as it
  arrives. It takes at most 8 followers at once and drops one that falls
  behind. `follow` needs no DuckDB. An older laptop is unaffected, and a
  laptop that follows an older sink is told the sink is too old. When a
  runner goes quiet, the line that says so carries the sink's own time, so
  the laptop reckons the runner's age by the sink's clock.
- **The sink counts each run's artifacts.** A run ending carries how many
  files its kept archive holds and the archive's size, never a name or a
  byte of content. The `runs` query and `follow`'s run endings gain
  `artifact_files` and `artifact_bytes`, null when no archive was kept or
  the runner is older.
- **The sink runs on a Mac.** `allmyram install --role sink --name NAME
  --join` installs it as your LaunchAgent `name.allmyram.sink`, with no
  `sudo`, so a hoard of Macs alone has a sink. It keeps its own copy of
  `allmyram`, its state and its telemetry in
  `~/Library/Application Support/allmyram-sink` and logs to
  `~/Library/Logs/allmyram-sink/sink.log`, apart from a runner on the same
  Mac: installing, upgrading or removing either leaves the other alone. It
  finds DuckDB in Homebrew's directories. Upgrade it with
  `allmyram install --role sink`; `just upgrade-runner` does not. It needs
  its own Local Network allowance, and a Mac that stays awake and logged
  in. See [How to collect telemetry with a
  sink](docs/how-to/collect-telemetry-with-a-sink.md#add-the-sink-on-a-mac).
- Messages that told you to run `allmyram-warden install --role sink` now
  name the Mac's command beside it.

### For people working on allmyram

- **The release workflow signs and notarizes**, each of the two jobs waiting
  for the owner's approval, and a run started by hand rehearses it without
  publishing. [How to cut a release](docs/development/how-to/cut-a-release.md) has the
  steps.
- **`just app`** builds Hoard, `just app-test` tests it, and `just
  app-previews` draws its views to PNG files.
- **`just app-e2e`** runs Hoard's UI tests in a macOS guest on a Mac
  runner, so they don't take over your screen; a failed run hands back
  Xcode's result bundle. `just app-screenshots` takes the docs' pictures
  the same way.
- **`just test-race RUNNER`** runs the unit tests under the race detector as
  an allmyram job.
- **`skills/using-allmyram`** now tells an agent to choose a runner with
  `hoard` and find its runs with `runs`.

### Known limits

- A Mac runner runs one native macOS job at a time. It refuses a native job
  while Linux jobs run, and other jobs while a native one does: there is no
  queue.
- Native macOS jobs take only a command and `--time-limit`: no pads,
  services or environment.
- A Mac that sleeps drops off the network, which can interrupt a job.
  Keep a Mac runner awake.

## v0.1.2 (2026-12-10)

No message between machines changed in a way an older node cannot read.
Upgrade runners first, then the laptop.

### Before you upgrade

- **Let running jobs finish first.** Installing the new binary restarts
  the runner, which ends its jobs as `RunnerRestarted`.
- **A runner's host tools are now checked.** It needs git 2.40 or later,
  and a Mac runner needs Lima 2.3.0 or later. `install` and the runner's start refuse, naming the tool
  and how to get it, when a host tool would fail every job.
- **A runner now refuses new runs and stops running ones when its data
  filesystem runs low.** The floor is the smaller of 10% of the filesystem
  and 40 GiB. A refused submit exits 125; a stopped run ends with reason
  `DiskFull`, and a v0.1.2 client exits 123 for it (an older client exits
  125). On a Mac runner the floor watches the host volume, not the disk
  inside the VM. Check the free space on your runners before upgrading.
- **On Linux, gVisor's overlay moves** from each sandbox's own root to a
  directory under the runner's data directory, so what a job writes to its
  root filesystem lands on the data filesystem.
- **A snapshot's `.git` directory counts against the workspace limits.** A
  workspace whose files fit but whose files and repository together do not
  is refused.
- **A snapshot that contains a path named `.git` is refused.** A normal
  client cannot produce one.

### The job's environment

- **`/workspace` is a git repository.** It holds one commit, the snapshot,
  on the branch the client was on, so `git status` is clean and tools that
  ask git for the tree's root or version work.
- **The job's user has a passwd and group entry**, usually named
  `allmyram-job`, added where the image has none for that uid and gid. Tools that look up the current user (ssh,
  git, Postgres clients) stop failing.
- **The proxy variables are set in both spellings**, upper and lower case,
  and `NO_PROXY` covers `0.0.0.0` and `::`. A job's dials to its own
  services at `localhost`, `127.0.0.1` or `0.0.0.0` no longer go to the
  proxy; some clients (Python's urllib) still proxy `[::1]`. The bracketed IPv6 entries that broke
  httpx are gone.
- **`us-docker.pkg.dev` is in the default registry list.**

### Seeing what a job used

- **The end-of-run line reports `/tmp` and disk**, beside memory and CPU:
  the most the job held in `/tmp` (which is memory) and the most it wrote
  to disk outside `/workspace` and pads, with the largest directories
  named when either is big. The figures are sampled about every 10 seconds, so a short job can end
  before any sample; an image that declares `/tmp` as a volume has it left
  out of both.
- **`status` shows a running job's usage so far.**
- **Run-end telemetry carries the two new peaks**, `tmp_peak` and
  `overlay_peak`.

### The client

- **Several clients on one laptop share a connection to each runner.**
  Two commands with one client key used to fight over the runner: a
  `status` could cut a `run`'s connection, or wait until the run ended.
  A background `allmyram tunnel` process now holds one connection per
  runner and hands each command a stream. It starts on demand and exits
  when idle.
- **Runs started together from one tree no longer fail** with `cannot lock
  ref`; the runner takes pushes into one repository in turn.
- **Hints that name a command include `--config PATH`** when you ran with
  a config other than the default.
- **A sink's host certificate is renewed when it is due**, before `run`,
  `attach` and `status`, the way runners' certificates are.
- Messages say "sink" where they meant a sink, and name the sink install
  command.

### Installing and running a runner

- **`install --data-dir DIR`** (Linux) puts job data where you say, on a
  first install. An existing runner keeps its directory; changing it means
  uninstalling and installing again.
- **`install --data-free-floor-bytes N`** (Linux) sets the free-space
  floor. It is remembered across reinstalls; `0` restores the default.
  The Mac installer does not have it.
- **`install` shows its self-check as pass marks**, and waits out the Mac
  runner's first VM image download.
- **Old Mac VM images are pruned** from the cache when a newer one is in
  use.
- **A Mac runner needs the Local Network permission.** Without it the
  runner's sends to LAN addresses fail and connections are relayed and
  slow. [Add a Mac runner](docs/how-to/add-a-mac-runner.md) has the step.
- An install that changes the shared binary restarts the other role on
  the host and says so in `status`; the CNI cache is cleared at boot.
- Telemetry reopens its buffer after a failure without a restart, and a
  runner ships the run ends of the runs a stop ends.

### For people working on allmyram

- **`just upgrade-runner HOST` and `just rollback-runner HOST`** upgrade a
  development runner to the checkout's build with Ansible, and put the
  previous build back. See [Upgrade runners with
  Ansible](docs/development/how-to/upgrade-runners-with-ansible.md).
- **`just test-hoard RUNNER`** runs the unit tests as an allmyram job on
  a Linux runner.
- **`skills/using-allmyram`** is a skill for coding agents: what to send
  to a runner, how to split it and how to send it.

### Known limits

- GPU jobs do not work on an installed runner.
- A terminal inside a job mishandles some reads (`VMIN=0`); this is a
  gVisor limit, recorded in experiment 37.
- A job returns output and an exit status. Files it writes are discarded,
  except what it leaves in a pad for later jobs.

## v0.1.1 (2026-12-05)

- An install that changes the binary a runner and a sink share restarts
  the other role too, and stops an unjoined sink first.

## v0.1.0 (2026-12-05)

The first release.
