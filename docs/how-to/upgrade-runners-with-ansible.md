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

- A checkout of allmyram on the laptop, with Go and [`just`](https://just.systems)
  installed, and [`uv`](https://docs.astral.sh/uv/). The recipes run
  `ansible-core` through `uvx`, pinned to one minor release, so there is
  nothing to install.
- Each host is a runner you installed already, reachable by ssh with a key.
- `ansible-core` needs a Python 3.9 or newer on each host. Debian ships one;
  on a Mac, `/usr/bin/python3` (from the Command Line Tools) is enough.
- On a Linux host, `sudo` must let you run `allmyram-warden` from the staging
  directory without a password. The playbook does not use Ansible's `become`,
  which runs its modules through `sudo sh -c`; it runs
  `sudo -n STAGING_DIR/allmyram-warden install` and nothing else as root.
  A sudoers line for that is
  `you ALL = (root) NOPASSWD: /home/you/allmyram-plan/allmyram-warden`.

## Write the inventory

The inventory names your machines, so it stays out of the repository. Copy
`ansible/inventory.example.yml` to `~/.config/allmyram-ansible/inventory.yml`
and put your hosts in. To keep it elsewhere, set `ANSIBLE_INVENTORY` to its
path. Each host needs:

- `allmyram_os`: `linux` or `darwin`.
- `staging_dir`: where the upgrade puts the binaries on the host. On Linux it
  is the directory in your sudo rule.
- `ansible_python_interpreter`, and any ssh options (`ansible_host`,
  `ansible_ssh_common_args`).

The host name you give a recipe is the inventory name.

## Upgrade

```sh
just upgrade-runner smaug
```

The recipe builds for the host's `allmyram_os` (`just build-linux` or `just
build-darwin`), then the playbook:

1. copies the binaries to `staging_dir`;
2. keeps the installed binaries in `staging_dir/previous`, when they differ
   from the new ones, so a repeat run never overwrites the rollback copy with
   the new build;
3. runs the installer: `sudo -n STAGING/allmyram-warden install` on Linux,
   `STAGING/allmyram install` on a Mac. On a Mac the installer always
   restarts the runner, so the playbook runs it only when the installed
   version differs from the new one;
4. fails unless the installed `allmyram` (and `allmyram-warden`) report the
   new version and the installer printed `egress self-check: passed`.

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
