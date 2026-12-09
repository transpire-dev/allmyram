# Copyright 2026 Gavin Carothers
# SPDX-License-Identifier: Apache-2.0

"""shell_words: split a string into words the way a POSIX shell would, and nothing more.

Why it exists: the test recipes take their ARGS as one string, and a test filter such as
-test.run '^(TestA|TestB)$' has to reach the test binary as one word. ansible-core's `split`
filter cuts on whitespace and ignores quotes. This filter honours single quotes, double
quotes and backslashes and does no expansion, globbing or redirection, so nothing in the
string is ever run as shell.
"""

from __future__ import annotations

import shlex


def shell_words(text):
    return shlex.split(text)


class FilterModule:
    def filters(self):
        return {"shell_words": shell_words}
