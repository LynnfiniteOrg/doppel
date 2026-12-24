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

**What to do**

- If your app uses an official SDK, you don't have to set a version: the SDK sends its own. Change the code that reads a field from the table above. SDKs for Node, Python, Ruby and PHP from before mid-2023 send no version, so do the next step.
- If your app calls Stripe without a `Stripe-Version`, set `fakes.stripe.api_version` in `doppel.json` to your Stripe account's default version. Until then doppel guesses and warns.
- Save your `--expect` files again. They hold whole Stripe answers, so the old ones no longer match.
- Rebuild your snapshots, so that they save the version your webhooks use.

**Webhooks keep their version.** Upgrading the SDK doesn't upgrade your webhook endpoint, on real Stripe or in doppel. To test upgrading both, set `api_version` in the branch's `doppel.json`. See [API versions](fakes/stripe.md#api-versions).

**An SDK upgrade alone is not a difference.** `doppel check` compares Stripe's answers by what they say and names both versions in the report.
