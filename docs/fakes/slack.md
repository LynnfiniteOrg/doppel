# Fake Slack

| | |
|---|---|
| Config | `fakes.slack`: `team`, `bot`, `users`, `channels`, `webhook_channel` (all optional; `{}` uses defaults). |
| Variables | `DOPPEL_FAKE_SLACK_URL` (`http://doppel-fake-slack`, [stable address](../config.md#determinism) also serving HTTPS on port 443); `DOPPEL_FAKE_SLACK_API_URL` (`http://doppel-fake-slack/api/`); `DOPPEL_FAKE_SLACK_BOT_TOKEN`; `DOPPEL_FAKE_SLACK_WEBHOOK_URL`; `DOPPEL_FAKE_SLACK_CLIENT_ID`; `DOPPEL_FAKE_SLACK_CLIENT_SECRET`. |
| Real hosts | `slack.com` (Web API, OAuth) and `hooks.slack.com` (webhooks) over HTTPS ([real host names](../config.md#real-host-names)); `"real_hosts": false` disables. |
| Hosted pages | `GET /oauth/v2/authorize` (auto-approves OAuth v2 install with `302` redirect). |
| Recordings | Service `slack` (tokens and `client_secret` omitted/redacted). Address `doppel-fake-slack`. |
| State | `fakes/slack.json` (workspace, messages, files, codes, tokens, webhooks, counters). |
| Diff | Posted messages are `messages` entries (`"Messages sent"`, `key: ["channel"]`, `label: ["channel", "text"]`, `required: ["channel"]`; `--expect` names `channel`). Other API calls and failed posts are `calls`. |

## SDK wiring

`@slack/web-api` and `@slack/webhook` work unmodified via `slack.com` and `hooks.slack.com` ([real host names](../config.md#real-host-names)). For `"real_hosts": false` or clients [routing can't reach](../config.md#what-routing-cant-reach):

- **`@slack/web-api`**: `new WebClient(token, { slackApiUrl: process.env.DOPPEL_FAKE_SLACK_API_URL })` (any `xoxb-`/`xoxp-` token works, including `DOPPEL_FAKE_SLACK_BOT_TOKEN`).
- **`@slack/webhook`**: `new IncomingWebhook(process.env.DOPPEL_FAKE_SLACK_WEBHOOK_URL)` or an install's `incoming_webhook.url`.
- **OAuth**: send browsers to `${DOPPEL_FAKE_SLACK_URL}/oauth/v2/authorize?...` and call `${DOPPEL_FAKE_SLACK_API_URL}oauth.v2.access`.

## The workspace

| Key | Defaults & fields |
|---|---|
| `team` | `{"id": "T0000000001", "name": "Doppel", "domain": "doppel"}` (`domain` defaults to lowercased hyphenated `name`). |
| `bot` | `{"name": "doppel"}` (`UB000000001`, `B0000000001`, `A0000000001`). |
| `users` | `ada` (`Ada Lovelace`, `ada@example.com`, admin) and `bob` (`bob@example.com`). Fields: `id`, `name`, `real_name`, `email`, `admin`, `deleted`. Ids default `U0000000001`, ... (`U`/`W` prefix). First non-deleted admin (else first non-bot user) installs the app and owns `xoxp-` tokens. |
| `channels` | `general` and `random` (non-empty when set). Fields: `id`, `name`, `private`, `archived`, `topic`, `purpose`, `members` (user names/ids; default all non-deleted users), `bot_member` (default `true`). Ids default `C0000000001`, ... (`C`/`G` prefix). Only `channels[0]` when not `private` has `is_general: true`. |
| `webhook_channel` | `channels[0].name`. Target for `DOPPEL_FAKE_SLACK_WEBHOOK_URL` and `incoming-webhook` installs. |

## Web API

`GET`/`POST /api/<method>` taking query, form, multipart, or JSON (`Authorization: Bearer` required for JSON; `token` allowed in query/form). Answers HTTP `200` with `ok: true|false`:

| Method | Does & key params | Errors |
|---|---|---|
| `api.test` | Echoes args under `args` (no token needed). | |
| `auth.test` | `url`, `team`, `team_id`, `user`, `user_id`, `bot_id`. | |
| `chat.postMessage` | Posts to `channel` (id, `#name`, `name`, or user id DM): `text`, `blocks`, `attachments`, `thread_ts`, `reply_broadcast`, `username`, `icon_emoji`, `icon_url`, `mrkdwn`, `unfurl_links`, `unfurl_media`, `parse`, `link_names`, `metadata`. | `channel_not_found`, `is_archived`, `not_in_channel`, `no_text`, `invalid_blocks`, `invalid_attachments`, `too_many_attachments`, `msg_too_long` |
| `chat.update` | Updates caller's message (`text`, `blocks`, `attachments`); sets `edited`. | `channel_not_found`, `message_not_found`, `cant_update_message`, `no_text`, ... |
| `chat.delete` | Deletes caller's message. | `channel_not_found`, `message_not_found`, `cant_delete_message` |
| `chat.postEphemeral` | Ephemeral post to `user` in `channel`. | `chat.postMessage` errors + `user_not_found`, `user_not_in_channel` |
| `conversations.list` | `types` (`public_channel` default, `private_channel`, `im`, `mpim`), `exclude_archived`, `limit` (100, max 1000), `cursor`. | `invalid_types`, `invalid_limit`, `invalid_cursor` |
| `conversations.info` | `channel`, `include_num_members`. | `channel_not_found` |
| `conversations.join` | Joins public channel (`warning: "already_in_channel"`). | `channel_not_found`, `method_not_supported_for_channel_type`, `is_archived` |
| `conversations.open` | Opens DM (`D...`, 1 user), group DM (`G...`, 2–8 `users`), or `channel` (`return_im`). | `users_list_not_supplied`, `user_not_found`, `too_many_users`, `channel_not_found` |
| `users.list` | Paginates users + bot (`limit`, `cursor`, `cache_ts`). | `invalid_limit`, `invalid_cursor` |
| `users.info` | User by `user` id. | `user_not_found` |
| `users.lookupByEmail` | Case-insensitive `email` lookup. | `users_not_found` |
| `files.getUploadURLExternal` | `filename`, `length` -> `file_id` + `upload_url` (`http://doppel-fake-slack/upload/v1/<id>`); `POST`/`PUT` raw or multipart bytes -> `200 OK - <size>`. | `invalid_arguments` |
| `files.completeUploadExternal` | Completes `files` (`[{"id", "title"}]`), optional `channel_id`/`channels` share (`initial_comment`, `thread_ts`). | `file_not_found`, `file_upload_not_completed`, posting errors |
| `oauth.v2.access` | Exchanges code for tokens (below). | `invalid_client_id`, `bad_client_secret`, `invalid_code`, `bad_redirect_uri` |

Unimplemented methods return `unknown_method` (`req_method`); missing token -> `not_authed` (stray); unknown token prefix -> `invalid_auth`; non-Slack paths -> `404` (stray). Private channels require membership; bots posting to unjoined public channels need `chat:write.public` (checked on issued tokens; external `xoxb-`/`xoxp-` tokens get all scopes). Cursors base64-encode `team:<id>` or `user:<id>`.

## Webhooks and OAuth v2

- **Incoming webhooks:** `POST /services/<team>/<bot>/<secret>` (JSON or form `payload`) posts to the webhook's channel (ignores payload `channel`; keeps `username`, `icon_*`, legacy attachment fields) -> `200 ok`, or `404` (`no_team`, `no_service`, `channel_not_found`), `400` (`no_service_id`, `invalid_payload`, `no_text`, `too_many_attachments` > 100), `410` (`channel_is_archived`).
- **OAuth v2 install:** `GET /oauth/v2/authorize?client_id=...&scope=...&user_scope=...&redirect_uri=...&state=...` returns `302` to `redirect_uri` with `code` and `state` (`400` without `client_id`, any scope, or valid `redirect_uri`). `oauth.v2.access` (form/JSON or Basic auth for `client_id`, `client_secret`, `code`, `redirect_uri`) returns bot `access_token` (`xoxb-...`), `team`, `authed_user` (`xoxp-...` if `user_scope` set), and `incoming_webhook` (for `webhook_channel` if `scope` includes `incoming-webhook`). Any non-empty `client_id`/`client_secret` works.

## Determinism, diff, and limits

Message `ts` and `edited.ts` pair doppel's clock seconds (`DOPPEL_CLOCK`, or stepped time via [`clock_step`](../config.md#a-clock-that-steps)) with monotonic counters (`1767603600.000001`); IDs and tokens use `fakes/slack.json` counters. `http://doppel-fake-slack` also serves HTTPS on port 443 ([Determinism](../config.md#determinism)).

`messages` entries pair by `channel` (`#name`, `@user` DM, or id) and hold `via` (`api`/`webhook`), `text`, `blocks`, `attachments`, `thread` (`thread_ts`), `username`, `icon` (`icon_emoji`/`icon_url`), `visible_to`, `files` (`[{name, title, size}]`; bytes compared in upload call), `broadcast` (`reply_broadcast`), `metadata`, and `unfurl_links`, `unfurl_media`, `mrkdwn`, `link_names`, `parse`.

**Left out:** Events API, interactive callbacks, slash commands, Socket Mode, `conversations.history`/`replies`, reactions, pins, `chat.scheduleMessage`, `views.*`, rate limits (429), Enterprise Grid; `thread_ts` checks, non-`chat:write.public` scopes, Slackbot in `users.list`, delayed `shares`, and interactive webhook channel selection.
