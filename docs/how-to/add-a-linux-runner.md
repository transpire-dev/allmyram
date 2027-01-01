# How to add a Linux runner

This turns a Debian 13 or Bazzite host into a runner in your hoard.
`allmyram-warden install` is the only step that runs as root, as is
`uninstall` if you later remove the runner. You need a
[set-up laptop](set-up-the-laptop.md) and `sudo` on the host.
[Linux runner](../reference/linux-runner.md) lists everything install sets
up.

## Before you start

- git 2.40 or later, from the distribution's package manager; Debian 13
  and Bazzite both ship a newer one. The runner runs the first `git` in
  `/usr/local/sbin`, `/usr/local/bin`, `/usr/sbin` and `/usr/bin`, in that
  order, so an older copy earlier in that list must be upgraded or removed.
  Install checks it and refuses with what it found and what to do. See [Host tools](../reference/linux-runner.md#host-tools).

## Steps

1. On the laptop, make a directory for the release and download the
   linux/amd64 tarball and `SHA512SUMS` from the newest `vX.Y.Z` release on
   the [releases page](https://github.com/transpire-dev/allmyram/releases)
   into it, with the release's version in place of `vX.Y.Z`:

    ```sh
    mkdir allmyram-vX.Y.Z && cd allmyram-vX.Y.Z
    gh release download vX.Y.Z --repo transpire-dev/allmyram --pattern '*linux-amd64*' --pattern SHA512SUMS
    ```

    Or download with `curl` in place of `gh release download`. The
    attestation check in the next step still needs `gh`.

    ```sh
    curl -fL -O https://github.com/transpire-dev/allmyram/releases/download/vX.Y.Z/allmyram-vX.Y.Z-linux-amd64.tar.gz \
      -O https://github.com/transpire-dev/allmyram/releases/download/vX.Y.Z/SHA512SUMS
    ```

    Releases have linux/amd64 builds only.

2. Check the download, and unpack it only if the checks pass:

    ```sh
    shasum -a 512 -c SHA512SUMS --ignore-missing \
      && gh attestation verify allmyram-vX.Y.Z-linux-amd64.tar.gz --repo transpire-dev/allmyram \
      && tar -xzf allmyram-vX.Y.Z-linux-amd64.tar.gz
    ```

    `shasum` prints `allmyram-vX.Y.Z-linux-amd64.tar.gz: OK`, which shows
    the files arrived intact. `SHA512SUMS` comes from the same release, so
    it can't show who built them. `gh attestation verify` checks that the
    repository's release workflow built the tarball; it needs `gh`, signed
    in with `gh auth login`. Without `gh`, leave out the `gh attestation
    verify` line, and the checksum is your only check. If the checksum
    fails, the files are damaged or incomplete: `cd ..`, delete the
    `allmyram-vX.Y.Z` directory, and download again. If `gh attestation
    verify` can't run, because `gh` isn't signed in or can't reach GitHub,
    fix that and run the check again. Install nothing until it passes. If it
    runs and says the attestation doesn't verify on a download whose
    checksum passed, stop. The release itself is suspect, and downloading
    again won't fix it. Don't install it; [report it](https://github.com/transpire-dev/allmyram/security/advisories/new),
    as [SECURITY.md](https://github.com/transpire-dev/allmyram/blob/main/SECURITY.md) describes.

    The tarball unpacks into `allmyram-vX.Y.Z-linux-amd64/`, which holds
    `allmyram` and `allmyram-warden`.

3. Copy the two binaries to the host, side by side. In these examples
   `smaug` is both what `ssh` calls the host and, from step 5, the name its
   runner is given. Put your own in their places; the runner's name is a
   short one of your choosing, not a full host name:

    ```sh
    ssh smaug mkdir -p allmyram-install
    scp allmyram-vX.Y.Z-linux-amd64/allmyram allmyram-vX.Y.Z-linux-amd64/allmyram-warden smaug:allmyram-install/
    ```

    To build them from a checkout instead, run `just build-linux`, which
    writes `dist/linux-amd64/allmyram` and `dist/linux-amd64/allmyram-warden`,
    and copy those two.

4. On the laptop, start the invite, just before you run install on the
   host:

    ```sh
    allmyram invite
    ```

    It prints an invite: one line starting `allmyram-invite-v1:`. The
    invite is a secret, good for 15 minutes and one connection. Leave
    `invite` running; it says `waiting for the runner to connect...`.

5. On the host, run install:

    ```sh
    sudo ~/allmyram-install/allmyram-warden install --name smaug --join
    ```

    Install checks every flag and every fact about the host first, so a
    bad flag, a missing tool or a git older than 2.40 fails before anything
    is changed. Then it
    asks `Invite: `. Paste the invite line. It reads the invite from the
    terminal, never from an argument, so `ps` and shell history never hold
    it.

    `allmyram-warden` carries containerd, runc and the CNI plugins inside
    it. Install downloads only gVisor, over HTTPS, as an unprivileged user,
    and checks it against the checksum pinned in `deploy/components.toml`.

6. Once install has set up the host, it connects to the laptop and prints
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
    refuses the join. The owner key asks you to approve only when the day key needs renewing. The host
    prints `joined`, and the laptop prints `smaug joined`.

7. Wait for install to finish. It prints each unit's state, the allmyram
   version it installed (`allmyram vX.Y.Z`), the versions of containerd,
   runc and gVisor, and the egress self-check: a `✓` line for each check that
   passed and, for one that failed, a `✗` line with what was expected and what
   happened, then `egress self-check: passed`. It exits 0 only when the self-check passed.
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

## Run your first job

From inside any git repository on the laptop that has at least one commit,
with your runner's name in place of `NAME`:

```sh
allmyram run --runner NAME --no-compose --image docker.io/library/alpine:3.20 -- echo hello
```

`--no-compose` keeps the repository's own Compose files out of this first
run.

It prints `hello`, then a line with the memory and CPU time the run used,
and exits 0. The first run on a runner also pulls the image, so it takes a
little longer. Outside a git working tree, `run` stops with git's `not a
git repository`. [Run a job](run-a-job.md) goes on from here.

## Check that the runner answers during a run

If you want to confirm the runner behaves under load, start a run that
lasts, and ask for its state from another terminal while it runs. The
run's ID is the job's hostname:

```sh
allmyram run --runner NAME --image docker.io/library/alpine:3.20 -- sh -c 'hostname; sleep 90'
allmyram status --runner NAME RUN_ID   # from a second terminal, 30 s in
```

`status` should print at once, with `"state":"Running"`. If it waits for the
run to end, two connections are fighting over the laptop's one tailcat key; see
[the tunnel](../reference/cli.md#the-tunnel).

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
- If you want job data on another disk, because the root filesystem is
  small or a dataset suits it better, add `--data-dir PATH` on the
  runner's first install. The directory must be empty (a new dataset's
  mount point is), or one an earlier install made; install creates it if
  it is missing and never changes its owner or mode. Staging, workspaces,
  logs, scratch pads and gVisor's root overlay files go there, and the
  runner keeps its [free-space floor](../reference/linux-runner.md#the-free-space-floor)
  on that filesystem. Run records and pushed repos stay in
  `/var/lib/allmyram`, so a full data disk can't stop records being saved.
  For example, on a dataset made for it:

    ```sh
    sudo zfs create -o mountpoint=/tank/allmyram -o acltype=posix -o xattr=sa -o atime=off tank/allmyram
    sudo ~/allmyram-install/allmyram-warden install --name smaug --join --data-dir /tank/allmyram
    ```

  The filesystem must support POSIX ACLs (install runs `setfacl` on the
  logs directory), and the directory and every directory above it must be
  searchable by other users (`chmod o+x`), since the runner and the warden
  are users of their own. The directory can't be under `/home`, `/root`, `/run`, `/tmp` or the
  system's own directories, which the runner's services can't use.
- If you want to move an installed runner's job data, run
  `sudo allmyram-warden uninstall` (it keeps keys, trust and data) and
  install again with `--data-dir NEW`. A rerun that names another directory
  is refused: install moves nothing and deletes nothing, so what is left in
  the old directory is yours to move or delete. A rerun after
  an uninstall without `--data-dir` reuses the directory the record kept;
  to go back to `/var/lib/allmyram`, name it: `--data-dir /var/lib/allmyram`.
- allmyram's containerd keeps its image store, and the files of any
  `VOLUME` an image declares, under `/var/lib/allmyram/containerd`, whatever
  `--data-dir` says: that is containerd's own territory, and install leaves
  it where it is. If that filesystem is small, mount a bigger one there.
- `--name`, `--host-key`, `--registries`, `--gpu`, `--data-dir`,
  `--data-free-floor-bytes` and `--auto-update` are stored in `/etc/allmyram/install.json` and the files
  beside it, so a rerun without them keeps them. `--join` is not repeated
  by a rerun. `--data-free-floor-bytes N` sets how much free space the
  runner keeps on the data filesystem (`0` puts back the default, the
  smaller of 10% and 40 GiB); set it with the flag, since a rerun rewrites
  `runner.json` and drops a hand edit.
- If you want scratch pads cloned rather than copied and the host has ZFS,
  and you did not give `--data-dir`, move all of `/var/lib/allmyram` onto
  its own dataset, naming the units to stop and restart. With `--data-dir`
  on a dataset, pads clone already. Copy `deploy/linux/move-to-zfs.sh` to
  the host first:

    ```sh
    sudo bash ~/allmyram-install/move-to-zfs.sh minipool/allmyram /var/lib/allmyram \
      allmyram-runner allmyram-warden allmyram-egress
    ```

  Running jobs end as `RunnerRestarted`. The script's header has the undo.

## Upgrade a runner

[Check existing client and host keys](set-up-the-laptop.md#check-existing-client-and-host-keys)
before upgrading. Ed25519 client or host keys require a fresh setup.

Upgrade runners before clients: a runner refuses request fields it doesn't
know, so a newer client's runs fail against an older runner.

Download, check and unpack the new release on the laptop and copy its two
binaries to the host, as in steps 1 to 3, with the new version in place of
`vX.Y.Z`, so it gets a directory of its own. Then run the new copy without flags:

```sh
sudo ~/allmyram-install/allmyram-warden install
```

The installer takes `allmyram` and its payload from beside the binary that
runs, so `/usr/local/bin/allmyram-warden` would reinstall the old version.
It keeps the runner's identity, trust settings and configuration, and
restarts only the units whose files changed: when nothing changed it prints
`nothing changed: no unit restarted`. On a host that is also a
[sink](collect-telemetry-with-a-sink.md), it restarts the sink too, and says
so, since both run `/usr/local/bin/allmyram`. Once the units run on the new
version, install removes the older versions under `/var/lib/allmyram/bin`,
except one that a running job's shim still uses; a later install removes
that one.

Then check, on the host, that the installed binaries are the new version.
Their first lines are `allmyram-warden vX.Y.Z` and `allmyram vX.Y.Z`:

```sh
allmyram-warden --version
allmyram --version
```

## Rejoin a runner

Pass `--join` again, with a fresh `allmyram invite`. `--join` is never
remembered. Rejoin after `allmyram init --new-owner`, or to move a runner to
a new owner key. A rejoin replaces `trust.json`.

## Remove a runner

1. On the laptop: `allmyram remove smaug`. The runner keeps admitting the
   laptop's key until you uninstall it.
2. On the host:

    ```sh
    sudo /usr/local/bin/allmyram-warden uninstall
    ```

    It stops the runner, removes the jobs' pods, stops the units and removes
    their files, deletes the nft tables and the bridge, removes allmyram's
    containerd, its binaries and its SELinux labels. It keeps
    `/etc/allmyram`, the rest of `/var/lib/allmyram`, a `--data-dir`
    directory and the users, so a
    later `sudo ~/allmyram-install/allmyram-warden install`, with the flags
    you first installed with (`--name` among them), needs no new join, as
    long as the laptop still lists the runner. After `allmyram remove`, add
    it back with `--join` and a fresh invite.

    On a host that also holds the sink, add `--role runner` to remove only
    the runner, and pass `--role runner` to the later install too.

    Once no role is left, uninstall removes
    `/usr/local/bin/allmyram-warden` too, so keep the copy in
    `~/allmyram-install` for a reinstall or a purge. Run from that copy, a
    second uninstall says `nothing installed`, with a pointer to `--purge`
    for what an interrupted install left, and exits 0.

3. To remove the settings, keys, data and users too, run
   `sudo ~/allmyram-install/allmyram-warden uninstall --purge`, either
   instead of the uninstall above or after it. The host then needs a new
   join. After a complete uninstall, `--purge` still removes what the
   uninstall kept.

    Without `--role`, `--purge` removes every role on the host. On a host
    that also holds the sink, that stops the sink and deletes what it has
    stored. To purge the runner and keep the sink, run
    `sudo ~/allmyram-install/allmyram-warden uninstall --role runner --purge`.

Uninstall leaves the host's own containerd, Docker and Podman alone. It
does not remove the empty directory `/run/containerd/s`, which systemd makes
at the first start of allmyram's containerd; it goes at the next reboot.

If the host ran the spike scripts under `spike/`, remove what they left by
hand before the first install: their sudo rule, bridges, CNI configs,
cgroup, runsc debug wrapper and nerdctl.
