# Fake OpenID Connect provider

| | |
|---|---|
| Config | `fakes.oidc`: `users` (default `user-1`), `clients` (any when empty). `{}` runs defaults. |
| Variables | `DOPPEL_FAKE_OIDC_URL`, `DOPPEL_FAKE_OIDC_ISSUER` (`http://doppel-fake-oidc`), `DOPPEL_FAKE_OIDC_DISCOVERY_URL` (`http://doppel-fake-oidc/.well-known/openid-configuration`). |
| Real hosts | None (coexists with [FCM](fcm.md) and [Google Calendar](gcal.md); tokens are separate). |
| Recordings | Service `oidc`. Address `doppel-fake-oidc`. `client_secret` recorded as `[redacted]`. |
| State | `fakes/oidc.json`: codes, tokens, counters, and pending next sign-in. |
| Diff | `calls`. |
| Control | `POST /_doppel/next-sign-in` on `DOPPEL_FAKE_OIDC_URL`. |

`"fakes": {"oidc": {}}` runs a generic OIDC provider (Google, Entra ID, Keycloak, Auth0, Okta, etc.). GitHub sign-in uses [its own fake](github.md).

## Reaching it

Point your OIDC client at `DOPPEL_FAKE_OIDC_ISSUER` or `DOPPEL_FAKE_OIDC_DISCOVERY_URL`:

| Library | Setting |
|---|---|
| `openid-client` 6 | `client.discovery(new URL(DOPPEL_FAKE_OIDC_ISSUER), id, secret, undefined, { execute: [client.allowInsecureRequests] })` |
| Auth.js / NextAuth | `type: "oidc"`, `issuer: DOPPEL_FAKE_OIDC_ISSUER` (or issuer-taking Keycloak/Auth0/Okta/Entra providers) |
| `passport-openidconnect` | `issuer`, `authorizationURL`, `tokenURL`, `userInfoURL` from discovery |
| Custom `fetch` | `DOPPEL_FAKE_OIDC_DISCOVERY_URL` |

The [stable address](../config.md#determinism) `doppel-fake-oidc` listens on HTTP port 80 and HTTPS port 443 (with doppel's CA; see [What routing can't reach](../config.md#what-routing-cant-reach)). `DOPPEL_FAKE_OIDC_URL`, `DOPPEL_FAKE_OIDC_ISSUER`, and discovery URLs use `http://doppel-fake-oidc`, so `openid-client` 6 needs `allowInsecureRequests`.

## Configuration and sign-in

```json
"oidc": {
  "users": [
    {"sub": "ada-1", "email": "ada@example.com", "name": "Ada Lovelace", "claims": {"groups": ["admins"]}},
    {"sub": "bob-2", "email": "bob@example.com", "name": "Bob"}
  ],
  "clients": [{"client_id": "my-app", "client_secret": "s3cret",
               "redirect_uris": ["/callback"], "post_logout_redirect_uris": ["/logged-out"]}]
}
```

- **`users`:** `sub` (default `user-1`, `user-2`, ...), `email`, `name`, `claims`. Standard claims follow scopes (`profile`: `name`, `given_name`, `picture`, `locale`, ...; `email`: `email`, `email_verified` default `true`; `phone`: `phone_number`; `address`: `address`; custom claims always) in ID tokens and `/userinfo`. Reserved claims (`sub`, `iss`, `aud`, `exp`, `iat`, `auth_time`, `nonce`, `azp`, `at_hash`, `sid`) cannot be overridden. Empty `users` defaults to `user-1` (`doppel-user@example.com`, "Doppel User").
- **`clients`:** `client_id`, `client_secret` (empty = public client), `redirect_uris`, `post_logout_redirect_uris`. Absolute URIs match exactly; path entries (e.g. `/callback`) match any origin ending in that path (handling per-run `DOPPEL_APP_URL` prefixes). Empty `clients` accepts any client and absolute redirect URI.

`/authorize` approves immediately without a browser. User selection order:
1. `login_hint` matching `sub` or `email` (unknown hint redirects with `invalid_request`).
2. `POST {DOPPEL_FAKE_OIDC_URL}/_doppel/next-sign-in` (`{"user": "<sub or email>"}` or `{"error": "...", "error_description": "..."}`; errors: `access_denied`, `login_required`, `consent_required`, `interaction_required`, `account_selection_required`, `temporarily_unavailable`, `server_error`), saved in state for the next sign-in only.
3. First entry in `users`.

`/authorize` and `/_doppel/next-sign-in` wait for idleness ([Ordering](../config.md#determinism)).

## Endpoints and errors

| Endpoint | Behavior |
|---|---|
| `GET /.well-known/openid-configuration`, `/.well-known/oauth-authorization-server` | Discovery metadata. |
| `GET /jwks` | Fixed RS256 key (`kid: "doppel-oidc-1"`). |
| `GET`, `POST /authorize` | `response_type=code`, `client_id`, `redirect_uri`, `scope`, `state`, `nonce`, `code_challenge` (`code_challenge_method` `S256`/`plain`, default `plain`), `response_mode` (`query` default/`form_post`), `login_hint`. Ignores `prompt`, `max_age`, `display`, `ui_locales`. |
| `POST /token` | Grants: `authorization_code` (checks `redirect_uri`, PKCE `code_verifier`), `refresh_token` (optional narrower `scope`; no rotation), `client_credentials` (confidential only). Auth: `client_secret_basic`, `client_secret_post`, or `none`. Returns `access_token`, `token_type: "Bearer"`, `expires_in: 3600`, `refresh_token`, `scope`, `id_token` (with `openid` scope; none for `client_credentials`), `Cache-Control: no-store`, `Pragma: no-cache`. |
| `GET`, `POST /userinfo` | Scope-filtered claims via `Authorization: Bearer` or POST `access_token` (needs `openid` and user token). |
| `GET`, `POST /end_session` | `id_token_hint`, `client_id`, `post_logout_redirect_uri`, `state`. Revokes `sid` tokens and redirects or shows signed-out HTML. |
| `POST /revoke` | RFC 7009; revoking refresh token revokes its access tokens; unknown token -> 200. |
| `POST /introspect` | RFC 7662 (`active`, `scope`, `client_id`, `sub`, `aud`, `iss`, `exp`, `iat`, `token_type`, `username`). |

Known client/redirect errors on `/authorize` redirect back (`unsupported_response_type`, `request_not_supported`, `request_uri_not_supported`, `invalid_request`, or control error). Other errors return JSON `{"error", "error_description"}`: 400 for `/authorize` unknown client/redirect or `/token` grant/scope/request errors; 401 `invalid_client` (`WWW-Authenticate: Basic` when Basic used, or unsupported `private_key_jwt`/`client_secret_jwt`); 401/403 on `/userinfo` (`WWW-Authenticate: Bearer`); 405 bad method; 404 unknown path. Reusing a code revokes its issued tokens. Missing auth/`client_id`/token on `/token`, `/userinfo`, or unknown paths logs a stray.

## Determinism and limits

- IDs use state counters (`code_doppel...`, `at_doppel...`, `rt_doppel...`, `sid_doppel...`). The fake signs ID tokens with a fixed private key (`internal/fakes/oidc/signing-key.pem`) distributed with doppel. Anyone can sign tokens with it. Trust the corresponding public key only in disposable tests.
- `iat`, `auth_time`, `exp` (+1h), and `Date` headers use doppel's clock (`DOPPEL_CLOCK`, or stepping clock with [`clock_step`](../config.md#a-clock-that-steps)); code/token expiry is not enforced even when `clock_step` passes `exp`.
- **Left out:** Access tokens are opaque (use `/introspect`, not JWKS); `response_type=code` (`query`/`form_post`) only; no implicit/hybrid, `fragment`, JAR/PAR/JARM, DPoP, CIBA, device flow, dynamic registration, `iss` response param, front/back-channel logout, key rotation, or encrypted ID tokens.
