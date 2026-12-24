# Fake CAPTCHA verification

| | |
|---|---|
| Config | `fakes.captcha`: `hostname` (default `localhost`), `recaptcha` (`v3` default or `v2`), `real_hosts` (default `true`). |
| Variables | `DOPPEL_FAKE_CAPTCHA_URL`, base URL serving all three providers. |
| Real hosts | `challenges.cloudflare.com`, `www.google.com`, `www.recaptcha.net`, `api.hcaptcha.com`, `hcaptcha.com` over HTTPS ([real host names](../config.md#real-host-names)). |
| Recordings | Service `captcha` (logged without `secret`). Address `doppel-fake-captcha`. |
| State | None. |
| Diff | `calls`. |

Real hosts serve only their own path (`404` on others); `DOPPEL_FAKE_CAPTCHA_URL` serves all three for `"real_hosts": false` or [unsupported clients](../config.md#what-routing-cant-reach):

| Provider | Real host path | Fake URL path |
|---|---|---|
| Turnstile | `POST https://challenges.cloudflare.com/turnstile/v0/siteverify` | `POST .../turnstile/v0/siteverify` |
| reCAPTCHA | `POST/GET https://www.google.com/recaptcha/api/siteverify` (or `www.recaptcha.net`) | `POST/GET .../recaptcha/api/siteverify` |
| hCaptcha | `POST https://api.hcaptcha.com/siteverify` (or `hcaptcha.com`) | `POST .../siteverify` |

## Magic tokens and secrets

Verification is stateless: any non-empty token passes unless it triggers a failure. Append `?action=<a>&cdata=<c>` to set Turnstile `action`/`cdata` and reCAPTCHA v3 `action`. Turnstile tokens >2048 chars fail with `invalid-input-response`.

| Token (before `?`) | Turnstile | reCAPTCHA | hCaptcha |
|---|---|---|---|
| `doppel-invalid` | `invalid-input-response` | `invalid-input-response` | `invalid-input-response` |
| `doppel-expired` | `timeout-or-duplicate` | `timeout-or-duplicate` | `expired-input-response` |
| `doppel-used` | `timeout-or-duplicate` | `timeout-or-duplicate` | `already-seen-response` |
| `doppel-low-score` | passes | `v3`: passes (`score: 0.1`); `v2`: passes | passes |
| Anything else | passes | passes (`v3`: `score: 0.9`) | passes |

| Secret | Outcome |
|---|---|
| Missing | `missing-input-secret` (+ `missing-input-response` if token missing) |
| `doppel-invalid-secret` | `invalid-input-secret` |
| Turnstile `1x0000000000000000000000000000000AA` / `2x…AA` / `3x…AA` | Always pass / `invalid-input-response` / `timeout-or-duplicate` |
| Anything else | Valid |

## Protocol and limits

- **Bodies & params:** Turnstile (`secret`, `response`, `remoteip`, `idempotency_key`; `application/x-www-form-urlencoded`, `multipart/form-data` such as a JavaScript `FormData`, or JSON strings), reCAPTCHA (`secret`, `response`, `remoteip`; URL-encoded form or `GET`/`POST` query), hCaptcha (`secret`, `response`, `remoteip`, `sitekey`; URL-encoded form only, as its docs ask). Unknown params, a file in a form or a wrong Content-Type return `400 bad-request` with `Doppel-Error`; wrong methods return `405`. Missing both `secret` and `response` logs as a stray.
- **Responses & clock:** HTTP `200` JSON with `hostname` (`fakes.captcha.hostname`) and `challenge_ts` from the fake's clock (`DOPPEL_CLOCK` or [`clock_step`](../config.md#a-clock-that-steps); millisecond ISO on Turnstile, RFC 3339 on reCAPTCHA/hCaptcha). Turnstile passes include `error-codes: []`, `messages: []`, `metadata: {"interactive": false}`; reCAPTCHA v3 adds `score`/`action`; hCaptcha adds `credit: false`.
- **Omitted:** Single-use tracking, auto-expiry, `sitekey`/`secret` matching, `remoteip` validation, Enterprise fields (`metadata.ephemeral_id`, hCaptcha `score`/`score_reason`, reCAPTCHA Enterprise), and `api.js` widgets.
