#!/usr/bin/env python3
# Copyright 2026 Gavin Carothers
# SPDX-License-Identifier: Apache-2.0

"""Ansible dynamic inventory: the hoard's runners you develop on, found on the tailnet.

A host is in the inventory when its name is all three of: a runner in the client config, a key of
the development hosts file, and the first label of a Tailscale machine's DNS name. The client
config says what is in the hoard, the development hosts file says which of those may get builds
of a checkout, and Tailscale supplies the address and OS. No other runner and no other tailnet
machine appears. A development host that is not a runner, or that Tailscale does not know, is
reported on stderr and left out; one Tailscale shows offline stays in, noted on stderr. Sinks are
left out.

Environment:
  ALLMYRAM_CONFIG                      the client config (default ~/.config/allmyram/client.json)
  ALLMYRAM_DEVELOPMENT_HOSTS           JSON file {"runner name": {"variable": value}}: the runners to
                                       develop on, each with its per-host variables, {} for none
                                       (default ~/.config/allmyram-development-ansible/hosts.json)
  TAILSCALE                            the tailscale CLI: an executable, or a command line with
                                       arguments
                                       (default: tailscale on PATH, else the Mac app's)

Per host: ansible_host (Tailscale's DNS name), allmyram_os (linux or darwin), staging_dir (~ is the
ssh user's home), and ansible_ssh_common_args with HostKeyAlias set to the runner's name, so a
known_hosts entry made by `ssh NAME` applies.
"""

import json
import os
import shutil
import shlex
import subprocess
import sys

MAC_APP_CLI = "/Applications/Tailscale.app/Contents/MacOS/Tailscale"
OS_NAMES = {"linux": "linux", "macOS": "darwin"}


def build_inventory(config, status, development, warn):
    machines = {}
    for m in [status.get("Self") or {}, *(status.get("Peer") or {}).values()]:
        label = m.get("DNSName", "").split(".")[0].lower()
        if label:
            machines[label] = m
    hostvars = {}
    runners = config.get("runners") or {}
    for name in sorted(development):
        m = machines.get(name.lower())
        if name not in runners:
            warn(f"development host {name} is not a runner in the client config; left out of the inventory")
        elif m is None:
            warn(f"runner {name} is not on the tailnet; left out of the inventory")
        elif m.get("OS") not in OS_NAMES:
            warn(f"runner {name} reports OS {m.get('OS')!r}, not linux or macOS; left out of the inventory")
        else:
            if not m.get("Online"):
                warn(f"runner {name} is offline on the tailnet")
            hostvars[name] = {
                "ansible_host": m["DNSName"].rstrip("."),
                "allmyram_os": OS_NAMES[m["OS"]],
                "staging_dir": "~/allmyram-install",
                "ansible_ssh_common_args": f"-o HostKeyAlias={name}",
                **development[name],
            }
    return {"_meta": {"hostvars": hostvars}, "all": {"hosts": list(hostvars)}}


def tailscale_command(environ, which):
    """The command that prints `tailscale status --json`. TAILSCALE that names an executable
    is that executable, spaces and all. Anything else is split like a shell command line, so
    it can name a wrapper with arguments that picks one of several tailnets."""
    given = environ.get("TAILSCALE")
    if not given:
        cli = [which("tailscale") or MAC_APP_CLI]
    elif which(given):
        cli = [given]
    else:
        cli = shlex.split(given)
    return [*cli, "status", "--json"]


def tailscale_status():
    command = tailscale_command(os.environ, shutil.which)
    return json.loads(subprocess.run(command, check=True, stdout=subprocess.PIPE, text=True).stdout)


def load_json(path, default):
    try:
        with open(os.path.expanduser(path)) as f:
            return json.load(f)
    except FileNotFoundError:
        return default


def main():
    if "--list" not in sys.argv[1:]:
        print("{}")  # --host: --list already gave every host's variables in _meta
        return
    config = load_json(os.environ.get("ALLMYRAM_CONFIG", "~/.config/allmyram/client.json"), None)
    if config is None:
        sys.exit("hoard_inventory: no client config; set ALLMYRAM_CONFIG to the client.json you use")
    hosts_file = os.environ.get("ALLMYRAM_DEVELOPMENT_HOSTS", "~/.config/allmyram-development-ansible/hosts.json")
    development = load_json(hosts_file, None)
    if development is None:
        sys.exit(f"hoard_inventory: no development hosts file at {hosts_file}; write one naming the runners you develop on, like {{\"runner-name\": {{}}}}")
    json.dump(build_inventory(config, tailscale_status(), development, lambda m: print(f"hoard_inventory: {m}", file=sys.stderr)), sys.stdout)


if __name__ == "__main__":
    main()
