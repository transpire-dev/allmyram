---
search:
  exclude: true
---

## 40. Watching the ledger directory, and a quiet stream through the holder

**Result (fsnotify): one watch on the ledger directory reports each kind of change the ledger
makes, on both systems, and costs nothing while idle.** A single append gave one event, on macOS
(kqueue) and Linux (inotify); 100 appends in a loop gave 62 to 100, never more than 100; ten idle seconds
gave none. `chmod` gives a `Chmod` event on both. On macOS fsnotify holds an open descriptor for
every file in the watched directory, as its documentation says, `compress.lock` included; on
Linux it holds one inotify descriptor whatever the directory holds. Two things the plan did not
expect: on macOS a new file written in the same `open` gives `Create` and no `Write`, and on
macOS a second kqueue opened once, during the first case, and stayed open after `Close`, so it is
not the watch's (most likely the Go runtime's poller, started by the program's first timer).

**Result (quiet stream through the holder): not run.** The test is written
(`TestHolderKeepsAQuietStreamOpenToASink` in `internal/tunnel/integration_test.go`) but needs the
internet, and the sandbox it was written in refused the connection to the DERP map. Its result
is still open.

**Learning goal:** the events design
([Runs this laptop submits](../superpowers/specs/2026-12-15-hoard-events-design.md#runs-this-laptop-submits))
has `watch` add one fsnotify watch on the ledger directory and holds its loop to six limits.
Before building on it: does a single directory watch report an `O_APPEND` write to a file in the
directory, on both systems? How many events does one append give, and a burst? Does `chmod`
give one? What does the watch cost in descriptors, and does that grow? And does the tunnel
holder keep a stream to the sink open when it carries nothing for longer than the Client's idle
limit, as a follow stream will?

### Method

`spike/fsnotify_ledger/main.go`, with `github.com/fsnotify/fsnotify` v1.10.1, adds one watch on
a fresh directory and runs six cases, each on its own week file, logging each event (op, name,
time since the case started) and, before and after each case, `len(WatchList())` and the open
descriptors (the entries of `/dev/fd` still open after the listing is closed, so the reading's
own descriptors, two on macOS, are not counted). Week files
W01, W02, W04 and W05 exist, one line each, before the watch is added, as last week's and this
week's would when `watch` starts. Each case waits one second after its last write before its
events are read; the idle case waits ten.

1. One 200-byte line appended to W01: `open(O_WRONLY|O_APPEND)`, `write`, `close`, as
   `ledger.Append` does.
2. 100 such appends to W02 in a loop.
3. W03 made with `O_WRONLY|O_APPEND|O_CREATE|O_EXCL` and written in the same `open`, as `Append`
   starts a week.
4. W04 compressed as `ledger.compressWeek` does it, under `compress.lock` as `CompressFinished`
   takes it: a renameio pending file for `2026-W04.jsonl.zst`, a zstd frame, `CloseAtomicallyReplace`,
   the plain file removed.
5. `chmod 0200` on W05, 300 ms, then an append to it.
6. Ten idle seconds.

macOS: the laptop, macOS 27.2.1 (Darwin 27.2.0, arm64), APFS, go1.27.5,
`go run ./spike/fsnotify_ledger "$(mktemp -d)"`. Linux: the Linux test host, Debian 13
(kernel 6.12.118+deb13-amd64), go1.27.5; the directory sat under `/tmp` inside the test recipe's
own directory. On Linux the spike ran as a test, `TestObserveLedgerWatch` in `main_test.go`, through
`just test-linux-unit HOST ./spike/fsnotify_ledger "-test.run TestObserveLedgerWatch -observe"`,
which copies, runs and removes a test binary; the brief's way (copy a built binary to the host's
`/tmp` by hand) would have created files on the host outside a recipe, which this plan's rules
forbid. Without `-observe` the test skips, so `just test` stays quick.

### macOS (kqueue)

Before the watcher 3 descriptors (stdin, stdout, stderr); after `NewWatcher` 6 (fsnotify's kqueue
and its pipe pair); after `Add(dir)` with four files in the directory, 11: the directory and one
per file. `WatchList` was 1 before and after every case. The figures are from the last run;
earlier runs, before fixes to how the spike counts and prints, agreed apart from the burst's
count and the offset of one more descriptor of the `/dev/fd` reading.

| Case | Events seen | Ops | Count | Descriptors before → after |
|---|---|---|---|---|
| One append | WRITE W01 at +76 µs | WRITE | 1 | 11 → 12 (the second kqueue, below) |
| 100 appends | WRITE W02 | WRITE | 62 (other runs: 100, 100, 100, 99, 99, 87) | 12 → 12 |
| New file, written in the same `open` | CREATE W03 at +238 µs | CREATE | 1 | 12 → 13 (W03) |
| Compression | CREATE `compress.lock`; CREATE, REMOVE `.2026-W04.jsonl.zst<random>`; REMOVE `2026-W04.jsonl`; CREATE `2026-W04.jsonl.zst` (this pair came in the other order in other runs) | CREATE ×3, REMOVE ×2 | 5 | 13 → 14 (`compress.lock` opened; the `.zst` took the number the plain W04 gave back) |
| `chmod 0200`, then an append | CHMOD W05 at +41 µs, WRITE W05 at +301 ms | CHMOD, WRITE | 2 | 14 → 14 |
| Ten idle seconds | none | | 0 | 14 → 14 |

At the end `lsof` showed the directory and each of the six files in it (five week files and
`compress.lock`) open read-only, the plain W04 no longer among them, and two kqueues. After
`Close`: 4, the three standard descriptors and the second kqueue.

- **One descriptor per file**, as fsnotify's documentation says ("if you're watching a directory
  with five files then that's six file descriptors"). A new file adds one, a removed file gives
  its back, and the compression's net +1 is `compress.lock` and the `.zst` (new) less the plain
  file (removed). `lsof` names each descriptor the spike saw opened.
- **A second kqueue** opened during the first case in every run, did not grow after it, and was
  still open after `Close` (3 before the watcher, 4 after `Close`), so it is not the watch's. It
  is most likely the Go runtime's network poller, which starts on the first timer, and the first
  case's one-second wait is the program's first `time.Sleep`; that is inferred, not traced. A
  descriptor count taken before a program's first timer is one short of one taken after.
- **A new file gives only `Create`.** No `Write` follows for the line written in the creating
  `open`. The likely cause, not traced, is that the line lands before fsnotify has opened the new
  file to watch it.

### Linux (inotify)

Before the watcher 6 descriptors; after `NewWatcher` 7 (the inotify descriptor); after
`Add(dir)` still 7. `WatchList` was 1 before and after every case.

| Case | Events seen | Ops | Count | Descriptors before → after |
|---|---|---|---|---|
| One append | WRITE W01 at +30 µs | WRITE | 1 | 7 → 7 |
| 100 appends | WRITE W02, within about 1 ms | WRITE | 82 (other runs: 77, 84, 76) | 7 → 7 |
| New file, written in the same `open` | CREATE W03 at +84 µs, WRITE W03 at +86 µs | CREATE, WRITE | 2 | 7 → 7 |
| Compression | CREATE `compress.lock`; CREATE ×2, REMOVE `.2026-W04.jsonl.zst<random>`; CREATE `2026-W04.jsonl.zst`; REMOVE `2026-W04.jsonl` | CREATE ×4, REMOVE ×2 | 6 | 7 → 7 |
| `chmod 0200`, then an append | CHMOD W05 at +62 µs, WRITE W05 at +301 ms | CHMOD, WRITE | 2 | 7 → 7 |
| Ten idle seconds | none | | 0 | 7 → 7 |

After `Close`: 6. The process's descriptors at the end, from `/dev/fd`: stdin, stdout, stderr,
the Go runtime's `cpu.max`, the inotify descriptor, and the runtime's epoll and eventfd (open
before the watcher, since the test framework had already used timers).

### Both systems

- The hidden `.2026-W04.jsonl.zst<random>` file is renameio's check that the system temporary
  directory is on the same filesystem as the destination (`tempDir` in renameio v2.0.2's
  `tempfile.go`): it makes a file in each and renames one onto the other. Here both were, so the
  real pending file was written in the temporary directory and renamed into the ledger
  directory, which is the `CREATE 2026-W04.jsonl.zst`. Where the two differ, the pending file is
  made in the ledger directory itself and shows as one more hidden name.
- One append gave one event. 100 appends gave 62 to 100 events in all; the spike counts them in
  aggregate and does not tie an event to a write, so it shows a burst was never reported as more
  events than writes, not which writes each event stands for.

### Quiet stream through the holder

`TestHolderKeepsAQuietStreamOpenToASink`, with `TUNNEL_TEST_CLIENT_IDLE=1s` and
`TUNNEL_TEST_MIN_LIFE=500ms`: an echo server listed under `sinks` as `collector`, one `Dial`, one
line echoed, five quiet seconds, another line echoed on the same connection; the holder log must
not say `idle, closing client` before the connection closes, and the holder must exit after.
Reading `holder.go`, it should pass: `reapIdle` closes a Client only when its open-stream count
is zero. **Not run:** the sandbox it was written in could not reach `tailcat.dev`
(`dial tcp [::]:443: connect: connection refused` fetching the DERP map; the existing
`TestHolderClosesItsClientAndExitsWhenIdle` failed the same way there). Run:

```sh
go test -tags integration -run TestHolderKeepsAQuietStreamOpenToASink -v ./internal/tunnel
```

### Decisions

| Finding | Seen | Changes |
|---|---|---|
| An append to a file in the watched directory gives no event on either system | No: a single append gave one event on each system, and every case that wrote to a file gave events for it (bursts counted in aggregate) | Nothing; the single directory watch works |
| kqueue holds one descriptor per file in the directory | Yes, on macOS, `compress.lock` included; on Linux, none | Task 4's leak test checks descriptors over appends and failed reads only, and `TestWatchAcrossAWeekTurn` expects exactly one more for each new file on darwin, none on linux. A real week turn through `ledger.Append` also compresses the old week, which on the first turn makes `compress.lock` (one more file) and swaps the plain file for its `.zst` (no change) |
| `chmod` gives an event | Yes, on both | Task 4's loop ignores events whose only op is `Chmod` |
| One append gives several events | No: one append, one event; 100 appends, 62 to 100 events | None: the 100 ms gathering absorbs them; the burst test stays |
| (new) A new file gives only `Create` on macOS | Yes | Task 4's loop must read on `Create` as well as `Write` |
| (new) A second kqueue opens on macOS during the first case and outlives `Close` | Yes | Task 4's leak test takes its starting count after the process has used a timer (a test binary has, by the time a test runs), or it may see one more on darwin |
| The quiet stream is cut, or the holder closes its Client while it is open | Not known: not run | Task 7 waits on this run |

### Not established

- That the second macOS kqueue is the Go runtime's poller.
- A compression onto a `.zst` that already exists (the week compressed twice after a crash)
  renames onto a watched file; whether kqueue then releases the old file's descriptor was not
  tried.
- Ledger directories on a filesystem other than the temporary directory's.
- The quiet stream, above.
