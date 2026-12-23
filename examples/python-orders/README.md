# Python orders demo app

A small pure-stdlib Python 3 order-processing app used to exercise doppel's Python shim without third-party packages:

| Feature | Layer it tests |
|---|---|
| SQLite database (`orders.db`) | Snapshot and fork |
| `clock` and its default one-second step | Deterministic advancing timestamps in Python and Stripe webhooks |
| Seeded `uuid4`, `secrets`, `PYTHONHASHSEED`, fixed `os.getpid()` | Deterministic IDs, hashes, signer child process, and `email.utils.make_msgid()` without `--control` |
| Request streams & per-file streams | Isolating extra random draws to their request/file |
| Child subprocess (`app/sign.py`) | Separate deterministic child seed and fixed PPID/PID |
| Stripe & Resend real host HTTPS routes | `https://api.stripe.com` and `https://api.resend.com` with `SSL_CERT_FILE` |
| `http.client` direct socket routes | `DOPPEL_OUTBOUND_ROUTES` (`doppel-fake-webhooks`) and `app.host` (`orders.doppel.test` via `DOPPEL_APP_SOCKET` / Windows named pipe) |
| Receipt files (`ORDERS_FILES_DIR`) | Copy-on-write files and diff |

## With doppel

```sh
doppel snapshot
doppel check --code ../agent-worktree/examples/python-orders
```

On Linux and macOS the demo uses SQLite write-ahead logging for the database
managed by doppel. While serving a disposable fork it keeps one connection
open and uses `synchronous=NORMAL` on each connection. SQLite can then
checkpoint the writes at shutdown instead of on every request. These forks
may lose recent transactions on power failure. The ordinary database outside
doppel keeps its original settings. Windows keeps rollback journaling.
