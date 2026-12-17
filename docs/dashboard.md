# Local dashboard

Run `doppel dashboard` with repeated `--root <dir>` or one `--store <dir>` (defaults to `http://127.0.0.1:7845`, `--listen` overrides). Serves read-only GET endpoints on loopback without starting apps or mutating stores.

## Exploring & durable history

Filters by store, time, and text cover up to 300 chronological runs (median/p95 computed over plotted runs) and 14 days of comparisons, with colored [line diffs](cli.md#line-diffs-of-text-values). Discovery walks rooted stores (depth 8, 20k total entries, 2k/dir, 32 MiB total, 4 MiB/file; child symlinks skipped). Atomic `schema_version: 1` events in `history/runs` and `history/comparisons` survive fork pruning (logs/payloads require retained run files; reports > 4 MiB retain counts only).

## API

- `GET /api/state`: `{generated_at, stores[], forks[], runs[], comparisons[], warnings[]}` (`stores[]` includes `snapshots`, `forks`, `running`, `pool_ready`, `disk_bytes`; `runs[]` and `comparisons[]` include optional `cost`, and `comparisons[]` includes `changes` for database, files, calls, emails, sms, responses, blocked, setup).
- `GET /api/run?id=<id>`: run metadata (incl. optional `cost`), retained `output`, and `logs` (`app`, `scenario`, `state` tailed to 64 KiB with `[last 64 KiB]`). Missing logs show `Log unavailable (not retained or pruned).` / `Log unavailable (pruned or not retained).` / `Log unavailable.`.
- `GET /api/comparison?id=<id>`: saved entry (incl. optional `cost`) and structured `report` (`null` with warning if > 4 MiB).
- Unknown IDs return 404 JSON (`{"error":{"code":"Not Found","message":"..."}}`). Pool staleness checks share discovery limits and cache unchanged input fingerprints across refreshes.
