---
search:
  exclude: true
---

## 37. Reading a pty in non-canonical mode under gVisor

**Result: it reproduces, and it is gVisor's.** A read of an empty pty slave in non-canonical mode
with `VMIN=0, VTIME=0` returns 0 bytes at once on Linux and macOS and blocks under gVisor until a
signal interrupts it. `VMIN=0, VTIME=5` blocks too, where Linux returns 0 after 0.5 s, and with
`O_NONBLOCK` gVisor fails the read with `EAGAIN` where Linux returns 0. With input queued, gVisor
returns it at once, and `select` with a zero timeout answers as Linux does in every case tried. The
same runsc binary run as `runsc --rootless do`, outside allmyram, behaves the same, so allmyram's pod
set-up is not the cause. gVisor's line discipline never reads `VMIN` or `VTIME`. Open pull request
gvisor/gvisor#16089 fixes the `VMIN=0, VTIME=0` case and is not merged.

**Learning goal:** issue 77k9 reported, unverified, that seven of transpire's
`test_in_a_terminal_*` tests hang in a job because a read of a pty "master" with `VMIN=0, VTIME=0`
blocks under gVisor. Does it, on which side of the pty, and is it gVisor or allmyram?

**The original test.** In transpire's `scripts/test_add_secret_version.py` (read at `c540ae931`),
`_OnPty` opens the pair with `self.near, self.far = pty.openpty()`. `pty.openpty()` returns
`(master, slave)`, so `near` is the master and `far` the slave. `left_for_the_shell()` turns off
`ICANON`, sets `VMIN=0, VTIME=0` on `far` and, before `0e0a653d5`, called `os.read(self.far, 4096)`:
termios was set on the slave and the slave was read. The issue's "master" is wrong. The helper is
called by exactly seven test cases (2 + 2 + 3 parametrizations of three tests), which matches the
seven hangs. Commit `0e0a653d5` changed the helper to `select` before each read.

**Method:** `spike/pty_vmin0/repro.py` (standard library only) runs thirteen cases, each on a fresh
pty pair: termios set through the slave or the master, the slave or the master read, input queued
or not, `O_NONBLOCK`, `select(0)` before the read, and `VMIN=0, VTIME=5`, with the default canonical
mode and `VMIN=1` as controls that block everywhere. A 2 s `ITIMER_REAL` bounds every call; one still
waiting is reported as `BLOCKED`. `spike/pty_vmin0/repro.c` does the three core slave cases in C with
`alarm(2)` and no `SA_RESTART`, to rule out Python. Places:

- macOS 27.2.1 on this Mac (arm64), Python 3.14.5, Apple's `cc`.
- smaug's own kernel: Debian 13, Linux 6.12.118+deb13-amd64, Python 3.13.5, as gavin in a
  `mktemp -d /tmp/ptyrepro.XXXXXX` directory removed afterwards.
- An allmyram job on smaug: client `allmyram-batch` (built from `69f4887`), runner on smaug, whose
  containerd (2.4.2) runs `/var/lib/allmyram/bin/2c627f96dd4b/runsc`, `runsc version
  release-20261116.0` (the release `deploy/components.toml` pins), with the default platform
  (systrap) since `/etc/allmyram/containerd/runsc.toml` sets none.
- Plain gVisor on smaug: `/home/gavin/.local/opt/gvisor/runsc`, byte-identical to the runner's
  (`cmp`), run unprivileged as `runsc --rootless --network=none --root=<tmp>/state do`.

**What ran**

On the Mac and on smaug:

```sh
python3 repro.py
cc -Wall -o repro repro.c && ./repro
```

As jobs, from a scratch git repository holding the two files:

```sh
allmyram-batch run --config ~/.config/allmyram-join/client.json --runner smaug \
  --image docker.io/library/python:3.13-slim --memory 1G -- python3 repro.py
allmyram-batch run --config ~/.config/allmyram-join/client.json --runner smaug \
  --image docker.io/library/gcc --memory 1G -- sh -c 'cc -Wall -o /tmp/repro repro.c && /tmp/repro && uname -a'
```

Under plain gVisor on smaug, in the temporary directory:

```sh
R=/home/gavin/.local/opt/gvisor/runsc
$R --rootless --network=none --root=$D/state do python3 repro.py
$R --rootless --network=none --root=$D/state do ./repro
```

smaug's kernel, `repro.py`:

```text
# Linux 6.12.118+deb13-amd64 x86_64, python 3.13.5
# a call still waiting after 2.0 s is reported as BLOCKED
slave  VMIN=0 VTIME=0 empty  [the original test]     returned b''                                   0.000s
slave  VMIN=0 VTIME=0 queued 'abc'                   returned b'abc'                                0.000s
slave  VMIN=0 VTIME=0 empty  O_NONBLOCK              returned b''                                   0.000s
slave  VMIN=0 VTIME=0 empty  select(0) first         select: not readable, no read made             0.000s
slave  VMIN=0 VTIME=0 queued select(0) first         select: readable; read returned b'abc'         0.000s
slave  VMIN=0 VTIME=5 empty  (expect ~0.5 s)         returned b''                                   0.519s
slave  VMIN=1 VTIME=0 empty  (blocks everywhere)     BLOCKED                                        2.000s
slave  canonical      empty  (blocks everywhere)     BLOCKED                                        2.000s
slave  VMIN=0 set via master, read slave, empty      returned b''                                   0.000s
master VMIN=0 set via master, read master, empty     BLOCKED                                        2.000s
master VMIN=0 set via slave, read master, empty      BLOCKED                                        2.000s
master default, read master, queued 'abc'            returned b'abc'                                0.000s
master default, read master, empty O_NONBLOCK        error Resource temporarily unavailable         0.000s
```

macOS gave the same outcome in every case, with `VTIME=5` taking 0.509 s.

The allmyram job, `repro.py`:

```text
# Linux 4.19.0-gvisor x86_64, python 3.13.18
# a call still waiting after 2.0 s is reported as BLOCKED
slave  VMIN=0 VTIME=0 empty  [the original test]     BLOCKED                                        2.002s
slave  VMIN=0 VTIME=0 queued 'abc'                   returned b'abc'                                0.000s
slave  VMIN=0 VTIME=0 empty  O_NONBLOCK              error Resource temporarily unavailable         0.000s
slave  VMIN=0 VTIME=0 empty  select(0) first         select: not readable, no read made             0.000s
slave  VMIN=0 VTIME=0 queued select(0) first         select: readable; read returned b'abc'         0.000s
slave  VMIN=0 VTIME=5 empty  (expect ~0.5 s)         BLOCKED                                        2.002s
slave  VMIN=1 VTIME=0 empty  (blocks everywhere)     BLOCKED                                        2.001s
slave  canonical      empty  (blocks everywhere)     BLOCKED                                        2.000s
slave  VMIN=0 set via master, read slave, empty      BLOCKED                                        2.000s
master VMIN=0 set via master, read master, empty     BLOCKED                                        2.001s
master VMIN=0 set via slave, read master, empty      BLOCKED                                        2.001s
master default, read master, queued 'abc'            returned b'abc'                                0.000s
master default, read master, empty O_NONBLOCK        error Resource temporarily unavailable         0.000s
```

`runsc --rootless do python3 repro.py` printed the same thirteen outcomes (smaug's Python 3.13.5,
`4.19.0-gvisor`). `repro.c` on smaug's kernel, then as the job (`runsc do` gave the same three
outcomes):

```text
slave VMIN=0 VTIME=0 empty               returned 0 bytes 0.000s
slave VMIN=0 VTIME=0 queued 'abc'        returned 3 bytes 0.000s
slave VMIN=0 VTIME=5 empty               returned 0 bytes 0.512s
```

```text
slave VMIN=0 VTIME=0 empty               BLOCKED (interrupted by the 2 s alarm) 2.001s
slave VMIN=0 VTIME=0 queued 'abc'        returned 3 bytes 0.000s
slave VMIN=0 VTIME=5 empty               BLOCKED (interrupted by the 2 s alarm) 2.000s
```

Summary (slave read unless named; the master rows matched Linux everywhere):

| Case | Linux 6.12 | macOS 27.2 | gVisor job | `runsc do` |
|---|---|---|---|---|
| `VMIN=0 VTIME=0`, empty | 0 at once | 0 at once | blocks | blocks |
| same, termios set through the master | 0 at once | 0 at once | blocks | blocks |
| `VMIN=0 VTIME=0`, empty, `O_NONBLOCK` | 0 | 0 | `EAGAIN` | `EAGAIN` |
| `VMIN=0 VTIME=5`, empty | 0 after 0.5 s | 0 after 0.5 s | blocks | blocks |
| `VMIN=0 VTIME=0`, `abc` queued | `abc` | `abc` | `abc` | `abc` |
| `select(0)`, empty / queued | not ready / ready | same | same | same |
| `VMIN=1` or canonical, empty | blocks | blocks | blocks | blocks |
| master read, empty | blocks | blocks | blocks | blocks |

**Cause.** Read in gVisor at `release-20261116.0` (commit `89cacadae21e`):

- `replicaFileDescription.Read` (`pkg/sentry/fsimpl/devpts/replica.go:127`) calls
  `lineDiscipline.inputQueueRead` (`line_discipline.go:321`). When the queue gives no bytes and the
  terminal is not canonical, that returns `linuxerr.ErrWouldBlock` (`line_discipline.go:348`);
  `queue.read` returns the same when the queue is not readable (`queue.go:133`).
- `VMIN` and `VTIME` appear under `pkg/` only as constants and defaults in `pkg/abi/linux/tty.go`;
  nothing in `pkg/sentry` reads them.
- The read syscall (`pkg/sentry/syscalls/linux/sys_read_write.go:88`) turns `ErrWouldBlock` on a
  blocking file into a wait for a readable event. `blockPolicy` (`sys_read_write.go:524`) gives a
  deadline only to sockets (`SO_RCVTIMEO`), so a pty read waits with none, and an `O_NONBLOCK` file
  returns `ErrWouldBlock` as `EAGAIN`. That accounts for all three divergences.

Prior reports: gvisor/gvisor#16089 (<https://github.com/gvisor/gvisor/pull/16089>, opened
2026-10-21, open and unmerged, changes requested and then a syscall test added in
`test/syscalls/linux/pty.cc`) returns 0 from `inputQueueRead` for `VMIN=0, VTIME=0` with no input,
found through btop. Its description says the `VTIME` timeout "is still not implemented and is left
alone". A search of the tracker for VMIN, VTIME, termios, pty read and btop found no issue for this.
The repository has moved from google/gvisor to gvisor/gvisor.

**Conclusions**

- The report holds for the slave, which is what the test read. Jobs can't rely on `VMIN`/`VTIME`
  on a pty created inside the sandbox: a polling read waits for input that may never come, a timed
  read never times out, and a non-blocking one fails with `EAGAIN` instead of returning 0.
- It is gVisor, not allmyram: the same binary blocks the same way under `runsc --rootless do`.
- The workaround is to ask `select` or `poll` before reading, as transpire's `0e0a653d5` does, or to
  set `O_NONBLOCK` and treat `EAGAIN` as "nothing there". Both behave the same on Linux, macOS and
  gVisor.
- `spike/pty_vmin0/UPSTREAM-ISSUE.md` drafts a report that adds the `VTIME>0` and `O_NONBLOCK` cases
  to #16089's. Not filed.

**Not done, and unknown**

- Whether #16089's change fixes the job case: it was not built or run here. From its description,
  `O_NONBLOCK` would then also get 0 (inferred: it changes `inputQueueRead`, which both paths use),
  and `VTIME>0` would still block.
- Other platforms (ptrace, KVM) and other gVisor releases were not tried. The code read above has no
  platform-specific path, so they are unlikely to differ (inferred).
- A pty from the host (a terminal attached to the container, `pkg/sentry/fsimpl/host`) was not
  tested; #16089 says it is not affected.
- transpire's test file was not rerun as a job after `0e0a653d5`.
