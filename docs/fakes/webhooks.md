# Webhook sink

| | |
|---|---|
| Config | `fakes.webhooks`: `responses`, optional delivery response rules ([Responses](#responses)). `{}` returns `200 {}`. |
| Variables | `DOPPEL_FAKE_WEBHOOKS_URL` (`http://doppel-fake-webhooks/hooks`, [stable address](../config.md#determinism) also serving HTTPS on port 443). |
| Real hosts | None (configure targets under `DOPPEL_FAKE_WEBHOOKS_URL`). |
| Recordings | Service `webhooks` (`request`). Address `doppel-fake-webhooks`. |
| State | `fakes/webhooks.json` (`deliveries` count and per-rule match counts). |
| Diff | Deliveries under `/hooks` are `webhooks` entries (`"Webhooks sent"`, `key: ["url"]`, `label: ["url", "event"]`, `required: ["url"]`; `--expect` names `url`). |

## Wiring and strays

`"fakes": {"webhooks": {}}` accepts outgoing webhooks sent to app-configured target URLs (calls to hard-coded external hosts still hit the outbound proxy; use a provider fake or [generic HTTP fake](http.md) for those). Point targets at subpaths/queries under `${DOPPEL_FAKE_WEBHOOKS_URL}` (e.g. `${DOPPEL_FAKE_WEBHOOKS_URL}/acme/orders?source=shop`) so diffs distinguish them. Both `http://doppel-fake-webhooks/hooks/...` and `https://doppel-fake-webhooks/hooks/...` route to the sink ([Determinism](../config.md#determinism)); recorded `url` values always begin with `http://doppel-fake-webhooks`. Requests outside `/hooks` return `404` plain text and go to `stray.jsonl`.

## What is recorded

| Field | Holds |
|---|---|
| `url`, `method`, `status` | Full `http://doppel-fake-webhooks/hooks/...` URL, HTTP method, and response status. |
| `event` | First non-empty header of `X-Event`, `X-Event-Name`, `X-Event-Type`, `X-Webhook-Event`, `X-GitHub-Event`, `X-Gitlab-Event`, `X-Gitea-Event`, `X-Shopify-Topic`, `X-WC-Webhook-Topic`, `X-Ghost-Event`, `X-Hook-Event`; else body's top-level `event`, `type`, `event_type`, `eventType`, `topic`, or `action` string. |
| `headers` | Meaningful headers, lowercased, multi-values joined with `, ` (`Authorization` redacted to `<scheme> [redacted]`). |
| `body` | JSON (`application/json`, `*+json`, or valid JSON `{...}`/`[...]`) as JSON at any size; `application/x-www-form-urlencoded` as nested fields; other UTF-8 text ≤ 64 KiB as string; binary or larger text as `{"size", "sha256"}`. Omitted if empty. |

Stripped headers: `Sec-*` and `X-Forwarded-*` (prefix match), plus exact keys `Accept`, `Accept-Encoding`, `Accept-Language`, `Cache-Control`, `Connection`, `Content-Length`, `Date`, `Doppel-Request`, `Expect`, `Forwarded`, `Host`, `Keep-Alive`, `Pragma`, `Proxy-Authorization`, `Proxy-Connection`, `TE`, `Trailer`, `Transfer-Encoding`, `Upgrade`, `User-Agent`, `Via`, `Traceparent`, `Tracestate`, `Baggage`, `Sentry-Trace`, `X-Amzn-Trace-Id`, `X-B3-TraceId`, `X-B3-SpanId`, `X-B3-ParentSpanId`, `X-B3-Sampled`, `X-Cloud-Trace-Context`. Signatures (`X-Hub-Signature-256`, `X-Ghost-Signature`, `webhook-*`), version (`Content-Version`), and custom headers are retained.

## Responses

Rules in `responses` are tried in order; the first matching rule with remaining `times` wins (default `200 {}` `application/json`):

```json
"fakes": {"webhooks": {"responses": [
  {"path": "/flaky", "status": 503, "times": 2, "headers": {"Retry-After": "0"}},
  {"path": "/legacy", "method": "POST", "status": 400, "body": "invalid payload"},
  {"path": "/", "status": 202, "body": {"accepted": true}}
]}}
```

| Key | Means |
|---|---|
| `path` | Required segment-prefix below `/hooks` (`/flaky` matches `/flaky` and `/flaky/orders`, not `/flakyness`; `/` matches all). |
| `method` | Optional HTTP method filter (case-insensitive). |
| `status` | `200`–`599` (default `200`). |
| `body` | JSON value (`application/json`), or JSON string sent raw as `text/plain; charset=utf-8` (default `{}` for 2xx, empty otherwise). |
| `headers` | Extra response headers (`Content-Type` overrides default; `Content-Length` rejected). |
| `times` | Max deliveries matched (`0`/absent = unlimited). Match counts persist in `fakes/webhooks.json`. |

## Timing, determinism, and diff

Before each seed/scenario request and before stopping the app, doppel waits until fakes and Node apps (`app.idle.wait`, default `true`, up to `app.idle.timeout` 2s) are idle (see [Waiting for the app](../config.md#waiting-for-the-app)). Deliveries sent during a request or asynchronously after a Node app's response (e.g. Ghost model events) are waited for automatically; timers > 1s, external worker queues, or non-Node apps are not tracked and may need `${DOPPEL_APP_URL}/_doppel/wait`.

The sink generates no ids or timestamps; signatures computed by the app over `DOPPEL_CLOCK` and seeded randomness match across forks. `webhooks` diff entries pair by `url` in order (e.g. `{"section": "webhooks", "match": {"change": "changed", "a": {"url": "http://doppel-fake-webhooks/hooks/acme/orders?source=shop"}, "b": {"url": "http://doppel-fake-webhooks/hooks/acme/orders?source=shop", "body": {"order": {"gift": true}}}}}`).

**Limits.** Receive-only sink (provider fakes send inbound webhooks); stable name routing requires doppel's Node/Python shim or `HTTP_PROXY`/`HTTPS_PROXY` ([What routing can't reach](../config.md#what-routing-cant-reach)).
