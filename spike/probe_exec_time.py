#!/usr/bin/env python3
"""Time `crictl exec` of one command in an exp35 pod, repeated, for experiment 35.

Use it on smaug to see what running a command in a job-shaped pod costs from outside
(sudo, crictl, the shim, the sandbox's exec, the process and its output), so a probe's
start-up can be read against a trivial command such as /bin/true in the same pod.
Prints the min, median and max wall time. Stdout of the command is
discarded except for the last run, whose first 300 bytes are printed.

    probe_exec_time.py NAME COUNT -- COMMAND [ARG ...]

NAME is the exp35 pod (see probe_pod.py). Needs passwordless sudo for
/home/gavin/allmyram-plan/crictl, like probe_pod.py.
"""

import re
import statistics
import subprocess
import sys
import time

CRICTL = ["sudo", "-n", "/home/gavin/allmyram-plan/crictl", "--runtime-endpoint",
          "unix:///run/allmyram/containerd/containerd.sock"]


def crictl(*args):
    """The words crictl prints on stdout; exits with its error when it fails."""
    r = subprocess.run([*CRICTL, *args], capture_output=True, text=True)
    if r.returncode != 0:
        sys.exit(f"crictl {args[0]} failed ({r.returncode}): {r.stderr.strip()[-300:]}")
    return r.stdout.split()


def main():
    if len(sys.argv) < 5 or sys.argv[3] != "--":
        sys.exit(__doc__)
    name, cmd = sys.argv[1], sys.argv[4:]
    try:
        count = int(sys.argv[2])
    except ValueError:
        sys.exit(f"COUNT must be a positive integer, got {sys.argv[2]!r}")
    if not re.fullmatch(r"[a-z0-9]+", name):
        sys.exit(f"NAME must be lowercase letters and digits, got {name!r}")
    if count < 1:
        sys.exit(f"COUNT must be at least 1, got {count}")
    pod = crictl("pods", "--name", f"^exp35-{name}$", "-q")
    if not pod:
        sys.exit(f"no pod exp35-{name}")
    ids = crictl("ps", "--pod", pod[0], "--name", "^main$", "-q")
    if not ids:
        sys.exit(f"exp35-{name} has no running main container")
    cid = ids[0]
    times, last = [], None
    for _ in range(count):
        t0 = time.monotonic()
        last = subprocess.run([*CRICTL, "exec", cid, *cmd], capture_output=True, text=True)
        times.append(time.monotonic() - t0)
        if last.returncode != 0:
            sys.exit(f"exit {last.returncode}: {last.stderr.strip()[-300:]}")
    times.sort()
    print(f"{count} runs: min {times[0]*1000:.0f} ms, median {statistics.median(times)*1000:.0f} ms, max {times[-1]*1000:.0f} ms")
    print(last.stdout[:300])


main()
