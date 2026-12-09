# Copyright 2026 Gavin Carothers
# SPDX-License-Identifier: Apache-2.0

"""Tests for hoard_inventory with a canned client config and `tailscale status --json`.
Run: python3 -m unittest discover -s ansible (just test-ansible)."""

import unittest

from hoard_inventory import build_inventory

# Only the fields the inventory reads; the config's keys and addresses are not needed.
CONFIG = {
    "runners": {"alpha": {}, "bravo": {}, "gone": {}, "sleeper": {}, "console": {}},
    "sinks": {"alpha-sink": {}},
}
STATUS = {
    "Self": {"HostName": "Laptop", "DNSName": "laptop.example.ts.net.", "OS": "macOS", "Online": True},
    "Peer": {
        "k1": {"HostName": "alpha", "DNSName": "alpha.example.ts.net.", "OS": "linux", "Online": True},
        # HostName is a display name on a Mac; the DNS name's first label is what matches.
        "k2": {"HostName": "Bravo’s Mac mini", "DNSName": "bravo.example.ts.net.", "OS": "macOS", "Online": True},
        "k3": {"HostName": "stranger", "DNSName": "stranger.example.ts.net.", "OS": "linux", "Online": True},
        "k4": {"HostName": "sleeper", "DNSName": "sleeper.example.ts.net.", "OS": "linux", "Online": False},
        "k5": {"HostName": "console", "DNSName": "console.example.ts.net.", "OS": "freebsd", "Online": True},
    },
}


class HoardInventory(unittest.TestCase):
    def build(self, overrides=None):
        warnings = []
        return build_inventory(CONFIG, STATUS, overrides or {}, warnings.append), warnings

    def test_runner_on_the_tailnet_gets_its_facts(self):
        inv, _ = self.build()
        self.assertEqual(
            inv["_meta"]["hostvars"]["bravo"],
            {
                "ansible_host": "bravo.example.ts.net",
                "allmyram_os": "darwin",
                "staging_dir": "~/allmyram-install",
                "ansible_ssh_common_args": "-o HostKeyAlias=bravo",
            },
        )
        self.assertEqual(inv["_meta"]["hostvars"]["alpha"]["allmyram_os"], "linux")

    def test_tailnet_machine_that_is_not_a_runner_never_appears(self):
        inv, _ = self.build()
        self.assertEqual(sorted(inv["all"]["hosts"]), ["alpha", "bravo", "sleeper"])
        self.assertNotIn("stranger", inv["_meta"]["hostvars"])
        self.assertNotIn("laptop", inv["_meta"]["hostvars"])

    def test_runner_missing_from_the_tailnet_is_left_out_and_reported(self):
        inv, warnings = self.build()
        self.assertNotIn("gone", inv["_meta"]["hostvars"])
        self.assertIn("runner gone is not on the tailnet; left out of the inventory", warnings)

    def test_offline_runner_stays_in_and_is_reported(self):
        inv, warnings = self.build()
        self.assertIn("sleeper", inv["_meta"]["hostvars"])
        self.assertIn("runner sleeper is offline on the tailnet", warnings)

    def test_runner_with_another_os_is_left_out_and_reported(self):
        inv, warnings = self.build()
        self.assertNotIn("console", inv["_meta"]["hostvars"])
        self.assertTrue(any("console" in w and "freebsd" in w for w in warnings))

    def test_sinks_are_left_out(self):
        inv, _ = self.build()
        self.assertNotIn("alpha-sink", inv["_meta"]["hostvars"])

    def test_overrides_replace_defaults(self):
        inv, _ = self.build({"alpha": {"staging_dir": "/srv/stage"}})
        self.assertEqual(inv["_meta"]["hostvars"]["alpha"]["staging_dir"], "/srv/stage")
        self.assertEqual(inv["_meta"]["hostvars"]["bravo"]["staging_dir"], "~/allmyram-install")


if __name__ == "__main__":
    unittest.main()
