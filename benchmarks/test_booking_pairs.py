import io
import json
import unittest
from contextlib import redirect_stderr
from pathlib import Path
from unittest.mock import patch

import booking_pairs as pairs


class BookingPairsTests(unittest.TestCase):
    def test_large_check_budget_is_independent_of_speedup_and_saved_diff(self):
        for before, after, tenfold, gap in [(80000, 8000, True, 1000), (10000, 7000, False, 0)]:
            samples = [{"before": {"wall_ms": before, "saved_ms": 20},
                        "after": {"wall_ms": after, "saved_ms": 1}}]
            summary = pairs.summarize(samples, large=True)
            self.assertEqual(summary["wall_ms"]["met_10x"], tenfold)
            self.assertEqual(summary["latency"], {"target_ms": 7000, "gap_ms": gap, "met": gap == 0})
            self.assertNotIn("latency", pairs.summarize(samples))

    @patch("booking_pairs.apps.validate")
    @patch("booking_pairs.bench.cli")
    def test_refund_trial_checks_the_retained_pair(self, cli, validate):
        arm = dict(run=1, stale=False, stray_requests=[])
        check = dict(kept=True, cost={"forks_created": 2}, base=dict(arm, fork="a"), branch=dict(arm, fork="b"))
        saved = dict(a="a", b="b", stale=False, equal=True, calls=[], emails=[])
        cli.side_effect = [(3, check), (1, saved), (1, {}), (3, check), (1, saved)]
        self.assertEqual(pairs.refund_trial("bin", "app", "app", "store", set()), {"wall_ms": 3, "saved_ms": 1})
        self.assertEqual(cli.call_args_list[1].args[3:], (["diff", "a", "b"], 0))
        self.assertEqual(cli.call_args_list[2].args[3], ["rm", "a", "b"])
        self.assertEqual(pairs.fork_count({"still_clock": {"compared": True}}), 4)
        # A saved comparison that loses a change must fail even if check found it.
        with self.assertRaisesRegex(ValueError, "saved"):
            pairs.refund_trial("bin", "app", "altered", "store", set())
        self.assertEqual(cli.call_args.args[3:], (["diff", "a", "b"], 1))
        validate.assert_called_with(check, False, "default", True)

    @patch("booking_pairs.apps.prepare_booking", return_value=("app", "changed"))
    @patch("booking_pairs.snapshot_identity", return_value={"sha256": "seed"})
    @patch("booking_pairs.trial", return_value=({"wall_ms": 9000}, {}))
    @patch("booking_pairs.refund_trial")
    def test_refunds_repeat_both_inputs_after_warmup(self, trial, cold, identity, prepare):
        trial.side_effect = [{"wall_ms": ms, "saved_ms": 1} for ms in (9000, 5000, 7000) for _ in range(4)]
        with redirect_stderr(io.StringIO()):
            report = pairs.compare_refunds("booking-128x", {"before": "a", "after": "b"}, 2)
        self.assertEqual(cold.call_count, 2)
        self.assertEqual([(c.args[0], c.args[2]) for c in trial.call_args_list],
                         [(binary, code) for order in ("ab", "ba", "ab")
                          for code in ("app", "changed") for binary in order])
        for case in ("clean", "missing_refund"):
            self.assertEqual(report["summary"][case]["after"]["wall_ms"]["median"], 6000)
            self.assertTrue(report["summary"][case]["latency"]["met"])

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
