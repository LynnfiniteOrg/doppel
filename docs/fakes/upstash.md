# Fake Upstash (Redis over REST, and QStash)

| | |
|---|---|
| Config | `fakes.upstash`: `{}` enables it (`real_hosts` optional via [real host names](../config.md#real-host-names)). |
| Variables | `DOPPEL_FAKE_UPSTASH_URL` (Redis + QStash endpoint), `DOPPEL_FAKE_UPSTASH_REDIS_TOKEN`, `DOPPEL_FAKE_UPSTASH_QSTASH_TOKEN`, `DOPPEL_FAKE_UPSTASH_QSTASH_CURRENT_SIGNING_KEY`, `DOPPEL_FAKE_UPSTASH_QSTASH_NEXT_SIGNING_KEY`. |
| Real hosts | `*.upstash.io` over HTTPS: Redis hosts (`<name>.upstash.io`) and QStash hosts (`qstash.upstash.io`, `qstash-*.upstash.io`). `"real_hosts": false` disables routing. |
| Recordings | Service `upstash`. Address `doppel-fake-upstash`. QStash deliveries record as webhooks. |
| State | `fakes/upstash/`: `state.json` (keys, scripts, QStash state) and `blobs/`. |
| Diff | `files`: `redis://<database>/<key>` (with `type` and `expires_at` metadata). Successful Redis write-only calls compare via keys and leave `calls`; reads, failures, scripts, and QStash calls stay in `calls`. |
| Control | `POST /_doppel/redis/expire` and `POST /_doppel/qstash/schedules/{id}/trigger` on `DOPPEL_FAKE_UPSTASH_URL`. |

`"fakes": {"upstash": {}}` fakes Upstash Redis REST and QStash offline with state saved in snapshots and forked cleanly.

## Reaching it

With real-host routing enabled, `@upstash/redis`, `@upstash/ratelimit`, and `@upstash/qstash` work against `https://<name>.upstash.io` and `https://qstash.upstash.io` with just doppel's tokens and signing keys:

```json
"env": {
  "UPSTASH_REDIS_REST_URL": "https://us1-merry-cat-32748.upstash.io",
  "UPSTASH_REDIS_REST_TOKEN": "${DOPPEL_FAKE_UPSTASH_REDIS_TOKEN}",
  "QSTASH_TOKEN": "${DOPPEL_FAKE_UPSTASH_QSTASH_TOKEN}",
  "QSTASH_CURRENT_SIGNING_KEY": "${DOPPEL_FAKE_UPSTASH_QSTASH_CURRENT_SIGNING_KEY}",
  "QSTASH_NEXT_SIGNING_KEY": "${DOPPEL_FAKE_UPSTASH_QSTASH_NEXT_SIGNING_KEY}"
}
```

For clients [routing can't reach](../config.md#what-routing-cant-reach) or with `"real_hosts": false`, set `"UPSTASH_REDIS_REST_URL": "${DOPPEL_FAKE_UPSTASH_URL}"` and `"QSTASH_URL": "${DOPPEL_FAKE_UPSTASH_URL}"`. Requests to `<name>.upstash.io` isolate per-host database `<name>.upstash.io` (serving Redis only); `qstash*.upstash.io` serves QStash only; `DOPPEL_FAKE_UPSTASH_URL` routes `/v2/` to QStash and everything else to database `default`.

## Redis

- **Wire format:** `POST /` JSON command array (`["SET", "k", "v", "EX", 60]`), path-style commands (`/set/k/v` with body as final arg and query params except `_token` appended), `POST /pipeline`, and `POST /multi-exec` (aborts with `EXECABORT` if any command fails arity/syntax check).
- **Auth & headers:** `Authorization: Bearer <token>` or `?_token=<token>` (any non-empty token; missing answers `401 {"error": "Unauthorized"}` stray). `Upstash-Encoding: base64` base64-encodes result strings except `OK`; `Upstash-Response-Format` other than `json` returns `400`.
- **Recording:** Path commands normalize to `POST /` with arg arrays; responses record decoded; strings > 4 KiB or invalid UTF-8 record as size/SHA-256 digests. Tokens are omitted.

### Supported commands

- **Strings:** `GET`, `SET` (`NX`, `XX`, `GET`, `EX`, `PX`, `EXAT`, `PXAT`, `KEEPTTL`), `SETNX`, `SETEX`, `PSETEX`, `GETSET`, `MGET`, `MSET`, `MSETNX`, `INCR`, `DECR`, `INCRBY`, `DECRBY`, `INCRBYFLOAT`, `APPEND`, `STRLEN`, `GETRANGE`, `SETRANGE`, `GETDEL`, `GETEX`.
- **Keys:** `DEL`, `UNLINK`, `EXISTS`, `TOUCH`, `EXPIRE`, `PEXPIRE`, `EXPIREAT`, `PEXPIREAT` (`NX`, `XX`, `GT`, `LT`), `TTL`, `PTTL`, `EXPIRETIME`, `PEXPIRETIME`, `PERSIST`, `TYPE`, `KEYS`, `SCAN` (`MATCH`, `COUNT`, `TYPE`), `RENAME`, `RENAMENX`, `DBSIZE`, `FLUSHDB`, `FLUSHALL`.
- **Hashes:** `HSET`, `HMSET`, `HSETNX`, `HGET`, `HMGET`, `HGETALL`, `HKEYS`, `HVALS`, `HDEL`, `HEXISTS`, `HLEN`, `HSTRLEN`, `HINCRBY`, `HINCRBYFLOAT`, `HSCAN`.
- **Lists:** `LPUSH`, `RPUSH`, `LPUSHX`, `RPUSHX`, `LPOP`, `RPOP` (with count), `LRANGE`, `LLEN`, `LINDEX`, `LSET`, `LREM`, `LTRIM`, `LINSERT`, `LPOS`, `LMOVE`, `RPOPLPUSH`.
- **Sets:** `SADD`, `SREM`, `SMEMBERS`, `SISMEMBER`, `SMISMEMBER`, `SCARD`, `SPOP`, `SRANDMEMBER`, `SUNION`, `SINTER`, `SDIFF`, `SUNIONSTORE`, `SINTERSTORE`, `SDIFFSTORE`, `SMOVE`, `SSCAN`.
- **Sorted sets:** `ZADD` (`NX`, `XX`, `GT`, `LT`, `CH`, `INCR`), `ZINCRBY`, `ZREM`, `ZSCORE`, `ZMSCORE`, `ZCARD`, `ZCOUNT`, `ZLEXCOUNT`, `ZRANK`, `ZREVRANK` (`WITHSCORE`), `ZRANGE` (rank, `BYSCORE`, `BYLEX`, `REV`, `LIMIT`, `WITHSCORES`), `ZREVRANGE`, `ZRANGEBYSCORE`, `ZREVRANGEBYSCORE`, `ZRANGEBYLEX`, `ZREVRANGEBYLEX`, `ZREMRANGEBYSCORE`, `ZREMRANGEBYRANK`, `ZREMRANGEBYLEX`, `ZPOPMIN`, `ZPOPMAX`, `ZSCAN`.
- **Server & scripts:** `PING`, `ECHO`, `TIME` (doppel's clock), `EVAL`, `EVALSHA`, `EVAL_RO`, `EVALSHA_RO`, `SCRIPT LOAD`, `SCRIPT EXISTS`, `SCRIPT FLUSH`.

Unsupported commands return `ERR unknown command ...` (including HyperLogLog, JSON, streams, bitmaps, geo, pub/sub, blocking commands, single `MULTI`/`EXEC`, `ZUNIONSTORE`, `ZINTERSTORE`, `OBJECT`, `DUMP`). Where Redis order is unspecified (`KEYS`, `SCAN`, `SMEMBERS`, set ops, `SPOP`, `SRANDMEMBER`), the fake returns sorted deterministic order.

## Scripts

There is no general Lua interpreter; known scripts execute natively in Go by SHA-1, keeping per-database script caches (`EVALSHA` returns `NOSCRIPT` until loaded via `EVAL` or `SCRIPT LOAD`):

- **Covered (`@upstash/ratelimit` 1.1.0–2.2.1, 38 hashes):** `fixedWindow` (`limit`, `getRemaining`), `slidingWindow` (`limit`, `getRemaining`), `tokenBucket` (`limit`, `getRemaining`), `cachedFixedWindow` (`limit`, `getRemaining`), `MultiRegionRatelimit` fixed and sliding windows (`limit`, `getRemaining`), `resetUsedTokens`, and `enableProtection` deny-list checks (`1.2.1+`). Version-specific arg/dynamic-limit/reply quirks are preserved (including `cachedFixedWindow`'s upstream quirk that never sets a key expiry).
- **Not covered:** `@upstash/ratelimit` 1.0.x (8 hashes), `@upstash/lock`, Upstash Workflow, `@upstash/core-analytics` read scripts, and any other Lua script fail `EVAL`/`SCRIPT LOAD` with `ERR doppel's fake Upstash does not interpret Lua scripts: script <sha1> is not one it knows. It runs @upstash/ratelimit's scripts (1.1.0 to 2.2.1) natively by their SHA-1; see docs/fakes/upstash.md`.

### Expiry, rate limits, and the clock

Expiry and `TIME` read doppel's clock (see [A clock that steps](../config.md#a-clock-that-steps)):

- **By default, or with your own `clock_step`:** Keys expire and `@upstash/ratelimit` windows/buckets advance across app requests (`blockUntilReady` still loops within one request because the clock only steps between requests; see [A clock that steps](../config.md#a-clock-that-steps)).
- **With `"clock_step": "0s"`:** Keys with positive TTLs do not expire during or across runs on a fork (past `EXPIREAT` / `EXPIRE 0` expires immediately); rate-limit windows stay fixed, and `blockUntilReady` hangs until timeout once limited.
- **Control expiry:** `POST {DOPPEL_FAKE_UPSTASH_URL}/_doppel/redis/expire` (optional `{"database": "default", "keys": [...]}`; waits for idleness per [Ordering](../config.md#determinism)) immediately deletes matching keys that have a TTL and returns `{"expired": [...]}`. Note `@upstash/ratelimit`'s in-memory `ephemeralCache` may still block identifiers locally until reset.
- `@upstash/ratelimit` `analytics: true` writes via `ZINCRBY` (succeeds), while reading analytics fails (unknown Lua script). `enableProtection` downloads IP deny lists from GitHub (blocked offline).

## QStash

Served on `qstash*.upstash.io` or `/v2/` on `DOPPEL_FAKE_UPSTASH_URL`, requiring `Authorization: Bearer <token>` (missing returns `401` stray):

| Request | Behavior |
|---|---|
| `POST /v2/publish/{destination}` | Returns `201 {"messageId", "url"}` (plus `"deduplicated": true` if deduplicated). |
| `POST /v2/enqueue/{queue}/{destination}` | Same; auto-creates `queue` if absent. |
| `POST /v2/batch` | Array of `{"destination", "headers", "body", "queue"}`; returns `201` array. |
| `POST /v2/schedules/{destination}` | Requires `Upstash-Cron` (5 fields, optional `CRON_TZ=`/`TZ=`); optional `Upstash-Schedule-Id` to upsert. Returns `201 {"scheduleId"}`. |
| `GET /v2/schedules`, `GET`/`DELETE /v2/schedules/{id}`, `PATCH /v2/schedules/{id}/pause` & `/resume` | Manage schedules. |
| `GET`/`DELETE /v2/messages/{id}` | Inspect or cancel (`202`) pending messages. |
| `POST /v2/queues` (`{"queueName", "parallelism", "paused"}`), `GET /v2/queues`, `GET`/`DELETE /v2/queues/{name}` | Manage queues. |
| `GET /v2/dlq`, `DELETE /v2/dlq/{dlqId}` | List entire DLQ (no filters/paging) or delete entry. |

Supported headers: `Upstash-Method`, `Upstash-Delay`, `Upstash-Not-Before`, `Upstash-Retries` (default `3`), `Upstash-Retry-Delay`, `Upstash-Callback`, `Upstash-Failure-Callback`, `Upstash-Timeout`, `Upstash-Deduplication-Id`, `Upstash-Content-Based-Deduplication`, `Upstash-Flow-Control-Key`, `Upstash-Flow-Control-Value`, `Upstash-Label`, `Upstash-Redact-Fields`, `Upstash-Cron`, `Upstash-Schedule-Id`, `Upstash-Queue-Name`, `Content-Type`, `Upstash-Forward-*` (forwarded without prefix), and `Upstash-Telemetry-*` (ignored). Unknown `Upstash-*` headers fail with `400`; `upstash-*` query params are stripped from destinations.

- **Delivery:** Destinations target the running app's path and query through doppel's webhook queue in publish order, carrying `Upstash-Message-Id`, `Upstash-Retried`, `Upstash-Schedule-Id`, `User-Agent: Upstash-QStash`, forwarded headers, and `Upstash-Signature` (HS256 JWT signed with `DOPPEL_FAKE_UPSTASH_QSTASH_CURRENT_SIGNING_KEY`, verified by `@upstash/qstash`'s `Receiver`). Delays (`Upstash-Delay`, `Upstash-Not-Before`) are recorded but delivered immediately; non-2xx responses retry immediately until exhausted, moving to the DLQ (stripping hop headers including `Date`) and enqueueing callbacks.
- **Addresses:** A destination or callback keeps its escapes: `/files/a%2Fb` and `/files/a/b` are two addresses, in the recording, in the signature's `sub` and in the call your app gets. Publish and enqueue also accept a destination encoded as a whole (`https%3A%2F%2F...`); it counts as the plain address. A schedule is recorded with its destination's query.
- **Schedules:** Never fire on timer; trigger via `POST {DOPPEL_FAKE_UPSTASH_URL}/_doppel/qstash/schedules/{id}/trigger` (`409` if paused; waits for idleness per [Ordering](../config.md#determinism)).
- **Deduplication & limits:** Deduplication persists for the fork's lifetime. URL groups/topics, LLM/email APIs, Upstash Workflow, `/v2/events`, DLQ filtering/paging/retry, bulk cancel, queue pause/resume, signing key rotation (`501`), flow-control enforcement, and queue parallelism limits are not implemented.

## Diff and determinism

- **Diff:** Each Redis key renders to `files` as `redis://<database>/<key>` (indented JSON strings/objects, sorted hashes/sets/zsets, `type` and `expires_at` metadata). Calls made solely of successful Redis writes (e.g. `SET` without `GET`, `DEL`, `HSET`, `INCR`, `LPUSH`, `ZADD`, or pure-write pipelines) are omitted from `calls`; reads, failures, script calls, and all QStash API/webhook calls appear in `calls`.
- **Determinism:** QStash IDs (`msg_doppel...`, `scd_doppel...`, `jwt_doppel...`, DLQ `<ms>-<n>`) use state counters; timestamps, TTLs, and `Upstash-Signature` `iat`/`nbf`/`exp` (+5m) use doppel's clock (`DOPPEL_CLOCK`, or stepping clock with `clock_step`). `INCRBYFLOAT` rounds to 15 significant digits; script error strings follow Redis's `@user_script` format.
