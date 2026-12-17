# Fake SendGrid

| | |
|---|---|
| Config | `fakes.sendgrid`: optional `inbound_path` (app path for [Inbound Parse](#inbound-parse)), `inbound_raw` (`true` to post raw MIME), `inbound_user` (HTTP Basic Auth username), `real_hosts` (default `true`). `{}` enables it. |
| Variables | `DOPPEL_FAKE_SENDGRID_URL` (per-run port URL); `DOPPEL_FAKE_SENDGRID_INBOUND_PASSWORD` (Basic Auth password); `DOPPEL_FAKE_SENDGRID_INBOUND_PUBLIC_KEY` (ECDSA P-256 public key for inbound signatures). |
| Real hosts | `api.sendgrid.com` over HTTPS ([real host names](../config.md#real-host-names)). `"real_hosts": false` turns routing off. |
| Recordings | Service `sendgrid`. Address `doppel-fake-sendgrid`. |
| State | `fakes/sendgrid.json`: sends, emails, `MessageIDs`, counters. |
| Diff | Sent emails (one per personalization) are `emails` entries (`--expect` names `to` as a list and `subject`). Failed and sandboxed sends are `calls`. Inbound webhooks are `calls` keyed by `request.to`. |
| Control | `POST /_doppel/inbound` (deliver inbound email); `GET /_doppel/sent` (`?to=` optional, list sent emails). |

`"fakes": {"sendgrid": {}}` runs a fake of SendGrid's v3 Mail Send API at `DOPPEL_FAKE_SENDGRID_URL`, and can run alongside other mail fakes. Nothing is sent.

## SDK wiring

`@sendgrid/mail` reaches `https://api.sendgrid.com` automatically. For clients routing can't reach ([what routing can't reach](../config.md#what-routing-cant-reach)), `"real_hosts": false`, or EU residency (`api.eu.sendgrid.com`, not in `real_hosts`), set `baseUrl`:

```js
import sgMail from "@sendgrid/mail";
import client from "@sendgrid/client";
client.setApiKey(process.env.SENDGRID_API_KEY);
client.setDefaultRequest("baseUrl", process.env.SENDGRID_API_URL); // ${DOPPEL_FAKE_SENDGRID_URL}
sgMail.setClient(client);
```

Any non-empty `Authorization: Bearer <key>` works; missing/empty answers `401` `authorization required` as a stray.

## What it implements

`POST /v3/mail/send` (JSON, 30 MB limit) answers **202** with an empty body and `X-Message-Id: doppelmsg0000000000001`. With `mail_settings.sandbox_mode.enable: true`, it validates and answers **200** with an empty body, no `X-Message-Id`, and no `emails` entry (`calls` only).

- **Request fields**: `personalizations` (1–1000, max 1000 recipients total; each produces one email with `to` required and optional `cc`, `bcc`, `from`, `subject`, `headers`, `substitutions`, `dynamic_template_data`, `custom_args`, `send_at`), `from` (required), `reply_to` or `reply_to_list` (mutually exclusive), `subject`, `content` (`text/plain`, `text/html`, `text/x-amp-html`, once each in order), `attachments` (base64 `content`, `filename`, `type`, `disposition` `attachment`/`inline`, `content_id`), `template_id`, `headers`, `categories` (max 10 strings), `custom_args`, `send_at` (Unix timestamp), `batch_id`, `asm` (`group_id`, `groups_to_display`), `ip_pool_name`, `tracking_settings`, and `mail_settings` (`bypass_*_management`, `footer`, `sandbox_mode`).
- **Substitutions, templates & headers**: `substitutions` replaces literal keys (longest key first) in `subject`, `text`, `html`, and `headers`. Templates aren't rendered (`template: {"id", "variables", "substitutions"}`). `Message-ID` and `Date` in `headers` are excluded from `emails` (`Message-ID` is kept in state for `/_doppel/sent`). Unknown fields, nested members, or unsupported mail/tracking settings answer `400` rather than being ignored.

## Errors

Responses use `{"errors": [{"message", "field", "help"}]}` returning all validation errors together:

- **401**: missing/empty Bearer token (stray).
- **400**: non-object/trailing JSON (`Bad Request`), SendGrid validation failures (missing/invalid addresses, duplicate address across `to`/`cc`/`bcc` in one personalization, >1000 personalizations or recipients, >10 categories, empty/out-of-order/unsupported `content`, missing `subject`/`content` without `template_id`, `dynamic_template_data` without `template_id`, non-string `substitutions`/`headers`/`custom_args`/`categories`, invalid `send_at`, `reply_to` with `reply_to_list`, missing attachment `filename`/base64 or `content_id` on `inline`), or unsupported fields (`sections`, unknown mail/tracking settings).
- **413**: body over 30 MB.
- **404**: any other route.

## Inbound Parse

`POST {DOPPEL_FAKE_SENDGRID_URL}/_doppel/inbound` (no credentials; ordered via the shared webhook queue, see [Determinism](../config.md#determinism)) takes [the description](mailgun.md#the-description) plus `spam_score` (numeric string) and `spam_report` (requires `spam_score`), delivers `multipart/form-data` once to `path` or `fakes.sendgrid.inbound_path` (rewriting stored URLs to the current app), and returns `200 {delivered, path, status, response, message_id}`, `502` if unreachable, or `400` on invalid input.

- **Parsed (default)**: `headers`, `dkim` (`{@<domain> : pass}`), `content-ids` (inline), `to`, `cc` (when present), `text`, `html`, `from`, `sender_ip` (`192.0.2.1`), `spam_report`/`spam_score` (when given), `envelope`, `attachments` (count), `subject`, `attachment-info`, `charsets`, `SPF` (`pass`), `attachment1`..`attachmentN`.
- **Raw (`"inbound_raw": true`)**: `dkim`, `email` (full MIME, Action Mailbox format), `to`, `from`, `sender_ip`, optional spam fields, `envelope`, `subject`, `charsets` (`to`/`from`/`subject`), `SPF`.
- **Authentication**: always sets `X-Twilio-Email-Event-Webhook-Timestamp` (clock Unix seconds) and `X-Twilio-Email-Event-Webhook-Signature` (deterministic RFC 6979 ECDSA P-256 ASN.1 SHA-256 of `timestamp + rawBody`), verifiable with `DOPPEL_FAKE_SENDGRID_INBOUND_PUBLIC_KEY` (note: `@sendgrid/eventwebhook` decodes the body as UTF-8, so verify binary-attachment posts over raw bytes with `crypto.verify`). With `inbound_user`, posts also send HTTP Basic Auth using `DOPPEL_FAKE_SENDGRID_INBOUND_PASSWORD` (or credentials in `path`). `"bad_signature": true` breaks both signature and Basic Auth.
- **Replying**: `GET /_doppel/sent` ([replying](mailgun.md#replying-to-an-email-the-app-sent)) returns the app's `Message-ID` header or `null`.

## Diff, determinism & limits

- **Diff**: `emails` entries hold `from`, `to`, `cc`, `bcc`, `reply_to`, `subject`, `text`, `html`, `amp_html`, `headers`, `tags` (`categories`), `metadata` (`custom_args`), `scheduled_at` (`send_at` RFC 3339 UTC), `attachments` (`filename`, `content_type`, `size`, `sha256`, `content_id`, `inline`), `template`, and `options`. Send recordings replace attachment `content` with `size`/`sha256` and keep `X-Message-Id` in call `headers`; inbound webhooks record under `sendgrid` (with `email` parsed as MIME) keyed by `request.to`.
- **Determinism**: counters drive `X-Message-Id` (`doppelmsg0000000000001`...) and inbound `Message-ID`; `created_at` and inbound timestamp/Date follow `DOPPEL_CLOCK` / [`clock_step`](../config.md#a-clock-that-steps); state lives in `fakes/sendgrid.json`.
- **Approximated or left out**: no Event Webhook, template rendering, `sections`, parse settings API, OAuth security policy, retries, or automatic quote stripping / spam calculation; `dkim`/`SPF`/`sender_ip` are fixed; EU `api.eu.sendgrid.com` is not in `real_hosts`.
