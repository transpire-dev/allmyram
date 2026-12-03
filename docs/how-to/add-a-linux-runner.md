# How to add a Linux runner

This turns a Debian 13 or Bazzite host into a runner in your hoard.
`allmyram-warden install` is the only step that runs as root. You need a
[set-up laptop](set-up-the-laptop.md) and `sudo` on the host.
[Linux runner](../reference/linux-runner.md) lists everything install sets
up.

## Steps

1. On the laptop, build the binaries:

    ```sh
    just build-linux        # dist/linux-amd64/{allmyram,allmyram-warden}
    ```

    `allmyram-warden` carries containerd, runc and the CNI plugins inside
    it. Install downloads only gVisor, over HTTPS, as an unprivileged user,
    and checks it against the checksum pinned in `deploy/components.toml`.

2. Copy the two binaries to the host, side by side:

    ```sh
    ssh smaug mkdir -p allmyram-install
    scp dist/linux-amd64/allmyram dist/linux-amd64/allmyram-warden smaug:allmyram-install/
    ```

3. On the laptop, start the invite:

    ```sh
    allmyram invite
    ```

    It prints the tailnet IP the runner's egress self-check will prove a job
    can't reach, and an invite that is good for 15 minutes and one
    connection. Leave it waiting.

4. On the host, run install and paste the invite when it asks:

    ```sh
    sudo ~/allmyram-install/allmyram-warden install --name smaug --join
    ```

    It reads the invite from the terminal, never from an argument, so `ps`
    and shell history never hold it. Install checks every flag and every
    fact about the host first, so a bad flag, a missing tool or a bad paste
    fails before anything is changed.

5. The host prints a fingerprint. If the laptop shows the same fingerprint
   and the right name, approve on the laptop. Touch ID asks only when the
   day key needs renewing.

6. Wait for install to finish. It prints each unit's state, the versions of
   containerd, runc and gVisor, and the egress self-check:
   `egress self-check: passed`. It exits 0 only when the self-check passed.
   Exit 1 is a failure, and exit 2 means everything is installed but the
   runner hasn't joined yet.

The runner is now in `client.json` under its name. When the laptop has a
sink, the invite then waits up to 2 minutes for the runner to answer and
hands it the sink record, so the sink starts collecting from it. A runner
that doesn't answer in time gets the record the next time the laptop
connects to it.

Install leaves the host's own container tools alone: allmyram runs its own containerd
(`allmyram-containerd.service`), with every path under `/var/lib/allmyram`,
`/run/allmyram` and `/etc/allmyram`, so a Docker, Podman or containerd that
is already on the host keeps running untouched. On an SELinux host such as
Bazzite, install gives allmyram's paths the labels the container policy
gives containerd's, and checks that allmyram's containerd runs as
`container_runtime_t`.

## Options

- If you want the egress self-check to prove jobs can't reach a different
  tailnet machine, add `--tailnet-peer ADDR`; pick one that is up. On a
  runner that has already joined it works without `--join`, changing the
  existing trust settings.
- If you want to limit which registries jobs pull from, add
  `--registries FILE`, one `host[:port]` per line. To return to the
  defaults, `sudo rm /etc/allmyram/registries` and rerun install.
- `--name`, `--host-key`, `--registries`, `--gpu` and `--auto-update` are
  stored in `/etc/allmyram/install.json` and the files beside it, so a
  rerun without them keeps them. `--join` and `--tailnet-peer` are not
  repeated by a rerun.
- If you want scratch pads cloned rather than copied and the host has ZFS,
  move the data onto its own dataset, naming the units to stop and restart.
  Copy `deploy/linux/move-to-zfs.sh` to the host first:

    ```sh
    sudo bash ~/allmyram-install/move-to-zfs.sh minipool/allmyram /var/lib/allmyram \
      allmyram-runner allmyram-warden allmyram-egress
    ```

  Running jobs end as `RunnerRestarted`. The script's header has the undo.

## Upgrade a runner

Copy the new binaries to the host, as in the steps above, and run the new
copy without flags: `sudo ~/allmyram-install/allmyram-warden install`. The
installer takes `allmyram` and its payload from beside the binary that
runs, so `/usr/local/bin/allmyram-warden` would reinstall the old version.
It keeps the runner's identity, trust settings and
configuration, and restarts only the units whose files changed: when
nothing changed it prints `nothing changed: no unit restarted`. Once the
units run on the new version, install removes the older versions under
`/var/lib/allmyram/bin`, except one that a running job's shim still uses;
a later install removes that one.
Upgrade runners before clients: a runner refuses request fields it doesn't
know, so a newer client's runs fail against an older runner.

A host installed before joins existed has no `trust.json`, and the runner
refuses its old `runner.json`, so it stays stopped until it joins with
`--join`. Install refuses `--ca-pub`, `--host-cert`, `--allowed`, `--bin-dir`
and `--vm`, and says what replaced each.

## Rejoin a runner

Pass `--join` again, with a fresh `allmyram invite`. `--join` is never
remembered. Rejoin after `allmyram init --new-owner`, or to move a runner to
a new owner key. A rejoin replaces `trust.json`, so add `--tailnet-peer`
again if you used it.

## Remove a runner

1. On the laptop: `allmyram remove smaug`. The runner keeps admitting the
   laptop's key until you uninstall it.
2. On the host:

    ```sh
    sudo allmyram-warden uninstall
    ```

    It stops the runner, removes the jobs' pods, stops the units and removes
    their files, deletes the nft tables and the bridge, removes allmyram's
    containerd, its binaries and its SELinux labels. It keeps
    `/etc/allmyram`, the rest of `/var/lib/allmyram` and the users, so a
    later `sudo ~/allmyram-install/allmyram-warden install` needs no new
    join. Add `--role runner` to remove only the runner on a host that also
    holds the sink.
    A second uninstall says `nothing installed`, with a pointer to
    `--purge` for what an interrupted install left, and exits 0. Once no role
    is left, uninstall removes `/usr/local/bin/allmyram-warden` too, so keep
    the copy in `~/allmyram-install` for a reinstall or a purge.

3. To remove the settings, keys, data and users too, run
   `sudo ~/allmyram-install/allmyram-warden uninstall --purge`, either
   instead of the uninstall above or after it. The host then needs a new
   join. After a complete uninstall, `--purge` still removes what the
   uninstall kept.

Uninstall leaves the host's own containerd, Docker and Podman alone. It
does not remove the empty directory `/run/containerd/s`, which systemd makes
at the first start of allmyram's containerd; it goes at the next reboot.

If the host ran the spike scripts under `spike/`, remove what they left by
hand before the first install: their sudo rule, bridges, CNI configs,
cgroup, runsc debug wrapper and nerdctl.
