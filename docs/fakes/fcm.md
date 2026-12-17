# Fake Firebase Cloud Messaging

| | |
|---|---|
| Config | `fakes.fcm`: `project_id` (6–30 lowercase letters, digits, hyphens, starting with a letter; default `doppel-fake-project`). `{}` runs defaults. |
| Variables | `DOPPEL_FAKE_FCM_URL` (`http://doppel-fake-fcm`, [stable address](../config.md#determinism) also serving HTTPS on port 443); `DOPPEL_FAKE_FCM_PROJECT_ID`; `DOPPEL_FAKE_FCM_SERVICE_ACCOUNT`. |
| Real hosts | `fcm.googleapis.com`, `iid.googleapis.com`, and shared `oauth2.googleapis.com` over HTTPS ([real host names](../config.md#real-host-names)); `"real_hosts": false` disables. |
| Control | `POST /_doppel/tokens/unregister` (`{"token": "..."}`); `GET /_doppel/service-account.json`. |
| Recordings | Service `fcm` (assertions and access tokens redacted). Address `doppel-fake-fcm`. |
| State | `fakes/fcm.json` (message counter, unregistered tokens, exhausted one-shot error tokens); `fakes/google-sign-in.json` when combined with a Google sign-in fake. |
| Diff | Accepted sends (excluding `validate_only`) are entries in the shared `push` section (`"Push notifications"`, `key: ["to"]`, `label: ["to", "title"]`, `required: ["to"]`; `--expect` names `to`). Dry runs, refused sends, topic calls, and token requests are `calls`. |

## SDK wiring

`"fakes": {"fcm": {}}` serves FCM HTTP v1, Instance ID topic management, and Google OAuth2 token exchange under one handler. `firebase-admin` and `google-auth-library` work unmodified via [real host names](../config.md#real-host-names) over HTTP/1.1 and HTTP/2 (`send`, `sendEach`, `sendEachForMulticast`, `subscribeToTopicLegacy`, `GoogleAuth`, `JWT`), except `firebase-admin` v14's `subscribeToTopic`/`unsubscribeFromTopic` (which call the unimplemented v1 registrations API and receive `501`).

With `"real_hosts": false` or clients [routing can't reach](../config.md#what-routing-cant-reach):

- **`firebase-admin` with an agent**: pass an `https.Agent` whose `createConnection` connects TCP to `new URL(process.env.DOPPEL_FAKE_FCM_URL).hostname` port `80` to both `cert(credentialsFilePath, agent)` (not an object, which drops the agent for token calls) and `initializeApp({ credential, httpAgent: agent })`, and call `messaging.enableLegacyHttpTransport()` so `sendEach*` avoid HTTP/2.
- **Custom credential or `fetch`**: provide a `getAccessToken()` credential or client posting JWT assertions to `token_uri` and messages to `${DOPPEL_FAKE_FCM_URL}/v1/projects/{project}/messages:send`.

## Service account and token endpoint

`DOPPEL_FAKE_FCM_SERVICE_ACCOUNT` (and `GET ${DOPPEL_FAKE_FCM_URL}/_doppel/service-account.json`) returns a deterministic RSA service account JSON for `fakes.fcm.project_id` (`client_email`: `firebase-adminsdk-doppel@<project_id>.iam.gserviceaccount.com`, `token_uri`: `http://doppel-fake-fcm/token`). Its key is public in doppel's source — never use it for anything real.

`POST /token` (also `/o/oauth2/token` and `/oauth2/v4/token`) accepts form-encoded `grant_type=urn:ietf:params:oauth:grant-type:jwt-bearer` with an RS256 `assertion` signed by that key:

- `iss` must equal `client_email` (`invalid_grant`).
- `aud` must be `https://oauth2.googleapis.com/token`, `https://accounts.google.com/o/oauth2/token`, `https://www.googleapis.com/oauth2/v4/token`, or the fake's `token_uri` (`invalid_grant`).
- `iat` and `exp` are checked against doppel's clock (`exp > now`, `exp - iat <= 3600`, `iat <= now + 300`, `invalid_grant`).
- `scope` must be non-empty (`invalid_scope`); non-issuer `sub` returns `unauthorized_client`; `target_audience` returns `invalid_request`.

Returns `{"access_token": "ya29.doppel...", "expires_in": 3599, "token_type": "Bearer"}`. Tokens expire 3599 seconds after issuance on doppel's clock (dynamic under [`clock_step`](../config.md#a-clock-that-steps)).

**Shared Google sign-in.** `oauth2.googleapis.com` is shared with other Google fakes such as [Google Calendar](gcal.md#signing-in) (requests route to the first enabled fake in registry order and share state; [OIDC](oidc.md) declares no real hosts). When another enabled fake turns on user sign-in, `/token` also accepts `authorization_code` and `refresh_token` grants and FCM accepts user tokens holding FCM scopes.

## Sending

`POST /v1/projects/{project}/messages:send` requires `Authorization: Bearer <token>` with `https://www.googleapis.com/auth/firebase.messaging` or `https://www.googleapis.com/auth/cloud-platform` for `fakes.fcm.project_id` (`401` missing/invalid/server-key auth, missing auth is stray; `403 PERMISSION_DENIED` wrong scope or project).

- **Fields**: accepts snake_case or camelCase proto names (recorded in snake_case). Unknown keys on top-level (`message`, `validate_only`), `message` (`name`, `data`, `notification`, `android`, `webpush`, `apns`, `fcm_options`, `token`, `topic`, `condition`, `fid`), `notification` (`title`, `body`, `image`), or top-level keys of `android`/`webpush`/`apns`/`fcm_options` return `400 INVALID_ARGUMENT`.
- **Targets & limits**: requires exactly one of `token`, `fid`, `topic` (`[a-zA-Z0-9-_.~%]+`, without `/topics/`), or `condition`. `data` values must be strings without reserved keys (`from`, `message_type`, `google.*`, `gcm.notification.*`). `android.ttl` must match `<seconds>s` (optional fractional nanos) up to `2419200s` (4 weeks). Payload size (`data` keys + values + `notification` values) is capped at `4096` bytes (`2048` for `topic`/`condition`).
- **Response**: returns `{"name": "projects/{project}/messages/0:<clock µs>%doppel<n>"}` (or `fake_message_id` when `validate_only: true`). Errors use Google's JSON format with `google.firebase.fcm.v1.FcmError`.

## Error tokens and unregistering

Device tokens (`token` and `fid`, including `validate_only`) succeed unless matching a trigger below; unregistered tokens and once-only failures persist in `fakes/fcm.json`:

| Trigger | Answer | `firebase-admin` code |
|---|---|---|
| Prefix `doppel-unregistered` | `404 UNREGISTERED` (always) | `messaging/registration-token-not-registered` |
| `POST /_doppel/tokens/unregister` `{"token": "..."}` | `404 UNREGISTERED` (from then on) | `messaging/registration-token-not-registered` |
| Prefix `doppel-invalid` | `400 INVALID_ARGUMENT` (always) | `messaging/invalid-argument` |
| Prefix `doppel-sender-id-mismatch` | `403 SENDER_ID_MISMATCH` (always) | `messaging/mismatched-credential` |
| Prefix `doppel-quota-exceeded` | `429 QUOTA_EXCEEDED` with `QuotaFailure` (first send only) | `messaging/message-rate-exceeded` |
| Prefix `doppel-unavailable` | `503 UNAVAILABLE` with `Retry-After: 0` (first send only) | Retried automatically by SDK |

## Topics

`POST /iid/v1:batchAdd` and `POST /iid/v1:batchRemove` require `Authorization: Bearer <token>` (with FCM scope), `access_token_auth: true`, `to: "/topics/<name>"`, and 1–1000 `registration_tokens`. Returns per-token `{}`, `{"error": "NOT_FOUND"}`, or `{"error": "INVALID_ARGUMENT"}` (note: `firebase-admin` 14's `subscribeToTopicLegacy` has a client-side bug formatting string `error` values). Topic subscriptions are not stored; `subscribeToTopic`/`unsubscribeFromTopic` (`/v1/projects/{project}/registrations/...`) return `501 UNIMPLEMENTED`.

## Determinism and diff

Message names combine doppel's clock (microseconds) with a persistent counter; access tokens are deterministic HMACs over `(project, scope)`. Each `push` diff entry contains `to` (`token`, `fid`, `/topics/<topic>`, or `condition`), `via: "fcm"`, optional `title`, and normalized `notification`, `data`, `android`, `webpush`, `apns`, and `fcm_options` objects, paired by `to`.

## Approximated or left out

- **Validation & delivery**: nested subfields (`android.notification.*`, `apns.payload`, `webpush.notification`), `android.priority` values, and `condition` syntax are recorded unvalidated; payload byte counting approximates FCM's unpublished formula; nothing is delivered (`android.ttl`, `collapse_key`, `analytics_label`, and topic membership have no effect).
- **Unimplemented**: v1 registrations (`501`), legacy `/fcm/send` and `/batch` (`404`), other Instance ID methods (`/iid/info`, `batchImport`), non-JWT-bearer grants (unless a user sign-in Google fake is also enabled).
