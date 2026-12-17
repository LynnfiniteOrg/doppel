**Behavior changed.**

2 scenarios: 1 changed, 0 failed.

| Scenario | Result | Scenario exits |
|---|---|---|
| default | Behavior changed | base 0, branch 0 |
| double-booking | Same behavior | base 0, branch 0 |

## Summary

1. **[high]** [default] missing stripe request: POST /v1/refunds
2. **[high]** [default] missing stripe webhook: POST /webhooks/stripe (charge.refunded)
3. **[high]** [default] missing email: &#34;Refund issued&#34; to sam.rivera@example.com

## Scenario: default

**Behavior changed.**

Scenario exits: base **0**, branch **0**.

### Summary

1. **[high]** missing stripe request: POST /v1/refunds
2. **[high]** missing stripe webhook: POST /webhooks/stripe (charge.refunded)
3. **[high]** missing email: &#34;Refund issued&#34; to sam.rivera@example.com

### Database

0 row differences.

### Files

0 file differences.

### Outbound calls

0 added, 2 missing, 0 changed.

<details>
<summary>Missing from branch: stripe request: POST /v1/refunds -&gt; 200</summary>

```json
{
  "change": "only_in_a",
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
  }
}
```

</details>

<details>
<summary>Missing from branch: stripe webhook: POST /webhooks/stripe -&gt; 200</summary>

```json
{
  "change": "only_in_a",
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
  }
}
```

</details>

### Emails

0 added, 1 missing, 0 changed.

<details>
<summary>Missing from branch: to [&#34;sam.rivera@example.com&#34;]: &#34;Refund issued&#34;</summary>

```json
{
  "change": "only_in_a",
  "a": {
    "from": "Booking \u003cbookings@example.com\u003e",
    "subject": "Refund issued",
    "text": "We refunded 8000 cents for booking ab006a5d-5cd2-4c16-acff-272932a0abb4.",
    "to": [
      "sam.rivera@example.com"
    ]
  }
}
```

</details>

### SMS

0 added, 0 missing, 0 changed.

### Responses

0 added, 0 missing, 0 changed.

### Blocked outbound calls

0 added, 0 missing, 0 changed.


## Scenario: double-booking

**Same behavior.**

Scenario exits: base **0**, branch **0**.

### Database

0 row differences.

### Files

0 file differences.

### Outbound calls

0 added, 0 missing, 0 changed.

### Emails

0 added, 0 missing, 0 changed.

### SMS

0 added, 0 missing, 0 changed.

### Responses

0 added, 0 missing, 0 changed.

### Blocked outbound calls

0 added, 0 missing, 0 changed.

