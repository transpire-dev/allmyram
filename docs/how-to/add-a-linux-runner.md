# How to add a Linux runner

This turns a Debian 13 or Bazzite host into a runner in your hoard.
`allmyram-warden install` is the only step that runs as root. You need a
[set-up laptop](set-up-the-laptop.md) and `sudo` on the host.
[Linux runner](../reference/linux-runner.md) lists everything install sets
up. If the host was set up with the old `install.sh`, start with
[Move a host set up by install.sh](#move-a-host-set-up-by-installsh).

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
- `--name`, `--host-key`, `--registries` and `--auto-update` are stored in
  `/etc/allmyram/install.json` and the files beside it, so a rerun without
  them keeps them. `--gpu` is stored too, but a rerun without it records
  `auto`, so pass `--gpu off` every time you want it. `--join` and
  `--tailnet-peer` are not repeated by a rerun.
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

A host whose warden is still called the helper (`allmyram-helper`) needs
the rename by hand. Install stops and prints the five commands, in order.

## Rejoin a runner

Pass `--join` again, with a fresh `allmyram invite`. `--join` is never
remembered. Rejoin after `allmyram init --new-owner`, or to move a runner to
a new owner key. A rejoin replaces `trust.json`, so add `--tailnet-peer`
again if you used it.

## Move a host set up by install.sh

Copy the new binaries to the host and run `sudo
~/allmyram-install/allmyram-warden install` with no `--join`: the host keeps
its join. Before it installs anything, it moves the host off
the system containerd that `install.sh` configured:

1. It stops the runner and the warden, and removes the jobs' pods from the
   system containerd.
2. It puts back the `/etc/containerd/config.toml` that was there before
   `install.sh`, from `config.toml.before-allmyram-install`, and restarts
   containerd. If the file changed since `install.sh` wrote it, install
   leaves it and everything that goes with it, and prints what to do by
   hand.
3. It removes the files `install.sh` added for the system containerd: the
   `runsc` binary and shim, `gvisor-bin`, `allmyram-runsc.toml` and the CNI
   conflist.
4. It moves `/etc/allmyram/runner-name` into `install.json`.

It then installs allmyram's own containerd as above. The system containerd
keeps its images; `ctr -n k8s.io images ls -q` lists them and
`ctr -n k8s.io images rm` removes the ones you don't want. The apt packages
`containerd`, `containernetworking-plugins` and `zstd` are no longer needed.
Check what the restored config is: `config.toml.before-allmyram-install` is
whatever the host had when `install.sh` ran, which on a host that ran the
spike scripts or `dev-host.sh` first is not Debian's own.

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
    A second uninstall prints `nothing installed` and exits 0. Once no role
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
