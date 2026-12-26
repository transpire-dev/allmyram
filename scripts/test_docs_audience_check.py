# Copyright 2026 Gavin Carothers
# SPDX-License-Identifier: Apache-2.0
"""Tests of docs_audience_check.py. Run with `just test-scripts`."""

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

    def test_a_tilde_line_inside_a_backtick_fence_does_not_end_it(self):
        text = "```md\n~~~\n[a](../development/x.md)\n```\n[b](../development/y.md)\n"
        self.assertEqual(self.found("how-to/x.md", text), [(5, "../development/y.md")])

    def test_a_double_backtick_span_is_left_and_a_link_beside_it_is_caught(self):
        text = "``[a](../development/x.md)`` and [b](../development/y.md)"
        self.assertEqual(self.found("how-to/x.md", text), [(1, "../development/y.md")])

    def test_a_target_on_the_next_line_is_caught(self):
        text = "see [the\nguide](\n  ../development/x.md)\n"
        self.assertEqual(self.found("how-to/x.md", text), [(3, "../development/x.md")])

    def test_a_link_from_the_site_root_is_caught(self):
        text = "[a](/development/x/) [b](/how-to/run/) [c](//example.org/development/)"
        self.assertEqual(self.found("how-to/x.md", text), [(1, "/development/x/")])

    def test_escaped_backticks_around_a_link_do_not_hide_it(self):
        text = "a literal \\` here [a](../development/x.md) and \\` there"
        self.assertEqual(self.found("how-to/x.md", text), [(1, "../development/x.md")])

    def test_a_code_span_does_not_run_on_into_the_next_paragraph(self):
        text = "a stray ` here\n\n[a](../development/x.md)\n\nand ` there"
        self.assertEqual(self.found("how-to/x.md", text), [(3, "../development/x.md")])

    def test_a_code_span_wrapped_within_a_paragraph_is_left(self):
        self.assertEqual(self.found("how-to/x.md", "`see\n[a](../development/x.md)`"), [])

    def test_a_fence_inside_a_list_item_is_left_and_a_link_after_it_is_caught(self):
        text = "1. item\n\n    ~~~md\n    [a](../development/x.md)\n    ~~~\n\n    [b](../development/y.md)\n"
        self.assertEqual(self.found("how-to/x.md", text), [(7, "../development/y.md")])

    def test_a_link_in_an_html_comment_is_left(self):
        self.assertEqual(self.found("how-to/x.md", "<!-- [a](../development/x.md)\n-->"), [])

    def test_a_page_of_the_developing_half_may_link_within_it(self):
        self.assertEqual(self.found("development/how-to/a.md", "[b](../reference/b.md) [c](b.md)"), [])

    def test_an_archive_page_may_link_into_the_developing_half(self):
        self.assertEqual(self.found("acceptance/a.md", "[b](../development/how-to/b.md)"), [])


class NavGroups(unittest.TestCase):
    def test_finds_pages_at_every_depth_and_splits_them_by_group(self):
        config = {"project": {"nav": [
            {"Using": [{"Home": "index.md"}, {"How-to": [{"Run": "how-to/run.md"}]}]},
            {"Developing": ["development/index.md", {"Records": [{"Spikes": ["experiments/index.md"]}]}]},
        ]}}
        self.assertEqual(
            check.nav_groups(config),
            ({"index.md", "how-to/run.md"}, {"development/index.md", "experiments/index.md"}),
        )

    def test_a_page_listed_in_both_groups_is_in_both(self):
        config = {"project": {"nav": [
            {"A": [{"Home": "index.md"}, {"P": "explanation/p.md"}]},
            {"B": ["development/index.md", {"P": "explanation/p.md"}]},
        ]}}
        self.assertEqual(
            check.nav_groups(config),
            ({"index.md", "explanation/p.md"}, {"development/index.md", "explanation/p.md"}),
        )

    def test_an_entry_outside_both_groups_is_in_neither(self):
        config = {"project": {"nav": [
            {"Using": ["index.md"]},
            {"Developing": ["development/index.md"]},
            {"Release": "development/how-to/release.md"},
        ]}}
        self.assertEqual(check.nav_groups(config), ({"index.md"}, {"development/index.md"}))


class Misplaced(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)
        for page in [
            "index.md",
            "how-to/run.md",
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

    def groups(self, using, developing):
        return check.nav_groups({"project": {"nav": [{"Using": using}, {"Developing": developing}]}})

    def test_each_page_in_its_group_passes_and_archive_pages_are_never_reported(self):
        using, others = self.groups(
            ["index.md", "how-to/run.md", "explanation/why.md"],
            ["development/index.md", "development/how-to/release.md"],
        )
        self.assertEqual(check.misplaced(self.dir.name, using, others), [])

    def test_a_shared_page_is_in_both_groups(self):
        using, others = self.groups(
            ["index.md", "how-to/run.md", "explanation/why.md"],
            ["development/index.md", "development/how-to/release.md", "explanation/why.md"],
        )
        self.assertEqual(check.misplaced(self.dir.name, using, others), [])

    def test_a_living_page_in_no_group_is_reported(self):
        using, others = self.groups(["index.md", "how-to/run.md"], ["development/index.md"])
        self.assertEqual(check.misplaced(self.dir.name, using, others), [
            "development/how-to/release.md: not in the developing group of the nav",
            "explanation/why.md: not in the using group of the nav",
        ])

    def test_a_developing_page_in_the_using_group_is_reported(self):
        using, others = self.groups(
            ["index.md", "how-to/run.md", "explanation/why.md", "development/how-to/release.md"],
            ["development/index.md"],
        )
        self.assertEqual(check.misplaced(self.dir.name, using, others), [
            "development/how-to/release.md: a developing page is in the using group of the nav",
        ])

    def test_a_using_page_only_in_the_developing_group_is_reported(self):
        using, others = self.groups(
            ["index.md", "how-to/run.md"],
            ["development/index.md", "development/how-to/release.md", "explanation/why.md"],
        )
        self.assertEqual(check.misplaced(self.dir.name, using, others), [
            "explanation/why.md: not in the using group of the nav",
        ])


class Archive(unittest.TestCase):
    OUT = "---\nsearch:\n  exclude: true\n---\n\n"

    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)

    def write(self, page, text):
        path = os.path.join(self.dir.name, page)
        os.makedirs(os.path.dirname(path), exist_ok=True)
        with open(path, "w") as f:
            f.write(text)

    def test_a_record_out_of_search_and_in_an_index_passes(self):
        self.write("superpowers/index.md", self.OUT + "[a](specs/a.md) [b](../acceptance/b.md) [r](../research/r.md)\n")
        self.write("experiments/index.md", self.OUT + "[1](01.md)\n")
        for page in ["superpowers/specs/a.md", "acceptance/b.md", "research/r.md", "experiments/01.md"]:
            self.write(page, self.OUT + "# record\n")
        self.assertEqual(check.archive_findings(self.dir.name), [])

    def test_a_record_still_in_search_is_reported(self):
        self.write("superpowers/index.md", self.OUT + "[b](../acceptance/b.md)\n")
        self.write("acceptance/b.md", "# record\n\nsearch:\n  exclude: true\n")
        self.assertEqual(check.archive_findings(self.dir.name), [
            "acceptance/b.md: an archive page must start with front matter that sets search.exclude: true",
        ])

    def test_a_nested_exclude_does_not_count(self):
        self.write("superpowers/index.md", self.OUT + "[b](../acceptance/b.md)\n")
        self.write("acceptance/b.md", "---\nsearch:\n  exclude: false\n  other:\n    exclude: true\n---\n# record\n")
        self.assertEqual(check.archive_findings(self.dir.name), [
            "acceptance/b.md: an archive page must start with front matter that sets search.exclude: true",
        ])

    def test_a_commented_out_index_link_does_not_count(self):
        self.write("superpowers/index.md", self.OUT + "<!-- [b](../acceptance/b.md) -->\n")
        self.write("acceptance/b.md", self.OUT + "# record\n")
        self.assertEqual(check.archive_findings(self.dir.name), [
            "acceptance/b.md: an archive record is not linked from superpowers/index.md or experiments/index.md",
        ])

    def test_a_stray_backtick_in_a_comment_does_not_expose_its_link(self):
        self.write("superpowers/index.md", self.OUT + "<!-- [b](../acceptance/b.md)\na ` b --> then `code`\n")
        self.write("acceptance/b.md", self.OUT + "# record\n")
        self.assertEqual(check.archive_findings(self.dir.name), [
            "acceptance/b.md: an archive record is not linked from superpowers/index.md or experiments/index.md",
        ])

    def test_a_record_in_no_index_is_reported(self):
        self.write("superpowers/index.md", self.OUT + "nothing\n")
        self.write("acceptance/b.md", self.OUT + "# record\n")
        self.assertEqual(check.archive_findings(self.dir.name), [
            "acceptance/b.md: an archive record is not linked from superpowers/index.md or experiments/index.md",
        ])

    def test_a_plan_needs_no_index_entry_but_stays_out_of_search(self):
        self.write("superpowers/index.md", self.OUT + "nothing\n")
        self.write("superpowers/plans/p.md", "# plan\n")
        self.assertEqual(check.archive_findings(self.dir.name), [
            "superpowers/plans/p.md: an archive page must start with front matter that sets search.exclude: true",
        ])

    def test_a_living_page_is_not_an_archive_page(self):
        self.write("how-to/run.md", "# run\n")
        self.write("development/index.md", "# dev\n")
        self.assertEqual(check.archive_findings(self.dir.name), [])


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
            "how-to/run.md: not in the using group of the nav",
        ])

    def test_a_missing_docs_directory_fails(self):
        with tempfile.TemporaryDirectory() as root:
            config = os.path.join(root, "zensical.toml")
            with open(config, "w") as f:
                f.write('[project]\nnav = [{ "Home" = "index.md" }]\n')
            lines = []
            missing = os.path.join(root, "nope")
            self.assertEqual(check.main(["--docs", missing, "--config", config], lines.append), 1)
            self.assertEqual(lines, [f"{missing}: no such documentation directory"])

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
