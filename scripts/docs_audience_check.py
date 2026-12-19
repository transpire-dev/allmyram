# Copyright 2026 Gavin Carothers
# SPDX-License-Identifier: Apache-2.0
"""Keep the two halves of the documentation apart.

The site has a half for people using allmyram (docs/index.md, how-to/,
reference/, explanation/) and a half for people changing it
(docs/development/). `just docs-build` runs this before the site builds. It
fails when:

  - a page of the using half links to a page under development/. The other
    direction is fine, and so is a link to an archive record;
  - a living page is not in the nav of zensical.toml. Living pages are
    index.md and every page under how-to/, reference/, explanation/ and
    development/. Archive records (superpowers/, acceptance/, experiments/,
    research/) are listed by their own index pages instead.

Usage: docs_audience_check.py [--docs docs] [--config zensical.toml]

It prints one line per finding on stderr and exits 1, or prints nothing and
exits 0. Needs Python 3.11 or newer, for tomllib.
"""

import argparse
import os
import posixpath
import re
import sys
import tomllib

USING = ("how-to/", "reference/", "explanation/")
DEVELOPING = "development/"

# An inline link's or a reference definition's target, up to a space (which
# starts a title), a closing bracket or a fragment's end.
INLINE = re.compile(r"\]\(\s*<?([^)\s>]+)")
DEFINITION = re.compile(r"^\s{0,3}\[[^\]]+\]:\s*<?(\S+?)>?\s*(?:[\"'(].*)?$")
CODE_SPAN = re.compile(r"`[^`\n]*`")
FENCE = re.compile(r"^\s*(```|~~~)")


def is_using(page):
    return page == "index.md" or page.startswith(USING)


def is_living(page):
    return is_using(page) or page.startswith(DEVELOPING)


def links_into_development(page, text):
    """The (line number, target) of each link from a using page into the
    developing half. `page` is the page's path under the docs directory."""
    if not is_using(page):
        return []
    found = []
    fenced = False
    for number, line in enumerate(text.splitlines(), start=1):
        if FENCE.match(line):
            fenced = not fenced
            continue
        if fenced:
            continue
        line = CODE_SPAN.sub("", line)
        targets = INLINE.findall(line)
        definition = DEFINITION.match(line)
        if definition:
            targets.append(definition.group(1))
        for target in targets:
            if "://" in target or target.startswith(("#", "mailto:", "/")):
                continue
            path = target.split("#", 1)[0]
            resolved = posixpath.normpath(posixpath.join(posixpath.dirname(page), path))
            if resolved.startswith(DEVELOPING):
                found.append((number, target))
    return found


def nav_pages(config):
    """Every page the nav of a parsed zensical.toml lists, at any depth."""
    pages = set()

    def walk(entry):
        if isinstance(entry, str):
            pages.add(entry)
        elif isinstance(entry, list):
            for item in entry:
                walk(item)
        elif isinstance(entry, dict):
            for value in entry.values():
                walk(value)

    walk(config.get("project", {}).get("nav", []))
    return pages


def markdown_pages(docs_dir):
    pages = []
    for directory, _, files in os.walk(docs_dir):
        for name in files:
            if name.endswith(".md"):
                relative = os.path.relpath(os.path.join(directory, name), docs_dir)
                pages.append(relative.replace(os.sep, "/"))
    return sorted(pages)


def unlisted(docs_dir, listed):
    """The living pages under docs_dir that the nav does not list, sorted."""
    return [page for page in markdown_pages(docs_dir) if is_living(page) and page not in listed]


def main(argv, say):
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--docs", default="docs", help="the documentation directory (default: docs)")
    parser.add_argument("--config", default="zensical.toml", help="the site's settings (default: zensical.toml)")
    args = parser.parse_args(argv)

    with open(args.config, "rb") as f:
        listed = nav_pages(tomllib.load(f))

    findings = []
    for page in markdown_pages(args.docs):
        with open(os.path.join(args.docs, page), encoding="utf-8") as f:
            for number, target in links_into_development(page, f.read()):
                findings.append(f"{page}:{number}: a using page links into the developing half: {target}")
    findings.extend(f"{page}: not in the nav" for page in unlisted(args.docs, listed))

    for line in findings:
        say(line)
    return 1 if findings else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:], lambda line: print(line, file=sys.stderr)))
