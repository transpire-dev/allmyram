# Copyright 2026 Gavin Carothers
# SPDX-License-Identifier: Apache-2.0

import io
import json
import stat
import subprocess
import sys
import tempfile
import unittest
from contextlib import redirect_stderr, redirect_stdout
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import fleet_status


def _write_exec(path: Path, body: str) -> None:
    path.write_text(body, encoding="utf-8")
    path.chmod(0o755)


class TestFleetStatus(unittest.TestCase):
    def test_build_ssh_command_honors_hostvars_and_runner_binary_paths(self):
        cmd = fleet_status.build_ssh_command(
            "alpha",
            {
                "ansible_host": "alpha.tailnet.ts.net",
                "allmyram_os": "linux",
                "ansible_ssh_common_args": "-o HostKeyAlias=alpha",
            },
        )
        self.assertEqual(cmd[0], "ssh")
        self.assertIn("-o", cmd)
        self.assertIn("BatchMode=yes", cmd)
        self.assertIn("ConnectTimeout=5", cmd)
        self.assertIn("HostKeyAlias=alpha", cmd)
        self.assertIn("alpha.tailnet.ts.net", cmd)
        self.assertIn("/usr/local/bin/allmyram", cmd[-1])
        self.assertIn("/usr/local/bin/allmyram-warden", cmd[-1])
        self.assertIn("--version", cmd[-1])

        mac_cmd = fleet_status.build_ssh_command(
            "mini",
            {
                "ansible_host": "mini.tailnet.ts.net",
                "allmyram_os": "darwin",
            },
        )
        self.assertIn("Library/Application Support/allmyram/bin/allmyram", mac_cmd[-1])
        self.assertNotIn("allmyram-warden", mac_cmd[-1])

    def test_remote_script_executes_version_fallback_and_propagates_errors(self):
        with tempfile.TemporaryDirectory() as tmp:
            bindir = Path(tmp) / "bin"
            bindir.mkdir()

            # Modern v0.1.3+ binaries: accept --version, reject `version` with exit 2.
            _write_exec(
                bindir / "allmyram",
                '#!/bin/sh\n[ "${1:-}" = "--version" ] && { echo "allmyram v0.1.5"; exit 0; }\necho "unknown command" >&2; exit 2\n',
            )
            _write_exec(
                bindir / "allmyram-warden",
                '#!/bin/sh\n[ "${1:-}" = "--version" ] && { echo "allmyram-warden v0.1.5"; exit 0; }\necho "unknown command" >&2; exit 2\n',
            )
            script = fleet_status.remote_version_script("linux", bin_dir=str(bindir))
            proc = subprocess.run(["bash", "-c", script], stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
            self.assertEqual(proc.returncode, 0, msg=proc.stderr)
            self.assertIn("CLI=allmyram v0.1.5", proc.stdout)
            self.assertIn("WARDEN=allmyram-warden v0.1.5", proc.stdout)

            # Legacy v0.1.2 binary: rejects --version, accepts `version`.
            _write_exec(
                bindir / "allmyram",
                '#!/bin/sh\n[ "${1:-}" = "version" ] && { echo "allmyram v0.1.2"; exit 0; }\nexit 2\n',
            )
            script_mac = fleet_status.remote_version_script("darwin", bin_dir=str(bindir))
            proc_leg = subprocess.run(["bash", "-c", script_mac], stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
            self.assertEqual(proc_leg.returncode, 0, msg=proc_leg.stderr)
            self.assertIn("CLI=allmyram v0.1.2", proc_leg.stdout)

            # Missing binary must exit non-zero (never report ok with stderr text).
            (bindir / "allmyram").unlink()
            proc_miss = subprocess.run(["bash", "-c", script_mac], stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
            self.assertNotEqual(proc_miss.returncode, 0)

            # Broken binary exiting non-zero on both --version and version must exit non-zero.
            _write_exec(bindir / "allmyram", '#!/bin/sh\necho "broken" >&2\nexit 2\n')
            proc_fail = subprocess.run(["bash", "-c", script_mac], stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
            self.assertNotEqual(proc_fail.returncode, 0)

    def test_probe_host_parses_linux_and_darwin_outputs(self):
        def fake_linux(cmd, timeout):
            return subprocess.CompletedProcess(
                cmd,
                0,
                stdout="CLI=allmyram v0.1.4-201-gb0b35f09\nWARDEN=allmyram-warden v0.1.4-201-gb0b35f09\n",
                stderr="",
            )

        st = fleet_status.probe_host(
            "alpha",
            {"ansible_host": "alpha.ts.net", "allmyram_os": "linux"},
            runner=fake_linux,
        )
        self.assertTrue(st.reachable)
        self.assertEqual(st.os, "linux")
        self.assertEqual(st.allmyram_version, "allmyram v0.1.4-201-gb0b35f09")
        self.assertEqual(st.warden_version, "allmyram-warden v0.1.4-201-gb0b35f09")

        def fake_darwin(cmd, timeout):
            return subprocess.CompletedProcess(
                cmd,
                0,
                stdout="CLI=allmyram v0.1.4-201-gb0b35f09\n",
                stderr="",
            )

        st_mac = fleet_status.probe_host(
            "mini",
            {"ansible_host": "mini.ts.net", "allmyram_os": "darwin"},
            runner=fake_darwin,
        )
        self.assertTrue(st_mac.reachable)
        self.assertEqual(st_mac.warden_version, "-")

    def test_unreachable_host_does_not_abort_fleet_and_strict_exit_code(self):
        hostvars = {
            "alpha": {"ansible_host": "alpha.ts.net", "allmyram_os": "linux"},
            "bravo": {"ansible_host": "bravo.ts.net", "allmyram_os": "linux"},
        }

        def runner(cmd, timeout):
            if "bravo.ts.net" in cmd:
                return subprocess.CompletedProcess(cmd, 255, stdout="", stderr="ssh: connect to host bravo.ts.net: Operation timed out")
            return subprocess.CompletedProcess(
                cmd,
                0,
                stdout="CLI=allmyram v0.1.4-1-gabcdef01\nWARDEN=allmyram-warden v0.1.4-1-gabcdef01\n",
                stderr="",
            )

        statuses = fleet_status.probe_all(hostvars, runner=runner)
        self.assertEqual([s.name for s in statuses], ["alpha", "bravo"])
        self.assertTrue(statuses[0].reachable)
        self.assertFalse(statuses[1].reachable)
        self.assertIn("timed out", statuses[1].detail)

        table = fleet_status.format_table(statuses, local_head="abcdef01")
        self.assertIn("alpha", table)
        self.assertIn("bravo", table)
        self.assertIn("unreachable", table)
        self.assertIn("local HEAD: abcdef01", table)

        # CLI exits 0 normally, 1 with --strict.
        out = io.StringIO()
        with redirect_stdout(out):
            rc = fleet_status.run_cli(
                [],
                inventory_loader=lambda: hostvars,
                head_loader=lambda: "abcdef01",
                runner=runner,
            )
        self.assertEqual(rc, 0)
        self.assertIn("unreachable", out.getvalue())

        out2 = io.StringIO()
        with redirect_stdout(out2):
            rc_strict = fleet_status.run_cli(
                ["--strict"],
                inventory_loader=lambda: hostvars,
                head_loader=lambda: "abcdef01",
                runner=runner,
            )
        self.assertEqual(rc_strict, 1)

    def test_host_filter_and_json_output(self):
        hostvars = {
            "alpha": {"ansible_host": "alpha.ts.net", "allmyram_os": "linux"},
            "mini": {"ansible_host": "mini.ts.net", "allmyram_os": "darwin"},
        }

        def runner(cmd, timeout):
            return subprocess.CompletedProcess(cmd, 0, stdout="CLI=allmyram v0.1.4\n", stderr="")

        out = io.StringIO()
        with redirect_stdout(out):
            rc = fleet_status.run_cli(
                ["--host", "mini", "--json"],
                inventory_loader=lambda: hostvars,
                head_loader=lambda: "12345678",
                runner=runner,
            )
        self.assertEqual(rc, 0)
        payload = json.loads(out.getvalue())
        self.assertEqual(payload["local_head"], "12345678")
        self.assertEqual(len(payload["hosts"]), 1)
        self.assertEqual(payload["hosts"][0]["name"], "mini")

        err = io.StringIO()
        with redirect_stderr(err):
            rc_bad = fleet_status.run_cli(
                ["--host", "nope"],
                inventory_loader=lambda: hostvars,
                head_loader=lambda: "12345678",
                runner=runner,
            )
        self.assertEqual(rc_bad, 2)
        self.assertIn("nope", err.getvalue())

    def test_empty_inventory_prints_actionable_hint(self):
        out = io.StringIO()
        err = io.StringIO()
        with redirect_stdout(out), redirect_stderr(err):
            rc = fleet_status.run_cli(
                [],
                inventory_loader=lambda: {},
                head_loader=lambda: "12345678",
            )
        self.assertEqual(rc, 0)
        self.assertIn("TAILSCALE", err.getvalue())


if __name__ == "__main__":
    unittest.main()
