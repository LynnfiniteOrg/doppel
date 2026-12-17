# Fake GitHub (OAuth sign-in and user API)

| | |
|---|---|
| Config | `fakes.github`: `users` (default `doppel-user`), `clients` (any when empty). `{}` runs defaults. |
| Variables | `DOPPEL_FAKE_GITHUB_URL` (`http://doppel-fake-github`), `DOPPEL_FAKE_GITHUB_API_URL` (`http://doppel-fake-github/api/v3`). |
| Real hosts | `github.com` (OAuth only) and `api.github.com` (API only) over HTTPS ([real host names](../config.md#real-host-names)). `"real_hosts": false` disables both. |
| Recordings | Service `github`. Address `doppel-fake-github`. `client_secret` recorded as `[redacted]`. |
| State | `fakes/github.json`: codes, tokens, counters, and pending next sign-in. |
| Diff | `calls`. |
| Control | `POST /_doppel/next-sign-in` on `DOPPEL_FAKE_GITHUB_URL`. |

`"fakes": {"github": {}}` fakes GitHub's OAuth app flow and user/org/team REST API. (Use [the OIDC fake](oidc.md) for OpenID Connect.)

## Reaching it

With real-host routing enabled, stock SDKs reach `https://github.com` and `https://api.github.com` unchanged. For `"real_hosts": false` or clients [routing can't reach](../config.md#what-routing-cant-reach):
- **Auth.js / NextAuth:** `enterprise: { baseUrl: process.env.DOPPEL_FAKE_GITHUB_URL }`
- **Octokit:** `baseUrl: process.env.DOPPEL_FAKE_GITHUB_API_URL`
- **`passport-github2` / custom `fetch`:** `authorizationURL` & `tokenURL` on `DOPPEL_FAKE_GITHUB_URL`; `userProfileURL` & `userEmailURL` on `DOPPEL_FAKE_GITHUB_API_URL`

`doppel-fake-github` listens on HTTP port 80 and HTTPS port 443 (with doppel's CA); `DOPPEL_FAKE_GITHUB_URL`, `DOPPEL_FAKE_GITHUB_API_URL`, and API links use `http://doppel-fake-github`.

## Configuration and sign-in

```json
"github": {
  "users": [{"login": "ada", "name": "Ada Lovelace", "email": "ada@example.com",
             "orgs": [{"login": "analytical"}, {"login": "engines", "private": true}],
             "teams": [{"org": "analytical", "slug": "core", "permission": "admin"}]}],
  "clients": [{"client_id": "my-app", "client_secret": "s3cret", "redirect_uris": ["/auth/github/callback"]}]
}
```

- **`users`:** `login` (required), `id` (`1+`), `name`, `email`, `emails` (`{email, primary, verified, visibility}`, default from `email`), `orgs` (`login`, `id` `1001+`, `description`, `private`), `teams` (`org`, `slug`, `name`, `id` `2001+`, `description`, `permission` default `pull`, `privacy` default `closed`), `fields` (extra `/user` keys). Empty `users` -> `doppel-user` (`id: 1`, `doppel-user@example.com`).
- **`clients`:** `client_id`, `client_secret`, `redirect_uris`. Absolute URIs match scheme/host/port and path-or-subpath; path entries (`/auth/github/callback`) match any origin/prefix. Empty `clients` accepts any client (non-empty `client_secret` on token exchange) and redirect URI.

`GET /login/oauth/authorize` approves immediately. User order: `login` param (unknown -> 400 HTML), `POST {DOPPEL_FAKE_GITHUB_URL}/_doppel/next-sign-in` (`{"user": "<login>"}` or `{"error": "access_denied"}`; 422 otherwise; persists for next sign-in only), or first `users` entry. Authorize and control endpoints wait for idleness ([Ordering](../config.md#determinism)).

## Endpoints and errors

| Endpoint | Behavior |
|---|---|
| `GET /login/oauth/authorize` | `client_id`, `redirect_uri` (default: first absolute callback), `scope` (space/comma separated), `state`, `login`, `code_challenge` (`code_challenge_method=S256` only); ignores `allow_signup`, `prompt`. |
| `POST /login/oauth/access_token` | `client_id`, `client_secret` (or Basic), `code`, `redirect_uri`, `code_verifier` (form/JSON/query). Returns `access_token`, `scope`, `token_type: "bearer"` (form, JSON, or XML via `Accept`). |
| `GET /user` | Profile (`login`, `id`, `node_id`, `avatar_url`, `url`, `html_url`, `*_url`, `type`, `name`, `email`, `created_at`, `updated_at`, ...; private fields with `user` scope). |
| `GET /user/emails`, `/user/orgs`, `/user/teams` | Scope-gated: `emails` (`user`/`user:email`), private `orgs` (`user`/`*:org`), `teams` (`read:org`/`repo`/`user`/`write:org`/`admin:org`). |

API calls accept `Authorization: token ...`, `Bearer ...`, or Basic auth password under `/` or `/api/v3/`. Lists paginate (`per_page` 30/max 100, `page`, `Link`). Headers: `X-OAuth-Scopes`, `X-Accepted-OAuth-Scopes`, `X-OAuth-Client-Id`, `X-GitHub-Media-Type`, `X-RateLimit-*` (`4999`/`5000`), `X-GitHub-Request-Id`, `X-GitHub-Api-Version-Selected`.

- **Errors:** Token errors return HTTP 200 (`incorrect_client_credentials`, `bad_verification_code`, `redirect_uri_mismatch`, `unsupported_grant_type`). Authorize: unknown `client_id` -> 404 HTML; bad `redirect_uri` -> redirect `redirect_uri_mismatch` (400 HTML if path-only); non-`S256` PKCE -> `invalid_request`. API (`{"message", "documentation_url", "status"}`): 401 `Bad credentials`, 404 `Not Found` (missing scope/route). Unauthenticated API/unknown calls or token requests without `client_id` and `code` are strays.

## Determinism and limits

- Codes (`doppel000...`) and tokens (`gho_doppel000...`) use state counters. `created_at`, `updated_at`, `X-RateLimit-Reset` (+1h), and `Date` headers use doppel's clock (`DOPPEL_CLOCK`, or stepping clock with [`clock_step`](../config.md#a-clock-that-steps)).
- **Left out:** Code/token expiry is never enforced (even with `clock_step`) and tokens cannot be revoked; unknown scopes are kept; missing scopes return 404 (not 403); `avatar_url` (`avatars.githubusercontent.com`) is blocked if fetched; GitHub Apps (`ghu_`) and device flow are unsupported.
