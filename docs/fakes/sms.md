# Fake SMS (Twilio Messages and Verify)

| | |
|---|---|
| Config | `fakes.sms`: `provider` (`twilio`, default/only); for [Verify](#twilio-verify), `verify_code` and `verify_services`. |
| Variables | `DOPPEL_FAKE_SMS_URL` (base URL for Messages & Verify); `DOPPEL_FAKE_SMS_AUTH_TOKEN` (signs status callbacks). |
| Real hosts | `api.twilio.com` and `verify.twilio.com` over HTTPS ([real host names](../config.md#real-host-names)); `"real_hosts": false` disables. |
| Recordings | Service `sms`. Address `doppel-fake-sms`. |
| State | `fakes/sms.json` |
| Diff | Sent Messages and Verify `sms`/`whatsapp` codes are `sms` entries paired by `To` (`--expect` names `To`); failed sends, fetches, callbacks (`webhook` keyed by `request.MessageStatus`), and other Verify calls are `calls`. |

`"fakes": {"sms": {"provider": "twilio"}}` fakes Twilio's 2010-04-01 Messages API and Verify v2 under `DOPPEL_FAKE_SMS_URL`. The `twilio` Node SDK works unmodified via `api.twilio.com` and `verify.twilio.com` ([real host names](../config.md#real-host-names)). For `"real_hosts": false` or clients [routing can't reach](../config.md#what-routing-cant-reach), pass a `twilio.RequestClient` subclass rewriting origin (`scheme` + `host`) to `DOPPEL_FAKE_SMS_URL` while keeping the path, or configure per-product base URLs with `DOPPEL_FAKE_SMS_URL`.

## Messages API

| Endpoint | Does |
|---|---|
| `POST /2010-04-01/Accounts/{AccountSid}/Messages.json` | Form-encoded send. Answers `201` (`status: "queued"`); stored as `delivered` with `date_sent`. |
| `GET /2010-04-01/Accounts/{AccountSid}/Messages/{Sid}.json` | Fetches message for `AccountSid`. |

Missing Basic auth -> `401` (`20003`, stray); unknown routes -> `404` (`20404`). Validation failures return `400` `{"code", "message", "more_info", "status"}`: `21604` missing `To`; `21603` missing `From` and `MessagingServiceSid`; `21602` missing `Body`/`MediaUrl`/`ContentSid`; `21211`/`21212` invalid `To` (E.164, optional `whatsapp:`) or `From` (E.164 with optional `whatsapp:`, shortcode, or 1–11 char alphanumeric sender); `21609` invalid `StatusCallback` (`http(s)` URL with host).

Magic test numbers fail with `400` and consume no sid:

| Number | As `To` (optional `whatsapp:`) | As `From` |
|---|---|---|
| `+15005550001` | `21211`, invalid number | `21212`, invalid number |
| `+15005550002` | `21612`, unreachable | |
| `+15005550003` | `21408`, no region permission | |
| `+15005550004` | `21610`, blocked | |
| `+15005550009` | `21614`, not mobile | |
| `+15005550007` | | `21606`, not SMS-capable |
| `+15005550008` | | `21611`, queue full |

**Callbacks, determinism, & diff.** With `StatusCallback`, the fake queues `sent` then `delivered` form-encoded `POST` webhooks (`MessageSid`, `SmsSid`, `MessageStatus`, `SmsStatus`, `AccountSid`, `ApiVersion`, `To`, `From`, `MessagingServiceSid`) to the callback path and query on the app, signed in `X-Twilio-Signature` (HMAC-SHA1 of exact `StatusCallback` URL + sorted params using `DOPPEL_FAKE_SMS_AUTH_TOKEN`, accepted by `twilio.validateRequest`). Sids are `SM` + 32 hex digits from a counter in `fakes/sms.json`; RFC 2822 dates read doppel's clock (`DOPPEL_CLOCK`, or stepped time under [`clock_step`](../config.md#a-clock-that-steps)). `sms` entries keep Twilio params (`To`, `From`, `Body`, `MediaUrl` list, `StatusCallback`, ...) paired by `To`.

## Twilio Verify

Shares `DOPPEL_FAKE_SMS_URL`, Basic auth (`account_sid` from username), and `fakes/sms.json`:

| Endpoint | Does |
|---|---|
| `POST /v2/Services` | Creates service (`FriendlyName` required, `CodeLength` 4–10 default 6). Answers `201`. |
| `GET /v2/Services/{ServiceSid}` | Fetches service from state or `verify_services`. |
| `POST /v2/Services/{ServiceSid}/Verifications` | Starts/resends (`To`, `Channel`: `sms`, `call`, `email`, `whatsapp`). Answers `201` (`pending`). |
| `GET /v2/Services/{ServiceSid}/Verifications/{Sid}` | Fetches verification in current status (after expiry check). |
| `POST /v2/Services/{ServiceSid}/Verifications/{Sid}` | Updates `Status` (`canceled` or `approved`). |
| `POST /v2/Services/{ServiceSid}/VerificationCheck` | Checks `Code` by `To` or `VerificationSid` -> `200` (`approved`/`valid: true` or `pending`/`valid: false`). |

Other `/v2/` paths answer `404` (`20404`).

- **Services & codes.** `fakes.sms.verify_services` maps preset `VA` + 32-hex sids to friendly names (default flags: `code_length: 6`, `dtmf_input_required: true`, `push.include_date: true`). Codes default to the first `code_length` digits of `1234567890` (`123456`), overridden by `fakes.sms.verify_code` (4–10 digits) or `CustomCode` (4–10 alphanumeric chars, no `CustomCodeEnabled` check).
- **Statuses & expiry.** Starts `pending`; resending to a `pending` or `max_attempts_reached` `To` reuses the sid/code and appends `send_code_attempts` (6th send -> `429` `60203`). Right code -> `approved` (`valid: true`); 5th wrong code -> `max_attempts_reached`, after which checks return `429` `60202`. Verifications expire 10 minutes after creation against doppel's clock (`f.clock()`): fixed clocks expire only if a later run/fork advances `clock` ≥ 10 minutes; [`clock_step`](../config.md#a-clock-that-steps) expires them once stepped request time reaches 10 minutes past `date_created`. Checking/updating an `approved`, `canceled`, or `expired` verification returns `404` (`20404`), while `GET` still returns it.
- **Errors:** `400, 20001` missing required param (`FriendlyName`, `To`, `Channel`, `Code`, `Status`); `400, 60200` invalid/unknown param, invalid `To`/`Channel`/`Status`/`CodeLength`/`CustomCode`, missing `To`+`VerificationSid`, or unsupported `Channel` (`sna`, `auto`, `rcs`) / `EnableSnaClientToken`/`SnaClientToken`; `400, 60205` `+15005550009` via `sms` (`call` succeeds); `404, 20404` missing/closed resource; `429, 60203`/`60202` max sends/checks.
- **Ids, diff, & limits.** `VA`/`VE`/`VL` sids use separate counters in `fakes/sms.json`; dates are ISO 8601 from doppel's clock. `sms`/`whatsapp` sends emit `sms` diff entries with request params, `ServiceSid`, and `Body: "Your {friendly_name} verification code is: {code}"` (`CustomFriendlyName` overrides service name via the internal `Doppel-Sms-Body` recording header); `call`/`email` sends, checks, updates, fetches, and services stay in `calls`. Bodies are English (`Locale` ignored); Verify Events webhooks aren't sent; `lookup` is `{}`; `Amount`/`Payee` are echoed; rate limits, Fraud Guard, templates, and channel prerequisites have no effect.
