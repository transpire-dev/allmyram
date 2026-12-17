# Copyright 2026 Gavin Carothers
# SPDX-License-Identifier: Apache-2.0

"""Exercise the offline Ethernet sink with real Unix datagrams."""

import socket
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
