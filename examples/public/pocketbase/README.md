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
