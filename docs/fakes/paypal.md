# Fake PayPal

| | |
|---|---|
| Config | `fakes.paypal`: `webhook_path` (app webhook path; empty disables), `client_id` & `client_secret` (set both or neither; empty accepts any non-empty pair), `environment` (`sandbox` default or `live`), `real_hosts` (default `true`). |
| Variables | `DOPPEL_FAKE_PAYPAL_URL` ([stable address](../config.md#determinism) `http://doppel-fake-paypal`; `https://doppel-fake-paypal` also works when TLS routing is active), `DOPPEL_FAKE_PAYPAL_WEBHOOK_ID` (`WDOPPEL0000000000`). |
| Real hosts | `api-m.paypal.com`, `api-m.sandbox.paypal.com`, `api.paypal.com`, `api.sandbox.paypal.com` over HTTPS ([real host names](../config.md#real-host-names)). |
| Recordings | Service `paypal` (API calls, webhooks, approve visits, cert fetches; records `PayPal-Request-Id`, `PayPal-Mock-Response`, `Prefer` headers). Address `doppel-fake-paypal`. |
| State | `fakes/paypal.json`. |
| Diff | `calls`; webhooks keyed by `request.event_type`. |
| Hosted pages | `GET {DOPPEL_FAKE_PAYPAL_URL}/checkoutnow?token={order}` (`/cancel`). |

`"fakes": {"paypal": {"webhook_path": "/webhooks/paypal"}}` runs an offline PayPal REST v2 fake. `new Client({ clientCredentialsAuthCredentials: ..., environment: Environment.Sandbox })` reaches `api-m.sandbox.paypal.com` automatically; for `"real_hosts": false` or [unsupported clients](../config.md#what-routing-cant-reach), point the client at `DOPPEL_FAKE_PAYPAL_URL`.

`POST /v1/oauth2/token` requires HTTP Basic credentials and `grant_type=client_credentials` (`401 invalid_client` / `400 unsupported_grant_type`), returning counter token `A21AADOPPEL...` (`expires_in: 32400`). API endpoints accept `Authorization: Bearer <issued-token>` or Basic auth; missing `Authorization` returns `401 AUTHENTICATION_FAILURE` (stray).

## Implemented API

| Resource | Endpoints |
|---|---|
| Orders v2 | `POST /v2/checkout/orders`, `GET` & `PATCH /v2/checkout/orders/{id}`, `POST .../capture`, `POST .../authorize` |
| Payments v2 | `GET /v2/payments/captures/{id}`, `POST .../refund`, `GET /v2/payments/refunds/{id}`, `GET /v2/payments/authorizations/{id}`, `POST .../capture`, `POST .../void` |
| Webhooks | `POST`/`GET /v1/notifications/webhooks` (`anchor_type`), `GET`/`PATCH`/`DELETE /v1/notifications/webhooks/{id}`, `GET .../event-types`, `GET /v1/notifications/webhooks-events/{id}`, `POST /v1/notifications/verify-webhook-signature`, `GET /v1/notifications/certs/{name}` |

- **Orders & amounts:** Supports `CAPTURE`/`AUTHORIZE`, <=10 `purchase_units` (`reference_id` default/unique), the 25 [currencies PayPal lists](https://developer.paypal.com/api/rest/reference/currency-codes/) (`INVALID_CURRENCY_CODE` for others) and their decimals (max 2; 0 for `JPY`, `HUF`, `TWD` -> `DECIMAL_PRECISION`), a purchase unit total above zero (`CANNOT_BE_ZERO_OR_NEGATIVE`), items and breakdown lines of zero or more (`CANNOT_BE_NEGATIVE`; a free item is fine), breakdown & item/tax math (`AMOUNT_MISMATCH`, `ITEM_TOTAL_REQUIRED`/`MISMATCH`, `TAX_TOTAL_REQUIRED`/`MISMATCH`). `payment_source.paypal.experience_context` sets `PAYER_ACTION_REQUIRED` (`payer-action` link); `application_context` sets `CREATED` (`approve` link). `Prefer: return=representation` returns full order; default `return=minimal` returns compact fields.
- **Patching & payments:** `PATCH` supports `add`/`replace`/`remove` on `/intent` and `/purchase_units/@reference_id=='...'/` (`amount`, `description`, `custom_id`, `invoice_id`, `soft_descriptor`, `items`, `shipping/*`; `FIELD_NOT_PATCHABLE`, `ORDER_COMPLETED_OR_VOIDED`). Captures record `seller_receivable_breakdown`; authorizations expire `+29d` from clock and support partial/final capture or void; refunds support partial/full capture refunds. A capture or refund amount must be above zero (`CANNOT_BE_ZERO_OR_NEGATIVE`), in a listed currency (`INVALID_CURRENCY_CODE`) and without decimals for `JPY`, `HUF` and `TWD` (`DECIMALS_NOT_SUPPORTED`).
- **Idempotency:** `PayPal-Request-Id` on Orders/Payments `POST` replays matching `(method, path, Prefer, body)` within the current run only (`422 PAYPAL_REQUEST_ID_PREVIOUSLY_USED` on mismatch).

## Buyer approval and failure triggers

Scenarios approve orders via `DOPPEL_FAKE_PAYPAL_URL` (not served on real hosts; ordered via [Determinism](../config.md#determinism)):

| Visit | Behavior |
|---|---|
| `GET /checkoutnow?token={order}` | Approves as `DOPPELBUYER01` (US shipping unless `NO_SHIPPING`), emits `CHECKOUT.ORDER.APPROVED`, `302` to `return_url` with `token` & `PayerID` (or `200` HTML if omitted). Optional `?email=`, `?funding=declined|denied`. |
| `GET /checkoutnow/cancel?token={order}` | `302` to `cancel_url` with `token` (or `200` HTML); order unchanged. |

```js
const res = await fetch(approveLink, { redirect: "manual" });
const to = new URL(res.headers.get("location"));
await fetch(process.env.APP_URL + to.pathname + to.search);
```

| Trigger | Result |
|---|---|
| Capture/authorize unapproved, duplicate, or mismatched intent | `422 ORDER_NOT_APPROVED`, `ORDER_ALREADY_CAPTURED`/`AUTHORIZED`, `ACTION_DOES_NOT_MATCH_INTENT` |
| Approve with `&funding=declined` / `&funding=denied` | `422 INSTRUMENT_DECLINED` (+ `redirect` link; re-approving clears) / `201 DECLINED` + `PAYMENT.CAPTURE.DENIED` |
| Duplicate capture `invoice_id` | `422 DUPLICATE_INVOICE_ID` |
| Over-refund, refunded capture, voided/captured auth conflicts | `422 REFUND_AMOUNT_EXCEEDED`, `CAPTURE_FULLY_REFUNDED`, `PREVIOUSLY_VOIDED`, `PREVIOUSLY_CAPTURED`, `AUTHORIZATION_VOIDED` |
| `PayPal-Mock-Response: {"mock_application_codes": "CODE"}` | Returns `422` for `INSTRUMENT_DECLINED`, `TRANSACTION_REFUSED`, `PAYER_ACTION_REQUIRED`, `ORDER_NOT_APPROVED`, `ORDER_ALREADY_CAPTURED`, `DUPLICATE_INVOICE_ID`, `MAX_NUMBER_OF_PAYMENT_ATTEMPTS_EXCEEDED`, `CAPTURE_FULLY_REFUNDED`, `REFUND_AMOUNT_EXCEEDED`, `PREVIOUSLY_CAPTURED`, `PREVIOUSLY_VOIDED`, `AUTHORIZATION_VOIDED`, or `500 INTERNAL_SERVER_ERROR` |

## Webhooks

Deliveries share the global queue: `webhook_path` first (read-only, `*`), then up to 10 total registered webhooks (`url` rebased onto app origin; `event_types` or `*`; `PATCH` `/url` or `/event_types`). Emits `CHECKOUT.ORDER.APPROVED`, `PAYMENT.CAPTURE.COMPLETED`/`DENIED`/`REFUNDED`, and `PAYMENT.AUTHORIZATION.CREATED`/`VOIDED` with `PAYPAL-TRANSMISSION-ID`, `PAYPAL-TRANSMISSION-TIME`, `PAYPAL-TRANSMISSION-SIG`, `PAYPAL-CERT-URL`, `PAYPAL-AUTH-ALGO` (`SHA256withRSA`), and `PAYPAL-AUTH-VERSION` (`v2`).

Verify via `POST /v1/notifications/verify-webhook-signature` or locally with SHA256withRSA over `<id>|<time>|<webhook_id>|<decimal CRC32(body)>` using the self-signed cert from `PAYPAL-CERT-URL` (`https://api.sandbox.paypal.com/v1/notifications/certs/CERT-d0ppe1fa-4e000000-00000001`, or `api.paypal.com` when `environment: "live"`). Note: clients checking public CA chains (DigiCert) reject the self-signed cert; with `"real_hosts": false`, verify through the API via `DOPPEL_FAKE_PAYPAL_URL`.

## Clock, determinism, and limits

- **Clock:** Counter IDs (`ODOPPEL...`, `WH-DOPPEL...`), deterministic RSA signatures, all timestamps (`create_time`, `update_time`, token `nonce`, event `create_time`, `PAYPAL-TRANSMISSION-TIME`), and authorization `expiration_time` (+29 days) use the fake's clock (`DOPPEL_CLOCK`, or the latest request time under [`clock_step`](../config.md#a-clock-that-steps)). Authorizations still never auto-expire, and captures never settle asynchronously from pending.
- **Approximations & unsupported features:** Fee is `3.49% + 0.49` (`0` fixed for `JPY`/`HUF`/`TWD`; refund fee `0`). Unknown fields, unsupported query parameters (all `GET` query params except `anchor_type` on `/v1/notifications/webhooks`), subscriptions (`/v1/billing`), payouts, disputes, invoicing, vault (`/v3/vault`), non-`paypal` payment sources, `confirm-payment-source`, reauthorization, `payment_instruction`, order tracking, webhook resends/simulations, and non-`client_credentials` grants fail loudly (`404` or `400 NOT_SUPPORTED_BY_DOPPEL`).
