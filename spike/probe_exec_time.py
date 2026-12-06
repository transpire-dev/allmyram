#!/usr/bin/env python3
"""Time `crictl exec` of one command in an exp35 pod, repeated, for experiment 35.

Use it on smaug to see what running a command in a job-shaped pod costs from outside
(sudo, crictl, the shim, the sandbox's exec, the process and its output), so a probe's
start-up can be read against a trivial command such as /bin/true in the same pod.
Prints the sorted wall times and their min, median and max. Stdout of the command is
discarded except for the last run, whose first 300 bytes are printed.

    probe_exec_time.py NAME COUNT -- COMMAND [ARG ...]

NAME is the exp35 pod (see probe_pod.py). Needs passwordless sudo for
/home/gavin/allmyram-plan/crictl, like probe_pod.py.
"""

import statistics
import subprocess
import sys
import time

CRICTL = ["sudo", "-n", "/home/gavin/allmyram-plan/crictl", "--runtime-endpoint",
          "unix:///run/allmyram/containerd/containerd.sock"]


def main():
    if len(sys.argv) < 5 or sys.argv[3] != "--":
        sys.exit(__doc__)
    name, count, cmd = sys.argv[1], int(sys.argv[2]), sys.argv[4:]
    pod = subprocess.run([*CRICTL, "pods", "--name", f"^exp35-{name}$", "-q"], capture_output=True, text=True).stdout.split()
    if not pod:
        sys.exit(f"no pod exp35-{name}")
    cid = subprocess.run([*CRICTL, "ps", "--pod", pod[0], "--name", "^main$", "-q"], capture_output=True, text=True).stdout.split()[0]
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
