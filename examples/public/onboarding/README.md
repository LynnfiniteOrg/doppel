# From `doppel init` to a real diff

Run one or all three apps with Go and a Linux Docker engine with BuildKit.
From the doppel repository root, in a POSIX shell, build the CLI for the
engine's architecture (shown for amd64).

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o bin/doppel-linux/doppel ./cmd/doppel
for app in rails django next; do
  docker build --build-arg APP="$app" --build-context cli=./bin/doppel-linux \
    -t "doppel-onboarding-$app" examples/public/onboarding || exit 1
  docker run --rm --network none "doppel-onboarding-$app" || exit 1
done
```

The [Dockerfile](Dockerfile) fetches pinned public source and installs dependencies
at build time. Each image contains the original app in `/base` and a copy with
one change in `/branch`. No host project or database is mounted.
[check.py](check.py) runs `doppel init` offline in `/base`, adapts
the draft, and copies the same config and scripts to `/branch`. It then runs
these checks.

```sh
doppel snapshot
doppel check --code . --control=off        # exit 0
doppel check --code /branch --control=off  # exit 1
```

The script checks both scenario outcomes and the expected database or response
diff. To inspect the full report, start an image with `bash` as its command,
run `python3 /check.py`, and read `/tmp/changed.json`.

## What each check exercises

- **[Rails Store](https://github.com/excid3/store/tree/a44b1573f12e2bfee68ca67d1ce54da5b384d10d)** migrates SQLite and creates one out-of-stock product before boot. The scenario signs up for a restock notification. Both controllers redirect, but the changed controller saves `wrong@example.org` in `subscribers`. Test mode allows the form POST without a CSRF token. Puma binds only the private Unix socket, skipping the app's TCP configuration. The example disables Bootsnap and loads Bundler and Zeitwerk before the Ruby shim to avoid recursive `require` hooks.
- **[Django Local Library](https://github.com/mdn/django-locallibrary-tutorial/tree/e93dc17a6528dccec47117d01c31825062338c2a)** supports both PostgreSQL and SQLite. The generated SQLite URL points `dj-database-url` at each fork. Readiness uses the book list and the example skips the seed probe because the home page counts visits. The changed view increments visits by two. Both the rendered count and the `django_session` row change.
- **[Next.js Portfolio Starter](https://github.com/vercel/nextjs-portfolio-starter/tree/90cfee0f74c25bb3688369a0587e435f8b8f114d)** uses the generated config and probes unchanged. It has no database. The scenario checks the home page served by `next start`. Rebuilding both copies with a shared build ID makes the change from Senior to Principal Software Engineer visible without random build IDs in links.
