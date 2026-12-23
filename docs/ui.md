# Interactive local UI

Run `doppel ui` in a project or pass `--config path/to/doppel.json` (defaults to `http://127.0.0.1:7846`, `--listen` overrides). Open the link it prints, including the part after `#`. The page keeps the token for that tab only, so reloading works, and a new tab needs the printed link again. The link changes each time `doppel ui` starts.

Your browser's history may keep the printed link. It stops working when `doppel ui` ends.

## Views

- **Scenarios:** edit command and replay scenarios, import retained `calls.jsonl`, run scratch tests, inspect responses/calls/logs.
- **Check and diff:** compare forks or checkouts, inspect behavior sections, copy Markdown, build/evaluate `--expect` rules.
- **Configuration:** structured and raw `doppel.json` editor with validation and tracked-input preview.
- **Runs and forks:** monitor background jobs, build snapshots, fork, run, inspect logs, and prune.

## Security model

Loopback only with strict `Host`/origin checks, 256-bit launch token (carried after `#` in the printed link, kept in the tab's `sessionStorage`, and required as `X-Doppel-Token` on every `/api/` request; no cookies), strict CSP, and atomic revision-checked project-local JSON writes (symlinks, dotfiles, store paths, and cross-kind overwrites rejected).
