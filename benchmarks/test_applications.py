import json
import unittest
from collections import Counter
from copy import deepcopy

import applications as apps
import bench


class ApplicationTests(unittest.TestCase):
    def test_workload_matrix(self):
        self.assertEqual(len(apps.PROFILES), 4)
        self.assertEqual(set(apps.BOOKING_CASES), set(apps.BOOKING_CALLS))
        for cases in (apps.BOOKING_CASES, apps.GHOST_CASES):
            self.assertEqual(Counter(cases.values()), {"small": 2, "medium": 2, "large": 2})

    def test_booking_config_for_reference_cli(self):
        for profile in ("booking", "booking-pg", "booking-128x"):
            with self.subTest(profile=profile):
                config = apps.booking_config(profile)
                self.assertEqual(set(config["scenarios"]), set(apps.BOOKING_CASES))
                for scenario in config["scenarios"].values():
                    self.assertNotIn("start_early", scenario)
                self.assertEqual("--benchmark-128x" in config["snapshot"]["setup"][0], profile == "booking-128x")
                self.assertEqual(config["state"]["type"], "postgres" if profile == "booking-pg" else "sqlite")

    def test_check_seed(self):
        for name, scale, total in (("booking", 1, 16012), ("booking-pg", 1, 16012),
                                   ("booking-128x", 128, 2049536)):
            rows = {k: n * scale for k, n in apps.BOOKING_ROWS.items()}
            self.assertEqual(sum(rows.values()), total)
            apps.check_seed(name, {"rows": rows})
            rows["rooms"] += 1
            rows["users"] -= 1
            with self.assertRaises(ValueError):
                apps.check_seed(name, {"rows": rows})

    def test_bad_comparison(self):
        run = {"ok": True, "exit_code": 0, "blocked_hosts": [], "scenario": "duplicate-signup",
               "output": json.dumps({"verified": "duplicate-signup"}), "calls": {"app": 2, "mail": 1},
               "coverage": {"tables_observed": True, "tables": [{"name": "users", "inserts": 1}],
                            "endpoints": [{"count": 2}]}}
        clean = {"changed": False, "snapshot_built": False, "stale": False, "base": run, "branch": run,
                 "diff": {"equal": True, "stale": False, "calls": [], "emails": []}}
        apps.validate(clean, False, "duplicate-signup")
        apps.validate(dict(clean, snapshot_built=True), False, "duplicate-signup", cold=True)
        with self.assertRaises(ValueError):
            apps.validate(clean, False, "duplicate-signup", cold=True)
        for bad in ({"stale": True}, {"snapshot_built": True}, {"changed": True},
                    {"diff": dict(clean["diff"], calls=[{}])}):
            with self.assertRaises(ValueError):
                apps.validate(dict(clean, **bad), False, "duplicate-signup")
        for side in ("base", "branch"):
            for bad in ({"blocked_hosts": ["example.test"]}, {"calls": {"app": 2}},
                        {"coverage": dict(run["coverage"], tables=[])}, {"output": "{}"}):
                with self.assertRaises(ValueError):
                    apps.validate(dict(clean, **{side: dict(run, **bad)}), False, "duplicate-signup")

    def test_provider_effects(self):
        calls = apps.BOOKING_CALLS["group-change"]
        stripe = {"name": "stripe", "operations": ["POST /v1/refunds"], "webhooks": 9}
        run = {"calls": calls, "coverage": {"fakes": [stripe]}}
        for callbacks in (9, 8):
            stripe["webhooks"] = callbacks
            self.assertEqual(apps.booking_ok("group-change", {"verified": "group-change"}, run,
                                             {"bookings": 6}, False), callbacks == 9)
        for recipients in (400, 399):
            self.assertEqual(apps.ghost_ok("newsletter", {"email": "submitted", "recipients": 400},
                                           {"mailgun": 1}, {"email_recipients": recipients}), recipients == 400)

    def test_planted_changes_require_specific_evidence(self):
        def missing(kind, path):
            return {"change": "only_in_a", "a": {"service": "stripe", "kind": kind, "path": path,
                                                 "method": "POST", "status": 200}}

        diff = {"equal": False, "stale": False,
                "calls": [missing("request", "/v1/refunds"), missing("webhook", "/webhooks/stripe")],
                "emails": [{"change": "only_in_a", "a": {"subject": "Refund issued"}}]}
        diff["calls"][1]["a"]["request"] = {"type": "charge.refunded"}
        self.assertTrue(apps.booking_diff_ok(diff, True))
        for extra in ({"calls": diff["calls"] * 2}, {"emails": diff["emails"] * 2},
                      {"database": [{}]}, {"other_provider": [{}]}, {"equal": True}, {"stale": True}):
            with self.subTest(extra=extra):
                self.assertFalse(apps.booking_diff_ok(dict(diff, **extra), True))
        wrong = deepcopy(diff)
        wrong["calls"][1]["a"]["request"]["type"] = "charge.succeeded"
        self.assertFalse(apps.booking_diff_ok(wrong, True))
        wrong = deepcopy(diff)
        wrong["emails"][0]["change"] = "only_in_b"
        self.assertFalse(apps.booking_diff_ok(wrong, True))
        diff["calls"].pop()
        self.assertFalse(apps.booking_diff_ok(diff, True))
        responses = [{"fields": [{"text": '- "@context": "https://schema.org"'}]}] * 11
        self.assertTrue(apps.ghost_change({"responses": responses}))
        responses[3] = {"fields": [{"text": "unrelated"}]}
        self.assertFalse(apps.ghost_change({"responses": responses}))

    def test_seed_and_storage_compatibility(self):
        report = {"schema": 1, "suite": "test", "environment": {"storage": "ssd"}, "iterations": 1,
                  "apps": [{"app": "booking", "seed": "doppel", "clock": "fixed", "rows": apps.BOOKING_ROWS,
                            "seed_sha256": "abc", "scenarios": [{"scenario": "default", "median_ms": 123}]}]}
        self.assertTrue(bench.compare(report, report)[0])
        other = deepcopy(report)
        other["apps"][0]["seed_sha256"] = "def"
        self.assertFalse(bench.compare(report, other)[0])
        self.assertFalse(bench.compare(report, dict(report, environment={"storage": "ram"}))[0])
