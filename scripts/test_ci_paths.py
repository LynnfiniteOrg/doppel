import unittest

from ci_paths import select


class SelectJobsTest(unittest.TestCase):
    def test_docs_and_code(self):
        docs = ["README.md", "docs/config.md", "docs/release notes.md"]
        self.assertEqual(select(docs, same_repo_main=True), set())
        for path in ("cmd/doppel/main.go", "e2e/cli_test.go", "go.sum", ".github/workflows/ci.yml",
                     "scripts/ci_go_test.py", "scripts/test_ci_go_test.py", "scripts/ci_verify_shards.py"):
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
