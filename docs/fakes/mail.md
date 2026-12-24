# Fake mail

| | |
|---|---|
| Config | `fakes.mail`: `provider` (`resend` default, or `smtp`); `real_hosts` (default `true`). See [fakes](../config.md#fakes). |
| Variables | `DOPPEL_FAKE_MAIL_URL` (`resend`, per-run port); `DOPPEL_FAKE_SMTP_HOST` (`127.0.0.1`), `DOPPEL_FAKE_SMTP_PORT` (`smtp`). |
| Real hosts | `api.resend.com` over HTTPS (`resend`; [real host names](../config.md#real-host-names)). `"real_hosts": false` disables it. |
| Recordings | Service `mail`; address `doppel-fake-mail` (`resend`) or `doppel-fake-smtp` (`smtp`). |
| State | `fakes/mail.json` (counter, stored emails). |
| Diff | Sent mail is `emails` (`--expect` names `to` list and `subject`; [diff](../cli.md#diff)); failures and refused SMTP commands are `calls`. |

## Resend

`"fakes": {"mail": {}}` (or `{"provider": "resend"}`) fakes Resend at `DOPPEL_FAKE_MAIL_URL`. The `resend` SDK hits `https://api.resend.com` automatically; set `RESEND_BASE_URL=${DOPPEL_FAKE_MAIL_URL}` (`examples/booking/doppel.json`) for clients [routing can't reach](../config.md#what-routing-cant-reach) or `"real_hosts": false`. Any `Bearer <key>` works; missing `Bearer` answers `401` `missing_api_key` (stray).

- **Endpoints**: `POST /emails` (`200 {"id"}`), `POST /emails/batch` (JSON array, `200 {"data": [{"id"}, ...]}` or `422` `validation_error`), `GET /emails/{id}` (`200` or `404` `not_found`); other paths `404`.
- **Fields & state**: sends require non-empty `from`, `to`, `subject`, and `html`, `text`, or `react` (`422` `missing_required_field`). `fakes/mail.json` (`GET /emails/{id}`) keeps `object: "email"`, `id` (`00000000-0000-4000-8000-NNNNNNNNNNNN`), `created_at` (`DOPPEL_CLOCK` / [`clock_step`](../config.md#a-clock-that-steps)), `last_event: "delivered"`, `from`, `to`, `cc`, `bcc`, `reply_to`, `subject`, `html`, `text`, `headers`, `tags`. Diff `emails` keep all sent fields (`react`, `attachments`, etc.) with `to`/`cc`/`bcc` as lists.

## SMTP

`"fakes": {"mail": {"provider": "smtp"}}` listens on `127.0.0.1` (`DOPPEL_FAKE_SMTP_HOST`, `DOPPEL_FAKE_SMTP_PORT`; `examples/booking/doppel.smtp.json`):

```json
"env": { "SMTP_HOST": "${DOPPEL_FAKE_SMTP_HOST}", "SMTP_PORT": "${DOPPEL_FAKE_SMTP_PORT}" }
```

```js
nodemailer.createTransport({ host: process.env.SMTP_HOST, port: Number(process.env.SMTP_PORT), secure: false, ignoreTLS: true });
```

- **No TLS**: no implicit TLS; `STARTTLS` answers `502`. Disable TLS in clients (Rails `enable_starttls_auto: false`, Django `EMAIL_USE_TLS = False` / `EMAIL_USE_SSL = False`, Laravel `MAIL_ENCRYPTION=null`; Go `smtp.PlainAuth` permits plain auth on `127.0.0.1`).
- **Protocol & limits**: `220 doppel-fake-smtp`; `EHLO`/`HELO` (`PIPELINING`, `8BITMIME`, `SMTPUTF8`, `SIZE 33554432`, `AUTH PLAIN LOGIN`), optional `AUTH PLAIN`/`LOGIN` (any base64, unrecorded), `MAIL FROM`, `RCPT TO`, `DATA` (dot-unstuffing), `RSET`, `NOOP`, `VRFY` (`252`), `HELP` (`214`), `QUIT` (`221`), multi-message connections. Max 32 MiB (`552`), 1000 recipients (`452`), 4 KiB line (`500`), 10 s hello / 5 min command timeouts; no `BDAT` or `DSN`.
- **Diff & recordings**: `SMTP DATA 250` parses MIME into `emails` (`from`, `to`, `cc`, `bcc` including envelope-only, `not_sent_to`, `reply_to`, `subject`, first `text`/`html` parts as UTF-8/LF or `base64:…`, other `headers`, `attachments` `{filename, content_type, size, sha256, content_id, inline}`, or `{malformed, size, sha256}`); refused post-`EHLO` commands record `SMTP <VERB> <code>` in `calls`.
- **Who gets the mail**: the envelope (`RCPT TO`) decides, not the headers ([RFC 5321, section 2.3.1](https://www.rfc-editor.org/rfc/rfc5321#section-2.3.1)). `to` and `cc` show the headers. `bcc` shows a `Bcc` header and everyone who is only in the envelope. `not_sent_to` lists the bare lower-case addresses that a header names and the envelope leaves out, and is absent when there are none. Addresses match without regard to case, display names, repeats, groups (`Team: a@x.com, b@x.com;`) or how an international domain is written (`bücher.example`, `xn--bcher-kva.example`). A header that can't be read as addresses is shown as it is and adds nothing to `not_sent_to`.
- **Message-ID & Date**: omitted from `emails`, saved in `sent_headers` (`fakes/mail.json`). Assigns `<N@doppel-fake-smtp>`, normalizes client `Message-ID`s (`<>`/bare) in recordings, and rewrites matching `In-Reply-To`/`References`. App-stored PID `Message-ID`s vary in unshimmed runtimes (e.g. Rails; Node and Python shims fix `process.pid` / `os.getpid()`); switching Resend vs SMTP shifts PRNG streams after the first email.
- **Strays, ordering & outbound**: pre-`EHLO` commands outside `EHLO`/`HELO`/`NOOP`/`RSET`/`QUIT` answer `500`, close, and log in `stray.jsonl`. Connections count active from accept until the first message (or `RSET`) and during `MAIL`..`DATA` ([ordering](../config.md#determinism)). Node and Python shims block real outbound SMTP; other runtimes outside [isolated runtime](../runtime.md) ignore proxy vars.
