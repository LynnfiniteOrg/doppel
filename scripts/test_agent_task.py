import subprocess
import unittest
from unittest.mock import patch

from agent_task import claim, gate


def ticket(**changes):
    return dict({
        "state": "open", "labels": [{"name": "Now"}], "assignees": [],
        "issue_dependencies_summary": {"blocked_by": 0}, "sub_issues_summary": {"total": 0},
    }, **changes)


class TestClaim(unittest.TestCase):
    def test_eligibility(self):
        self.assertIsNone(gate(ticket()))
        self.assertIsNone(gate(ticket(labels=[{"name": "Next"}])))
        for changes in [
            {"state": "closed"}, {"assignees": [{"login": "alice"}]},
            {"labels": [{"name": "Now"}, {"name": "tracking"}]},
            {"labels": [{"name": "Later"}]}, {"pull_request": {}},
            {"sub_issues_summary": {"total": 1}}, {"issue_dependencies_summary": {"blocked_by": 1}},
        ]:
            with self.subTest(changes=changes):
                self.assertTrue(gate(ticket(**changes)))

    @patch("agent_task.api", return_value={"login": "alice"})
    @patch("agent_task.repo")
    def test_duplicate_ref_stops_before_assignment(self, repo, _):
        repo.side_effect = [{"object": {"sha": "abc"}}, ticket(), subprocess.CalledProcessError(1, "gh")]
        with self.assertRaises(subprocess.CalledProcessError):
            claim(30)
        repo.assert_called_with("git/refs", {"ref": "refs/heads/agent/issue-30", "sha": "abc"})

    @patch("agent_task.api", return_value={"login": "alice"})
    @patch("agent_task.repo")
    def test_recheck_after_reservation(self, repo, _):
        repo.side_effect = [{"object": {"sha": "abc"}}, ticket(), {}, ticket(state="closed")]
        with self.assertRaisesRegex(SystemExit, "Stopped after creating"):
            claim(30)
        repo.assert_called_with("issues/30")

    @patch("agent_task.api", return_value={"login": "alice"})
    @patch("agent_task.repo")
    @patch("builtins.print")
    def test_success(self, output, repo, _):
        repo.side_effect = [{"object": {"sha": "abc"}}, ticket(), {}, ticket(), {"assignees": [{"login": "alice"}]}]
        claim(30)
        repo.assert_called_with("issues/30/assignees", {"assignees": ["alice"]})
        self.assertIn("agent/issue-30", output.call_args.args[0])
