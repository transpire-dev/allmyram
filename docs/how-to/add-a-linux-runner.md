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

3. On the laptop, start the invite, just before you run install on the
   host:

    ```sh
    allmyram invite
    ```

    It prints an invite: one line starting `allmyram-invite-v1:`. The
    invite is a secret, good for 15 minutes and one connection. Leave
    `invite` running; it says `waiting for the runner to connect...`.

4. On the host, run install:

    ```sh
    sudo ~/allmyram-install/allmyram-warden install --name smaug --join
    ```

    Install checks every flag and every fact about the host first, so a
    bad flag or a missing tool fails before anything is changed. Then it
    asks `Invite: `. Paste the invite line. It reads the invite from the
    terminal, never from an argument, so `ps` and shell history never hold
    it.

5. Once install has set up the host, it connects to the laptop and prints
   a fingerprint:

    ```
    fingerprint: ABCD-EFGH
    check that the laptop shows the same fingerprint, and approve there
    ```

    The laptop asks:

    ```
    Approve smaug (new runner), fingerprint ABCD-EFGH? [y/N]
    ```

    If the name and the fingerprint match, type `y` or `yes`. Anything else
    refuses the join. Touch ID asks only when the day key needs renewing. The host
    prints `joined`, and the laptop prints `smaug joined`.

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

## If the join fails

After fixing the cause, start a new `allmyram invite` and rerun install
with `--join`.

- **`no runner joined within 15m0s`** The invite expired before install
  reached it.
- **`join: the invite is damaged; copy it again in full`** or **`not an
  allmyram invite`** The paste was cut short or picked up something else.
- **`join: the owner refused the join`** You answered something other than
  `y` or `yes` on the laptop.
- **`more than the 5m0s certificates allow; set the clock right on ...`**
  The two clocks disagree, and the message says which one to fix. On a
  Linux host, enabling chrony or systemd-timesyncd usually does it; on a
  Mac, turn on setting the time automatically in System Settings.
- **`join: the runner holds a revocation of this laptop's client key`**
  Run `allmyram rotate-client-key` on the laptop, then join again.
- The laptop asks to approve a **`replacement for smaug`**. `client.json`
  already has a runner of that name with a different host key or address.
  Approve only if you expect that, for instance after a `--purge` or a
  reinstall of the host's OS.

## Options

- If you want to limit which registries jobs pull from, add
  `--registries FILE`, one `host[:port]` per line. To return to the
  defaults, `sudo rm /etc/allmyram/registries` and rerun install.
- `--name`, `--host-key`, `--registries`, `--gpu` and `--auto-update` are
  stored in `/etc/allmyram/install.json` and the files beside it, so a
  rerun without them keeps them. `--join` is not repeated by a rerun.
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

## Rejoin a runner

Pass `--join` again, with a fresh `allmyram invite`. `--join` is never
remembered. Rejoin after `allmyram init --new-owner`, or to move a runner to
a new owner key. A rejoin replaces `trust.json`.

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
