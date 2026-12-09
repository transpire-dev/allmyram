#!/usr/bin/env python3
# Copyright 2026 Gavin Carothers
# SPDX-License-Identifier: Apache-2.0

"""Ansible dynamic inventory: the runners in the allmyram client config, found on the tailnet.

A host is in the inventory when its name is a runner in the client config and the first label of a
Tailscale machine's DNS name. Tailscale supplies the address and OS; no other tailnet machine
appears. A runner Tailscale does not know is reported on stderr and left out; one it shows
offline stays in, noted on stderr. Sinks are left out.

Environment:
  ALLMYRAM_CONFIG                      the client config (default ~/.config/allmyram/client.json)
  ALLMYRAM_INVENTORY_OVERRIDES         JSON file {"runner name": {"variable": value}} of per-host
                                       variables (default ~/.config/allmyram-ansible/overrides.json); absent is fine
  TAILSCALE                            the tailscale CLI (default: tailscale on PATH, else the Mac app's)

Per host: ansible_host (Tailscale's DNS name), allmyram_os (linux or darwin), staging_dir (~ is the
ssh user's home), and ansible_ssh_common_args with HostKeyAlias set to the runner's name, so a
known_hosts entry made by `ssh NAME` applies.
"""

import json
import os
import shutil
import subprocess
import sys

MAC_APP_CLI = "/Applications/Tailscale.app/Contents/MacOS/Tailscale"
OS_NAMES = {"linux": "linux", "macOS": "darwin"}


def build_inventory(config, status, overrides, warn):
    machines = {}
    for m in [status.get("Self") or {}, *(status.get("Peer") or {}).values()]:
        label = m.get("DNSName", "").split(".")[0].lower()
        if label:
            machines[label] = m
    hostvars = {}
    for name in sorted(config.get("runners") or {}):
        m = machines.get(name.lower())
        if m is None:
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
                **overrides.get(name, {}),
            }
    return {"_meta": {"hostvars": hostvars}, "all": {"hosts": list(hostvars)}}


def tailscale_status():
    cli = os.environ.get("TAILSCALE") or shutil.which("tailscale") or MAC_APP_CLI
    return json.loads(subprocess.run([cli, "status", "--json"], check=True, stdout=subprocess.PIPE, text=True).stdout)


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
    overrides = load_json(os.environ.get("ALLMYRAM_INVENTORY_OVERRIDES", "~/.config/allmyram-ansible/overrides.json"), {})
    json.dump(build_inventory(config, tailscale_status(), overrides, lambda m: print(f"hoard_inventory: {m}", file=sys.stderr)), sys.stdout)


if __name__ == "__main__":
    main()
