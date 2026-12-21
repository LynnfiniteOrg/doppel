import io
import json
import unittest
from contextlib import redirect_stderr
from pathlib import Path
from unittest.mock import patch

import booking_pairs as pairs


class BookingPairsTests(unittest.TestCase):
    def test_pool_cost_belongs_to_each_sample(self):
        def sample(wall, prep):
            return {"wall_ms": wall, "with_prep_ms": wall + prep, "pool_prep_ms": prep}

        summary = pairs.summarize([{"before": sample(100, 10), "after": sample(wall, prep)}
                                   for wall, prep in [(5, 50), (10, 0), (30, 5)]])
        self.assertEqual(summary["after"]["wall_ms"], {"min": 5, "median": 10, "max": 30})
        self.assertEqual(summary["after"]["with_prep_ms"]["median"], 35)
        self.assertEqual(summary["wall_ms"], {"speedup": 10, "target_ms": 10, "met_10x": True})
        self.assertFalse(summary["with_prep_ms"]["met_10x"])

    @patch("booking_pairs.apps.validate")
    @patch("booking_pairs.bench.cli")
    def test_pooled_check_requires_fresh_forks(self, cli, validate):
        def arm(name):
            return dict(fork=name, run=1, stale=False, stray_requests=[], calls={}, coverage={}, output="ok")

        result = dict(base=arm("a"), branch=arm("b"), kept=False, diff={"equal": True},
                      cost=dict(forks_created=2, pooled_forks=2,
                                timings=dict(fork_ms=1, run_ms=9, diff_ms=2)))
        cli.side_effect = [(3, {"created": 2, "ready": 2}), (15, result)] * 3
        forks = set()

        def run():
            return pairs.trial("cli", "app", Path("store"), "pooled", forks)

        sample, _ = run()
        self.assertEqual(sample["with_prep_ms"], 18)
        self.assertEqual(sample["snapshot_ms"], 0)
        validate.assert_called_once_with(result, False, "default", cold=False)
        with self.assertRaisesRegex(ValueError, "reuse"):
            run()
        result["cost"]["pooled_forks"] = 0
        with self.assertRaisesRegex(ValueError, "fork count"):
            run()

    @patch("booking_pairs.apps.prepare_booking", return_value=("app", "changed"))
    @patch("booking_pairs.apps.measure")
    @patch("booking_pairs.trial")
    def test_pair_order_and_warmup(self, trial, measure, prepare):
        runs = []

        def check(binary, app, store, mode, forks):
            if mode == "cold":
                snapshot = store / "snapshots/base"
                (snapshot / "state").mkdir(parents=True)
                (snapshot / "state/booking.db").write_bytes(b"seed")
                meta = {"rows": pairs.apps.BOOKING_ROWS, "clock": "fixed", "seed": "doppel"}
                (snapshot / "snapshot.json").write_text(json.dumps(meta))
                runs.append(binary)
            return {"wall_ms": len(runs), "with_prep_ms": len(runs)}, {}

        trial.side_effect = check
        with redirect_stderr(io.StringIO()):
            report = pairs.compare("booking", {"before": "a", "after": "b"}, 2)
        self.assertEqual(runs, ["a", "b", "b", "a", "a", "b"])
        self.assertEqual(measure.call_count, 2)
        self.assertEqual(report["warmup"]["cold"]["before"]["wall_ms"], 1)
        self.assertEqual(len(report["pairs"]), 2)
        for mode in pairs.MODES:
            self.assertEqual(report["summary"][mode]["before"]["wall_ms"]["median"], 4.5)
