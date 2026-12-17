# Copyright 2026 Gavin Carothers
# SPDX-License-Identifier: Apache-2.0

"""Exercise the offline Ethernet sink with real Unix datagrams."""

import socket
import subprocess
import sys
import tempfile
from pathlib import Path
import unittest

from offline import discard


class OfflineTests(unittest.TestCase):
    def test_frames_are_counted_without_reply(self):
        nic, sink = socket.socketpair(type=socket.SOCK_DGRAM)
        with nic, sink:
            nic.settimeout(1)
            sink.settimeout(0.01)
            nic.send(bytes(64))
            nic.send(bytes(1500))
            self.assertEqual(discard(sink), 2)
            self.assertEqual(discard(sink), 0)
            nic.setblocking(False)
            with self.assertRaises(BlockingIOError):
                nic.recv(2048)

    def test_rejects_unsafe_provisioning(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            for name in ("Xcode.tar", "xcodegen"):
                (root / name).touch()

            def refused(vm, diagnostic):
                result = subprocess.run(
                    [sys.executable, str(Path(__file__).with_name("offline.py")),
                     vm, "--tools", directory],
                    env={"PATH": ""}, capture_output=True, text=True, timeout=10)
                self.assertEqual(result.returncode, 2, result.stderr)
                self.assertIn(diagnostic, result.stderr)
                self.assertEqual(result.stdout, "")

            refused("job", "VM named base")
            (root / "extra").touch()
            refused("base", "regular files")
            (root / "extra").unlink()
            (root / "xcodegen").unlink()
            (root / "xcodegen").symlink_to(root / "Xcode.tar")
            refused("base", "regular files")
