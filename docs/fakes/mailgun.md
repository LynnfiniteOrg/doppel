# Fake Mailgun

| | |
|---|---|
| Config | `fakes.mailgun`: `inbound_path` (optional path for [inbound email](#inbound-email)); `real_hosts` (default `true`). `{}` enables it. |
| Variables | `DOPPEL_FAKE_MAILGUN_URL` (`http://doppel-fake-mailgun`, a [stable address](../config.md#determinism) served on HTTP/80 and HTTPS/443); `DOPPEL_FAKE_MAILGUN_WEBHOOK_SIGNING_KEY`. |
| Real hosts | `api.mailgun.net`, `api.eu.mailgun.net` over HTTPS ([real host names](../config.md#real-host-names)). `"real_hosts": false` turns routing off. |
| Recordings | Service `mailgun`. Address `doppel-fake-mailgun`. |
| State | `fakes/mailgun.json`: sent messages (`sent_headers`), events, suppressions, stored inbound messages, counters. |
| Diff | Sent emails are `emails` entries (one per recipient in a batch; `--expect` names `to` as a list and `subject`). Failed sends, event reads, suppressions, stored fetches, and inbound webhooks (`calls`, keyed by `request.recipient`). |
| Control | `POST /_doppel/inbound` (deliver inbound email); `GET /_doppel/sent` (`?to=` optional, list sent emails). |

`"fakes": {"mailgun": {}}` runs a fake of Mailgun's v3 API at `DOPPEL_FAKE_MAILGUN_URL`, and can run alongside `fakes.mail`. Nothing is sent.

## SDK wiring

`mailgun.js` reaches `https://api.mailgun.net` and `https://api.eu.mailgun.net` automatically. For clients routing can't reach ([what routing can't reach](../config.md#what-routing-cant-reach)) or `"real_hosts": false`, set `url`:

```js
const mg = new Mailgun(FormData).client({ username: "api", key: process.env.MAILGUN_API_KEY, url: process.env.MAILGUN_URL }); // ${DOPPEL_FAKE_MAILGUN_URL}
```

Endpoints are at root (Ghost's `mailgun_base_url` / `bulkEmail.mailgun.baseUrl` strips `/v3`, so `${DOPPEL_FAKE_MAILGUN_URL}` and `${DOPPEL_FAKE_MAILGUN_URL}/v3` both work). `nodemailer-mailgun-transport` takes host, port, and `protocol: "http:"`. Because `DOPPEL_FAKE_MAILGUN_URL` is a [stable address](../config.md#determinism) served on both HTTP (port 80) and HTTPS (port 443, `https://doppel-fake-mailgun` with doppel's CA), seed-stored URLs and event paging links work across all forks.

Auth requires HTTP Basic Auth as user `api` with any non-empty key; missing/wrong auth answers `401` `Forbidden` (plain text) as a stray.

## Endpoints

| Endpoint | Behavior |
|---|---|
| `POST /v3/{domain}/messages` | Form-encoded or multipart send (32 MiB limit). Answers `200 {"id": "<YYYYMMDDhhmmss.NNNNNN@domain>", "message": "Queued. Thank you."}`. |
| `POST /v3/{domain}/messages.mime` | MIME send: `to`, `message` (file or string), `recipient-variables`, `template`, `t:version`, `t:text`, `t:variables`, plus `h:`, `v:`, `o:`. |
| `GET /v3/{domain}/events` and `/v3/{domain}/events/{page}` | Filtered and paged domain events (see [Events](#events)). |
| `POST /v3/{domain}/{bounces,complaints,unsubscribes}` | Add suppression via form (`address`, optional `created_at`; `code`/`error` for bounces; `tag` for unsubscribes, default `*`) or JSON list up to 1000 (`tags` supported). |
| `GET`, `DELETE /v3/{domain}/{bounces,complaints,unsubscribes}/{address}` | Read or delete one suppression (`404` `Address not found in <kind> table`). |
| `GET /v3/domains/{domain}/messages/{key}` and `.../attachments/{n}` | Fetch stored `action: "store"` inbound message JSON (or `body-mime` with `Accept: message/rfc2822`) or attachment bytes (`404` `Message not found`). |

Accepted send fields: `from`, `to`, `cc`, `bcc` (repeatable, comma-separated, max 1000 recipients), `subject`, `text`, `html`, `amp-html`, `attachment` and `inline` (repeatable files; inline `content_id` is filename), `h:<Header>` (`h:Reply-To` maps to `reply_to`; `h:Message-Id` and `h:Date` go only to `sent_headers`), `v:<name>` (`metadata`), `o:tag` (max 10), `o:deliverytime` (RFC 2822), `o:testmode`, `o:tracking`, `o:tracking-clicks`, `o:tracking-opens`, `o:require-tls`, `o:skip-verification`, `o:dkim`, `o:secondary-dkim`, `o:secondary-dkim-public`, `o:deliverytime-optimize-period`, `o:time-zone-localize`, `o:sending-ip`, `o:sending-ip-pool`, `o:tracking-pixel-location-top`, `o:archive-to`, `o:suppress-headers`, `template` (`t:version`, `t:text`, `t:variables`), and `recipient-variables`.

- **Batch sending**: `recipient-variables` (JSON object keyed by address) produces 1 recorded call and 1 `emails` entry per `to` recipient (`cc`/`bcc` copied; diff pairs batches in O(N²)). `%recipient.<name>%` expands in `subject`, `text`, `html`, `amp-html`, `h:` headers (`h:Reply-To` included), and `v:` variables (not `from` or `template`); missing variables stay literal.
- **Who gets `messages.mime` mail**: the `to` parameter decides, not the message's headers, as [on SMTP](mail.md#smtp): `bcc` includes people only named in `to`, and `not_sent_to` lists people a header names that `to` leaves out. They get no events and don't match `/_doppel/sent?to=`.
- **Templates**: not rendered; `template` records `{"name", "version", "text", "variables"}` (`t:variables` decoded).

## Errors

- **401** `Forbidden` (plain text, stray): missing Basic Auth user `api`.
- **400** `{"message": "..."}`: missing/invalid `from`/`to`/`cc`/`bcc`, missing body/template, >1000 recipients, >10 tags, invalid `recipient-variables`/`t:variables` JSON, invalid `o:deliverytime`, invalid `o:testmode`/`o:tracking*` values (accepts `yes`/`no`/`true`/`false`, plus `htmlonly` on `o:tracking-clicks`), unsupported content type, or any unsupported parameter/`o:` option/file field/events param/parentheses in event filters (refused instead of ignored).
- **404** `{"message": "..."}`: domains, templates, suppression lists, webhooks, routes, mailing lists, stats, `/v1/analytics/logs`, validation.
- **413**: body over 32 MiB.

## Events

Each recipient (`to`, `cc`, `bcc`, without `not_sent_to`) adds `accepted` then `delivered`, or `failed` (`severity: "permanent"`, `log-level: "error"`, `reason`: `suppress-bounce` / `suppress-complaint` / `suppress-unsubscribe`, `delivery-status` code `605`/`607`/`606`) if suppressed (`*` or matching tag for unsubscribes). If `o:deliverytime` is after the clock at send time, only `accepted` is emitted. Event fields include `id` (`doppelevent00000000001`...), `event`, `timestamp` (clock Unix seconds), `log-level`, `recipient`, `recipient-domain`, `tags`, `user-variables` (substituted per batch recipient), `flags` (`is-test-mode`), `envelope`, `message` (`headers`: `to`, `from`, `subject`, `message-id` without `<>`; `attachments`), `method: "HTTP"` on `accepted`, and `delivery-status` (`code: 250`, `message: "OK"`, etc.) on `delivered`.

`GET /v3/{domain}/events` accepts `begin`, `end` (Unix seconds or RFC 2822), `ascending` (`yes`/`no`), `limit` (1–300, default 100), and case-insensitive filters `event`, `recipient`, `from`, `to`, `subject` (substring), `message-id`, `tags`, `severity` (`OR`, `AND`, `NOT`, quoted phrases; no parentheses). Without `end`, events return newest first unless `ascending=yes` or `begin` is given; with both, `begin` to `end`. Paging links use `<DOPPEL_FAKE_MAILGUN_URL>/v3/{domain}/events/{page}` (query params alongside `{page}` are ignored; past-end pages return empty `items`).

## Inbound email

`POST {DOPPEL_FAKE_MAILGUN_URL}/_doppel/inbound` (no credentials; ordered via the shared webhook queue, see [Determinism](../config.md#determinism)) builds and signs an inbound post from [the description](#the-description), delivers once to `path` or `fakes.mailgun.inbound_path` (URLs are rewritten to the current run's app, preserving `app.host`), and answers once the app responds: `200 {"delivered": true, "path", "status", "response", "message_id", "token", ...}` (`storage_key` and `message_url` for `store`), `502 {"delivered": false, "error", ...}` if unreachable, or `400 {"error"}` if invalid.

- **Formats**: URLs ending in `mime` (e.g. `.../mime`, `raw-mime`) send form-encoded `body-mime`, `recipient`, `sender`, `from`, `subject`, stripped fields, `message-headers`, header params, `timestamp`, `token`, `signature` (Action Mailbox format). URLs ending in `json` are refused (`400`). Other `forward` paths send form-encoded, or `multipart/form-data` with attachments (`body-plain`, `body-html`, stripped fields, `message-headers`, header params, `content-id-map`, `attachment-count`, `attachment-1`..`N`, `timestamp`, `token`, `signature`). `"action": "store"` posts `store(notify=)` fields (`domain`, `attachments` JSON, `message-url`, etc.) and saves the message in state.
- **Signing & stripping**: `timestamp` is clock Unix seconds, `token` is `doppel` + 44-digit counter, `signature` is hex HMAC-SHA256 of `timestamp+token` with `DOPPEL_FAKE_MAILGUN_WEBHOOK_SIGNING_KEY` (`"bad_signature": true` uses another key). `stripped-text`/`stripped-html`/`stripped-signature` default to full `text`/`html`/`""` (no quote heuristics); `html` without `text` is refused (`400`).

### The description

Shared by Mailgun, [SendGrid](sendgrid.md#inbound-parse), and [Postmark](postmark.md#inbound-email):

| Field | Means |
|---|---|
| `from` | Required. One address (`Name <user@host>` or `user@host`). |
| `to` | Required. Address list (string or list of strings), written verbatim when ASCII. |
| `cc`, `reply_to` | Optional address lists. |
| `recipient`, `sender` | Bare envelope addresses (`RCPT TO`, `MAIL FROM`). Default: first `to` and `from` address. |
| `subject`, `text`, `html` | Message content (UTF-8 encoded as quoted-printable / RFC 2047 when non-ASCII). |
| `stripped_text`, `stripped_html`, `stripped_signature` | Explicit stripped fields; each provider maps these to its own fields. |
| `message_id`, `in_reply_to`, `references`, `date` | Headers (`message_id` defaults to `<doppel-inbound-N@sender-domain>`, `references` to `in_reply_to`, `date` to clock RFC 5322). |
| `headers` | Extra headers (`{"X-Name": "value"}` or value list), sorted by name. |
| `attachments` | List of `{"filename", "content_type", "content" or "content_base64" or "file" (relative to doppel.json dir), "content_id", "inline"}` (max 25 MB each). |
| `path` | Delivery path or URL on the app (overrides `inbound_path`). |
| `bad_signature` | `true` breaks the provider's signature/basic-auth authentication. |
| Provider extras | Mailgun: `action` (`forward` or `store`); Postmark: `tag`; SendGrid: `spam_score`, `spam_report`. |

### Replying to an email the app sent

`GET <fake>/_doppel/sent` (`?to=<address>` optional, no credentials) lists sent emails (`{"emails": [{"id", "message_id", "from", "to", "cc", "reply_to", "subject", "headers"}]}`) on Mailgun, SendGrid, and Postmark (`created_at` included on SendGrid and Postmark, `not_sent_to` on Mailgun), with `message_id` ready for `in_reply_to`:

- **Mailgun**: `h:Message-Id` if sent, else `<…@domain>`.
- **SendGrid**: `Message-ID` header if sent, else `null`.
- **Postmark**: `Message-ID` header if sent, else `<MessageID@mtasv.net>`.
- **SMTP / Resend / SES**: no `/_doppel/sent` endpoint; reply to the app-set `Message-ID` (SMTP recordings normalize client `Message-ID`s to `<N@doppel-fake-smtp>`).

## Diff, determinism & limits

- **Diff**: `emails` entries hold `from`, `to`, `cc`, `bcc`, `not_sent_to` (`messages.mime`), `reply_to`, `subject`, `text`, `html`, `amp_html`, `headers`, `tags`, `scheduled_at` (RFC 3339 UTC), `attachments` (`filename`, `content_type`, `size`, `sha256`, `content_id`, `inline`), `metadata` (`v:`), `options` (`o:`), `template`, `recipient_variables`. `messages.mime` parses via the [SMTP fake](mail.md#smtp) parser; `h:Message-Id`/`h:Date` stay in `sent_headers` only. Inbound deliveries record as `mailgun` webhooks in `calls` (with `body-mime` parsed as MIME).
- **Determinism**: counters drive send IDs (`<YYYYMMDDhhmmss.NNNNNN@domain>`), event IDs, inbound tokens/Message-IDs/storage keys; times follow `DOPPEL_CLOCK` / [`clock_step`](../config.md#a-clock-that-steps); state lives in `fakes/mailgun.json`.
- **Approximated or left out**: no outbound delivery/open/click/bounce webhooks; no template rendering, suppression listing, domains, `/v3/routes`, mailing lists, stats, or `/v1/analytics/logs`; no inbound JSON forwarding, retries, `DELETE` stored messages, `stored` events, or auto-added `Received`/`DKIM`/spam headers; complaint/unsubscribe status codes (`607`/`606`) and validation error texts are approximated.
