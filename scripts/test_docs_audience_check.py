# Copyright 2026 Gavin Carothers
# SPDX-License-Identifier: Apache-2.0
"""Tests of docs_audience_check.py. Run with `just test-docs-check`."""

import os
import tempfile
import unittest

import docs_audience_check as check


class LinksIntoDevelopment(unittest.TestCase):
    def found(self, page, text):
        return check.links_into_development(page, text)

    def test_a_link_up_and_across_is_caught(self):
        got = self.found("how-to/run-a-job.md", "one\nsee [it](../development/how-to/x.md).\n")
        self.assertEqual(got, [(2, "../development/how-to/x.md")])

    def test_a_link_from_the_home_page_is_caught(self):
        got = self.found("index.md", "[it](development/index.md)")
        self.assertEqual(got, [(1, "development/index.md")])

    def test_a_fragment_and_a_title_are_still_caught(self):
        got = self.found("reference/cli.md", '[a](../development/x.md#part) [b](../development/y.md "why")')
        self.assertEqual(got, [(1, "../development/x.md#part"), (1, "../development/y.md")])

    def test_a_reference_style_definition_is_caught(self):
        got = self.found("reference/cli.md", "[it]: ../development/x.md\n")
        self.assertEqual(got, [(1, "../development/x.md")])

    def test_a_link_elsewhere_is_left(self):
        text = "[a](run-a-job.md) [b](../experiments/01-transport.md) [c](https://example.org/development/x.md)"
        self.assertEqual(self.found("how-to/x.md", text), [])

    def test_code_is_left(self):
        text = "`[a](../development/x.md)`\n\n```sh\ncat [a](../development/x.md)\n```\n"
        self.assertEqual(self.found("how-to/x.md", text), [])

    def test_a_page_of_the_developing_half_may_link_within_it(self):
        self.assertEqual(self.found("development/how-to/a.md", "[b](../reference/b.md) [c](b.md)"), [])

    def test_an_archive_page_may_link_into_the_developing_half(self):
        self.assertEqual(self.found("acceptance/a.md", "[b](../development/how-to/b.md)"), [])


class NavPages(unittest.TestCase):
    def test_finds_pages_at_every_depth(self):
        config = {"project": {"nav": [
            {"Using": [{"Home": "index.md"}, {"How-to": [{"Run": "how-to/run.md"}]}]},
            {"Developing": ["development/index.md", {"Records": [{"Spikes": ["experiments/index.md"]}]}]},
        ]}}
        self.assertEqual(
            check.nav_pages(config),
            {"index.md", "how-to/run.md", "development/index.md", "experiments/index.md"},
        )

    def test_a_page_listed_twice_is_one_page(self):
        config = {"project": {"nav": [{"A": [{"P": "explanation/p.md"}]}, {"B": [{"P": "explanation/p.md"}]}]}}
        self.assertEqual(check.nav_pages(config), {"explanation/p.md"})


class Unlisted(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)
        for page in [
            "index.md",
            "how-to/run.md",
            "reference/cli.md",
            "explanation/why.md",
            "development/index.md",
            "development/how-to/release.md",
            "acceptance/old.md",
            "superpowers/specs/design.md",
            "experiments/01.md",
            "research/audit.md",
        ]:
            path = os.path.join(self.dir.name, page)
            os.makedirs(os.path.dirname(path), exist_ok=True)
            open(path, "w").close()

    def test_a_living_page_out_of_the_nav_is_reported(self):
        listed = {"index.md", "how-to/run.md", "reference/cli.md", "development/index.md"}
        self.assertEqual(
            check.unlisted(self.dir.name, listed),
            ["development/how-to/release.md", "explanation/why.md"],
        )

    def test_an_archive_page_is_never_reported(self):
        listed = {
            "index.md", "how-to/run.md", "reference/cli.md", "explanation/why.md",
            "development/index.md", "development/how-to/release.md",
        }
        self.assertEqual(check.unlisted(self.dir.name, listed), [])


class Main(unittest.TestCase):
    def test_reports_both_kinds_and_fails(self):
        with tempfile.TemporaryDirectory() as root:
            docs = os.path.join(root, "docs")
            os.makedirs(os.path.join(docs, "how-to"))
            os.makedirs(os.path.join(docs, "development"))
            with open(os.path.join(docs, "index.md"), "w") as f:
                f.write("[dev](development/index.md)\n")
            with open(os.path.join(docs, "how-to", "run.md"), "w") as f:
                f.write("fine\n")
            with open(os.path.join(docs, "development", "index.md"), "w") as f:
                f.write("[run](../how-to/run.md)\n")
            config = os.path.join(root, "zensical.toml")
            with open(config, "w") as f:
                f.write('[project]\nnav = [{ "Home" = "index.md" }, { "Dev" = ["development/index.md"] }]\n')
            lines = []
            code = check.main(["--docs", docs, "--config", config], lines.append)
        self.assertEqual(code, 1)
        self.assertEqual(lines, [
            "index.md:1: a using page links into the developing half: development/index.md",
            "how-to/run.md: not in the nav",
        ])

    def test_a_clean_tree_passes_in_silence(self):
        with tempfile.TemporaryDirectory() as root:
            docs = os.path.join(root, "docs")
            os.makedirs(docs)
            with open(os.path.join(docs, "index.md"), "w") as f:
                f.write("hello\n")
            config = os.path.join(root, "zensical.toml")
            with open(config, "w") as f:
                f.write('[project]\nnav = [{ "Home" = "index.md" }]\n')
            lines = []
            self.assertEqual(check.main(["--docs", docs, "--config", config], lines.append), 0)
            self.assertEqual(lines, [])


if __name__ == "__main__":
    unittest.main()
