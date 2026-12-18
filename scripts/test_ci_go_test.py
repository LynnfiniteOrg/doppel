from collections import Counter
import contextlib
import io
import json
import re
import unittest
from unittest.mock import patch

import ci_go_test as ci


class LinuxJobsTest(unittest.TestCase):
    def test_each_top_level_test_runs_once(self):
        names = ["TestCheck", "TestCheckControl", "Test_A", "FuzzParse", "Example", "TestCheckAll"]
        listing = [*names, "ok  example.com/project/e2e  0.1s"]
        for count in range(1, len(names) + 1):
            with patch.object(ci, "go_lines", return_value=listing), contextlib.redirect_stderr(io.StringIO()):
                assignments = []
                for index in range(1, count + 1):
                    args, selected = ci.test_plan(index, count + 1)
                    self.assertEqual(args[0], "-run")
                    self.assertEqual(args[-1], "./e2e")
                    self.assertEqual([n for n in names if re.search(args[1], n)], selected)
                    assignments.extend(selected)
                self.assertCountEqual(assignments, names)

    def test_only_exclude_exact_e2e_package(self):
        packages = ["p", "p/e2e", "p/e2e/sub", "p/internal/e2e", "p/tools"]
        with patch.object(ci, "go_lines", side_effect=[["p/e2e"], packages]):
            args, selected = ci.test_plan(0, 6)
        self.assertEqual(args, ["p", "p/e2e/sub", "p/internal/e2e", "p/tools"])
        self.assertEqual(selected, [])

    def test_refuse_empty_or_invalid_partitions(self):
        for names, index, total in [([], 1, 2), (["TestA"], 2, 2), (["TestA", "TestA"], 1, 2)]:
            with self.assertRaises(ValueError):
                ci.select_tests(names, index, total)
        with self.assertRaises(ValueError):
            ci.test_plan(0, 1)

    def test_count_completions_without_subtests_or_package_events(self):
        lines = [json.dumps({"Action": action, "Test": name}) + "\n" for action, name in [
            ("run", "TestA"), ("pass", "TestA/sqlite"), ("pass", "TestA"),
            ("skip", "TestB"), ("pass", ""), ("pass", "TestA"),
        ]]
        with contextlib.redirect_stdout(io.StringIO()) as log:
            completed = ci.report(lines)
        self.assertEqual(log.getvalue(), "".join(lines))
        self.assertEqual(completed, Counter(TestA=2, TestB=1))
