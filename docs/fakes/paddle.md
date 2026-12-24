# Fake Paddle Billing

| | |
|---|---|
| Config | `fakes.paddle`: `webhook_path` (app webhook path; empty disables), `default_payment_link` (fallback base URL for `checkout.url`; empty uses `DOPPEL_FAKE_PADDLE_URL/pay`), `real_hosts` (default `true`). |
| Variables | `DOPPEL_FAKE_PADDLE_URL` ([stable address](../config.md#determinism) `http://doppel-fake-paddle`, also `https://doppel-fake-paddle` when TLS routing is active), `DOPPEL_FAKE_PADDLE_WEBHOOK_SECRET`. |
| Real hosts | `api.paddle.com`, `sandbox-api.paddle.com` over HTTPS ([real host names](../config.md#real-host-names)). |
| Recordings | Service `paddle` (API calls, webhooks, checkout calls). Address `doppel-fake-paddle`. |
| State | `fakes/paddle.json`. |
| Diff | `calls`; webhooks keyed by `request.event_type`. |
| Control | `POST {DOPPEL_FAKE_PADDLE_URL}/_doppel/checkout/{transaction}`, `GET {DOPPEL_FAKE_PADDLE_URL}/pay?_ptxn={transaction}`. |

`"fakes": {"paddle": {"webhook_path": "/webhooks/paddle"}}` runs an offline Paddle Billing fake (not Classic). `new Paddle(process.env.PADDLE_API_KEY, { environment: Environment.sandbox })` routes automatically; for `"real_hosts": false` or [unsupported clients](../config.md#what-routing-cant-reach), set `DOPPEL_FAKE_PADDLE_URL` as the SDK base URL.

`Authorization: Bearer <key>` (case-insensitive `bearer`) accepts any key; missing returns `401 authentication_missing` (stray), malformed returns `401 authentication_malformed`.

## Implemented API

| Resource | Endpoints |
|---|---|
| Products, prices | `POST`, `GET`, `PATCH`, list (products: `id`, `status`, `tax_category`, `type`, `include=prices`; prices: `id`, `product_id`, `status`, `recurring`, `type`, `include=product`) |
| Customers, children | `POST`, `GET`, `PATCH`, list (`id`, `status`, `search`, `email` on customers) at `/customers` and `/customers/{id}/addresses\|businesses` |
| Transactions | `POST`, `GET`, `PATCH`, `POST /transactions/preview`, list (`id`, `status`, `customer_id`, `subscription_id`, `origin`, `invoice_number`, `collection_mode`; `include=address,business,customer`) |
| Subscriptions | `GET`, `PATCH`, list (`id`, `customer_id`, `status`, `price_id`, `address_id`, `collection_mode`, `scheduled_change_action`; `include=next_transaction,recurring_transaction_details`), `pause`, `resume`, `cancel`, `activate`, `charge` |
| Adjustments, notifications | Adjustments: `POST` (refunds), list (`id`, `transaction_id`, `subscription_id`, `customer_id`, `action`, `status`); Notification settings: `POST`, `GET`, `PATCH`, `DELETE`, list (`active`) |

Responses wrap `data` and `meta.request_id` (lists add `meta.pagination` with `per_page` 1–200 default 50, `after`, `order_by` `id[ASC]`/`id[DESC]`, `next` on request origin, `has_more`, `estimated_total`; comma-separated filters match any value). IDs use 26-char counters (`pro_01doppel...`, `pri_`, `ctm_`, `add_`, `biz_`, `txn_`, `txnitm_`, `sub_`, `adj_`, `adjitm_`, `ntfset_`, `ntf_`, `evt_`, `paymtd_`, `inv_`); amounts are lowest-denomination strings; timestamps are microsecond RFC 3339. Errors use Paddle's shape (`invalid_field`, `not_found`, `customer_already_exists`, `transaction_immutable`, `subscription_update_when_canceled`, `subscription_not_active`/`paused`/`trialing`, `adjustment_transaction_invalid_status`, `adjustment_amount_above_remaining_allowed`).

- **Transactions:** Starts `draft` -> `ready` (`transaction.created`, `transaction.ready`) once `items`, `customer_id`, and customer-owned `address_id` are present. `checkout.url` appends `?_ptxn=<id>` to transaction `checkout.url`, `default_payment_link`, or `DOPPEL_FAKE_PADDLE_URL/pay`. Trial prices contribute `"0"` at checkout. Preview supports `include_in_totals`, `address`, `customer_ip_address`, `ignore_trials`.
- **Subscriptions:** Recurring items start `active` or `trialing` from the fake clock. `PATCH` requires `proration_billing_mode` on item changes (`prorated_immediately`/`full_immediately` bill immediately on `active` subs; `scheduled_change: null` clears scheduled changes). An existing item without `quantity` keeps its current one; a new item without one is `subscription_quantity_missing_for_new_items`, and the same `price_id` twice is `subscription_duplicate_price_ids`. `PATCH /subscriptions/{id}/preview` isn't supported (`404`). `pause`/`resume`/`cancel`/`activate`/`charge` emit events and immediate transactions where applicable.
- **Refunds:** `POST /adjustments` (`action: "refund"`, `type: "full"` or `items`) returns `pending_approval`, emits `adjustment.created`, then approves immediately (`adjustment.updated`) with proportional fee share.

## Checkout without a browser

Paddle.js runs client-side without a redirect, so scenarios pay via `DOPPEL_FAKE_PADDLE_URL` (not routed on real hosts; ordered via [Determinism](../config.md#determinism)):

| Endpoint | Behavior |
|---|---|
| `POST {DOPPEL_FAKE_PADDLE_URL}/_doppel/checkout/{transaction}` | Optional JSON: `email` (`buyer@example.com`), `name`, `country_code` (`US`), `postal_code` (`10001`), `outcome` (`paid` default or `declined`). Returns `{"data": transaction}`. |
| `GET {DOPPEL_FAKE_PADDLE_URL}/pay?_ptxn={transaction}` | Same options as query params; returns short HTML page. |

Paying uses Visa `4242` and emits: `customer.created` & `address.created` (if collected), `transaction.updated`, `transaction.ready` (if draft), `transaction.paid`, recurring `subscription.created` + `subscription.activated`/`trialing`, `transaction.updated`, and `transaction.completed`. `outcome: "declined"` logs attempt `status: "error"`, `error_code: "declined"`, emits `transaction.payment_failed`, and leaves the transaction `ready`.

## Webhooks

Deliveries share the global queue, going oldest-first to active non-`simulation` destinations: the read-only `webhook_path` destination (`*`, `DOPPEL_FAKE_PADDLE_WEBHOOK_SECRET`), then `POST /notification-settings` destinations (returns `endpoint_secret_key`; `subscribed_events` requires explicit Paddle event names, not `*`; `type: "url"`, `api_version: 1`, `traffic_source`). URLs rebase onto the current run's app origin (never dialing out) and carry `Paddle-Signature: ts=<unix>;h1=<hmac-sha256>` with `ts` from the fake's clock.

| Action | Events |
|---|---|
| Catalog/customer/address/business create or update | `<entity>.created`, `<entity>.updated` |
| Transaction create / update | `transaction.created`, `transaction.ready` / `transaction.updated`, `transaction.ready` or `transaction.canceled` |
| Subscription update / lifecycle / one-time charge | `subscription.updated` (+ immediate `transaction.*`); `subscription.paused`/`resumed`/`canceled`/`activated`; `transaction.*` (or `subscription.updated`) |
| Refund | `adjustment.created`, `adjustment.updated` |

## Clock, determinism, and limits

- **Clock:** Counter IDs, invoice numbers (`100-00001+`), and timestamps (`created_at`, `updated_at`, `billed_at`, `occurred_at`, `current_billing_period`, `next_billed_at`, `trial_dates`, `Paddle-Signature` `ts`) use the fake's clock (`DOPPEL_CLOCK`, or the latest request time under [`clock_step`](../config.md#a-clock-that-steps)).
- **Approximations & unsupported:** Tax is always `"0"`; fee is `5% + 50` minor units (`exchange_rate: "1"`). Even with `clock_step`, `prorated_immediately` always uses `rate: "1"` (full old-period credit and full new-period charge), and scheduled changes, trials, and renewals never trigger automatically. Unsupported endpoints/fields fail loudly (`404` / `400 invalid_field`): Paddle Classic, discounts, portal, reports, payment methods, non-catalog prices, `unit_price_overrides`, `collection_mode: "manual"`, `billing_details`, `on_resume: "continue_existing_billing_period"`, changing subscription customer/currency/billing cycle/`next_billed_at`, email destinations, and currency conversion.
