## 36. Spanner Omni as a job service under gVisor

**Result: it does not start.** The image pulls from `us-docker.pkg.dev` without credentials and a
shell from it runs in a job, but Omni's `spanner_server` aborts about 2.5 s after each start and its
supervisor restarts it without end: 73 times in three minutes, with port 15000 never opening. Every
abort logs the same fatal error, an `Open` through Omni's own file service that returns
"Operation not supported". Which system call gVisor refuses is not known: Omni's logs don't name it,
and seeing it needs gVisor's own trace of the sandbox, which needs root. Moving Omni's data from
gVisor's root overlay to a pad (a host directory) did not help.

**Learning goal:** transpire's checks as a job ([the record](../acceptance/transpire-check.md)) are
bound by the Spanner emulator, one process all test workers share. A hoard has memory to spare, so
could a job run real Spanner (Omni, which transpire already uses nightly) as a service instead? This
experiment asks the first three questions of issue esv5: does the image pull without credentials,
does Omni start under runsc, and what memory and start-up time does it need.

**Method:** onyx (Bazzite, 32 CPUs, 62 GiB), runner at main's `69f4887`, which has
`us-docker.pkg.dev` in the default registry list; client built from the same commit. A scratch git
repository held one Compose file and a script that waits for `spanner-omni:15000` and reports the
time. Runs used `--memory 16G --cpus 8`. Container state and memory were read with `crictl ps` and
`crictl stats`, and Omni's own logs with `crictl exec ... /bin/sh` in its container, as root on onyx
through the development sudo grant.

```yaml
services:
  job:
    image: docker.io/library/buildpack-deps:bookworm
    depends_on: [spanner-omni]
  spanner-omni:
    image: us-docker.pkg.dev/spanner-omni/images/spanner-omni:2026.r1-beta
    command: ["start-single-server"]
    volumes:
      - spanner-omni-data:/spanner
volumes:
  spanner-omni-data:
```

**What ran**

1. **Pull and a shell.** `allmyram run --runner onyx --image
   us-docker.pkg.dev/spanner-omni/images/spanner-omni:2026.r1-beta --entrypoint /bin/sh -- -c 'ls /'`
   exited 0 and listed `spanner`, `omni-jre`, `toybox` and the rest. No credentials were involved.
2. **Omni as a service** (the file above), three runs. The supervisor logged `Writing to: /spanner`,
   started `base_services`, `zone_services` and `server`, then repeated
   `Server server has stopped: failed to run spanner_server: signal: aborted` and `Starting server`
   every 2.4 to 2.6 s. The job's wait never saw port 15000. `crictl stats` showed the Omni container
   at 1.3 to 1.7 GB and two to three cores while it did this. Each abort wrote a FATAL log whose
   first line was, with only the ids changing:

    ```
    server_env.cc:39] Failed to save descriptor for database_id: 549758959615 uid: 3145729
    incarnation: 390 ressi: true: generic::unimplemented: Open
    /spanhostfs/L1Z1V1-localhost:15009/universes/box/zones/ba.0001/sysboot/b069/80002fffff/b166:
    Operation not supported (not quiesced)
    ```

    `/spanhostfs/...localhost:15009` is Omni's own file service, not a path in the container, so the
    refused operation is whatever that service does beneath it. The ERROR and WARNING logs of
    `base_services` and `server` name no system call. What they do show is noise that a gVisor
    sandbox would explain and that does not stop the processes: no PCI devices, no network devices
    under `/sys/class/net`, an unreadable cgroup file format, and `SO_TIMESTAMP` and TOS socket
    options answered "Protocol not available".
3. **Omni as the job itself with `/spanner` in a pad.** The job service used the Omni image with a
   repo pad at `/spanner` and the command `start-single-server`, so it ran as the runner's uid with
   its data in a host directory instead of gVisor's root overlay. Same loop: 71 aborts before the
   3-minute time limit. Its FATAL log was not read, so that the error is identical is assumed, not
   seen.

**Conclusions**

- The registry and the image are not the obstacle.
- Omni can't be a job service under gVisor as allmyram runs it today, and the fault is not simply
  where its data lives.
- The same image runs under podman and runc on smaug (`spanneromni.service`, about 2.4 GiB
  resident), so the failure is specific to gVisor or to the pod's shape.

**Not done, and unknown**

- Which system call is refused. Candidates, none tested: direct I/O, io_uring, a file-allocation
  mode, a socket option. `runsc`'s debug and strace logging for the sandbox would show it; that
  needs root and a change to the runner's runsc configuration.
- Whether a runsc setting, a different gVisor platform or a newer gVisor release changes the result.
- Omni's memory and start-up time when it does start, and transpire's `real-spanner-test` against
  it: neither could be measured.
- Along the way: a repo holding only `compose.allmyram.yaml`, with no base Compose file, gets
  `allmyram run: --image is required` and no hint that the file was not read.
