# pty read with VMIN=0 under gVisor

Shows that under gVisor (runsc release-20261116.0) a read of an empty pty
**slave** in non-canonical mode with `VMIN=0, VTIME=0` blocks, where Linux and
macOS return 0 bytes at once. `VMIN=0, VTIME>0` blocks too, where Linux returns
0 after the timeout. Experiment 37
(`docs/experiments/37-pty-read-under-gvisor.md`) has the results.

- `repro.py`: thirteen cases (slave or master, data queued or not,
  `O_NONBLOCK`, `select` first, `VTIME>0`, termios set through either side).
  Standard library only. Every call is bounded by a 2 s timer and reported as
  `BLOCKED` if it is still waiting, so the program never hangs.
- `repro.c`: the three core cases in C, for gVisor's maintainers.
- `UPSTREAM-ISSUE.md`: a draft report for gVisor's tracker. Not filed.

Run:

```sh
python3 repro.py
cc -o repro repro.c && ./repro
```

As an allmyram job, from a git repository holding these files:

```sh
allmyram run --config ~/.config/allmyram-join/client.json --runner smaug \
  --image docker.io/library/python:3.13-slim --memory 1G -- python3 repro.py
```

Under plain gVisor, without allmyram, as an unprivileged user on Linux:

```sh
runsc --rootless --network=none --root="$PWD/state" do python3 repro.py
```
