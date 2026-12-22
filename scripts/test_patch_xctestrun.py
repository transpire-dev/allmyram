# Copyright 2026 Gavin Carothers
# SPDX-License-Identifier: Apache-2.0
"""Unit tests for app/macos/UITests/patch-xctestrun.py."""

from __future__ import annotations

import contextlib
import importlib.util
import io
import os
import plistlib
import tempfile
import unittest
from pathlib import Path
from unittest import mock

PATCH_SCRIPT = Path(__file__).resolve().parent.parent / "app" / "macos" / "UITests" / "patch-xctestrun.py"


def load_patch_module():
    spec = importlib.util.spec_from_file_location("patch_xctestrun", PATCH_SCRIPT)
    assert spec and spec.loader
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


class PatchXctestrunTests(unittest.TestCase):
    def setUp(self) -> None:
        self.mod = load_patch_module()

    def test_v1_plist_injects_test_runner_vars(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            src = Path(td) / "in.xctestrun"
            dst = Path(td) / "out.xctestrun"
            plist = {
                "__xctestrun_metadata__": {"FormatVersion": 1},
                "HoardE2ETests": {
                    "TestHostPath": "__TESTROOT__/Debug/HoardE2ETests-Runner.app",
                    "EnvironmentVariables": {"EXISTING": "keep"},
                },
            }
            with src.open("wb") as f:
                plistlib.dump(plist, f)

            env = {
                "TEST_RUNNER_HOARD_E2E_ALLMYRAM": "/tmp/allmyram",
                "TEST_RUNNER_HOARD_SCREENSHOT_SHOTS": "runs,hoard",
                "TEST_RUNNER_": "ignored",
                "UNRELATED": "nope",
            }
            with mock.patch.dict(os.environ, env, clear=True):
                rc = self.mod.main(["--in", str(src), "--out", str(dst)])
            self.assertEqual(rc, 0)
            with dst.open("rb") as f:
                out = plistlib.load(f)
            got = out["HoardE2ETests"]["EnvironmentVariables"]
            self.assertEqual(got["EXISTING"], "keep")
            self.assertEqual(got["HOARD_E2E_ALLMYRAM"], "/tmp/allmyram")
            self.assertEqual(got["HOARD_SCREENSHOT_SHOTS"], "runs,hoard")
            self.assertNotIn("", got)
            self.assertNotIn("UNRELATED", got)

    def test_v2_plist_injects_into_test_configurations(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            src = Path(td) / "in.xctestrun"
            dst = Path(td) / "out.xctestrun"
            plist = {
                "__xctestrun_metadata__": {"FormatVersion": 2},
                "TestConfigurations": [
                    {
                        "Name": "Default",
                        "TestTargets": [
                            {"BlueprintName": "HoardE2ETests"},
                        ],
                    }
                ],
            }
            with src.open("wb") as f:
                plistlib.dump(plist, f)

            with mock.patch.dict(os.environ, {"TEST_RUNNER_HOARD_E2E_ROOT": "/tmp/r"}, clear=True):
                rc = self.mod.main(["--in", str(src), "--out", str(dst)])
            self.assertEqual(rc, 0)
            with dst.open("rb") as f:
                out = plistlib.load(f)
            got = out["TestConfigurations"][0]["TestTargets"][0]["EnvironmentVariables"]
            self.assertEqual(got, {"HOARD_E2E_ROOT": "/tmp/r"})

    def test_fails_when_no_targets_found(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            src = Path(td) / "empty.xctestrun"
            dst = Path(td) / "out.xctestrun"
            with src.open("wb") as f:
                plistlib.dump({"__xctestrun_metadata__": {"FormatVersion": 1}}, f)
            buf = io.StringIO()
            with contextlib.redirect_stderr(buf):
                rc = self.mod.main(["--in", str(src), "--out", str(dst)])
            self.assertEqual(rc, 1)
            self.assertIn("no test targets found", buf.getvalue())

    def test_fails_cleanly_on_malformed_plist(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            src = Path(td) / "bad.xctestrun"
            dst = Path(td) / "out.xctestrun"
            src.write_text("<<<not a plist", encoding="utf-8")
            buf = io.StringIO()
            with contextlib.redirect_stderr(buf):
                rc = self.mod.main(["--in", str(src), "--out", str(dst)])
            self.assertEqual(rc, 1)
            self.assertIn("cannot read", buf.getvalue())


if __name__ == "__main__":
    unittest.main()
