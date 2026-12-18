"""Write GitHub REST ruleset payloads locally. This script has no network access."""

import argparse
import json
from pathlib import Path


def ruleset(name, ref, *rules, bypass=()):
    return {
        "name": name,
        "target": "tag" if ref.startswith("refs/tags/") else "branch",
        "enforcement": "active",
        "conditions": {"ref_name": {"include": [ref], "exclude": []}},
        "bypass_actors": list(bypass),
        "rules": list(rules),
    }


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--release-owner-id", type=int, required=True, help="Numeric GitHub user ID")
    parser.add_argument("--out", type=Path, required=True, help="New directory outside the checkout")
    args = parser.parse_args()
    if args.release_owner_id <= 0:
        parser.error("expected a positive release owner ID")
    if args.out.resolve().is_relative_to(Path(__file__).resolve().parents[1]):
        parser.error("keep the generated account-specific files outside the checkout")

    main_branch = ruleset(
        "Protect main", "refs/heads/main",
        {"type": "deletion"},
        {"type": "non_fast_forward"},
        {"type": "pull_request", "parameters": {
            "required_approving_review_count": 0,
            "dismiss_stale_reviews_on_push": False,
            "require_code_owner_review": False,
            "require_last_push_approval": False,
            "required_review_thread_resolution": True,
        }},
        {"type": "required_status_checks", "parameters": {
            "strict_required_status_checks_policy": True,
            "required_status_checks": [{"context": "pr-check", "integration_id": 15368}],
        }},
    )
    # A bypass applies to the entire ruleset. Keep creation separate so
    # the release owner cannot move or delete an existing tag either.
    version_tags = "refs/tags/v*"
    create = ruleset(
        "Only the release owner can create version tags", version_tags,
        {"type": "creation"},
        bypass=[{"actor_type": "User", "actor_id": args.release_owner_id, "bypass_mode": "always"}],
    )
    freeze = ruleset(
        "Prevent version tag changes", version_tags,
        {"type": "update"}, {"type": "deletion"},
    )
    args.out.mkdir(parents=True, exist_ok=False)
    for name, payload in (("main", main_branch), ("tag-create", create), ("tag-freeze", freeze)):
        path = args.out / f"{name}.json"
        path.write_text(json.dumps(payload, indent=2) + "\n", encoding="utf-8")
        print(path)


if __name__ == "__main__":
    main()
