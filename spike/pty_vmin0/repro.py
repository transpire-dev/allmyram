#!/usr/bin/env python3
"""Does read() on a pty return at once with VMIN=0, VTIME=0 and nothing queued?

Each case opens a fresh pty pair, sets termios on one side, optionally queues
input, and makes one call on one side. A 2 s interval timer bounds every call,
so a call that blocks is reported as BLOCKED instead of hanging the program.
Only the standard library is used; os.read is a plain read(2).

Usage: python3 repro.py        (prints one line per case and a uname line)
"""

import fcntl
import os
import platform
import pty
import select
import signal
import termios
import time

LIMIT = 2.0  # seconds before a call counts as blocked


class Blocked(Exception):
    pass


def _on_alarm(signum, frame):
    raise Blocked()


def noncanonical(fd, vmin, vtime):
    attrs = termios.tcgetattr(fd)
    attrs[3] &= ~termios.ICANON
    attrs[6][termios.VMIN] = vmin
    attrs[6][termios.VTIME] = vtime
    termios.tcsetattr(fd, termios.TCSANOW, attrs)


def timed(call):
    """Run call() under the timer; return (description of the outcome, seconds)."""
    start = time.monotonic()
    signal.setitimer(signal.ITIMER_REAL, LIMIT)
    try:
        outcome = call()
    except Blocked:
        outcome = "BLOCKED"
    except OSError as exc:
        outcome = f"error {exc.strerror}"
    finally:
        signal.setitimer(signal.ITIMER_REAL, 0)
    return outcome, time.monotonic() - start


def read_bytes(fd):
    return lambda: f"returned {os.read(fd, 4096)!r}"


def select_then_read(fd):
    def call():
        ready = select.select([fd], [], [], 0)[0]
        if not ready:
            return "select: not readable, no read made"
        return f"select: readable; read returned {os.read(fd, 4096)!r}"

    return call


# Each case: (name, which fd gets termios, (VMIN, VTIME) or None for the
# default canonical mode, bytes written to the other side first, which fd is
# read, O_NONBLOCK on the read fd, how to read).
CASES = [
    ("slave  VMIN=0 VTIME=0 empty  [the original test]", "slave", (0, 0), b"", "slave", False, read_bytes),
    ("slave  VMIN=0 VTIME=0 queued 'abc'", "slave", (0, 0), b"abc", "slave", False, read_bytes),
    ("slave  VMIN=0 VTIME=0 empty  O_NONBLOCK", "slave", (0, 0), b"", "slave", True, read_bytes),
    ("slave  VMIN=0 VTIME=0 empty  select(0) first", "slave", (0, 0), b"", "slave", False, select_then_read),
    ("slave  VMIN=0 VTIME=0 queued select(0) first", "slave", (0, 0), b"abc", "slave", False, select_then_read),
    ("slave  VMIN=0 VTIME=5 empty  (expect ~0.5 s)", "slave", (0, 5), b"", "slave", False, read_bytes),
    ("slave  VMIN=1 VTIME=0 empty  (blocks everywhere)", "slave", (1, 0), b"", "slave", False, read_bytes),
    ("slave  canonical      empty  (blocks everywhere)", "slave", None, b"", "slave", False, read_bytes),
    ("slave  VMIN=0 set via master, read slave, empty", "master", (0, 0), b"", "slave", False, read_bytes),
    ("master VMIN=0 set via master, read master, empty", "master", (0, 0), b"", "master", False, read_bytes),
    ("master VMIN=0 set via slave, read master, empty", "slave", (0, 0), b"", "master", False, read_bytes),
    ("master default, read master, queued 'abc'", "slave", None, b"abc", "master", False, read_bytes),
    ("master default, read master, empty O_NONBLOCK", "slave", None, b"", "master", True, read_bytes),
]


def run(name, termios_on, mode, queued, read_on, nonblock, how):
    master, slave = pty.openpty()
    fds = {"master": master, "slave": slave}
    try:
        if mode is not None:
            noncanonical(fds[termios_on], *mode)
        if queued:
            other = master if read_on == "slave" else slave
            os.write(other, queued)
            time.sleep(0.1)  # let the line discipline take the bytes in
        fd = fds[read_on]
        if nonblock:
            fcntl.fcntl(fd, fcntl.F_SETFL, fcntl.fcntl(fd, fcntl.F_GETFL) | os.O_NONBLOCK)
        outcome, seconds = timed(how(fd))
        print(f"{name:52} {outcome:45} {seconds:6.3f}s", flush=True)
    finally:
        os.close(master)
        os.close(slave)


def main():
    signal.signal(signal.SIGALRM, _on_alarm)
    print(f"# {platform.system()} {platform.release()} {platform.machine()}, python {platform.python_version()}")
    print(f"# a call still waiting after {LIMIT} s is reported as BLOCKED")
    for case in CASES:
        run(*case)


if __name__ == "__main__":
    main()
