# Ghost under doppel

[Ghost](https://github.com/TryGhost/Ghost) 6.77.0 (Node, SQLite), the release build, unchanged.
This directory holds what doppel needs: a `doppel.json`, a setup step, a seed that
builds a site through Ghost's Admin API, and six scenarios that use only Ghost's Admin, Content and
Members APIs and its public pages.

## Setup

With Node 22.23.5+ or 24.22.3+ on `PATH` (Ghost 6.77's range) and doppel built:

```sh
node examples/public/ghost/get-ghost.mjs /path/to/ghost-6.77.0
```

The first run downloads `ghost-6.77.0.tgz` from Ghost's GitHub release (tag `v6.77.0`, commit
`228c3e2db9c590ec9fbfa7986509b69ebe4e19c2`), checks its SHA-256, extracts it and installs its
production dependencies from Ghost's own lockfile with pnpm 12.16.1 (through `npx`), keeping pnpm's
store beside the directory. That is the only step that uses the network. Every run, including
later ones, copies this directory's `doppel*` files into the Ghost directory, which is the code
directory doppel runs in.

```sh
cd /path/to/ghost-6.77.0
doppel snapshot                                   # migrate, boot, seed: about 40 s
doppel check --code . --scenario all              # each scenario on two forks; empty diffs
node /path/to/doppel/scripts/plant-ghost-change.mjs . ../ghost-planted
doppel check --code ../ghost-planted --scenario browse   # the planted change shows
```

`DOPPEL_PUBLIC_APPS=1 go test ./e2e -run TestPublicGhost` does all of it.

For a full check on a host with room for twelve simultaneous Ghost processes, use
`doppel check --code . --scenario all --parallel 6 --control=off`. Each of the six scenarios
starts its own base and branch. The same `--parallel 6` option on
[`scripts/bench-ghost.mjs`](../../../scripts/bench-ghost.mjs) applies to the full check,
and its JSON output records the setting in `check_parallel`.

## What runs

| Scenario | What it does | Fakes it reaches |
|---|---|---|
| `newsletter` | An editor publishes a post and sends it to every subscriber (400), then waits (doppel's wait endpoint) until Ghost has handed it to Mailgun. | Mailgun, webhooks, Slack |
| `signup` | A reader asks for a magic link and follows it. | SMTP, webhooks (`member.added`) |
| `checkout` | A signed-in member upgrades to the Supporter tier through Stripe Checkout; Stripe's webhooks make them paid. | Stripe, SMTP |
| `webhook` | Publishing a post fires the integration's `post.published` webhook. | webhooks, Slack |
| `upload` | An author uploads an image, uses it on a post and fetches a resized copy. | (files) |
| `browse` | The Content API and 16 public pages: home, archive, tag, author, posts, RSS, sitemaps. | |

The seed makes 4 staff and the owner, 25 tags, 300 posts, two paid tiers whose Stripe products and
prices Ghost creates, two newsletters, 400 members (25 complimentary, 16 paying through Stripe) and a
custom integration with `post.published` and `member.added` webhooks.

## Why it is set up this way

- **Development mode.** Ghost then takes Stripe's webhook secret from `WEBHOOK_SECRET` instead of
  registering a webhook endpoint with Stripe, and doesn't refuse webhook targets on loopback.
- **A stable site `url`**, `http://ghost.doppel.test`, through doppel's `app.host`: Ghost checks
  that staff sessions come from it, stores links built from it and calls it. Ghost gets it as
  `DOPPEL_APP_PUBLIC_URL`; its own calls to it (the favicon it measures for each page's metadata,
  ActivityPub's check for its service, which answers 404 here so Ghost skips it) reach this run's
  Ghost. The seed and scenarios use `DOPPEL_APP_URL` and send its origin, which doppel presents to
  Ghost as the site's. The cover is uploaded, because Ghost's default is on static.ghost.org.
- **Ghost starts as `node index.js`**, its own entry point. Ghost writes `process.pid` into every
  id; doppel's Node shim presents a fixed pid per program, so the example needs no launcher.
- **Stripe and Mailgun by their real hosts.** Ghost's Stripe SDK calls `https://api.stripe.com`
  and the seed stores Mailgun's own `https://api.mailgun.net/v3` as `mailgun_base_url` (Ghost
  sends no newsletter without one); doppel routes both hosts to the run's fakes over TLS, and Ghost
  trusts them through `NODE_EXTRA_CA_CERTS` ([real host names](../../../docs/config.md#real-host-names)).
  Slack and the webhook sink keep the stable URLs the seed configures, as a user would.
- **`doppel-setup.mjs`** runs after Ghost's migrator (`knex-migrator init`) and stores Stripe's
  keys before the first boot: Ghost only picks up new keys after a debounce, which never fires
  under a fixed clock and, under a stepping one, fires at a real-time moment during a later request.
  It also enables SQLite write-ahead logging for the seed and each fork. This lets Ghost
  append its many small transactions to a log in the fork's own directory.
- **A clock that steps a second per request** (`clock_step`). Ghost rate-limits Stripe calls with
  a bucket that refills with the clock: under a fixed clock a Ghost process got 23 Stripe calls,
  which capped the seed at two paying members and a run at one checkout. A one-second step refills
  the bucket between requests, so the seed makes 16 paying members, every one it selects. Ghost
  needs at least 500 ms ([A clock that steps](../../../docs/config.md#a-clock-that-steps)).
- **Tokens from the database.** Invitations and magic links arrive by email; the seed and scenarios
  read the token from Ghost's tables, read-only, as following the link would use it.
- **No milestones.** In development Ghost checks member milestones on a real timer five seconds
  after boot, which races any scenario that runs longer; `milestones__members` and
  `milestones__arr` are empty so it finds nothing to record.
