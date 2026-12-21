from collections import Counter
import contextlib
import io
import json
from pathlib import Path
import re
import tempfile
import unittest
from unittest.mock import patch

import ci_go_test as ci
import ci_verify_shards as verify


class GoJobsTest(unittest.TestCase):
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
        suites = verify.linux_suites()
        self.check_coverage(len(suites), ci.PACKAGE_JOBS)

    def test_nightly_coverage(self):
        for total in (8, 4):
            with self.subTest(total=total):
                self.check_coverage(total, 1)

    def check_coverage(self, total, package_jobs):
        packages = ["p", "p/e2e/sub", "p/internal/e2e", "p/tools", "p/internal/shim"]
        tests = [f"TestCase{i}" for i in range(2 * total)]
        seen = []
        for index in range(total):
            if index < package_jobs:
                with patch.object(ci, "go_lines", side_effect=[["p/e2e"], [*packages, "p/e2e"]]):
                    args, selected = ci.test_plan(index, total, package_jobs)
                self.assertFalse(selected)
                seen.extend(args)
            else:
                with patch.object(ci, "go_lines", return_value=tests), contextlib.redirect_stderr(io.StringIO()):
                    _, selected = ci.test_plan(index, total, package_jobs)
                seen.extend(selected)
        self.assertCountEqual(seen, packages + tests)

    @patch.object(ci.subprocess, "Popen")
    @patch.object(ci.subprocess, "run")
    def test_cli_defaults_and_nightly_options(self, run, popen):
        process = popen.return_value.__enter__.return_value
        process.returncode = 0
        process.stdout = []
        with patch.object(ci, "go_lines", side_effect=[["p/e2e"], ["p", "q", "r", "p/e2e"]]):
            ci.main(["0", "4"])
        run.assert_called_once_with([ci.sys.executable, "-m", "unittest", "discover", "-s", "scripts"], check=True)
        self.assertEqual(popen.call_args.args[0], ["go", "test", "-json", "-count=1", "-timeout=30m", "p"])

        run.reset_mock()
        tests = [f"TestCase{i}" for i in range(7)]
        with patch.object(ci, "go_lines", return_value=tests), contextlib.redirect_stderr(io.StringIO()):
            with self.assertRaisesRegex(SystemExit, "Unexpected top-level test completions"):
                ci.main(["1", "8", "--package-jobs", "1", "--timeout", "40m"])
        run.assert_not_called()
        self.assertEqual(popen.call_args.args[0], [
            "go", "test", "-json", "-count=1", "-timeout=40m", "-run", "^(TestCase0)$", "./e2e",
        ])

    def test_refuse_empty_or_invalid_partitions(self):
        for names, index, total in [
            ([], 1, 2), (["TestA"], 1, 2), (["TestA"], 2, 2), (["TestA", "TestA"], 1, 2),
        ]:
            with self.assertRaises(ValueError):
                ci.select_tests(names, index, total)
        for index, total in [(0, ci.PACKAGE_JOBS), (-1, 6), (6, 6)]:
            with self.assertRaises(ValueError):
                ci.test_plan(index, total)
        for package_jobs in (-1, 0, 4, 5):
            with self.assertRaises(ValueError):
                ci.test_plan(0, 4, package_jobs)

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


class ShardVerificationTest(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name)

    def log(self, suite, *events):
        path = self.root / f"{suite}.jsonl"
        with path.open("w") as output:
            for package, action, name in events:
                print(json.dumps({"Package": package, "Action": action, "Test": name}), file=output)
        return path

    def test_same_name_in_different_packages_and_nested_subtests(self):
        listing = [
            json.dumps({"Package": pkg, "Action": "output", "Output": name + "\n"})
            for pkg, name in [
                ("a", "TestShared"), ("b", "TestShared"), ("b", "Example"), ("b", "FuzzDecode"),
                ("a", "ok  a  0.1s"), ("c", "?  c  [no test files]"),
            ]
        ]
        expected = verify.discover(listing)
        logs = {
            "packages-1": self.log("packages-1", ("a", "run", "TestShared"),
                                   ("a", "pass", "TestShared/sqlite/nested"), ("a", "pass", "TestShared"),
                                   ("a", "pass", "")),
            "packages-2": self.log("packages-2", ("b", "skip", "TestShared"), ("b", "pass", "Example"),
                                   ("b", "pass", "FuzzDecode/seed#0"), ("b", "pass", "FuzzDecode")),
        }
        self.assertEqual(verify.check_coverage(expected, logs), [])

    def test_duplicate_assignment_cannot_hide_a_missing_test(self):
        expected = {("p/e2e", "TestA"), ("p/e2e", "TestB")}
        # Each job completes its own assignment, but both got TestA.
        logs = {suite: self.log(suite, ("p/e2e", "pass", "TestA")) for suite in ("e2e-1", "e2e-2")}
        self.assertCountEqual(verify.check_coverage(expected, logs), [
            "duplicate: p/e2e TestA in e2e-1, e2e-2", "missing: p/e2e TestB",
        ])

    def test_subtest_needs_its_parent_on_the_same_shard(self):
        logs = {
            "e2e-1": self.log("e2e-1", ("p", "pass", "TestA")),
            "e2e-2": self.log("e2e-2", ("p", "pass", "TestA/postgres"), ("p", "pass", "TestExtra")),
        }
        self.assertCountEqual(verify.check_coverage({("p", "TestA")}, logs), [
            "subtest without parent in e2e-2: p TestA", "unexpected: p TestExtra in e2e-2",
        ])

    def test_duplicate_within_a_shard(self):
        logs = {"one": self.log("one", ("p", "pass", "TestA"), ("p", "pass", "TestA"))}
        self.assertEqual(verify.check_coverage({("p", "TestA")}, logs), ["duplicate: p TestA in one, one"])

    def test_empty_discovery_is_an_error(self):
        with self.assertRaisesRegex(ValueError, "no top-level tests"):
            verify.discover([])

    def test_failed_job_blocks_success_even_with_exact_coverage(self):
        suites = verify.linux_suites()
        listing = [json.dumps({"Package": "p", "Action": "output", "Output": f"Test{i}\n"})
                   for i in range(len(suites))]
        indices = []

        def run(args, *, stdout):
            i = int(args[-2])
            self.assertEqual(args[-1], str(len(suites)))
            indices.append(i)
            action = "fail" if i == 0 else "pass"
            print(json.dumps({"Package": "p", "Action": action, "Test": f"Test{i}"}), file=stdout)
            return ci.subprocess.CompletedProcess(args, 1 if i == 0 else 0)

        with (
            patch.dict(verify.os.environ),
            patch.object(ci, "go_lines", return_value=listing),
            patch.object(verify.tempfile, "mkdtemp", return_value=str(self.root)),
            patch.object(verify.subprocess, "run", side_effect=run),
            contextlib.redirect_stdout(io.StringIO()),
            self.assertRaisesRegex(SystemExit, r"packages-1 failed \(exit 1\)") as failure,
        ):
            verify.main([])
        self.assertNotIn("missing", str(failure.exception))
        self.assertEqual(indices, list(range(len(suites))))
