# Fake Google Calendar

| | |
|---|---|
| Config | `fakes.gcal`: `project_id` (default `doppel-fake-project`), `users` (Google sign-in users `{email, name, sub}`), `time_zone` (default `UTC`). |
| Variables | `DOPPEL_FAKE_GCAL_URL` (`http://doppel-fake-gcal`), `DOPPEL_FAKE_GCAL_SERVICE_ACCOUNT`, `DOPPEL_FAKE_GCAL_PROJECT_ID`, `DOPPEL_FAKE_GCAL_CLIENT_ID`, `DOPPEL_FAKE_GCAL_CLIENT_SECRET`. |
| Real hosts | `www.googleapis.com`, `calendar.googleapis.com` (`/calendar/v3/` plus cert/tokeninfo/userinfo paths), and `accounts.google.com`, `oauth2.googleapis.com`, `openidconnect.googleapis.com` (shared with other Google fakes; see [Real host names](../config.md#real-host-names)). `"real_hosts": false` turns all off. |
| Recordings | Service `gcal`. Address `doppel-fake-gcal`. Push notifications are webhooks. Shared `oauth2.googleapis.com` calls record under the first enabled Google fake (`fcm` if enabled). |
| State | `fakes/gcal/` (`state.json`, `blobs/`) and shared `fakes/google-sign-in.json`. |
| Diff | `files`: `gcal://<calendar>`, `gcal://<calendar>/<event>` and `gcal://<calendar>/<series>/cancelled/<original start>` (successful calendar/event writes compare here and leave `calls`). Reads, lists, freeBusy, watches, failed writes, and push webhooks stay in `calls`. |
| Control | `POST /_doppel/gcal/calendars/{calendarId}/events`, `PATCH`/`PUT`/`DELETE /_doppel/gcal/calendars/{calendarId}/events/{eventId}`, `POST /_doppel/gcal/calendars/{calendarId}/invalidate-sync`, and `POST /_doppel/google/next-sign-in` on `DOPPEL_FAKE_GCAL_URL`. |

`"fakes": {"gcal": {}}` fakes Google Calendar API v3 and Google OAuth sign-in. Official Google SDKs reach the fake unmodified via Google's real HTTPS hosts; `DOPPEL_FAKE_GCAL_URL` (`http://doppel-fake-gcal`, also reachable over HTTPS on port 443) works for clients [routing can't reach](../config.md#what-routing-cant-reach) or with `"real_hosts": false`.

## Signing in

Both modes share Google sign-in state (`internal/fakes/googleauth`) with other Google fakes such as [FCM](fcm.md):

- **Service account:** Use `DOPPEL_FAKE_GCAL_SERVICE_ACCOUNT` (JSON key with `client_email` `firebase-adminsdk-doppel@<project>.iam.gserviceaccount.com` and `token_uri` `<DOPPEL_FAKE_GCAL_URL>/token`). Exchange a signed RS256 JWT (`urn:ietf:params:oauth:grant-type:jwt-bearer`) at `/token`, `/o/oauth2/token`, or `/oauth2/v4/token` (see [FCM's token endpoint](fcm.md#service-account-and-token-endpoint)). Its primary calendar ID is its `client_email`.
- **User OAuth:** Send users to `https://accounts.google.com/o/oauth2/v2/auth` (or `/o/oauth2/auth`) with `client_id`, `redirect_uri`, `response_type=code`, `scope`, and optional `state`, `access_type=offline`, `login_hint`, `nonce`, `code_challenge` (`S256` or `plain`). There is no browser prompt; it immediately redirects with `code`, `scope`, `state`, `authuser=0`, `prompt=consent`. User selection order:
  1. `login_hint` (any email works; an unlisted email gets a derived `sub`).
  2. `POST {DOPPEL_FAKE_GCAL_URL}/_doppel/google/next-sign-in` (`{"user": "<email>"}` or `{"error": "<code>"}`: `access_denied`, `admin_policy_enforced`, `consent_required`, `interaction_required`, `login_required`, `account_selection_required`, `server_error`, `temporarily_unavailable`; saved in state for the next sign-in only).
  3. First user in `users`, else `doppel-user@example.com`.

Token exchange (`authorization_code`, `refresh_token`), `/revoke`, `/tokeninfo`, `/oauth2/v3/userinfo` (and `/v1/userinfo`, `/oauth2/v2/userinfo`, `/userinfo/v2/me`), and `/oauth2/v1/certs` (`/v3/certs`) behave as Google's OAuth endpoints; reusing a code revokes its tokens. Access tokens expire `3599` seconds after issue against [doppel's clock](../config.md#a-clock-that-steps) (then `401 authError` until refreshed). For generic OIDC sign-in without Google API host conflicts, use the [OIDC fake](oidc.md).

## Calendar API and webhooks

All `/calendar/v3/` endpoints require `Authorization: Bearer <token>` (or `?access_token=`; missing token is a `401` stray, invalid/expired is `401`). Scopes (`calendar`, `calendar.readonly`, `calendar.events[.owned][.readonly]`, `calendar.app.created`, `calendar.freebusy`, `cloud-platform`) are enforced (`403 insufficientPermissions`). `primary` maps to the caller's email.

| Resource | Methods |
|---|---|
| `calendars` | `insert`, `get`, `patch`, `update`, `delete` (non-primary), `clear` (primary) |
| `users/me/calendarList` | `list`, `get`, `insert`, `delete`, `watch` |
| `calendars/{id}/events` | `insert`, `get` (`If-None-Match`), `patch`/`update` (`If-Match`), `delete`, `move`, `import`, `list`, `instances`, `watch` |
| `freeBusy` | `query` (`timeMin`, `timeMax` up to ~2 years, `timeZone`, up to 50 `items`) |
| `channels` | `stop` |

- **Events:** `start`/`end` take `date` (exclusive `end`) or `dateTime` (with offset or `timeZone`). Attendees default to `needsAction` (`accepted` for organizer); reminders take `useDefault` or up to 5 `email`/`popup` overrides (0–40320 min). `?conferenceDataVersion=1` with `conferenceData.createRequest` (`hangoutsMeet`) generates a deterministic `https://meet.google.com/...` link. `sendUpdates` is validated and recorded without sending mail. `import` updates the event that already has the `iCalUID`: for a repeating event the series, never one of its changed meetings, and the oldest if several separate events share it. Deleted events remain as `cancelled` (`410 deleted` on repeat delete).
- **Lists & sync:** Supports `timeMin`, `timeMax`, `singleEvents`, `orderBy` (`startTime` requiring `singleEvents`, or `updated`), `q`, `showDeleted`, `iCalUID`, `updatedMin`, `privateExtendedProperty`, `sharedExtendedProperty`, `maxResults` (default 250, max 2500), `pageToken`, and `syncToken` (incompatible with filters; `syncToken` + `singleEvents=true` returns `501`; invalidated tokens return `410 fullSyncRequired`).
- **Recurrence:** Supports single `RRULE` (`DAILY`, `WEEKLY`, `MONTHLY`, `YEARLY` with `INTERVAL`, `COUNT`, `UNTIL`, `WKST`, and supported `BYDAY`/`BYMONTHDAY`/`BYMONTH` combinations) plus `EXDATE`, expanded in the event's time zone, or at the offset in its `dateTime` if it has no `timeZone`, whatever the computer's time zone (unbounded series expand 2 years when `timeMax` is omitted). Unsupported rules fail with `400 invalid`. Patching/deleting `<id>_<start>` creates an instance exception.
- **Moved and cancelled instances:** A moved instance keeps its ID and `originalStartTime`, but `timeMin`, `timeMax`, `orderBy=startTime` and `freeBusy` go by its new time. A cancelled instance is left out of expanded lists, `instances` and `freeBusy`, and comes back with `showDeleted=true`, with `updatedMin` (as does every event deleted since) and on the next `syncToken`. A plain `events.list` (neither `singleEvents` nor `showDeleted`) also returns the cancelled instances of a series that still exists, so check `status`. Google's reference contradicts itself here: `showDeleted` on the `events.list` page includes them, which the fake follows, while `status` on the events page says cancelled events come only with `syncToken`, `updatedMin` or `showDeleted`. While a series has `status` `cancelled`, its changed instances count as cancelled too; setting `status` back to `confirmed` brings them back, except those cancelled by themselves. `events.delete` cancels them for good: restoring the series afterwards doesn't bring them back.
- **Push notifications:** `events.watch` and `calendarList.watch` require an `https://` `address`, unique `id`, optional `token`, `expiration`, or `params.ttl` (default 7 days). Like Stripe webhooks, deliveries target the running app with the registered path and query, sending empty-body `POST`s (`sync` on creation, `exists` on matching changes) with `X-Goog-Channel-*`, `X-Goog-Message-Number`, and `X-Goog-Resource-*` headers through doppel's webhook queue. Channels expire once doppel's clock passes `expiration`.
- **Errors:** Unknown event/calendar fields, unknown query parameters, `fields`, and non-`json` `alt` are rejected (`400`/`501`). `quickAdd`, ACLs, settings, colors, and batch requests return `501`. Unserved paths return `404`.

## Control endpoints, diff, and limits

Control endpoints on `DOPPEL_FAKE_GCAL_URL` take no auth token, work against existing calendars or configured users' primary calendars by email, emit the same push notifications, and wait for idleness like scenario requests ([Ordering](../config.md#determinism)):
- `POST /_doppel/gcal/calendars/{calendarId}/events` (`?conferenceDataVersion=1`)
- `PATCH` / `PUT` / `DELETE /_doppel/gcal/calendars/{calendarId}/events/{eventId}` (including recurring instances)
- `POST /_doppel/gcal/calendars/{calendarId}/invalidate-sync` (invalidates prior sync tokens with `410`)

- **Diff:** Each calendar renders to `gcal://<calendar>` (without `etag`, adding `owner`), each non-cancelled event to `gcal://<calendar>/<event>`, and each cancelled meeting of a series that still exists to `gcal://<calendar>/<series>/cancelled/<original start>` in `files`. The original start is written as in the meeting's ID: `20260106T100000Z` in UTC, or `20260106` for an all-day meeting. A cancelled meeting shows what Google guarantees for it (`id`, `recurringEventId`, `originalStartTime` and `status`) and the title of its series. The original start comes from the meeting's ID, and the title and time zone from the series as it is at the end of the run, so it makes no difference whether the app used `DELETE` or `status: "cancelled"`, or changed the series before or after. Cancelling a meeting adds this entry and bringing it back removes it. Deleting the series, or moving it to another calendar, removes it too. Changing the time or rule of the series doesn't: the calendar still holds the cancelled meeting and returns it, even if the series no longer has that day. Renaming a series, or giving it another time zone, also changes the entries of its cancelled meetings. Successful API/control writes to calendars or events are omitted from `calls`.
- **Made and deleted in one run:** The diff compares what is left in the calendar at the end. An event or a whole series that a run creates and then deletes leaves nothing behind and doesn't show. A meeting cancelled in a series that the run created and kept does.
- **Determinism:** IDs use state counters (`doppel000...`, `c_doppel...`, `doppelres...`, Meet codes, OAuth codes/tokens). `created`, `updated`, token timestamps, and channel expiry use doppel's clock (`DOPPEL_CLOCK`, or the stepping clock with [`clock_step`](../config.md#a-clock-that-steps)).
- **Approximated or left out:** No ACL enforcement between callers; nested object `PATCH` replaces whole nested values; any `login_hint` email signs in; non-recurring `instances` returns the event itself; an instance exception whose original start is no longer in its series' rule (the series' time or rule changed) is left out of expanded lists, `instances` and `freeBusy`; `events.move` of a series leaves its instance exceptions behind; no `quickAdd`, ACLs, settings, colors, batch requests, or `syncToken` with `singleEvents=true`; Meet links and `htmlLink` are synthetic.
