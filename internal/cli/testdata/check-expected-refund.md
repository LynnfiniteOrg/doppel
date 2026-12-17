**Unexpected behavior.**

Scenario exits: base **0**, branch **3**.

## Unexpected changes

2 differences.

<details>
<summary>calls: missing from branch: stripe webhook: POST /webhooks/stripe -&gt; 200 (charge.refunded)</summary>

```json
{
  "a": {
    "headers": null,
    "kind": "webhook",
    "method": "POST",
    "path": "/webhooks/stripe",
    "request": {
      "api_version": "doppel-fake",
      "created": 1767603600,
      "data": {
        "object": {
          "amount": 8000,
          "amount_refunded": 8000,
          "captured": true,
          "created": 1767603600,
          "currency": "usd",
          "id": "ch_doppel00000000000001",
          "livemode": false,
          "metadata": {
            "booking_id": "ab006a5d-5cd2-4c16-acff-272932a0abb4"
          },
          "object": "charge",
          "paid": true,
          "payment_intent": "pi_doppel00000000000001",
          "payment_method": "pm_card_visa",
          "refunded": true,
          "status": "succeeded"
        }
      },
      "id": "evt_doppel00000000000002",
      "livemode": false,
      "object": "event",
      "pending_webhooks": 1,
      "request": {
        "id": null,
        "idempotency_key": null
      },
      "type": "charge.refunded"
    },
    "response": {
      "received": true
    },
    "service": "stripe",
    "status": 200
  },
  "change": "only_in_a"
}
```

</details>

<details>
<summary>emails: missing from branch: to [&#34;sam.rivera@example.com&#34;]: &#34;Refund issued&#34;</summary>

```json
{
  "a": {
    "from": "Booking \u003cbookings@example.com\u003e",
    "subject": "Refund issued",
    "text": "We refunded 8000 cents for booking ab006a5d-5cd2-4c16-acff-272932a0abb4.",
    "to": [
      "sam.rivera@example.com"
    ]
  },
  "change": "only_in_a"
}
```

</details>

## Unmet expectations

1 unmet.

<details>
<summary>never-sent: emails: added in branch: to [&#34;ops@example.test&#34;]: &#34;Deployed&#34; (no matching difference)</summary>

```json
{
  "expectation": "never-sent",
  "section": "emails",
  "match": {
    "a": null,
    "b": {
      "subject": "Deployed",
      "to": [
        "ops@example.test"
      ]
    },
    "change": "only_in_b"
  },
  "remaining": 1,
  "reason": "no matching difference"
}
```

</details>

## Expected changes

2 differences.

<details>
<summary>calls: missing from branch: stripe request: POST /v1/refunds -&gt; 200 (expected by refund)</summary>

```json
{
  "a": {
    "headers": null,
    "kind": "request",
    "method": "POST",
    "path": "/v1/refunds",
    "request": {
      "payment_intent": "pi_doppel00000000000001"
    },
    "response": {
      "amount": 8000,
      "charge": "ch_doppel00000000000001",
      "created": 1767603600,
      "currency": "usd",
      "id": "re_doppel00000000000001",
      "metadata": {},
      "object": "refund",
      "payment_intent": "pi_doppel00000000000001",
      "reason": null,
      "status": "succeeded"
    },
    "service": "stripe",
    "status": 200
  },
  "change": "only_in_a"
}
```

</details>

<details>
<summary>scenario: base exit 0, branch exit 3 (failed) (expected by fails-now)</summary>

```json
{
  "a": {
    "exit_code": 0,
    "ok": true
  },
  "b": {
    "exit_code": 3,
    "ok": false
  }
}
```

</details>

## Warnings

<details>
<summary>Comparison warnings</summary>

```json
[
  "branch: the app died during 1 of its runs, so they may be incomplete"
]
```

</details>

