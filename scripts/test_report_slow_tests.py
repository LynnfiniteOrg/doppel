import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path


SCRIPT = Path(__file__).with_name("report-slow-tests.py")


class ReportSlowTestsTest(unittest.TestCase):
    def run_script(self, events: list[dict], *extra_args: str) -> subprocess.CompletedProcess[str]:
        with tempfile.NamedTemporaryFile("w", suffix=".jsonl", delete=False, encoding="utf-8") as f:
            for ev in events:
                f.write(json.dumps(ev) + "\n")
            path = Path(f.name)
        try:
            return subprocess.run(
                [sys.executable, str(SCRIPT), str(path), *extra_args],
                capture_output=True,
                text=True,
                check=False,
            )
        finally:
            path.unlink(missing_ok=True)

    def test_ranks_and_warns_non_postgres_e2e_only(self) -> None:
        events = [
            {"Action": "pass", "Package": "github.com/LynnfiniteOrg/doppel/e2e", "Test": "TestSlowBooking", "Elapsed": 25.5},
            {"Action": "pass", "Package": "github.com/LynnfiniteOrg/doppel/e2e", "Test": "TestSMSFake", "Elapsed": 41.0},
            {"Action": "pass", "Package": "github.com/LynnfiniteOrg/doppel/e2e", "Test": "TestSMSFake/sqlite", "Elapsed": 1.2},
            {"Action": "pass", "Package": "github.com/LynnfiniteOrg/doppel/e2e", "Test": "TestSMSFake/postgres", "Elapsed": 39.8},
            {"Action": "pass", "Package": "github.com/LynnfiniteOrg/doppel/e2e", "Test": "TestPostgresHeavy", "Elapsed": 45.0},
            {"Action": "pass", "Package": "github.com/LynnfiniteOrg/doppel/e2e", "Test": "TestPublicGhost", "Elapsed": 90.0},
            {"Action": "pass", "Package": "github.com/LynnfiniteOrg/doppel/internal/diff", "Test": "TestFast", "Elapsed": 0.1},
        ]
        res = self.run_script(events, "--warn-e2e-seconds", "20")
        self.assertEqual(res.returncode, 0, res.stderr)
        self.assertIn("TestPublicGhost", res.stdout)
        self.assertIn("::warning::Slow non-Postgres e2e test: TestSlowBooking", res.stdout)
        self.assertNotIn("Slow non-Postgres e2e test: TestSMSFake", res.stdout)
        self.assertNotIn("Slow non-Postgres e2e test: TestPostgresHeavy", res.stdout)
        self.assertNotIn("Slow non-Postgres e2e test: TestPublicGhost", res.stdout)

    def test_prints_failed_test_output(self) -> None:
        events = [
            {"Action": "output", "Package": "github.com/LynnfiniteOrg/doppel/e2e", "Test": "TestBroken", "Output": "    broken_test.go:42: boom\n"},
            {"Action": "fail", "Package": "github.com/LynnfiniteOrg/doppel/e2e", "Test": "TestBroken", "Elapsed": 1.2},
        ]
        res = self.run_script(events)
        self.assertEqual(res.returncode, 0, res.stderr)
        self.assertIn("FAIL e2e::TestBroken", res.stdout)
        self.assertIn("broken_test.go:42: boom", res.stdout)

    def test_fails_when_budget_exceeded(self) -> None:
        events = [
            {"Action": "pass", "Package": "github.com/LynnfiniteOrg/doppel/e2e", "Test": "TestTooSlow", "Elapsed": 35.0},
        ]
        res = self.run_script(events, "--fail-e2e-seconds", "30")
        self.assertEqual(res.returncode, 1)
        self.assertIn("::error::e2e test exceeded latency budget: TestTooSlow", res.stdout)


if __name__ == "__main__":
    unittest.main()
