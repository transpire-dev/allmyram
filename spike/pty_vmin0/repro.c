/*
 * read() on an empty pty slave in non-canonical mode with VMIN=0, VTIME=0:
 * POSIX and Linux return 0 at once. An alarm bounds each read at 2 s.
 *
 *   cc -o repro repro.c && ./repro
 *
 * Also reads the slave with VMIN=0, VTIME=5 (POSIX: return 0 after ~0.5 s)
 * and with one byte queued (return it at once).
 */
#define _XOPEN_SOURCE 600
#include <errno.h>
#include <fcntl.h>
#include <signal.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <termios.h>
#include <time.h>
#include <unistd.h>

static void on_alarm(int sig) { (void)sig; }

static double now(void) {
	struct timespec ts;
	clock_gettime(CLOCK_MONOTONIC, &ts);
	return ts.tv_sec + ts.tv_nsec / 1e9;
}

static void one(const char *name, cc_t vmin, cc_t vtime, const char *queued) {
	int master = posix_openpt(O_RDWR | O_NOCTTY);
	if (master < 0 || grantpt(master) || unlockpt(master)) { perror("posix_openpt"); exit(1); }
	int slave = open(ptsname(master), O_RDWR | O_NOCTTY);
	if (slave < 0) { perror("open slave"); exit(1); }

	struct termios t;
	tcgetattr(slave, &t);
	t.c_lflag &= ~ICANON;
	t.c_cc[VMIN] = vmin;
	t.c_cc[VTIME] = vtime;
	tcsetattr(slave, TCSANOW, &t);
	if (*queued) { write(master, queued, strlen(queued)); usleep(100000); }

	char buf[64];
	double start = now();
	alarm(2);
	ssize_t n = read(slave, buf, sizeof buf);
	int err = errno;
	alarm(0);
	double took = now() - start;
	if (n < 0 && err == EINTR)
		printf("%-40s BLOCKED (interrupted by the 2 s alarm) %.3fs\n", name, took);
	else if (n < 0)
		printf("%-40s error %s %.3fs\n", name, strerror(err), took);
	else
		printf("%-40s returned %zd bytes %.3fs\n", name, n, took);
	close(slave);
	close(master);
}

int main(void) {
	struct sigaction sa = {0};
	sa.sa_handler = on_alarm; /* no SA_RESTART: the alarm interrupts read */
	sigaction(SIGALRM, &sa, NULL);
	one("slave VMIN=0 VTIME=0 empty", 0, 0, "");
	one("slave VMIN=0 VTIME=0 queued 'abc'", 0, 0, "abc");
	one("slave VMIN=0 VTIME=5 empty", 0, 5, "");
	return 0;
}
