from collections import Counter
import contextlib
import io
import json
from pathlib import Path
import re
import unittest
from unittest.mock import patch

import ci_go_test as ci


class LinuxJobsTest(unittest.TestCase):
    def test_balance_slow_tests_and_fill_with_new_tests(self):
        names = ["TestNew", "TestSlow", "TestOther", "TestLong", "FuzzNew", "Example"]
        # Round-robin would put both expensive tests on the same runner.
        weights = {"TestSlow": 6, "TestLong": 4, "TestRemoved": 9}
        with patch.object(ci, "E2E_WEIGHTS", weights), contextlib.redirect_stderr(io.StringIO()):
            first = ci.select_tests(names, 1, 2)
            second = ci.select_tests(names, 2, 2)
        self.assertEqual(first, ["TestSlow", "FuzzNew"])
        self.assertEqual(second, ["TestNew", "TestOther", "TestLong", "Example"])

    def test_each_top_level_test_runs_once(self):
        names = ["TestCheck", "TestCheckControl", "Test_A", "FuzzParse", "Example", "TestCheckAll"]
        listing = [*names, "ok  example.com/project/e2e  0.1s"]
        for count in range(1, len(names) + 1):
            with patch.object(ci, "go_lines", return_value=listing), contextlib.redirect_stderr(io.StringIO()):
                assignments = []
                total = ci.PACKAGE_JOBS + count
                for index in range(ci.PACKAGE_JOBS, total):
                    args, selected = ci.test_plan(index, total)
                    self.assertEqual(args[0], "-run")
                    self.assertEqual(args[-1], "./e2e")
                    self.assertEqual([n for n in names if re.search(args[1], n)], selected)
                    assignments.extend(selected)
                self.assertCountEqual(assignments, names)

    def test_matrix_covers_all_packages_and_tests(self):
        workflow = Path(__file__).resolve().parents[1] / ".github/workflows/ci.yml"
        suites = re.findall(r"^ +- ((?:packages|e2e)-\d+)$", workflow.read_text(), re.MULTILINE)
        total = len(suites)
        self.assertGreater(total, ci.PACKAGE_JOBS)
        packages = ["p", "p/e2e/sub", "p/internal/e2e", "p/tools", "p/internal/shim"]
        tests = [f"TestCase{i}" for i in range(2 * total)]
        seen = []
        for index, suite in enumerate(suites):
            if index < ci.PACKAGE_JOBS:
                self.assertEqual(suite, f"packages-{index + 1}")
                with patch.object(ci, "go_lines", side_effect=[["p/e2e"], [*packages, "p/e2e"]]):
                    args, selected = ci.test_plan(index, total)
                self.assertFalse(selected)
                seen.extend(args)
            else:
                self.assertEqual(suite, f"e2e-{index - ci.PACKAGE_JOBS + 1}")
                with patch.object(ci, "go_lines", return_value=tests), contextlib.redirect_stderr(io.StringIO()):
                    _, selected = ci.test_plan(index, total)
                seen.extend(selected)
        self.assertCountEqual(seen, packages + tests)

    def test_refuse_empty_or_invalid_partitions(self):
        for names, index, total in [
            ([], 1, 2), (["TestA"], 1, 2), (["TestA"], 2, 2), (["TestA", "TestA"], 1, 2),
        ]:
            with self.assertRaises(ValueError):
                ci.select_tests(names, index, total)
        for index, total in [(0, ci.PACKAGE_JOBS), (-1, 6), (6, 6)]:
            with self.assertRaises(ValueError):
                ci.test_plan(index, total)

    def test_count_completions_without_subtests_or_package_events(self):
        lines = [json.dumps({"Action": action, "Test": name}) + "\n" for action, name in [
            ("run", "TestA"), ("pass", "TestA/sqlite"), ("pass", "TestA"),
            ("skip", "TestB"), ("pass", ""), ("pass", "TestA"),
        ]]
        with contextlib.redirect_stdout(io.StringIO()) as log:
            completed = ci.report(lines)
        self.assertEqual(log.getvalue(), "".join(lines))
        self.assertEqual(completed, Counter(TestA=2, TestB=1))


class PackageJobsTest(unittest.TestCase):
    def test_exact_coverage_independent_of_listing_order(self):
        packages = [
            "p", "p/e2e/sub", "p/internal/e2e", "p/internal/shim",
            "p/internal/shim/new", "p/tools/new", "p/internal/diff",
        ]
        for count in range(1, len(packages) + 1):
            with self.subTest(count=count):
                assigned = []
                for index in range(count):
                    group = ci.select_packages(packages, index, count)
                    self.assertTrue(group)
                    self.assertEqual(group, ci.select_packages(packages[::-1], index, count))
                    assigned.extend(group)
                self.assertCountEqual(assigned, packages)

    def test_start_long_packages_first_on_separate_runners(self):
        slow = ["p/internal/shim", "p/internal/diff", "p/internal/engine",
                "p/internal/state/postgres"]
        packages = [f"p/fast{i}" for i in range(60)] + slow
        for count in (3, 4):
            with self.subTest(count=count):
                groups = [ci.select_packages(packages, i, count) for i in range(count)]
                self.assertCountEqual([group[0] for group in groups], slow[:count])
                # Even very fast packages need to be built and linked.
                for group in groups:
                    self.assertTrue(any(p.startswith("p/fast") for p in group))

    def test_new_packages_fill_lighter_job_first(self):
        packages = ["p/a", "p/b", "p/internal/shim", "p/internal/engine"]
        self.assertEqual(ci.select_packages(packages, 0, 2), ["p/internal/shim"])
        self.assertEqual(ci.select_packages(packages, 1, 2), ["p/internal/engine", "p/a", "p/b"])

    def test_invalid_partitions(self):
        for packages, index, count in [
            ([], 0, 1), (["p"], 0, 2), (["p"], 0, 0), (["p"], -1, 1),
            (["p"], 1, 1), (["p", "p"], 0, 2), (["p", ""], 0, 2),
        ]:
            with self.subTest(packages=packages, index=index, count=count):
                with self.assertRaises(ValueError):
                    ci.select_packages(packages, index, count)
