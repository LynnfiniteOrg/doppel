# Security model

Report suspected vulnerabilities privately to
[LynnfiniteOrg@gmail.com](mailto:LynnfiniteOrg@gmail.com). See the
[reporting policy](.github/SECURITY.md) for what to include.

## What you trust when running doppel

Use doppel with applications you trust. A project can specify commands to
set up state, start the app and exercise scenarios. On the host these commands
run with your account's permissions. Review the code and configuration in
both checkouts before an agent runs them, especially changes from a fork.

A snapshot saves starting state. Each run gets its own fork of that state.
Point the app at the database and file paths doppel supplies. A hard-coded
database URL or a shared directory can send both runs to the same destination.
Use disposable data, test credentials and a dedicated store.

## Where the boundaries are

| Area | Expected behaviour | Examples to report privately |
| --- | --- | --- |
| Forks | An app using doppel's supplied state paths can change its fork independently. | Writing to one fork changes another fork or the source snapshot through doppel's storage operations. |
| Host networking | Supported clients cooperate with proxy and runtime settings. Clients that ignore those settings can contact real services. | Doppel forwards a request that its configured fake was required to handle locally. |
| Isolated runtime | Normal runs use loopback networking. HTTP recording deliberately permits access to configured origins. Project, store and checkout mounts are writable. | An ordinary isolated run reaches an external service, or the recording relay contacts an unapproved origin. |
| Local interfaces | The dashboard is read-only. The editor restricts writes to authorised project files. | A web page can change project files without authorisation, or a dashboard request can start a process. |

For runtime-specific limits, see [host routing](docs/config.md#what-routing-cant-reach),
[container behaviour](docs/runtime.md#container-behavior), the
[dashboard](docs/dashboard.md) and the [editor](docs/ui.md).

## Handling data

Treat the store, recordings, reports and logs as sensitive. They can contain
application data, request bodies and local paths. Review them before sharing
or uploading CI artifacts. Run `snapshot --record` only when you intend to
contact the configured services.

For example, a request body in a local recording may be expected. The same
body reaching an unrelated project or an unintended remote destination
through doppel warrants a private report.

## Test signing keys

Doppel ships three fixed private keys in the source and CLI binaries. Anyone
with a copy can produce signatures with them. Treat them as public test data.

| Fake | Embedded private key |
| --- | --- |
| Google service accounts | `internal/fakes/googleauth/service-account-key.pem` |
| OpenID Connect ID tokens | `internal/fakes/oidc/signing-key.pem` |
| PayPal webhooks | `internal/fakes/paypal/webhook-key.pem` |

Keep the corresponding public keys and certificates out of real trust stores.
If a service outside a disposable test environment accepts these signatures,
remove that trust and review what the service accepted.

## Correctness reports

If a comparison misses a change or flags harmless variation, follow the
[bug reporting guide](CONTRIBUTING.md#show-what-happened). If the result
suggests that data crossed a boundary above, report it privately first.
