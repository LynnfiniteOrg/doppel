# Isolated runtime

On macOS and Linux, host Node, Python and Ruby apps can use private Unix sockets. On Windows, Node and Python use named pipes. Other host apps must bind `DOPPEL_APP_SOCKET` or fail with `app_requires_isolation`.

For a Ruby app that reads `PORT`, set `"env": {"PORT": "${DOPPEL_PORT}"}` in `app`. On macOS and Linux the Ruby preload redirects `TCPServer.new`, `TCPServer.open` and `Socket.tcp_server_sockets` on that port to `DOPPEL_APP_SOCKET`. This covers ordinary WEBrick and Puma listeners. Self-requests through `TCPSocket` or `Socket.tcp` to `localhost`, `127.0.0.1` or `::1` on the same port use the socket too. Other ports keep their TCP behavior. Raw `Socket#bind` and native extensions that bypass these Ruby APIs need an explicit socket binding or isolation. Ruby's automatic routing and [idle reporting](config.md#waiting-for-the-app) do not support Windows named pipes.

Apps that can only listen on TCP need the isolated runtime. Run the host CLI as a non-root user on Linux or macOS with a local Linux Docker daemon (for example, Linux Engine or Colima). The active Docker context or `DOCKER_HOST` must use a local `unix://` socket. Native Windows Docker named pipes are unsupported.

## Build from source

Build the [host CLI](../README.md#install) and image from the same checkout. From the repository root, build for the daemon's Linux architecture and verify that the image reports `dev`.

```sh
docker build -t doppel-runtime:local -f runtime/Dockerfile .
docker run --rm --pull=never --network=none doppel-runtime:local version --json
```

Add `"runtime": {"image": "doppel-runtime:local"}` to the top level of your app's `doppel.json`. Include any extra dependencies in the image or project before running. Containers start with `--pull=never --network=none`.

## Container behavior

- Store commands (`snapshot`, `fork`, `run`, `diff`, `check`, `list`, `rm`, `prune`) execute inside fresh containers with loopback only; `snapshot --record` uses an isolated bridge relay restricted to configured HTTP origins.
- Set `DOPPEL_RUNTIME_SESSION=1` (opt-in, off by default) to reuse a strictly keyed `--network=none` container for repeated non-Postgres, offline commands against the same image, mounts, user, and forwarded environment while still creating fresh forks and fresh app processes per check. Idle session containers exit automatically after about 60 seconds.
- Paths with commas/newlines fail. Project, store, `--code`, and `--base` mount writable. `--expect` mounts read-only.
- To forward host variables, add `"env": ["MY_VAR"]` inside `runtime`. The `DOPPEL_INTERNAL_*` prefix is reserved.

## Readiness contract

| Mode | Signal |
|---|---|
| `{"path":"/health","timeout":"30s"}` | Side-effect-free HTTP `< 500` (retries connection errors and `5xx`). |
| `{"tcp":true,"timeout":"30s"}` | TCP connect without sending HTTP. |
| `{"log":"APP_READY","timeout":"30s"}` | Literal stdout/stderr line after initialization and binding. |

Set exactly one mode. See [CI runners](ci-runner.md) for local container verification (`DOPPEL_REQUIRE_CONTAINER=1`).
