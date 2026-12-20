"""List ready roadmap issues or reserve one with a create-only GitHub ref."""

import argparse
import json
import subprocess
import sys

REPO = "LynnfiniteOrg/doppel"


def api(path, data=None, *, pages=False):
    args = ["gh", "api", path]
    if data is not None:
        args += ["--method", "POST", "--input", "-"]
    if pages:
        args += ["--paginate", "--slurp"]
    raw = subprocess.check_output(args, input=json.dumps(data) if data else None, text=True)
    result = json.loads(raw)
    return [item for page in result for item in page] if pages else result


def repo(path, *args, **kwargs):
    return api(f"repos/{REPO}/{path}", *args, **kwargs)


def branch(number):
    return f"agent/issue-{number}"


def gate(issue):
    labels = {v["name"] for v in issue["labels"]}
    if issue["state"] != "open" or "pull_request" in issue:
        return "expected an open issue"
    if "tracking" in labels or issue["sub_issues_summary"]["total"]:
        return "parent issue"
    if len(labels & {"Now", "Next"}) != 1:
        return "expected exactly one of Now or Next"
    if issue["assignees"]:
        return "already assigned"
    if issue["issue_dependencies_summary"]["blocked_by"]:
        return "open dependencies"
    return None


def ready():
    refs = {r["ref"] for r in repo("git/matching-refs/heads/agent/issue-", pages=True)}
    for label in ("Now", "Next"):
        issues = repo(f"issues?state=open&labels={label}&per_page=100&sort=created&direction=asc", pages=True)
        for issue in issues:
            number = issue["number"]
            if not gate(issue) and "refs/heads/" + branch(number) not in refs:
                print(f"{label:4}  #{number}  {issue['title']}")


def claim(number):
    path = f"issues/{number}"
    login = api("user")["login"]
    sha = repo("git/ref/heads/main")["object"]["sha"]
    reason = gate(repo(path))
    if reason:
        raise SystemExit(f"Cannot claim #{number}: {reason}")
    name = branch(number)
    # A second agent, even using the same GitHub account, cannot create this ref.
    repo("git/refs", {"ref": "refs/heads/" + name, "sha": sha})
    try:
        reason = gate(repo(path))
        if reason:
            raise SystemExit(reason)
        updated = repo(path + "/assignees", {"assignees": [login]})
        if {a["login"] for a in updated["assignees"]} != {login}:
            raise SystemExit("unexpected assignment")
    except (SystemExit, subprocess.CalledProcessError, KeyError, ValueError) as exc:
        raise SystemExit(f"Stopped after creating {name}. Inspect #{number} and the ref before recovery: {exc}") from exc
    print(f"Reserved #{number} for {login} on {name} at {sha}.")
    print(f"git fetch origin {name} && git switch --track origin/{name}")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="command", required=True)
    commands.add_parser("ready")
    commands.add_parser("claim").add_argument("number", type=int)
    args = parser.parse_args()
    try:
        ready() if args.command == "ready" else claim(args.number)
    except subprocess.CalledProcessError:
        sys.exit("GitHub request failed. Check the issue and remote branch before retrying.")
