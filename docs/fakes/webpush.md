# Fake Web Push

| | |
|---|---|
| Config | `fakes.webpush`: `{}` (no settings). |
| Variables | `DOPPEL_FAKE_WEBPUSH_URL` (`http://doppel-fake-webpush`, [stable address](../config.md#determinism) also serving HTTPS on port 443). |
| Real hosts | None (endpoints come from `/_doppel/subscriptions`). |
| Control | `POST /_doppel/subscriptions`, `POST /_doppel/subscriptions/expire`, `POST /_doppel/throttle`. |
| Recordings | Service `webpush` (decrypted plaintext and VAPID metadata; never ciphertext or JWTs). Address `doppel-fake-webpush`. |
| State | `fakes/webpush.json` (minted subscriptions, counters, pending throttle). |
| Diff | Accepted pushes are entries in the shared `push` section (`"Push notifications"`, `key: ["to"]`, `label: ["to", "title"]`, `required: ["to"]`; `--expect` names `to`). Refused pushes and control calls are `calls`. |

## Subscriptions and control endpoints

`"fakes": {"webpush": {}}` fakes an RFC 8030 / 8291 / 8292 push service. Because scenarios have no browser, mint subscriptions and trigger failures via `POST` JSON control endpoints on `DOPPEL_FAKE_WEBPUSH_URL`:

| Path | Body | Answer |
|---|---|---|
| `/_doppel/subscriptions` | `{}` or `{"applicationServerKey": "<base64url P-256>"}` | `201` `PushSubscription.toJSON()` (`endpoint`: `http://doppel-fake-webpush/push/sub_doppel<n>`, `expirationTime: null`, `keys: {p256dh, auth}`). Restricts pushes to that VAPID key when set. |
| `/_doppel/subscriptions/expire` | `{"endpoint": "...", "reason": "expired"}` (`"expired"` default or `"unsubscribed"`; accepts full URL or `sub_doppel...` id) | `200` `{"endpoint", "state"}` (`404` if unknown). State persists. |
| `/_doppel/throttle` | `{"count": 1, "retry_after": 60}` (defaults shown; `count: 0` clears) | `200`. Next `count` pushes (after endpoint/method checks) answer `429` with `Retry-After`. |

Subscription keys derive deterministically from the counter and a constant seed in doppel's source (never use them for real data).

## SDK wiring

Both custom `fetch` senders and the `web-push` Node package work unmodified against minted `http://doppel-fake-webpush/push/...` endpoints: `web-push` opens TLS on port 443 even for `http://` endpoints, which doppel routes to the fake and accepts `http://doppel-fake-webpush` (and `https://doppel-fake-webpush` over TLS) as VAPID `aud`. For clients outside proxy/shim routing, see [What routing can't reach](../config.md#what-routing-cant-reach).

## Pushing

`POST /push/<id>` validates RFC 8030 headers and decrypts the message:

| Header | Rule |
|---|---|
| `TTL` | Required non-negative integer seconds (echoed in response `TTL`). |
| `Urgency` | `very-low`, `low`, `normal` (default), or `high` (single header value). |
| `Topic` | At most 32 base64url chars (`^[A-Za-z0-9_-]{1,32}$`). |
| `Content-Encoding` | `aes128gcm` (RFC 8291) or `aesgcm` with `Encryption: salt=...` and `Crypto-Key: dh=...` (required if body is non-empty). |
| `Authorization` | `vapid t=<JWT>, k=<pub>` or legacy `WebPush <JWT>` with `Crypto-Key: p256ecdsa=<pub>`. |

VAPID JWTs must use ES256 signed by `k`, have `aud` matching `http://doppel-fake-webpush` (or `https://doppel-fake-webpush` over TLS), and `exp` after doppel's clock (`DOPPEL_CLOCK`, or stepped time under [`clock_step`](../config.md#a-clock-that-steps)) and ≤ 24 hours ahead; `k` must not equal the message's ECDH key (`sub` is optional).

Accepted pushes up to 4096 octets (3993 plaintext with `aes128gcm`) answer `201 Created` with `Location: http://doppel-fake-webpush/m/msg_doppel<n>` and `TTL`. Payloads that fail decryption still answer `201` (like real push services) and record `error` so failures surface in diffs.

## Errors

Errors return Mozilla autopush's JSON shape (`{"code", "errno", "error", "message"}`):

| Status | `errno` | When |
|---|---|---|
| `400` | `111` / `112` / `113` | Missing `TTL` or missing `Content-Encoding` with body / invalid `TTL` / invalid `Topic`. |
| `400` | `999` / `110` / `101` | Bad or repeated `Urgency` / unsupported `Content-Encoding`, bad `Encryption`/`Crypto-Key`, or VAPID `k` reusing ECDH key / `aesgcm` missing `salt` or `dh`. |
| `401` | `109` | Missing VAPID on a restricted subscription, or malformed/non-VAPID `Authorization`. |
| `403` | `109` | Bad VAPID signature, wrong `aud`, expired or > 24h `exp`, non-ES256, or wrong `applicationServerKey`. |
| `404` | `102` | Unknown subscription endpoint (unknown non-push paths are also logged as strays). |
| `405` | `999` | Non-`POST` method. |
| `410` | `103` / `106` | Expired / unsubscribed via `/_doppel/subscriptions/expire`. |
| `413` | `104` | Body > 4096 octets. |
| `429` | `201` | Throttled via `/_doppel/throttle` (`Retry-After` set). |
| `501` | `999` | Any request to `/m/<id>` (receipts/deletion unimplemented). |

## Determinism and diff

Because encryption and ES256 VAPID signatures use fresh nonces per send, the fake discards ciphertext and JWTs and records only decrypted plaintext, validated headers, and VAPID `{key, subject}`. Subscription and message ids use counters in `fakes/webpush.json`.

Each accepted `push` entry (paired by `to` in order) holds:

| Field | Holds |
|---|---|
| `to`, `via` | Subscription endpoint (`http://doppel-fake-webpush/push/sub_doppel<n>`) and `"webpush"`. |
| `title` | JSON payload's `title` or `notification.title`, when present. |
| `payload` | Decrypted JSON, UTF-8 string, or `{"size", "sha256"}` (omitted when body is empty). |
| `ttl`, `urgency`, `topic`, `encoding` | Request headers (`urgency` defaults to `"normal"`). |
| `vapid`, `error` | `{"key", "subject"}` when VAPID was sent; decryption `error` when decryption failed. |

Refused pushes record their headers and decrypted `payload` (or `size`) in `calls`.

## Approximated or left out

- **Instant delivery**: `TTL`, `Urgency`, and `Topic` are validated and recorded but do not queue, expire, or replace messages; provider `TTL` caps (30d/28d) are not enforced.
- **Status conventions**: uses RFC 8292 `401`/`403` split and push-service `410` (rather than RFC 8030 `404`), with autopush `errno` JSON bodies.
- **Unimplemented**: `/m/<id>` receipts and deletion (`501`; `Prefer: respond-async` returns `201`), service worker delivery, and `expirationTime` (always `null`).
