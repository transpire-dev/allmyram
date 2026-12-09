# How to upgrade runners with Ansible

This upgrades a runner to a build of your checkout, and rolls it back, with
one command each. The playbooks do what the upgrade sections of [add a Linux
runner](add-a-linux-runner.md#upgrade-a-runner) and [add a Mac
runner](add-a-mac-runner.md#upgrade-a-mac-runner) do by hand: copy the new
binaries to the host, run the host's own installer with no flags, and check
the version. The installer keeps the flags of earlier installs (a runner's
`--gpu`, for instance), so nothing is repeated here. Use these recipes when
you upgrade the same hosts often; a first install still follows the two pages
above.

Upgrade runners before clients: a runner refuses request fields it doesn't
know. An upgrade restarts the runner, which ends the jobs running on it.

## Before you start

- A checkout of allmyram on the laptop, with Go, [`just`](https://just.systems),
  [`uv`](https://docs.astral.sh/uv/) and Python 3. The recipes run
  `ansible-core` through `uvx`, pinned to one minor release, so there is
  nothing else to install.
- Each host is a runner in your client config, on your tailnet, reachable by
  ssh with a key.
- `ansible-core` needs a Python 3.9 or newer on each host. Debian ships one;
  on a Mac, `/usr/bin/python3` (from the Command Line Tools) is enough.
- On a Linux host, `sudo` must let you run `allmyram-warden` from the staging
  directory without a password. The playbook does not use Ansible's `become`,
  which runs its modules through `sudo sh -c`; it runs
  `sudo -n STAGING_DIR/allmyram-warden install` and nothing else as root.
  A sudoers line for that is
  `you ALL = (root) NOPASSWD: /home/you/allmyram-install/allmyram-warden`.
  That grant is root-equivalent: you can write that file, and sudo runs it as
  root. Give it only to an account you trust with root. For a restricted
  account, upgrade by hand as [add a Linux runner](add-a-linux-runner.md#upgrade-a-runner) says.
- On a Mac, connect as the account that installed the runner, with a
  graphical session logged in: the installer restarts that account's
  LaunchAgent.
- The upgrade builds for Linux amd64 and macOS arm64 only. A Linux arm64 host
  needs `just build-linux-arm64` and the manual upgrade.

## Which hosts

The hosts are the runners in your allmyram client config, and nothing is
written down twice. `ansible/hoard_inventory.py` reads the runner names from
the client config and matches each against the first label of a machine's DNS
name in `tailscale status --json`. A runner found there becomes a host, with
Tailscale's DNS name as its address and its OS (`linux` or `darwin`). Other
machines on the tailnet never appear. A runner Tailscale doesn't know is
reported and left out; one it shows offline stays in, with a note, and the
recipe then fails when it can't reach it. Sinks are not included.

Point `ALLMYRAM_CONFIG` at the client config you use; the default is
`~/.config/allmyram/client.json`:

```sh
export ALLMYRAM_CONFIG=~/.config/allmyram-join/client.json
```

Each host gets these variables, which a JSON file can override per host:

- `staging_dir`: where the upgrade puts the binaries; `~/allmyram-install`,
  where `~` is the ssh user's home. On Linux it must be the directory your
  sudo rule names.
- `ansible_ssh_common_args`: `-o HostKeyAlias=NAME`, so the `known_hosts`
  entry that `ssh NAME` made applies.

Overrides go in `~/.config/allmyram-ansible/overrides.json`, or the file named
by `ALLMYRAM_INVENTORY_OVERRIDES`, outside the repository, keyed by runner
name. For a host whose sudo rule names another directory:

```json
{"smaug": {"staging_dir": "/home/you/allmyram-plan"}}
```

Ansible connects to Tailscale's DNS name, so ssh does not use a short-name
`Host smaug` stanza of your `~/.ssh/config`. A host that needs one (for its
user or key) takes `{"smaug": {"ansible_host": "smaug"}}` in the overrides.

The recipes' `HOST` is the runner's name and must name one host.

## Upgrade

```sh
just upgrade-runner smaug
```

The recipe builds for the host's `allmyram_os` (`just build-linux` or `just
build-darwin`), then the playbook:

1. copies the binaries to `staging_dir`;
2. keeps the installed binaries in `staging_dir/previous`, when they differ
   from the new ones, so repeating a finished upgrade never overwrites the
   rollback copy with the new build;
3. runs the installer: `sudo -n STAGING/allmyram-warden install` on Linux,
   `STAGING/allmyram install` on a Mac. On a Mac the installer always
   restarts the runner, so the playbook runs it only when the installed
   version differs from the new one;
4. fails unless the installed `allmyram` (and `allmyram-warden`) report the
   new version and the installer printed `egress self-check: passed`.

The playbook compares version strings, not file contents, so two builds with
the same version string (the same commit, both with uncommitted changes) count
as one. If an upgrade stops partway on a Linux host, copy the known-good pair out of
`staging_dir/previous` before you run it again, since a retry saves whatever is
installed then. A Mac whose installed version already equals the new one is
not touched, so the playbook cannot tell you that its runner is down; check the
LaunchAgent if an earlier restart failed.

The installer's output appears when it ends, which can take a few minutes,
because it waits for the self-check. Run it again and Ansible reports
`changed=0`; on Linux the installer says `nothing changed: no unit restarted`.

A Mac that sleeps can drop the ssh session mid-install; hold it awake with `caffeinate -i -t
900` on it first.

## Roll back

```sh
just rollback-runner smaug
```

This copies `staging_dir/previous` back over the staged binaries and installs
from there, with the same checks. It stops with a message when no upgrade has
kept a version on that host. A rollback does not keep the version it replaces;
`just upgrade-runner` puts the new build back.

The playbooks are in `ansible/`; `install-staged.yml` holds the steps both share.
