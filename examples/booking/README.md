# Booking demo app

Try the [missing refund walkthrough](../../README.md#catch-the-missing-refund) first.
It runs this TypeScript app under doppel with synthetic data and local services.

| Feature | Layer it tests |
|---|---|
| SQLite or Postgres database | Snapshot and fork |
| 12 rooms, 9,000 slots, 2,000 users and 5,000 bookings, all fake | Realistic data |
| Payments through Stripe's SDK, with a signed webhook back | Third-party fakes |
| Emails through Resend's SDK, or over SMTP with nodemailer when `SMTP_HOST` is set (`doppel.smtp.json`) | Recorded outbound calls, the same whichever provider |
| Texts through the Twilio SDK, with signed status callbacks | Fakes that diff messages and send webhooks |
| A text receipt for each paid booking, and terms the seed writes | Files the app writes |
| A JSON invoice for each paid booking, stored in S3 with the AWS SDK | Object storage |
| Two scenarios: `default` (sign up, book, pay, cancel with a refund) and `double-booking` (two people want one slot; the first books and pays, the second is refused) | Running the same thing against two forks |

## Run the app without doppel

This mode uses real service endpoints by default. Use the walkthrough above for
the local demo. The app needs Node 22.6 or newer for TypeScript and SQLite.

```sh
npm ci
npm run seed     # fills data/booking.db
npm start        # http://127.0.0.1:3000
```

Without doppel the Stripe, Resend, Twilio and S3 clients point at the real services; set `STRIPE_API_BASE`,
`RESEND_BASE_URL`, `TWILIO_API_BASE` and `S3_ENDPOINT` to use something else (the Twilio SDK has no base-URL
setting, so `src/services.ts` passes it a small HTTP client that sends its requests there). Receipts and terms go to `data/`, or `BOOKING_FILES_DIR`,
which doppel points at each fork's own files directory.

## With doppel

```sh
doppel snapshot                    # SQLite; add --config doppel.postgres.json for Postgres
doppel fork base main
doppel fork base agent
doppel run main
doppel run agent --code ../agent-worktree/examples/booking
doppel diff main agent
doppel check --code ../agent-worktree/examples/booking --scenario all   # every scenario, in parallel
```

### Preparing a checkout

`npm ci` prepares a smaller bundle of the official provider SDKs in `.providers/`.
It also uses Node's TypeScript stripper when available. The doppel commands load
the prepared source only when the Node version, the source file and the prepared
code all match. Editing a TypeScript file immediately runs that version through
Node's normal loader. Run `node build-providers.mjs` to refresh the prepared files
after edits or a Node upgrade. On Windows the installer also primes Node's
compile cache for the verified bundle because stopping an app can interrupt
the usual cache write on exit.

Both scenarios can start alongside the app. Their first HTTP request waits at
the proxy until the app is ready. The scenarios use Node's HTTP client with
keep-alive for the local JSON API and use fetch for other endpoints.
On Linux and macOS the demo uses SQLite WAL
for its private doppel databases and checkpoints on shutdown. Windows uses
the default rollback journal so abrupt process termination does not leave a
WAL file to recover during comparison. Rebuild older demo snapshots with
`doppel snapshot base --replace` after updating the database setup.

## API

Startup opens the database; provider SDKs load once on the first business request. `/health`,
`/slots` and booking reads do not load them. The first write or webhook therefore includes SDK
initialization time. SQLite runs do not import the Postgres driver.

| Endpoint | Does |
|---|---|
| `GET /health` | Readiness. |
| `POST /users` `{email, name, phone?}` | Sign up; sends a welcome email. `phone` is optional, in E.164 form. |
| `GET /slots?limit=&room_id=` | Open future slots. |
| `POST /bookings` `{user_id, slot_id}` | Holds the slot and creates a Stripe PaymentIntent, limited to payment methods that never redirect because the API has no page to return to. Texts the user, if they have a phone number. |
| `POST /bookings/:id/pay` `{payment_method}` | Confirms the payment. The `payment_intent.succeeded` webhook marks it paid, writes `receipts/<id>.txt`, stores `<id>.json` in the `invoices` bucket and sends a confirmation. |
| `GET /bookings/:id` | |
| `POST /bookings/:id/cancel` | Frees the slot and refunds a paid booking, and texts the user. The `charge.refunded` webhook sends a refund email. |
| `POST /webhooks/stripe` | Stripe webhooks, signature checked with the Stripe SDK. |
| `POST /webhooks/twilio` | Twilio status callbacks, checked with the Twilio SDK's `validateRequest`; they update the message's `status` in `sms_messages`. |
