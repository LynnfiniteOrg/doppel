from contextlib import redirect_stdout
from dataclasses import replace
import io
import json
import unittest
from unittest.mock import patch
import zipfile

import ci_timings as ci


def stamp(second):
    return f"2026-12-18T11:00:{second:02d}Z"


def job(name, start, end):
    return dict(name=name, started_at=stamp(start), completed_at=stamp(end),
                labels=["ubuntu-24.04"], conclusion="success")


RUN = dict(id=42, head_sha="a" * 40, created_at=stamp(0), event="pull_request",
           path=".github/workflows/ci.yml", run_attempt=1, conclusion="success")
JOBS = [
    job("plan", 5, 8),
    job("test-linux (packages)", 10, 31),
    job("test-linux (e2e-1)", 12, 32),
    dict(name="windows", conclusion="skipped"),
    job("pr-check", 39, 42),
]
START = '2026-12-18T11:00:14.2500000Z ##[group]Run set -o pipefail\n'
END = '2026-12-18T11:00:30.7500000Z ##[group]Run if [ -f "${RUNNER_TEMP:-/tmp}/test-results.jsonl" ]; then\n'
E2E = (START + '2026-12-18T11:00:17.5000000Z e2e shard 1/1: 5 of 5 top-level tests\n'
       '2026-12-18T11:00:30.7000000Z ok  example.com/repo/e2e\t12.351s\n' + END)
LOGS = {"test-linux (packages)": START + END, "test-linux (e2e-1)": E2E}


class TimingsTest(unittest.TestCase):
    def test_archive_and_parallel_jobs(self):
        archive = io.BytesIO()
        with zipfile.ZipFile(archive, "w") as z:
            for i, (name, log) in enumerate(LOGS.items()):
                z.writestr(f"{i}_{name}.txt", log.encode("utf-8-sig"))
            z.writestr("test-linux (packages)/1_step.txt", "ignore nested steps")
        answers = [json.dumps(RUN), json.dumps(dict(jobs=JOBS, total_count=len(JOBS))), archive.getvalue()]
        with patch.object(ci.subprocess, "check_output", side_effect=answers):
            run = ci.fetch(42)
        self.assertEqual(run.wait, 42)  # Includes initial queue and gaps before the verdict.
        self.assertEqual(run.total, 3 + 21 + 20 + 3)
        self.assertEqual(run.shards, [
            ci.Shard("packages", 21, 4.25, 16.5),
            ci.Shard("e2e-1", 20, 2.25, 16.5, 3.25, 12.351),
        ])

    def test_numbered_package_jobs_and_ties(self):
        jobs = [JOBS[0], JOBS[2], JOBS[-1]]
        logs = dict(LOGS)
        for i in [2, 1]:
            name = f"test-linux (packages-{i})"
            jobs.append(job(name, 10, 31))
            logs[name] = START + END
        run = ci.measure(RUN, jobs, logs)
        self.assertEqual([s.name for s in run.shards], ["packages-1", "packages-2", "e2e-1"])
        with redirect_stdout(io.StringIO()) as out:
            ci.report([run], [replace(run, number=43)])
        self.assertIn("packages-1, packages-2 (21)", out.getvalue())

    def test_medians_and_distinct_job_and_test_durations(self):
        run = ci.measure(RUN, JOBS, LOGS)
        after = [replace(run, number=i, wait=wait) for i, wait in enumerate([25, 500, 26])]
        with redirect_stdout(io.StringIO()) as out:
            ci.report([run], after)
        self.assertIn("| After | 3 | 26 | 47 | 21 |", out.getvalue())
        self.assertIn("packages (21)", out.getvalue())
        self.assertIn("| 3.2 | 13.2 | 12.4 |", out.getvalue())
        self.assertIn("| — | — | — |", out.getvalue())

    def test_reject_unrelated_or_retried_runs_before_downloading_logs(self):
        for change in [dict(path=".github/workflows/nightly.yml", event="schedule"),
                       dict(event="workflow_dispatch"), dict(run_attempt=2), dict(conclusion="failure")]:
            with self.subTest(change=change), patch.object(
                ci.subprocess, "check_output", return_value=json.dumps({**RUN, **change})
            ) as request:
                with self.assertRaises(ValueError):
                    ci.fetch(42)
                self.assertEqual(request.call_count, 1)

    def test_reject_noncomparable_jobs(self):
        for jobs in [JOBS + [job("macos / test-macos", 15, 35)], JOBS[:-1],
                     [JOBS[0], JOBS[-1]], JOBS + [dict(name="test-linux (e2e-2)", conclusion="skipped")]]:
            with self.subTest(jobs=jobs), self.assertRaises(ValueError):
                ci.measure(RUN, jobs, LOGS)
        run = ci.measure(RUN, JOBS, LOGS)
        with self.assertRaisesRegex(ValueError, "runner types"):
            ci.report([run], [replace(run, runner="ubuntu-22.04")])

    def test_missing_or_ambiguous_timing_is_not_zero(self):
        with self.assertRaisesRegex(ValueError, "missing archived log"):
            ci.measure(RUN, JOBS, {})
        for log in [START + END, START + E2E, E2E.replace("17.500", "31.500")]:
            with self.subTest(log=log), self.assertRaises(ValueError):
                ci.shard_timing("e2e-1", JOBS[2], log)


if __name__ == "__main__":
    unittest.main()
