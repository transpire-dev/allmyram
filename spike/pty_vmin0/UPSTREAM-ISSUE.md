# Draft: issue for gvisor/gvisor (not filed)

Open pull request gvisor/gvisor#16089 already fixes the `VMIN=0, VTIME=0` case
(open, not merged, changes requested on 2026-10-23). This draft could be filed
as an issue that the PR closes, or cut down to a comment on the PR. It adds a C
reproduction and two cases: `VTIME>0`, which the PR's description says it leaves
alone, and `O_NONBLOCK` (`EAGAIN` where Linux returns 0), which the PR's change
to `inputQueueRead` should also fix, though that was not tested here.

---

**Title:** devpts: non-canonical read on a pty replica ignores VMIN and VTIME (VMIN=0 read blocks forever)

**Description**

In non-canonical mode, a read on a pty replica (slave) with no input queued
should obey `VMIN` and `VTIME` (termios(3), "MIN == 0, TIME == 0" and
"MIN == 0, TIME > 0"). Under runsc:

| Case, replica side, nothing queued | Linux 6.12 | runsc |
|---|---|---|
| `VMIN=0, VTIME=0`, blocking fd | returns 0 at once | blocks forever |
| `VMIN=0, VTIME=5`, blocking fd | returns 0 after 0.5 s | blocks forever |
| `VMIN=0, VTIME=0`, `O_NONBLOCK` | returns 0 | fails with `EAGAIN` |
| `VMIN=1, VTIME=0`, blocking fd | blocks | blocks |

With input queued, both return it at once, and `select`/`poll` agree with Linux
in every case tried. Reads on the master side match Linux.

`lineDiscipline.inputQueueRead` (`pkg/sentry/fsimpl/devpts/line_discipline.go`)
returns `ErrWouldBlock` whenever the input queue is empty and the terminal is
not canonical; `VMIN` and `VTIME` are not read anywhere under `pkg/sentry`
(they appear only in `pkg/abi/linux/tty.go`). The read syscall then waits for
input with no deadline.

Programs that poll a terminal this way hang: btop (described in #16089), and a
Python test that sets `VMIN=0, VTIME=0` and calls `os.read` to collect what is
left on a pty.

**Steps to reproduce**

```c
#define _XOPEN_SOURCE 600
#include <errno.h>
#include <fcntl.h>
#include <signal.h>
#include <stdio.h>
#include <stdlib.h>
#include <termios.h>
#include <unistd.h>

static void on_alarm(int sig) { (void)sig; }

int main(void) {
	struct sigaction sa = {0};
	sa.sa_handler = on_alarm; /* no SA_RESTART */
	sigaction(SIGALRM, &sa, NULL);

	int master = posix_openpt(O_RDWR | O_NOCTTY);
	grantpt(master);
	unlockpt(master);
	int replica = open(ptsname(master), O_RDWR | O_NOCTTY);

	struct termios t;
	tcgetattr(replica, &t);
	t.c_lflag &= ~ICANON;
	t.c_cc[VMIN] = 0;
	t.c_cc[VTIME] = 0;
	tcsetattr(replica, TCSANOW, &t);

	char buf[64];
	alarm(2);
	ssize_t n = read(replica, buf, sizeof buf);
	if (n < 0 && errno == EINTR)
		printf("read blocked until the 2 s alarm\n");
	else
		printf("read returned %zd\n", n);
	return 0;
}
```

```sh
cc -o vmin0 vmin0.c
./vmin0                                                        # read returned 0
runsc --rootless --network=none --root="$PWD/state" do ./vmin0   # read blocked until the 2 s alarm
```

The same happens in a container under containerd with the runsc shim.

**Expected:** `read returned 0` at once, as on Linux (and macOS).

**Actual:** the read blocks until a signal interrupts it.

**runsc version**

```
runsc version release-20261116.0
spec: 1.2.1
```

**Environment**

- Host: Debian 13, Linux 6.12.118+deb13-amd64, x86_64
- Default platform (systrap); reproduced with `runsc --rootless do` and with
  containerd 2.4.2 and `containerd-shim-runsc-v1` from the same release
- Sandbox kernel reports `4.19.0-gvisor`
