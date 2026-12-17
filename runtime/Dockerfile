# Build explicitly before running doppel. Runtime commands use --pull=never and --network=none.
FROM --platform=$BUILDPLATFORM golang:1.26.5-bookworm AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
ARG VERSION=dev
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -ldflags "-X github.com/LynnfiniteOrg/doppel/internal/cli.Version=${VERSION}" -o /doppel ./cmd/doppel

FROM node:22-bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends \
    python3 postgresql gcc libc6-dev gosu passwd ca-certificates \
    && rm -rf /var/lib/apt/lists/*
COPY --from=build /doppel /usr/local/bin/doppel
COPY --chmod=0755 runtime/entrypoint.sh /usr/local/bin/doppel-entrypoint
ENTRYPOINT ["/usr/local/bin/doppel-entrypoint"]
