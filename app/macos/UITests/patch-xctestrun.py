#!/usr/bin/env python3
# Copyright 2026 Gavin Carothers
# SPDX-License-Identifier: Apache-2.0
"""Copy an Xcode .xctestrun plist with TEST_RUNNER_* env vars injected.

`xcodebuild test-without-building -xctestrun` does not reliably forward
`TEST_RUNNER_*` process environment variables across all Xcode versions.
This helper copies an `.xctestrun` file (formatVersion 1 or 2) and writes
every `TEST_RUNNER_<NAME>` environment variable into each target's
`EnvironmentVariables` dictionary as `<NAME>`.
"""

from __future__ import annotations

import argparse
import os
import plistlib
import sys
import xml.parsers.expat
from pathlib import Path

PREFIX = "TEST_RUNNER_"


def collect_runner_env(environ: dict[str, str]) -> dict[str, str]:
    return {
        key[len(PREFIX) :]: value
        for key, value in environ.items()
        if key.startswith(PREFIX) and len(key) > len(PREFIX)
    }


def inject_env(plist: dict, injected: dict[str, str]) -> int:
    """Inject key/value pairs into every test target's EnvironmentVariables.

    Returns the number of targets updated.
    """
    updated = 0
    if "TestConfigurations" in plist and isinstance(plist["TestConfigurations"], list):
        for cfg in plist["TestConfigurations"]:
            if not isinstance(cfg, dict):
                continue
            for target in cfg.get("TestTargets", []):
                if not isinstance(target, dict):
                    continue
                env = target.setdefault("EnvironmentVariables", {})
                env.update(injected)
                updated += 1
        return updated

    for key, val in plist.items():
        if key == "__xctestrun_metadata__" or not isinstance(val, dict):
            continue
        if "TestBundlePath" in val or "TestHostPath" in val or "EnvironmentVariables" in val:
            env = val.setdefault("EnvironmentVariables", {})
            env.update(injected)
            updated += 1
    return updated


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(
        description="Copy an .xctestrun plist with TEST_RUNNER_* env vars injected."
    )
    parser.add_argument("--in", dest="src", required=True, help="Source .xctestrun plist")
    parser.add_argument("--out", dest="dst", required=True, help="Destination .xctestrun plist")
    args = parser.parse_args(argv)

    src = Path(args.src)
    dst = Path(args.dst)
    try:
        with src.open("rb") as f:
            data = plistlib.load(f)
    except (OSError, plistlib.InvalidFileException, xml.parsers.expat.ExpatError) as e:
        print(f"patch-xctestrun.py: cannot read {src}: {e}", file=sys.stderr)
        return 1

    injected = collect_runner_env(dict(os.environ))
    updated = inject_env(data, injected)
    if updated == 0:
        print(f"patch-xctestrun.py: no test targets found in {src}", file=sys.stderr)
        return 1

    try:
        with dst.open("wb") as f:
            plistlib.dump(data, f, fmt=plistlib.FMT_XML)
    except OSError as e:
        print(f"patch-xctestrun.py: cannot write {dst}: {e}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
