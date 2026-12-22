#!/usr/bin/env python3
# Copyright 2026 Gavin Carothers
# SPDX-License-Identifier: Apache-2.0

"""Check reachability and installed allmyram versions across development runners.

Reads the runner list and SSH settings from development-ansible/hoard_inventory.py
(inheriting ALLMYRAM_CONFIG, ALLMYRAM_DEVELOPMENT_HOSTS, and TAILSCALE) and probes
all configured hosts concurrently over SSH.
"""

from __future__ import annotations

import argparse
import concurrent.futures
import json
import shlex
import subprocess
import sys
from dataclasses import asdict, dataclass
from pathlib import Path
from typing import Callable

REPO_ROOT = Path(__file__).resolve().parent.parent
INVENTORY_SCRIPT = REPO_ROOT / "development-ansible" / "hoard_inventory.py"

RunnerFn = Callable[[list[str], int], subprocess.CompletedProcess[str]]


@dataclass(frozen=True)
class HostStatus:
    name: str
    os: str
    reachable: bool
    allmyram_version: str
    warden_version: str
    detail: str = ""


def load_inventory(quiet: bool = False) -> dict[str, dict]:
    proc = subprocess.run(
        [sys.executable, str(INVENTORY_SCRIPT), "--list"],
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
    )
    if proc.returncode != 0:
        msg = proc.stderr.strip() or proc.stdout.strip() or f"exit {proc.returncode}"
        raise RuntimeError(f"hoard_inventory failed: {msg}")
    if not quiet and proc.stderr.strip():
        print(proc.stderr.strip(), file=sys.stderr)
    data = json.loads(proc.stdout)
    return data.get("_meta", {}).get("hostvars", {})


def local_head_sha() -> str:
    proc = subprocess.run(
        ["git", "rev-parse", "--short", "HEAD"],
        cwd=REPO_ROOT,
        stdout=subprocess.PIPE,
        stderr=subprocess.DEVNULL,
        text=True,
    )
    return proc.stdout.strip() if proc.returncode == 0 else "unknown"


def remote_version_script(os_name: str, bin_dir: str | None = None) -> str:
    """Build the remote bash script that reads installed runner binary versions.

    Matches development-ansible/install-staged.yml: uses `/usr/local/bin` on
    Linux and `$HOME/Library/Application Support/allmyram/bin` on macOS, trying
    `--version` first (v0.1.3+) and falling back to `version` (v0.1.2). Exits
    non-zero when a binary is missing or fails instead of reporting stderr text
    as a version.
    """
    ask = (
        'ask() { '
        'local b="$1" v; '
        'if ! v=$("$b" --version 2>/dev/null || "$b" version 2>/dev/null); then '
        'echo "cannot read version of $b" >&2; return 1; '
        'fi; '
        'printf "%s" "${v%%$\'\\n\'*}"; '
        '}; '
    )
    if os_name == "linux":
        cli = f"{shlex.quote(bin_dir)}/allmyram" if bin_dir is not None else "/usr/local/bin/allmyram"
        warden = f"{shlex.quote(bin_dir)}/allmyram-warden" if bin_dir is not None else "/usr/local/bin/allmyram-warden"
        return (
            f"set -euo pipefail; {ask}"
            f'cli=$(ask {cli}); '
            f'warden=$(ask {warden}); '
            'printf "CLI=%s\\nWARDEN=%s\\n" "$cli" "$warden"'
        )
    cli = (
        f"{shlex.quote(bin_dir)}/allmyram"
        if bin_dir is not None
        else '"$HOME/Library/Application Support/allmyram/bin/allmyram"'
    )
    return f'set -euo pipefail; {ask}cli=$(ask {cli}); printf "CLI=%s\\n" "$cli"'


def build_ssh_command(name: str, hostvars: dict, timeout: int = 5) -> list[str]:
    host = hostvars.get("ansible_host") or name
    os_name = hostvars.get("allmyram_os") or "unknown"
    extra = shlex.split(hostvars.get("ansible_ssh_common_args") or "")
    remote = f"bash -c {shlex.quote(remote_version_script(os_name))}"
    return [
        "ssh",
        "-o",
        "BatchMode=yes",
        "-o",
        f"ConnectTimeout={timeout}",
        *extra,
        host,
        remote,
    ]


def _default_runner(cmd: list[str], timeout: int) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        cmd,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
        timeout=timeout + 5,
    )


def probe_host(
    name: str,
    hostvars: dict,
    timeout: int = 5,
    runner: RunnerFn = _default_runner,
) -> HostStatus:
    os_name = hostvars.get("allmyram_os") or "unknown"
    cmd = build_ssh_command(name, hostvars, timeout=timeout)
    try:
        proc = runner(cmd, timeout)
    except subprocess.TimeoutExpired:
        return HostStatus(name, os_name, False, "-", "-", "ssh timed out")
    except OSError as exc:
        return HostStatus(name, os_name, False, "-", "-", str(exc))

    if proc.returncode != 0:
        detail = (proc.stderr.strip() or proc.stdout.strip() or f"ssh exit {proc.returncode}").splitlines()[-1]
        return HostStatus(name, os_name, False, "-", "-", detail)

    cli_ver = "-"
    warden_ver = "-"
    for line in proc.stdout.splitlines():
        if line.startswith("CLI="):
            cli_ver = line[len("CLI=") :].strip() or "-"
        elif line.startswith("WARDEN="):
            warden_ver = line[len("WARDEN=") :].strip() or "-"
    return HostStatus(name, os_name, True, cli_ver, warden_ver)


def probe_all(
    hostvars: dict[str, dict],
    timeout: int = 5,
    runner: RunnerFn = _default_runner,
) -> list[HostStatus]:
    names = sorted(hostvars)
    if not names:
        return []
    results: dict[str, HostStatus] = {}
    with concurrent.futures.ThreadPoolExecutor(max_workers=min(8, len(names))) as pool:
        futs = {
            pool.submit(probe_host, name, hostvars[name], timeout, runner): name
            for name in names
        }
        for fut in concurrent.futures.as_completed(futs):
            name = futs[fut]
            results[name] = fut.result()
    return [results[name] for name in names]


def format_table(statuses: list[HostStatus], local_head: str) -> str:
    headers = ("RUNNER", "OS", "STATE", "ALLMYRAM", "WARDEN")
    rows: list[tuple[str, str, str, str, str]] = []
    for st in statuses:
        if st.reachable:
            rows.append((st.name, st.os, "ok", st.allmyram_version, st.warden_version))
        else:
            state = f"unreachable ({st.detail})" if st.detail else "unreachable"
            rows.append((st.name, st.os, state, "-", "-"))

    all_rows = [headers, *rows]
    widths = [max(len(r[col]) for r in all_rows) for col in range(len(headers))]
    lines = ["  ".join(h.ljust(widths[i]) for i, h in enumerate(headers)).rstrip()]
    for r in rows:
        lines.append("  ".join(r[i].ljust(widths[i]) for i in range(len(headers))).rstrip())
    lines.append(f"\nlocal HEAD: {local_head}")
    return "\n".join(lines)


def run_cli(
    argv: list[str] | None = None,
    *,
    inventory_loader: Callable[[], dict[str, dict]] | None = None,
    head_loader: Callable[[], str] = local_head_sha,
    runner: RunnerFn = _default_runner,
) -> int:
    parser = argparse.ArgumentParser(
        description=__doc__,
        formatter_class=argparse.RawDescriptionHelpFormatter,
    )
    parser.add_argument("--host", help="check only this runner name from the inventory")
    parser.add_argument("--json", action="store_true", help="emit JSON output")
    parser.add_argument("--strict", action="store_true", help="exit 1 if any runner is unreachable")
    parser.add_argument("--timeout", type=int, default=5, help="SSH connect timeout in seconds (default: 5)")
    parser.add_argument("--quiet", action="store_true", help="suppress hoard_inventory warnings on stderr")
    args = parser.parse_args(argv)

    try:
        hostvars = inventory_loader() if inventory_loader is not None else load_inventory(quiet=args.quiet)
    except RuntimeError as exc:
        print(f"fleet-status: {exc}", file=sys.stderr)
        return 1

    if args.host:
        if args.host not in hostvars:
            known = ", ".join(sorted(hostvars)) or "(none)"
            print(f"fleet-status: unknown runner {args.host!r}; configured development runners: {known}", file=sys.stderr)
            return 2
        hostvars = {args.host: hostvars[args.host]}
    elif not hostvars and not args.quiet:
        print(
            "fleet-status: no runners matched (check ALLMYRAM_CONFIG, ALLMYRAM_DEVELOPMENT_HOSTS, and TAILSCALE)",
            file=sys.stderr,
        )

    statuses = probe_all(hostvars, timeout=args.timeout, runner=runner)
    head = head_loader()

    if args.json:
        print(json.dumps({"local_head": head, "hosts": [asdict(s) for s in statuses]}, indent=2))
    else:
        print(format_table(statuses, local_head=head))

    if args.strict and any(not s.reachable for s in statuses):
        return 1
    return 0


def main(argv: list[str] | None = None) -> int:
    return run_cli(argv)


if __name__ == "__main__":
    raise SystemExit(main())
