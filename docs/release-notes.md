# Release notes

## Next beta

### An app's own `NO_PROXY` no longer leads around doppel

An app that set `NO_PROXY` could reach real hosts during a test, and the report didn't say so. Doppel now ignores that setting, except for `localhost`, `127.0.0.1` and `::1`. Calls to other machines are blocked and named, or go to the fake.

**You may see new blocked hosts and failures** if your app relied on `NO_PROXY` to reach another machine, such as a shared test server. No setting lets a host through, but you can [record an HTTP service](fakes/http.md) and replay it. Go programs and `curl` can still get past if the start command or a loaded `.env` file sets `NO_PROXY`. See [Outbound calls](config.md#outbound-calls).

### A lost Stripe idempotency key is a difference

If a version of your app stops sending an `Idempotency-Key` to Stripe, a retry can charge a customer twice. Doppel said "same" to that before. It now records with each Stripe call whether it had a key, but not the key, and reports the change.

**You may see new differences** if your branch adds or loses keys, also through an SDK upgrade or its retry setting. If you meant it, accept it with `--expect`. Snapshots and recordings from before still work and don't differ because of this.

Your `--expect` files normally still match. But one saved before this can't notice that a call it approved loses its key, so save it again to have that checked. You have to save a file again if it approved a change in Stripe's error about a reused key. The same goes if it no longer matches because your branch adds or drops a call that equals another one in everything but the key. See [Lost idempotency keys](fakes/stripe.md#lost-idempotency-keys).

### The fake Stripe follows your API version

The fake now answers in the shape of the Stripe API version your app asks for, as real Stripe does. Before, every answer mixed fields from old and new versions, so code that read a field Stripe had removed still worked in doppel and failed in production.

**You may see new failures.** If your app reads a field that its version no longer has, it now gets nothing. The most common ones, all gone since `2025-03-31.basil`:

| If your app reads | Read this instead |
|---|---|
| `subscription.current_period_end` | `subscription.items.data[0].current_period_end` |
| `invoice.subscription` | `invoice.parent.subscription_details.subscription` |
| `invoice.payment_intent`, `invoice.charge` | `invoice.payments`, with `expand` |
| `subscription.discount` | `subscription.discounts`, with `expand` |

These are bugs your app would have on real Stripe too. [What changes by version](fakes/stripe.md#what-changes-by-version) has the full list.

Some requests are refused now. Real Stripe refuses them too, unless the table says that it's doppel's limit:

| If your app sends | From | Do this instead |
|---|---|---|
| A payment intent to confirm, without a `return_url` | `2023-08-16` | Send `return_url`, or `automatic_payment_methods[allow_redirects]=never` |
| `coupon` on a subscription | `2025-03-31.basil` | Send `discounts` |
| `coupon` or `promotion_code` on a customer | Every version | Send `discounts` on the subscription. From `2025-03-31.basil` Stripe refuses it; before that it's doppel's limit, which used to be ignored silently |
| `billing_mode[flexible][proration_discounts]=itemized` | Every version | Leave it out, or send `included`. This is doppel's limit |
| `ui_mode=hosted` to Checkout | `2026-03-25.dahlia` | Send `hosted_page` |
| `payment_method_types` to a payment intent or Checkout | `2026-09-30.endive` | Leave it out, or send `allowed_payment_method_types` |

One request is accepted with a warning: confirming a payment intent without a `return_url` after choosing its payment methods on an update or on the confirmation. Stripe's pages don't clearly allow this, so real Stripe may refuse it. Sending a `return_url` is safe.

**What to do**

- If your app uses an official SDK, you don't have to set a version: the SDK sends its own. Change the code that reads a field or sends a parameter from the tables above. SDKs for Node, Python, Ruby and PHP from before mid-2023 send no version, so do the next step.
- If your app calls Stripe without a `Stripe-Version`, set `fakes.stripe.api_version` in `doppel.json` to your Stripe account's default version. Until then doppel guesses and warns.
- Save your `--expect` files again. They hold whole Stripe answers, so the old ones no longer match.
- Rebuild your snapshots, so that they save the version your webhooks use.

**Webhooks keep their version.** Upgrading the SDK doesn't upgrade your webhook endpoint, on real Stripe or in doppel. To test upgrading both, set `api_version` in the branch's `doppel.json`. See [API versions](fakes/stripe.md#api-versions).

**An SDK upgrade alone is usually not a difference.** `doppel check` compares Stripe's answers by what they say, not by how each version arranges them, and names both versions in the report. It still reports what works differently in the new version, such as a new default.
