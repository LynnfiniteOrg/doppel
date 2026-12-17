# doppel

- Threat model: `doppel` runs the user's own app locally on ephemeral forks; adversarial local superusers (`pg_catalog`, `pg_hba.conf`) and slow-path-fallback fast paths do not get adversarial hardening.
- Run `python scripts/check-local.py` locally before finishing cross-OS changes.
- Use only synthetic fixtures and approved public examples as test targets. Never use private work repositories or data.
