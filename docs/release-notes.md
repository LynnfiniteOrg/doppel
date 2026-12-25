# Release notes

## Next beta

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

### QStash addresses keep their escapes

The fake QStash used to decode a destination, so it called your app at `/files/a/b` when your code had published to `/files/a%2Fb`, and `doppel check` couldn't tell the two apart. Destinations now stay as your app sent them, as with real QStash, and a schedule is recorded with its destination's query.

**You may see new differences.** If a saved `--expect` file holds a QStash destination or callback with a `%` escape, or a schedule whose destination has a query, save it again. `doppel check` may also report changes to such addresses that it used to miss.
