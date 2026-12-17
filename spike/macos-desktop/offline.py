#!/usr/bin/env python3
# Copyright 2026 Gavin Carothers
# SPDX-License-Identifier: Apache-2.0

"""Boot a disposable Tart clone with its Ethernet frames going nowhere."""

import argparse
import socket
import subprocess
import sys


def discard(sink):
    """Bound each batch so even a busy NIC cannot hide VM termination."""
    for count in range(256):
        try:
            sink.recv(65536)
        except socket.timeout:
            return count
    return 256


def main():
    parser = argparse.ArgumentParser(description=__doc__,
        epilog="Use tart exec for guest commands and tart stop to end the run.")
    parser.add_argument("clone", help="existing local VM clone name")
    args = parser.parse_args()
    if args.clone.startswith("-") or "/" in args.clone:
        parser.error("expected a local clone name")
    nic, sink = socket.socketpair(type=socket.SOCK_DGRAM)
    with nic, sink:
        sink.settimeout(0.25)
        command = ["tart", "run", args.clone, "--no-graphics", "--no-clipboard",
                   "--no-audio", "--no-usb-accessories", f"--net-fd={nic.fileno()}"]
        with subprocess.Popen(command, pass_fds=(nic.fileno(),)) as vm:
            frames = 0
            while vm.poll() is None:
                frames += discard(sink)
            print(f"Discarded {frames} Ethernet frames", file=sys.stderr)
            return vm.returncode


if __name__ == "__main__":
    try:
        sys.exit(main())
    except OSError as error:
        sys.exit(f"Cannot run offline VM: {error}")
