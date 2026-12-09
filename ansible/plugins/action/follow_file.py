# Copyright 2026 Gavin Carothers
# SPDX-License-Identifier: Apache-2.0

"""follow_file: show a file on the host as it grows, until another file appears.

Why it exists: Ansible's command module returns a command's output only when the command
ends, and ansible-core has no setting or module that shows it earlier. The test
playbook starts the test binary in the background (async, poll 0) with its output going
to a log file and its exit status written to a "done" file once it ends. This task reads
the log every `interval` seconds, over the same connection the other tasks use, and
prints what is new as it arrives. It needs only `tail`, `stat` and `slurp` on the host.

Arguments:
  path      the log file to follow (required)
  done      a file whose appearance ends the wait; its content is the exit status (required)
  interval  seconds between reads (default 1)
  timeout   seconds to wait for `done` before failing (default 3600)

Returns `exit_status` (not `rc`, which Ansible treats as a failed task when nonzero), the integer in `done`. The task itself fails only when the wait times out;
the playbook decides what a nonzero `exit_status` means.
"""

from __future__ import annotations

import base64
import time

from ansible.module_utils.common.text.converters import to_bytes, to_text
from ansible.plugins.action import ActionBase
from ansible.utils.display import Display

display = Display()


class ActionModule(ActionBase):
    def run(self, tmp=None, task_vars=None):
        result = super().run(tmp, task_vars)
        _, args = self.validate_argument_spec(
            argument_spec={
                "path": {"type": "path", "required": True},
                "done": {"type": "path", "required": True},
                "interval": {"type": "float", "default": 1.0},
                "timeout": {"type": "int", "default": 3600},
            }
        )

        def run_module(name, **module_args):
            return self._execute_module(module_name=name, module_args=module_args, task_vars=task_vars)

        offset = 0
        deadline = time.monotonic() + args["timeout"]
        while True:
            # Look for `done` before reading, so output written just before it is not missed.
            finished = run_module("ansible.legacy.stat", path=args["done"]).get("stat", {}).get("exists", False)
            read = run_module(
                "ansible.legacy.command",
                argv=["tail", "-c", "+%d" % (offset + 1), args["path"]],
                strip_empty_ends=False,
            )
            if read.get("failed") or read.get("rc", 0) != 0:
                # The log may not exist for a moment after the background task starts.
                if finished or not read.get("stderr", "").rstrip().endswith("No such file or directory"):
                    return {**result, "failed": True, "msg": "reading %s failed: %s" % (args["path"], read.get("msg") or read.get("stderr"))}
            else:
                chunk = to_bytes(read.get("stdout", ""), errors="surrogate_or_strict")
                if chunk:
                    display.display(to_text(chunk, errors="replace"), newline=False)
                    offset += len(chunk)
            if finished:
                break
            if time.monotonic() > deadline:
                return {**result, "failed": True, "msg": "%s did not appear within %d seconds" % (args["done"], args["timeout"])}
            time.sleep(args["interval"])

        status = run_module("ansible.legacy.slurp", src=args["done"])
        if "content" not in status:
            return {**result, "failed": True, "msg": "reading %s failed: %s" % (args["done"], status.get("msg"))}
        try:
            rc = int(base64.b64decode(status["content"]).decode().strip())
        except ValueError:
            return {**result, "failed": True, "msg": "%s does not hold an exit status" % args["done"]}
        return {**result, "changed": False, "exit_status": rc}
