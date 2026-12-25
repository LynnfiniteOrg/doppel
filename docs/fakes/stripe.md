# Fake Stripe

| | |
|---|---|
| Config | `fakes.stripe`: `webhook_path` (app webhook path; empty disables), `connect_webhook_path` (connected-account fallback path when no `connect` webhook endpoint is registered; empty drops), `api_version` (your Stripe account's default [API version](#api-versions)), `real_hosts` (default `true`). |
| Variables | `DOPPEL_FAKE_STRIPE_URL`, `DOPPEL_FAKE_STRIPE_WEBHOOK_SECRET`. |
| Real hosts | `api.stripe.com` (API) and `connect.stripe.com` (`/oauth/authorize`, `/express/oauth/authorize`, `/oauth/token`, `/oauth/deauthorize`) over HTTPS ([real host names](../config.md#real-host-names)). Wrong host returns `404`; `DOPPEL_FAKE_STRIPE_URL` serves all paths. |
| Recordings | Service `stripe` (API calls, webhooks, hosted-page visits). Address `doppel-fake-stripe`. |
| State | `fakes/stripe.json`. |
| Diff | `calls`; webhooks keyed by `request.type`. |
| Hosted pages | `GET {DOPPEL_FAKE_STRIPE_URL}/checkout/{session}` (`/cancel`), `/3d_secure/{payment_intent}`, `/billing_portal/{session}`, `/connect/setup/{link}`, `/connect/express/{account}`, `/oauth/authorize`, `/express/oauth/authorize`. |

`"fakes": {"stripe": {"webhook_path": "/webhooks/stripe"}}` starts an offline Stripe API fake. `new Stripe(process.env.STRIPE_SECRET_KEY)` routes automatically over HTTPS; for `"real_hosts": false` or [unsupported clients](../config.md#what-routing-cant-reach), pass `DOPPEL_FAKE_STRIPE_URL`:

```js
const base = new URL(process.env.DOPPEL_FAKE_STRIPE_URL);
const stripe = new Stripe(process.env.STRIPE_SECRET_KEY, {
  host: base.hostname, port: Number(base.port), protocol: base.protocol.slice(0, -1),
});
```

Any `Bearer` or `Basic` key works (`Authorization` missing/invalid returns `401` stray). Bodies are form-encoded (query params for `GET`/`DELETE`).

## Implemented API

| Resource | Endpoints |
|---|---|
| Customers | `create`, `retrieve`, `update` (`email`, `name`, `description`, `phone`, `metadata`, `invoice_settings[default_payment_method]`), `list` (`email`), [search](#search) |
| Payment intents | `create`, `retrieve`, `update`, `confirm`, [`capture`](#holds-and-captures), `cancel`, `list` (`customer`) |
| Charges, refunds | Charges: `retrieve`, `list` (`customer`, `payment_intent`); Refunds: `create`, `retrieve`, `list` (`charge`, `payment_intent`) |
| Payment/setup methods | Payment methods: `retrieve`, `attach`; Setup intents: `retrieve` |
| Products, prices | Products: `create` (custom `id`, `default_price_data`), `retrieve`, `update`, `list` (`active`, `ids`); Prices: `create` (`unit_amount`/`unit_amount_decimal`, `recurring`, `lookup_key`, `transfer_lookup_key`, `product`/`product_data`, `tax_behavior`, `billing_scheme=per_unit`), `retrieve`, `update`, `list` (`active`, `currency`, `product`, `type`, `lookup_keys`, `recurring[interval]`, `recurring[usage_type]`) |
| Checkout Sessions | `create` (`payment`, `subscription`, `setup`; `line_items` or legacy `subscription_data[items][0][plan]`), `retrieve`, `list` (`customer`, `payment_intent`, `subscription`, `status`), `line_items`, `expire` |
| Subscriptions, invoices | Subs: `create`, `retrieve`, `update` (`items` + `proration_behavior`, `cancel_at_period_end`, `default_payment_method`, `metadata`, `cancellation_details`, `description`, `trial_end` `now` or future timestamp, `coupon` or `""`), `cancel` (`DELETE`), `list` (`customer`, `price`, `status`; canceled excluded unless `canceled`/`ended`/`all`); Invoices: `retrieve`, `list` (`customer`, `subscription`, `status`) |
| Coupons | `create` (`id`, `name`, `duration`, `duration_in_months`, `percent_off`/`amount_off`+`currency`, `max_redemptions`, `redeem_by`, `metadata`), `retrieve`, `delete` |
| Webhook endpoints | `create` (`url`, `enabled_events`, `api_version` (a [supported version](#api-versions)), `connect`, `description`, `metadata`), `retrieve`, `update` (`disabled`), `delete`, `list` |
| Connect | `accounts`, `capabilities`, `account_links`, `account_sessions`, `login_links`, `transfers`+`reversals`, `application_fees`+`refunds`, `balance`, `GET /v1/account`, OAuth, `Stripe-Account` |
| Customer portal | `configurations` (`create`, `retrieve`, `update`, `list`; defaults populated), `sessions` (`create`) |

- **Lists & expand:** Lists return newest first (`limit` 1–100 default 10, `starting_after`, `ending_before`). `expand[]` resolves IDs up to 4 levels (incl. session `line_items` and non-canceled customer `subscriptions` with `total_count`). Subscription items and invoice lines embed `price` and legacy `plan`; `discounts` can be expanded, and so can an invoice's `payments` and `confirmation_secret` from `2025-03-31.basil`.
- **Errors & idempotency:** Unimplemented routes return `404`; unknown/unsupported params return `400`, except legacy payment endpoints (`customers` create, `payment_intents`, `refunds` create) which ignore unknown params. `Idempotency-Key` on `POST` replays matching `(method, path, params)` with `Idempotent-Replayed: true` within the current run only (`400 idempotency_error` on mismatch; 4xx validation errors except `402` are not cached).

## Lost idempotency keys

Without an `Idempotency-Key`, a request that is retried after a lost answer can charge a customer twice. So recordings say for each call whether it had one, as `idempotency_key`: `sent` or `not sent`. A version that stops sending it, or starts to, differs in `calls`:

```
idempotency_key: "sent" -> "not sent"
```

- **The recorded Stripe call and its answer never hold the key.** Where Stripe's answer quotes a reused key, the recording has `[key]`. Your app still gets the original answer. If your app repeats that message in a response or a log of its own, doppel records it there, like everything else your app says.
- **It's recorded where Stripe reads it:** on every `POST` ([API v1](https://docs.stripe.com/api/idempotent_requests)), and in [API v2](https://docs.stripe.com/api-v2-overview) on `DELETE` too, although the fake doesn't serve v2. Elsewhere a key has no effect. An empty key counts as `not sent`.
- **Reports show it where it can matter:** on a call that only one version made, and when some of the compared calls to a resource, such as `payment_intents`, had a key and others didn't. The text report prints a call that only one version made as one line, without its key, unless `--expect` lists it as unexpected. JSON and Markdown reports show it.
- **Older recordings don't say.** If one of the two compared runs has such calls to a resource, keys on that resource aren't compared. A call that only one run made still says whether it had one, unless that run also sent the same request the other way. The report doesn't mention that keys weren't compared, so record the old run again before you rely on it. The keys of a `--control` run never decide anything, so an older one doesn't stop the comparison.
- **An `--expect` file from before normally still matches.** It doesn't say which calls had a key, so it can't notice that a call it approved loses one. Save it again to have that checked. An old file can also stop matching if your branch adds or drops a call that equals another one in everything but the key. Save it again then. A rule you write yourself can require `"idempotency_key": "sent"` or `"not sent"` of a call that only one version made. Of a call that both made, the report names the key only where some calls to that resource had one and others didn't. Elsewhere such a rule never matches.
- **`--expect` can't tell when two identical new calls swap keys.** `--expect` doesn't look at the order of calls that only one side made. So if the new version makes two otherwise identical calls, one with a key and one without, and they swap keys later, the result stays as expected.
- **Official SDKs can send a key by themselves.** Those for Python, Go and Java send a key on every `POST`. Node and Ruby do so while retries are on, which is their default since 13.0.0 ([Node](https://github.com/stripe/stripe-node/blob/master/CHANGELOG.md#13-0-0), [Ruby](https://github.com/stripe/stripe-ruby/blob/master/CHANGELOG.md#13-0-0)), and Node does so even with retries off since [22.6.0](https://github.com/stripe/stripe-node/blob/v22.6.0/src/RequestSender.ts). PHP does so on API v1 only when you turn retries on. For API v2, current versions of these SDKs always send a key. Upgrading the SDK or changing its retries can therefore turn keys on or off. That is a real difference in what your app sends, so doppel reports it.
- **Unchanged code can show a difference if it sends two otherwise identical requests at once, one with a key and one without.** If they arrive in the other order, the report shows either one call that lost its key and one that gained it, or, if Stripe's answers are alike too, one call that is gone and one that is new. Outbound calls are compared in recorded order, so different requests sent at once can show up as changed in the same way. Doppel doesn't ignore this swap, because it could also be a key that moved to the wrong payment.
- **Doppel doesn't check which key was sent.** If your app stops passing its own key and the SDK sends a random one instead, that counts as `sent`, although your app's own retry would then charge again. The same goes for two charges that share a key by mistake.

## API versions

The fake supports the 35 versions that Stripe's official SDKs have sent since 2020: `2020-08-27`, and every version from `2022-08-01` to `2026-12-16.endive`, without previews. Answers and events have the shape Stripe documents for the version, for the fields listed in [what changes by version](#what-changes-by-version). Defaults, refused parameters and side effects follow it too.

| `Stripe-Version` | Answered as |
|---|---|
| A supported version | That version |
| A later month of the newest line, such as `2027-01-28.endive` | `2026-12-16.endive`, with a warning. Stripe promises no breaking changes within a line. |
| Anything after `;`, such as `2024-06-20;some_beta=v1` | The version before the `;`, with a warning |
| A preview, a newer line, or a version Stripe released before `2020-08-27` | `400`, doppel's fake Stripe does not support it |
| Not a Stripe version | `400`, Invalid Stripe API version |
| None | `fakes.stripe.api_version`, else the version saved in the snapshot. If neither is known, `2026-12-16.endive`, or `2024-06-20` if the snapshot has Stripe objects, with a warning. |

**Webhooks** use the first of these that is known:

1. The `api_version` the endpoint was created with.
2. `fakes.stripe.api_version` in that checkout's `doppel.json`.
3. The version saved in the snapshot: the newest `Stripe-Version` the app sent while it was made. A later run doesn't change it.
4. The `Stripe-Version` of the call that caused the event. For a hosted page, it's the version of the call that created the page.

As on real Stripe, upgrading the SDK doesn't upgrade the webhook endpoint, and some SDKs then refuse its events. To test an upgrade of both, set `api_version` to the new version in the branch's `doppel.json`:

```json
{ "fakes": { "stripe": { "webhook_path": "/webhooks/stripe", "api_version": "2026-12-16.endive" } } }
```

If the app sends two versions and `api_version` isn't set, a warning names both, because on real Stripe all webhooks without a version of their own use your account's.

**Comparing versions:** `check` and `diff` pair each call and event with its counterpart on the other side. If the two have different versions, they are compared in the newest shape, so an upgrade alone counts as the same behavior. If they have the same version, they are compared exactly as sent. Calls pair by what they say, ignoring IDs, times and random values. If two programs with different versions make the same call and trade places, their calls pair across versions, so a change in a field that only the old version has can be missed. The report's `notes` name both versions when those of the calls or of the webhooks change. The app's own requests, responses and data are always compared as they are.

### What changes by version

| From | Change |
|---|---|
| `2022-08-01` | Checkout Session `shipping` becomes `shipping_details` and `shipping_cost`; customers lose `default_currency` |
| `2022-11-15` | Payment intents lose `charges` (use `latest_charge`); a charge's `refunds` need `expand`; invoices get `amount_shipping` |
| `2024-04-10` | Product `features` (sent from `2023-08-16`) becomes `marketing_features`; invoice `rendering_options` becomes `rendering`; portal configurations lose `features.subscription_pause`; invoices get `issuer`, subscriptions get `invoice_settings` |
| `2025-03-31.basil` | `current_period_start` and `current_period_end` move from the subscription to its items; `discount` goes, use `discounts`; an invoice's `subscription` moves to `parent.subscription_details`, and its `payment_intent`, `charge` and `paid` to `payments`; invoice lines replace `price`, `plan`, `type`, `proration` and `subscription_item` with `pricing` and `parent`; `taxes` and `total_taxes` replace the older tax fields; payment intents and charges lose `invoice`; prices lose `recurring.aggregate_usage`; Checkout Session `shipping_details` moves to `collected_information` |
| `2025-06-30.basil` | Subscriptions get `billing_mode` |
| `2025-07-30.basil` | Portal products get `adjustable_quantity` |
| `2025-09-30.clover` | A discount's `coupon` becomes `source.coupon`; portal configurations get `trial_update_behavior` |
| `2026-01-28.clover` | Invoice lines get `subtotal` |
| `2026-03-25.dahlia` | Checkout Session `ui_mode` `hosted` becomes `hosted_page` |
| `2026-05-27.dahlia` | Invoices get `amount_paid_off_stripe`, subscriptions get `billing_schedules` |
| `2026-10-28.endive` | Portal configurations get `features.subscription_pause` again, with a `duration` |

From `2025-03-31.basil`, find a payment's invoice through the invoice's `payments`: `GET /v1/invoice_payments` isn't supported.

Tests check the answers of all 35 versions against [Stripe's OpenAPI files](https://github.com/stripe/openapi). [`schema-gaps.txt`](../../internal/fakes/stripe/testdata/schema-gaps.txt) lists the fields that still don't match.

### What works differently by version

| From | Change |
|---|---|
| `2022-08-01` | Checkout in `payment` mode creates its payment intent when the customer pays, not with the session, and creates a customer only if needed (`customer_creation` defaults to `if_required`); it refuses `subscription_data[items]` |
| `2023-08-16` | Payment intents take automatic payment methods by default. Confirming one needs a `return_url`, unless you send `off_session=true`, `automatic_payment_methods[allow_redirects]=never`, `payment_method_types` or `allowed_payment_method_types`. These two also count when you send them on an update or on the confirmation. Stripe's pages don't clearly allow that, so a run warns when a confirmation relies on it; sending a `return_url` is safe. `error_on_requires_action` needs one of them. Checkout `payment_method_collection` defaults to `if_required` in `payment` mode |
| `2023-10-16` | A connected account's statement descriptor is filled from its business name, URL or person's name |
| `2024-04-10` | `capture_method` defaults to `automatic_async`; products refuse `features` |
| `2025-03-31.basil` | Cancelling a hold or capturing part of it makes no refund, no `charge.refunded` and no `charge.refund.updated`; a cancelled hold's `amount_captured` is `0`, not `null`; Checkout creates the subscription after the payment; subscriptions and customers refuse `coupon` (use `discounts` on subscriptions); lists refuse `expand[]=total_count` |
| `2025-09-30.clover` | New subscriptions are `flexible`, unless you send `billing_mode[type]=classic`. The fake only shows the mode: it bills both like `classic`, and a run warns when a change to a `flexible` subscription is billed. `billing_mode[flexible][proration_discounts]=itemized` is refused |
| `2026-03-25.dahlia` | Checkout refuses `ui_mode=hosted`, use `hosted_page` |
| `2026-09-30.endive` | Payment intents and Checkout refuse `payment_method_types`, use `allowed_payment_method_types` |

A session's or payment's own version decides what happens on its hosted page. A parameter Stripe added later is accepted in every version. An upgrade across one of these dates can be a real difference, and `check` reports it.

Before `2022-08-01`, a Checkout Session's payment intent can't be confirmed or cancelled directly. Expiring the session cancels it.

`coupon` and `promotion_code` on a customer aren't supported in any version. Before `2025-03-31.basil` the error says that it's doppel's limit.

## Test cards

Use the `pm_card_…` names from [Stripe's testing page](https://docs.stripe.com/testing?testing-method=payment-methods) as `payment_method`, or attach one to a customer. A `pm_…` that doesn't exist gets `400 resource_missing`. A declined payment answers `402` with the failed charge's ID in `error.charge`, and emits `payment_intent.payment_failed`.

| Cards | Result |
|---|---|
| Brands, countries, co-branded, FSA/HSA, `pm_card_bypassPending*` | Pays. The payment method shows the card's brand, `last4`, funding and country. |
| `pm_card_visa_chargeDeclined`, `…InsufficientFunds`, `…LostCard`, `…StolenCard`, `…VelocityLimitExceeded`, `pm_card_chargeDeclinedFraudulent` | `card_declined` with `generic_decline`, `insufficient_funds`, `lost_card`, `stolen_card`, `card_velocity_exceeded`, `fraudulent`. Can't be attached to a customer (`402`). |
| `pm_card_chargeDeclinedExpiredCard`, `…IncorrectCvc`, `…ProcessingError` | `expired_card`, `incorrect_cvc`, `processing_error`, without a decline code. Can't be attached (`402`). |
| `pm_card_chargeCustomerFail` | Attaches, then every charge is declined. |
| `pm_card_radarBlock` | `card_declined`; the charge's `outcome.type` is `blocked` and its `risk_level` is `highest`. |
| `pm_card_avsLine1Fail`, `pm_card_avsUnchecked` | Pays. The result of the address check isn't shown. |
| `pm_card_riskLevelElevated` | Pays; the charge's `outcome.risk_level` is `elevated`. |
| `pm_card_authenticationRequired`, `pm_card_threeDSecure2Required` | Need 3D Secure for every payment. |
| `pm_card_authenticationRequiredOnSetup` | Needs 3D Secure until the attached card has been set up by a payment with `setup_future_usage=off_session`, or by a subscription's first payment. |
| `pm_card_authenticationRequiredSetupForOffSession` | Needs 3D Secure, except with `off_session=true`. |
| `pm_card_authenticationRequiredChargeDeclinedInsufficientFunds`, `pm_card_threeDSecureRequiredChargeDeclined` | Need 3D Secure, then are declined. |
| `pm_card_threeDSecureRequiredProcessingError` | `card_declined`. |
| `pm_card_threeDSecureOptional` | Pays; needs 3D Secure if `payment_method_options[card][request_three_d_secure]` is `any` or `challenge`. |
| `pm_card_threeDSecureOptionalProcessingError`, `pm_card_amex_threeDSecureNotSupported` | Pays without 3D Secure. |

Cards that need something the fake doesn't simulate are refused with `400`: disputes, early fraud warnings, pending or failed refunds, failed address or CVC checks, Radar settings (including `pm_card_riskLevelHighest`), and bank debits.

**3D Secure:** the payment becomes `requires_action` and emits `payment_intent.requires_action`. `GET {DOPPEL_FAKE_STRIPE_URL}/3d_secure/{payment_intent}` stands in for the customer's bank: it finishes the payment, or fails it with `?outcome=fail` (`payment_intent_authentication_failure`). With a `return_url`, the link is in `next_action.redirect_to_url.url` and the page redirects to `return_url` with `payment_intent` and `payment_intent_client_secret` added. Without one, `next_action.type` is `use_stripe_sdk`, the link is in `use_stripe_sdk.stripe_js` and the page answers `200`. With `off_session=true` or `error_on_requires_action=true` the payment fails at once with `402 authentication_required`. Most payments need a `return_url` [since `2023-08-16`](#what-works-differently-by-version).

**Subscriptions:** when the first payment is declined or needs 3D Secure, the subscription is `incomplete` and its invoice `open`. Finishing 3D Secure, or confirming the invoice's payment intent with another card, makes them `active` and `paid`. `payment_behavior=error_if_incomplete` refuses with `402` instead. An update works the same way, with the card the update sets: the subscription becomes `past_due` instead of `incomplete`. While a subscription is `past_due` or `incomplete`, changes that need another invoice are refused with `400`: confirm the payment intent of its open invoice first (`invoices.pay` isn't supported). Capturing only part of an invoice's payment is refused too. `error_if_incomplete` looks at the amount before discounts. Unpaid invoices are never retried.

## Holds and captures

With `capture_method=manual` (or `payment_method_options[card][capture_method]=manual`), confirming holds the money: `requires_capture`, `amount_capturable` set, `amount_received` `0`, and a charge with `captured: false` that isn't in the balance.

- `POST /v1/payment_intents/{id}/capture` takes all of it, or `amount_to_capture`. A payment can be captured once, and the rest is released. Transfers and application fees are made at capture, and never exceed the captured amount. `final_capture=false` is refused.
- `POST /v1/payment_intents/{id}/cancel` releases the hold.
- Releasing money makes no refund and no refund event since API version [`2025-03-31.basil`](https://docs.stripe.com/changelog/basil/2025-03-31/remove-refund-from-partial-capture-and-payment-cancellation-flow). With an older version, it makes a refund and sends `charge.refunded` and `charge.refund.updated`.
- Capturing in any other status, confirming a held payment, or changing its amount gives `400 payment_intent_unexpected_state`. Capturing too much gives `400 amount_too_large`. Refunding a held payment is refused; cancel it.
- Holds don't expire. Checkout's `payment_intent_data[capture_method]` is refused.

## Checkout and portal without a browser

Checkout accepts `subscription_data[trial_from_plan]` / `trial_period_days` / `metadata` / `description`, `submit_type=pay`, `invoice_creation[enabled]=true` + `invoice_data`, <=3 text/numeric `custom_fields`, `branding_settings` (URL icons/logos only; never fetched), `shipping_address_collection`, `phone_number_collection`, `tax_id_collection` (`required=if_supported` refused; visitor gives no tax ID), `customer_update`, `billing_address_collection`, `expires_at` (30 m–24 h after clock), `discounts[0][coupon]` (repeating coupons track `duration_in_months`; `times_redeemed` increments; no `promotion_code` or mixing with `allow_promotion_codes`), and `setup_intent_data[metadata]`. `automatic_tax[enabled]=true` and `managed_payments[enabled]=true` are refused (`false` accepted).

Hosted pages return `303 See Other` (ordered via [Determinism](../config.md#determinism); follow `APP_URL + to.pathname + to.search` after `fetch(..., { redirect: "manual" })`):

| Hosted page | Behavior |
|---|---|
| `GET {DOPPEL_FAKE_STRIPE_URL}/checkout/{session}` | Pays with Visa `4242` (only `open` sessions; else `400`). Creates customer when absent in `subscription` mode, `customer_creation=always`, or `invoice_creation[enabled]=true`; creates PI, subscription+invoice, or succeeded `setup_intent` (`setup` mode). Redirects to `success_url` (`{CHECKOUT_SESSION_ID}` replaced). Optional `?email=`, `?name=`, `?phone=` (when enabled), `?custom_fields[key]=value`. |
| `GET {DOPPEL_FAKE_STRIPE_URL}/checkout/{session}/cancel` | Redirects to `cancel_url`; session stays `open`. |
| `GET {DOPPEL_FAKE_STRIPE_URL}/billing_portal/{session}` | Redirects to `return_url` (or config `default_return_url`). Simulate subscription changes via `DELETE /v1/subscriptions/{id}`. |

## Webhooks

Deliveries share the global queue and carry `Stripe-Signature`. While >=1 endpoint is registered via `POST /v1/webhook_endpoints`, events go to matching enabled endpoints (oldest first, URL rebased onto current app origin) instead of `webhook_path`/`connect_webhook_path`. Deleting all endpoints restores `webhook_path`/`connect_webhook_path`. Payloads use unexpanded objects; `charge.refunded` omits `refunds`.

**Event versions:** see [API versions](#api-versions).

| Action | Events |
|---|---|
| Confirm / cancel PI | `payment_intent.succeeded`, `payment_intent.payment_failed` or `payment_intent.requires_action` / `payment_intent.canceled` |
| Hold / capture / cancel a hold | `payment_intent.amount_capturable_updated` / `charge.captured`, `payment_intent.succeeded` / `payment_intent.canceled` |
| Refund | `charge.refunded` |
| Payment Checkout | `payment_intent.succeeded`, `checkout.session.completed` (+ `invoice.paid`, `invoice.payment_succeeded` if `invoice_creation` enabled) |
| Create subscription (API or Checkout) | `customer.subscription.created`, `payment_intent.succeeded` (if charged), `invoice.paid`, `invoice.payment_succeeded` (+ `checkout.session.completed` for Checkout) |
| Subscription's first payment declined / needs 3D Secure / then paid (an update sends `customer.subscription.updated` instead of `created`) | `customer.subscription.created`, `payment_intent.payment_failed`, `invoice.payment_failed` / `customer.subscription.created`, `payment_intent.requires_action`, `invoice.payment_action_required`, `invoice.payment_failed` / `payment_intent.succeeded`, `customer.subscription.updated`, `invoice.paid`, `invoice.payment_succeeded` |
| Update subscription | `customer.subscription.updated` (`previous_attributes`, if changed), then on `proration_behavior=always_invoice` or `trial_end=now`: `payment_intent.succeeded` (if charged), `invoice.paid`, `invoice.payment_succeeded` |
| Cancel / expire / setup / attach PM | `customer.subscription.deleted` / `checkout.session.expired` / `payment_method.attached` (if customer), `setup_intent.succeeded`, `checkout.session.completed` / `payment_method.attached` |

## Connect

| Resource | Endpoints |
|---|---|
| Accounts | `create` (`standard`/`express`/`custom` or `controller`; default `US`, `default_currency` from country; Standard auto-requests `card_payments`+`transfers`), `retrieve`, `update`, `list`, `delete`; `GET /v1/account` with `Stripe-Account` |
| Capabilities, links, sessions | `capabilities` (`list`, `retrieve`, `update`); `account_links` (`account_onboarding`, `account_update`); `account_sessions`; `login_links` |
| Money & balance | `transfers` & `reversals` (`create`, `retrieve`, `update`, `list`); `application_fees` & `refunds` (`retrieve`, `list`, `create`, `update`); `balance` (platform or `Stripe-Account`) |
| OAuth | `GET /oauth/authorize` & `/express/oauth/authorize`, `POST /oauth/token` (`authorization_code`, `refresh_token`), `POST /oauth/deauthorize` |

- **Accounts & onboarding:** Accounts start with `charges_enabled`/`payouts_enabled`/`details_submitted` `false` and 8 static `currently_due` requirements; onboarding via `GET {DOPPEL_FAKE_STRIPE_URL}/connect/setup/{link}` (`303` to `return_url` or `refresh_url`) sets them `true`, activates requested capabilities, and emits `account.updated` then `capability.updated`. Query `?outcome=incomplete` changes nothing; `?outcome=refresh` or reused links redirect to `refresh_url`; `account_update` links require `controller[requirement_collection]=application` and mutate nothing. Express `login_links` return `200` HTML; `account_sessions` return `client_secret` for requested components only.
- **Isolation (`Stripe-Account` / OAuth):** Scopes reads, lists, search, expand, Checkout sessions, and idempotency keys per account (`403 account_invalid` if unknown/deleted/deauthorized; `401` for revoked OAuth token). Sets `Stripe-Account` header and `headers["stripe-account"]` in recordings. Platform-only endpoints (`accounts`, `account_links`, `account_sessions`, `transfers`, `application_fees`, `webhook_endpoints`) reject `Stripe-Account`.
- **Charges, transfers, balance:** `transfer_data[destination]`/`[amount]`, `application_fee_amount`, `on_behalf_of`, and `transfer_group` (default `group_<pi>`) create transfers/fees (`transfer.created`, `application_fee.created`) after `payment_intent.succeeded`; refunds with `reverse_transfer` / `refund_application_fee` reverse/refund proportionally (`transfer.reversed`, `application_fee.refunded`). Transfers require an active `transfers` capability; `balance` computes `available` per currency from charges/transfers/fees (`pending` is `0`, balances can go negative, no Stripe fee/payout).
- **OAuth & webhooks:** Authorize pages create an onboarded Standard or Express account, emit `account.application.authorized`, and redirect with `code`/`scope`/`state` (or `?outcome=denied` -> `error=access_denied`). Access/refresh tokens derive deterministically from account ID; `/oauth/deauthorize` revokes access and emits `account.application.deauthorized`. Connected-account events carry `account` and route to `connect=true` webhook endpoints or `connect_webhook_path`.
- **Connect limits:** Refuses `external_account`, `documents`, `account_token`, `groups`, `/external_accounts`, `/persons`, `/people`, `/reject`, and subscription Connect params (`application_fee_percent`, `transfer_data`, `on_behalf_of`). No verification/document checks, no connected-account `py_` mirror objects (`application_fee.charge` points to platform charge; `application` is `ca_doppel_platform`).

## Search

`GET /v1/customers/search` supports `query`, `limit` (1–100 default 10), `page`, `expand[]=data.subscriptions`. Syntax: up to 10 clauses joined by spaces/`AND` or `OR` (not mixed), `-` negation, `null`, `created` (`:`, `>`, `<`, `>=`, `<=`), `email`/`name`/`phone` (`:` word sequence, `~` >=3-char substring), `metadata["key"]` (`:`). Immediate indexing, newest first; other search endpoints return `404`.

## Clock, determinism, and limits

- **Clock & proration:** Counter IDs (`cus_doppel...`), invoice numbers (`DOPPEL-0001+`), and dynamic hosted URLs keep forks deterministic; state lives in `fakes/stripe.json`. Every timestamp, expiry check (`expires_at`, `redeem_by`, `trial_end`), webhook signature, card `exp_year`, and proration calculation uses the fake's clock (`DOPPEL_CLOCK`, or the latest request time under [`clock_step`](../config.md#a-clock-that-steps)). With `proration_behavior=always_invoice` on an active subscription, proration (`billing_reason: "subscription_update"`; net credits go to customer `balance`) computes `(current_period_end - now) / (current_period_end - current_period_start)` to the second: `1.0` when the clock is fixed at period start, and the actual remaining fraction as `clock_step` advances (not clamped if `now` passes `current_period_end`).
- **Limits:** Periods never auto-renew, trials never auto-end, `cancel_at_period_end` never triggers automatically, and sessions/coupons do not expire in the background. Changing interval resets the billing cycle at `now` and invoices the full new period less old credits unless `proration_behavior=none`; `trial_end=now` activates and invoices immediately. `create_prorations` creates no pending invoice items. Refuses tiered/metered/`custom_unit_amount` prices, mixed currencies/intervals, `payment_behavior=default_incomplete`/`pending_if_incomplete`, `collection_method=send_invoice`, non-hosted `ui_mode`, portal `flow_data`, subscription schedules, and `created` list filters. `incomplete` subscriptions never expire. A `coupon` sent together with `trial_end=now` isn't applied to that invoice, and customer credit is never used.
