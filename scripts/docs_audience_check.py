# Copyright 2026 Gavin Carothers
# SPDX-License-Identifier: Apache-2.0
"""Keep the two halves of the documentation apart.

The site has a half for people using allmyram (docs/index.md, how-to/,
reference/, explanation/) and a half for people changing it
(docs/development/). `just docs-build` runs this before the site builds. It
fails when:

  - a page of the using half links to a page under development/. The other
    direction is fine, and so is a link to an archive record;
  - a living page is not in its reader's group of the nav in zensical.toml.
    Living pages are index.md and every page under how-to/, reference/,
    explanation/ and development/. The using group is the top-level group
    that lists index.md; every using page must be in it, and no page under
    development/ may be. The developing group is the one that
    lists development/index.md, and every development page must be in it. A
    page for both readers is a using page listed in both. Archive records
    (superpowers/, acceptance/, experiments/, research/) are listed by their
    own index pages instead.

The archive (superpowers/, acceptance/, experiments/, research/) describes
allmyram on a past date, so it is kept out of the site's search, which has
no way to rank a page lower. The check also fails when:

  - an archive page does not start with exactly the front matter that sets
    `search.exclude: true`, as writing-the-docs.md gives it;
  - an archive record is not linked from superpowers/index.md or
    experiments/index.md, since without search that link is the way in.
    Index pages and implementation plans need no such link.

It reads each page's own Markdown: a link that a `--8<--` snippet brings in
from another file is not seen.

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
ARCHIVE = ("superpowers/", "acceptance/", "experiments/", "research/")
ARCHIVE_INDEXES = ("superpowers/index.md", "experiments/index.md")
OUT_OF_SEARCH = "---\nsearch:\n  exclude: true\n---\n"

# An inline link's target, which may sit on the line after `](`, and a
# reference definition's.
INLINE = re.compile(r"\]\(\s*<?([^)\s>]+)")
DEFINITION = re.compile(r"^ {0,3}\[[^\]\n]+\]:[ \t]*<?(\S+?)>?[ \t]*(?:[\"'(].*)?$", re.MULTILINE)
# At any indentation, since a fence inside a list item is indented with it.
FENCE = re.compile(r"^[ \t]*(`{3,}|~{3,})(.*)$")
# A code span or an HTML comment, whichever opens first, so neither's marks
# count inside the other. A span may wrap, but not past a blank line, and an
# escaped backtick opens none.
SPAN_OR_COMMENT = re.compile(r"<!--.*?-->|(?<![`\\])(`+)(?!`)(?:(?!\n[ \t]*\n).)+?(?<!`)\1(?!`)", re.DOTALL)


def without_code(text):
    """The text with fenced blocks, code spans and HTML comments blanked out,
    every line break kept, so offsets still give line numbers."""
    lines = []
    fence = None  # the opening marker of the fence we are inside
    for line in text.split("\n"):
        match = FENCE.match(line)
        if fence is None:
            if match and not (match.group(1)[0] == "`" and "`" in match.group(2)):
                fence = match.group(1)
                lines.append("")
            else:
                lines.append(line)
            continue
        closes = match and match.group(1)[0] == fence[0] and len(match.group(1)) >= len(fence) and not match.group(2).strip()
        if closes:
            fence = None
        lines.append("")
    blank = lambda m: re.sub(r"[^\n]", " ", m.group(0))
    return SPAN_OR_COMMENT.sub(blank, "\n".join(lines))


def is_using(page):
    return page == "index.md" or page.startswith(USING)


def is_living(page):
    return is_using(page) or page.startswith(DEVELOPING)


def links_into_development(page, text):
    """The (line number, target) of each link from a using page into the
    developing half. `page` is the page's path under the docs directory."""
    if not is_using(page):
        return []
    text = without_code(text)
    targets = [(m.start(1), m.group(1)) for m in INLINE.finditer(text)]
    targets += [(m.start(1), m.group(1)) for m in DEFINITION.finditer(text)]
    found = []
    for offset, target in sorted(targets):
        if "://" in target or target.startswith(("#", "mailto:", "//")):
            continue
        path = target.split("#", 1)[0]
        if path.startswith("/"):
            resolved = posixpath.normpath(path.lstrip("/"))
        else:
            resolved = posixpath.normpath(posixpath.join(posixpath.dirname(page), path))
        if resolved == DEVELOPING.rstrip("/") or resolved.startswith(DEVELOPING):
            found.append((text.count("\n", 0, offset) + 1, target))
    return found


def collect(entry, pages):
    if isinstance(entry, str):
        pages.add(entry)
    elif isinstance(entry, list):
        for item in entry:
            collect(item, pages)
    elif isinstance(entry, dict):
        for value in entry.values():
            collect(value, pages)
    return pages


def nav_groups(config):
    """(the pages of the using group, the pages of the developing group). They
    are the top-level nav entries that list index.md and development/index.md."""
    using, developing = set(), set()
    for entry in config.get("project", {}).get("nav", []):
        pages = collect(entry, set())
        if "index.md" in pages:
            using |= pages
        elif "development/index.md" in pages:
            developing |= pages
    return using, developing


def misplaced(docs_dir, using, developing):
    """One line for each living page that is not in its reader's group."""
    lines = []
    for page in markdown_pages(docs_dir):
        if is_using(page) and page not in using:
            lines.append(f"{page}: not in the using group of the nav")
        elif page.startswith(DEVELOPING) and page in using:
            lines.append(f"{page}: a developing page is in the using group of the nav")
        elif page.startswith(DEVELOPING) and page not in developing:
            lines.append(f"{page}: not in the developing group of the nav")
    return lines


def markdown_pages(docs_dir):
    pages = []
    for directory, _, files in os.walk(docs_dir):
        for name in files:
            if name.endswith(".md"):
                relative = os.path.relpath(os.path.join(directory, name), docs_dir)
                pages.append(relative.replace(os.sep, "/"))
    return sorted(pages)


def archive_findings(docs_dir):
    """One line for each archive page still in search, and for each archive
    record that neither archive index links to."""
    linked = set()
    for index in ARCHIVE_INDEXES:
        path = os.path.join(docs_dir, index)
        if not os.path.exists(path):
            continue
        with open(path, encoding="utf-8") as f:
            text = without_code(f.read())
        for match in INLINE.finditer(text):
            target = match.group(1).split("#", 1)[0]
            if "://" not in target and target:
                linked.add(posixpath.normpath(posixpath.join(posixpath.dirname(index), target)))
    lines = []
    for page in markdown_pages(docs_dir):
        if not page.startswith(ARCHIVE):
            continue
        with open(os.path.join(docs_dir, page), encoding="utf-8") as f:
            if not f.read().startswith(OUT_OF_SEARCH):
                lines.append(f"{page}: an archive page must start with front matter that sets search.exclude: true")
        record = page not in ARCHIVE_INDEXES and not page.startswith("superpowers/plans/")
        if record and page not in linked:
            lines.append(f"{page}: an archive record is not linked from superpowers/index.md or experiments/index.md")
    return lines


def main(argv, say):
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--docs", default="docs", help="the documentation directory (default: docs)")
    parser.add_argument("--config", default="zensical.toml", help="the site's settings (default: zensical.toml)")
    args = parser.parse_args(argv)

    if not os.path.isdir(args.docs):
        say(f"{args.docs}: no such documentation directory")
        return 1
    with open(args.config, "rb") as f:
        using, developing = nav_groups(tomllib.load(f))

    findings = []
    for page in markdown_pages(args.docs):
        with open(os.path.join(args.docs, page), encoding="utf-8") as f:
            for number, target in links_into_development(page, f.read()):
                findings.append(f"{page}:{number}: a using page links into the developing half: {target}")
    findings.extend(misplaced(args.docs, using, developing))
    findings.extend(archive_findings(args.docs))

    for line in findings:
        say(line)
    return 1 if findings else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:], lambda line: print(line, file=sys.stderr)))
