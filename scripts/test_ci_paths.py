import json
import os
from pathlib import Path
import subprocess
import sys
import textwrap
import unittest

from ci_paths import select


class SelectJobsTest(unittest.TestCase):
    def test_docs_and_code(self):
        docs = ["README.md", "docs/config.md", "docs/release notes.md"]
        self.assertEqual(select(docs, same_repo_main=True), set())
        for path in ("cmd/doppel/main.go", "e2e/cli_test.go", "go.sum", ".github/workflows/ci.yml",
                     "scripts/ci_go_test.py", "scripts/test_ci_go_test.py", "scripts/ci_verify_shards.py",
                     "scripts/test_ci_paths.py"):
            with self.subTest(path=path):
                self.assertEqual(select(docs + [path], same_repo_main=False), {"linux"})

    def test_native_paths(self):
        for path, native in [
            ("internal/shim/python_windows_test.go", "windows"),
            ("internal/shim/win32/header.h", "windows"),
            ("internal/shim/preload.c", "macos"),
            ("internal/state/postgres/rename.go", "macos"),
            ("internal/engine/x_darwin.go", "macos"),
        ]:
            with self.subTest(path=path):
                self.assertEqual(select([path], same_repo_main=True), {"linux", native})
        for path in ("internal/proc/p.go", "internal/lock/l.go"):
            self.assertEqual(select([path], same_repo_main=False), {"linux", "macos", "windows"})

    def test_install_only_on_trusted_main_pr(self):
        for path in ("scripts/install-smoke.py", ".github/workflows/install-smoke.yml"):
            self.assertEqual(select([path], same_repo_main=True), {"install"})
            self.assertEqual(select([path], same_repo_main=False), set())
            self.assertEqual(select([path, "go.mod"], same_repo_main=False), {"linux"})


class PullRequestVerdictTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        # Exercise the checkout-free verdict step itself, without copying its logic.
        workflow = Path(__file__).resolve().parents[1] / ".github/workflows/ci.yml"
        job = workflow.read_text().partition("\n  pr-check:\n")[2]
        headers, _, body = job.partition("\n        run: |\n")
        if "if: always() && github.event_name == 'pull_request'" not in headers or not body:
            raise ValueError("Expected an unconditional PR verdict step")
        lines = []
        for line in body.splitlines():
            if line.strip() and not line.startswith(" " * 10):
                break
            lines.append(line)
        cls.script = textwrap.dedent("\n".join(lines))

    def verdict(self, path, linux, plan="success"):
        selected = select([path], same_repo_main=True)
        outputs = {name: str(name in selected).lower() for name in ("linux", "windows", "macos", "install")}
        needs = {
            "plan": {"result": plan, "outputs": outputs},
            "test-linux": {"result": linux},
            "windows": {"result": "skipped"},
            "macos": {"result": "skipped"},
            "install": {"result": "skipped"},
        }
        return subprocess.run(
            [sys.executable, "-I", "-c", self.script],
            env={**os.environ, "RESULTS": json.dumps(needs)}, capture_output=True, text=True,
        )

    def test_docs_only_allows_planned_skips(self):
        result = self.verdict("README.md", "skipped")
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_docs_only_rejects_an_unplanned_run(self):
        result = self.verdict("README.md", "success")
        self.assertEqual(result.returncode, 1)
        self.assertIn("test-linux did not complete as planned", result.stderr)

    def test_linux_success_allows_other_skips(self):
        result = self.verdict("go.mod", "success")
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_required_linux_must_succeed(self):
        for status in ("failure", "skipped", "cancelled"):
            with self.subTest(status=status):
                result = self.verdict("go.mod", status)
                self.assertEqual(result.returncode, 1)
                self.assertIn(f"test-linux: {status} (expected success)", result.stdout)
                self.assertIn("test-linux did not complete as planned", result.stderr)

    def test_unsuccessful_plan_cannot_look_like_docs_only(self):
        for status in ("failure", "skipped", "cancelled"):
            with self.subTest(plan=status):
                result = self.verdict("README.md", "skipped", plan=status)
                self.assertEqual(result.returncode, 1)
                self.assertIn("Could not determine required tests", result.stderr)
