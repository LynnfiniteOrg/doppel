# Generic HTTP record/replay

| | |
|---|---|
| Config | `fakes.http.<name>`: `url`, upstream HTTP(S) origin. |
| Variables | `DOPPEL_FAKE_<NAME>_URL` (e.g. `DOPPEL_FAKE_QUOTES_URL`), base URL with prefix. |
| Real hosts | None (base-URL override required). |
| Recordings | Service `http.<name>`. Address `doppel-fake-<name>` (with prefix). |
| State | `fakes/http-<name>.json` (`0600`). |
| Diff | `calls`. |

```json
{"fakes": {"http": {"quotes": {"url": "https://quotes.example.test"}}}, "env": {"QUOTES_URL": "${DOPPEL_FAKE_QUOTES_URL}"}}
```

Names match `^[a-z][a-z0-9_]*$` and exclude built-in fake names ([Fakes](../config.md#fakes)). `url` must be an `http://` or `https://` origin without credentials, path, query, or fragment.

Unlike built-in SDK fakes (which route [real host names](../config.md#real-host-names) over TLS), generic HTTP fakes have no real hosts: point the client at `DOPPEL_FAKE_<NAME>_URL` and append paths while preserving its `/_doppel/<token>` prefix. Calls without the prefix return `403` (stray); direct calls to `url` hit outbound blocking.

- **Record (`--record`):** `doppel snapshot --record` (or `--replace --record`) forwards headers/bodies (<=16 MiB, 30 s timeout) only to `url`. Same-origin `Location` redirects rewrite onto the prefix; cross-origin redirects return unfollowed. Upstream errors return `502 {"error":"upstream_record_failed"}` and fail the snapshot.
- **Replay (offline):** Runs and normal snapshots stay offline. Requests match SHA-256 of method, escaped path, sorted query, `Content-Type` media type, and normalized body (JSON key order/whitespace and form field order ignored; JSON numbers, arrays, and raw bytes exact; other headers ignored). Duplicates replay in capture order; unseen/exhausted requests return `502 {"error":"unmatched_http_request"}` and `check` warns about them; a request whose URL or body contains the current time only matches with [`"clock_step": "0s"`](../config.md#a-clock-that-steps); malformed input or >16 MiB bodies return `400`. Changing `url` requires re-recording.
- **Bodies & LLMs:** `gzip`/`deflate` bodies record decoded while cassettes keep wire bytes ([Compressed bodies](../config.md#compressed-bodies)). For offline synthetic LLM replies, use [OpenAI](openai.md) or [Anthropic](anthropic.md).
