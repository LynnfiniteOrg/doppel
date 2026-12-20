import json
import sqlite3
import tempfile
import unittest
from collections import Counter
from pathlib import Path

import bench


class ContractTests(unittest.TestCase):
    def test_matrix_and_behaviour(self):
        self.assertEqual(Counter(bench.APPS.values()), {"light": 2, "medium": 2, "large": 2})
        for name, tier in bench.APPS.items():
            with self.subTest(name=name), tempfile.TemporaryDirectory() as folder:
                path, cases = bench.fixture(Path(folder), name)
                config = json.loads((path / "doppel.json").read_text())
                self.assertEqual(set(cases), set(config["scenarios"]))
                sizes = {"light": [2], "medium": [2, 8], "large": [2, 8, 32]}[tier]
                self.assertEqual(Counter(map(len, cases.values())), {n: 2 for n in sizes})
                self.assertEqual(len(set(map(repr, cases.values()))), len(cases))
                app = bench.importlib.import_module("apps." + name)
                db = sqlite3.connect(":memory:")
                try:
                    db.execute("PRAGMA foreign_keys=ON")
                    app.seed(db, bench.ROWS[tier])
                    db.commit()
                    for scenario, steps in cases.items():
                        for action, key, value, expected in steps:
                            self.assertEqual(app.handle(db, action, key, value), expected, scenario)
                        db.rollback()
                finally:
                    db.close()

    def test_bad_runs_cannot_produce_timings(self):
        coverage = {"tables_observed": True, "tables": [{"name": "audit", "inserts": 1}],
                    "endpoints": [{"method": "POST", "path": "/edit", "count": 1, "statuses": [200]}]}
        ok = {"scenario": "edit", "ok": True, "exit_code": 0, "output": "verified edit 1", "coverage": coverage}
        data = {"changed": False, "stale": False, "base": ok, "branch": ok}
        steps = [("edit", 1, None, 1)]
        bench.validate(data, "edit", steps)
        for bad in ({"ok": False}, {"exit_code": 1}, {"output": ""},
                    {"coverage": dict(coverage, endpoints=[])}, {"coverage": dict(coverage, tables=[])},
                    {"coverage": dict(coverage, incomplete=True)}):
            with self.subTest(bad=bad), self.assertRaises(ValueError):
                bench.validate(dict(data, branch=dict(ok, **bad)), "edit", steps)
        with self.assertRaises(ValueError):
            bench.validate(dict(data, changed=True), "edit", steps, changed=True)

    def test_baselines(self):
        report = {"schema": 1, "suite": "hash", "environment": {"cpu": "A"}, "iterations": 5,
                  "apps": [{"app": "notes", "scenarios": [{"scenario": "edit", "median_ms": 300}]}]}
        self.assertEqual(bench.compare(report, report)[0], {("notes", "edit"): 300})
        for field in ("suite", "schema", "environment", "iterations"):
            self.assertFalse(bench.compare(report, dict(report, **{field: None}))[0])

    def test_regression_requires_absolute_and_relative_change(self):
        self.assertEqual(bench.flag(140, 500, 100), "ok")
        self.assertEqual(bench.flag(1100, 3000, 1000), "ok")
        self.assertEqual(bench.flag(500, 500, None), "over target")
        self.assertEqual(bench.flag(1200, 3000, 1000), "regression")
        self.assertEqual(bench.flag(1300, 1000, 1000), "over target, regression")
