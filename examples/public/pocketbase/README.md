# PocketBase under doppel

[PocketBase](https://pocketbase.io) v0.40.6 (Go, SQLite), unchanged. This directory holds what
doppel needs: `doppel.json`, a seed that builds collections and data through PocketBase's API, and a
scenario.

```sh
# a code directory: the Linux release binary for your Docker daemon's architecture plus these files
curl -LO https://github.com/pocketbase/pocketbase/releases/download/v0.40.6/pocketbase_0.40.6_linux_arm64.zip
unzip pocketbase_0.40.6_linux_arm64.zip pocketbase
mkdir -p pb_hooks pb_migrations
docker build -t doppel-runtime:local -f ../../../runtime/Dockerfile ../../..
doppel snapshot && doppel fork base a && doppel fork base b
doppel run a && doppel run b
doppel diff a b
```

PocketBase listens only on TCP, so it runs in the [isolated runtime](../../../docs/runtime.md). It
makes its own random ids, salts, tokens and timestamps; the kernel shim fixes them, so the same code
gives an empty diff without a control fork. App code lives in `pb_hooks` (JavaScript hooks) and
`pb_migrations`.

[scenario.json](scenario.json) runs all eight requests through the live app
proxy. Each run signs up a user, signs in, lists posts, creates a post and a
comment, edits and reads the post, then deletes the comment. The replay binds
IDs and the token from that run's responses. It checks each status and requires
JSON for every response except the final HTTP 204. The original
[Node client](scenario.mjs) is available for comparison. This scenario sends one
request at a time. The example sets `GOMAXPROCS=1` on each PocketBase process to
limit CPU contention while both forks run in parallel. Remove that setting when
testing concurrent request handling.

## Repeated checks in one isolated runtime

The host CLI normally starts a fresh container for each check. For a faster
feedback loop, open a shell from the prepared PocketBase directory using the
image built above. It mounts the app read-only, keeps an ephemeral store in
memory and runs without external networking.

```sh
docker run -it --rm --pull=never --network=none --init \
  --workdir /app --user 1000:1000 --env HOME=/tmp --env DOPPEL_INTERNAL_CONTAINER=1 \
  --mount "type=bind,source=$PWD,target=/app,readonly" \
  --tmpfs /store:rw,exec,uid=1000,gid=1000,mode=700 \
  --entrypoint /bin/sh doppel-runtime:local
```

Inside that shell, build a snapshot and check that two copies of the same code
agree. Each check starts a new CLI process, creates fresh forks and boots both
app processes. Exiting the shell removes the container and its store.

```sh
doppel snapshot --store /store
doppel check --store /store --code . --control=off
```

To compare edits against the original, also mount a separate checkout at
`/changed` read-only when starting the container. Repeat the check with
`--code /changed` after each edit to that checkout.
