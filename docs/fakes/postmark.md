# Fake Postmark

| | |
|---|---|
| Config | `fakes.postmark`: optional `inbound_path` (app path for [inbound email](#inbound-email)), `inbound_user` (HTTP Basic Auth username), `real_hosts` (default `true`). `{}` enables it. |
| Variables | `DOPPEL_FAKE_POSTMARK_URL` (per-run port URL); `DOPPEL_FAKE_POSTMARK_INBOUND_PASSWORD` (Basic Auth password when `inbound_user` is set). |
| Real hosts | `api.postmarkapp.com` over HTTPS ([real host names](../config.md#real-host-names)). `"real_hosts": false` turns routing off. |
| Recordings | Service `postmark`. Address `doppel-fake-postmark`. |
| State | `fakes/postmark.json`: accepted emails, `SentMessageID`s, counters. |
| Diff | Accepted sends are `emails` entries (`--expect` names `to` as a list and `subject`). Failed sends, `POSTMARK_API_TEST` sends, and failed batch items are not `emails` (whole-request failures stay in `calls`). Inbound webhooks are `calls` keyed by `request.OriginalRecipient`. |
| Control | `POST /_doppel/inbound` (deliver inbound email); `GET /_doppel/sent` (`?to=` optional, list sent emails). |

`"fakes": {"postmark": {}}` runs a fake of Postmark's sending API at `DOPPEL_FAKE_POSTMARK_URL`, and can run alongside other mail fakes. Nothing is sent.

## SDK wiring

The `postmark` SDK reaches `https://api.postmarkapp.com` automatically. For clients routing can't reach ([what routing can't reach](../config.md#what-routing-cant-reach)) or `"real_hosts": false`:

```js
const url = new URL(process.env.POSTMARK_API_URL); // ${DOPPEL_FAKE_POSTMARK_URL}
const client = new postmark.ServerClient(process.env.POSTMARK_SERVER_TOKEN, { requestHost: url.host, useHttps: false });
```

Any non-empty `X-Postmark-Server-Token` works. Missing it returns `401` (`ErrorCode: 10`, `X-PM-ApiErrorCode: 10`) as a stray (unless `X-Postmark-Account-Token` was sent, which is recorded). With `POSTMARK_API_TEST` as the server token, sends validate and return `MessageID: "00000000-0000-0000-0000-000000000000"` (`Test job accepted`) without recording state or `emails`.

## What it implements

| Endpoint | Behavior |
|---|---|
| `POST /email` | Send one email (10 MB limit). |
| `POST /email/batch` | Send JSON array of up to 500 emails (50 MB limit). |
| `POST /email/withTemplate` | Send one template email (10 MB limit). |
| `POST /email/batchWithTemplates` | Send `{"Messages": [...]}` of up to 500 template emails (50 MB limit). |

- **Fields**: `From`, `To`, `Cc`, `Bcc`, `ReplyTo` (comma-separated strings, max 50 recipients total), `Subject`, `HtmlBody`, `TextBody`, `Tag`, `Headers` (`[{Name, Value}]`), `TrackOpens` (bool), `TrackLinks` (`None`/`HtmlAndText`/`HtmlOnly`/`TextOnly`), `Metadata` (string map), `Attachments` (`Name`, base64 `Content`, `ContentType`, `ContentID`, `ContentLength` number, `Disposition` `inline`/`attachment`), `MessageStream` (any accepted). Template sends omit `Subject`/`HtmlBody`/`TextBody` and take `TemplateId` or `TemplateAlias`, `TemplateModel` (object), and `InlineCss` (bool).
- **Responses**: `200 {"To", "SubmittedAt", "MessageID", "ErrorCode": 0, "Message": "OK"}` (or an array for batches, with per-item errors inline).
- **Templates & special headers**: templates aren't rendered (`template: {"id" or "alias", "variables"}`, `subject: null`). `Message-ID` and `Date` in `Headers` are excluded from `emails` and `Message-ID` is kept in state for replies.

## Errors

Responses use `{"ErrorCode", "Message"}` and `X-PM-ApiErrorCode`:

- **401** `10`: missing `X-Postmark-Server-Token`.
- **422** `300`: invalid `From`/`To`/`Cc`/`Bcc`/`ReplyTo`, zero or >50 recipients, missing `TextBody`/`HtmlBody`, invalid `TrackLinks`/`Headers`/`Metadata`/`Attachments`/`TrackOpens`/`InlineCss`.
- **422** `402`: invalid JSON or trailing data; `403`: unknown top-level or nested field; `410`: >500 batch items; `1101`: missing `TemplateId` and `TemplateAlias`; `1120`: missing `TemplateModel`; `1109`: missing `Messages` in `batchWithTemplates`.
- **413** `300`: request exceeds 10 MB (single) or 50 MB (batch).
- **404** `404`: all other routes (bounces, templates, servers, streams, stats, webhooks, suppressions, bulk).

## Inbound email

`POST {DOPPEL_FAKE_POSTMARK_URL}/_doppel/inbound` (no credentials; ordered via the shared webhook queue, see [Determinism](../config.md#determinism)) takes [the description](mailgun.md#the-description) plus `tag` (`Tag`), delivers JSON once to `path` or `fakes.postmark.inbound_path` (rewriting stored URLs to the current app), and returns `200 {delivered, path, status, response, message_id, MessageID}`, `502` if unreachable, or `400` on invalid input.

- **JSON payload**: `FromName`, `MessageStream` (`"inbound"`), `From`, `FromFull` (`{Email, Name, MailboxHash}`), `To`, `ToFull`, `Cc`, `CcFull`, `Bcc` (`""`), `BccFull` (`[]`), `OriginalRecipient`, `Subject`, `MessageID` (`00000000-0000-4000-9000-NNNNNNNNNNNN`), `ReplyTo`, `MailboxHash` (`+tag` from `OriginalRecipient`), `Date`, `TextBody`, `HtmlBody`, `StrippedTextReply` (`stripped_text`, else `text` if `In-Reply-To`/`References` present, else `""`), `Tag`, `Headers`, `Attachments` (`Content` base64, `ContentID` `cid:<id>` when set).
- **Authentication**: with `inbound_user`, posts send HTTP Basic Auth using `DOPPEL_FAKE_POSTMARK_INBOUND_PASSWORD` (or credentials in a `path` URL). `"bad_signature": true` sends a wrong password (refused with `400` if no basic auth is configured).
- **Replying**: `GET /_doppel/sent` ([replying](mailgun.md#replying-to-an-email-the-app-sent)) returns the app's `Message-ID` header or `<MessageID@mtasv.net>`.

## Diff, determinism & limits

- **Diff**: `emails` entries hold `from`, `to`, `cc`, `bcc`, `reply_to`, `subject`, `text`, `html`, `headers`, `tags` (`[Tag]`), `metadata`, `options` (`TrackOpens`, `TrackLinks`, `MessageStream`, `InlineCss`), `template`, and `attachments` (`filename`, `content_type`, `size`, `sha256`; `content_id` without `cid:` and `inline: true` for `ContentID` or `Disposition: "inline"`). Request and inbound webhook recordings replace attachment `Content` with `Size` and `Sha256`.
- **Determinism**: counters generate `MessageID` (`00000000-0000-4000-8000-...`) and inbound `MessageID` (`00000000-0000-4000-9000-...`); `SubmittedAt` (UTC, 7 fractional digits) and default inbound `Date` follow `DOPPEL_CLOCK` / [`clock_step`](../config.md#a-clock-that-steps); state lives in `fakes/postmark.json`.
- **Approximated or left out**: no outbound webhooks, template rendering, retries, `RawEmail`, inbound rules/API, auto-added SPF/DKIM/SpamAssassin headers, or non-sending APIs (`404`). For Postmark SMTP, use the [SMTP fake](mail.md#smtp).
