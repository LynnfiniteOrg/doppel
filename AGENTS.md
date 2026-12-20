# doppel

- Threat model: `doppel` runs the user's own app locally on ephemeral forks; adversarial local superusers (`pg_catalog`, `pg_hba.conf`) and slow-path-fallback fast paths do not get adversarial hardening.
- Run `python scripts/check-local.py` locally before finishing cross-OS changes.
- Use only synthetic fixtures and approved public examples as test targets. Never use private work repositories or data.

## Maintainer roadmap tasks

- For authorised roadmap work, follow [the issue workflow](docs/issue-workflow.md). Run `python scripts/agent_task.py ready` to find unblocked issues. Read the issue and its parent, check for open PRs, and reserve the selected issue before starting. Reuse a reservation explicitly assigned to this session.
- Include the issue number, evidence against each acceptance criterion, test commands, results and remaining gaps in the PR. Leave final review and merge to the maintainer unless explicitly authorised.
