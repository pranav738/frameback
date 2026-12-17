# These release images/binary URLs could not be fetched in this environment.
# Build the pinned upstream releases; keep storage tooling out of our Go module.
FROM golang:1.24.2-bookworm AS build
ADD https://github.com/minio/minio/archive/refs/tags/RELEASE.2025-04-22T22-12-26Z.tar.gz /tmp/minio.tar.gz
ADD https://github.com/minio/mc/archive/refs/tags/RELEASE.2025-04-16T18-13-26Z.tar.gz /tmp/mc.tar.gz
RUN mkdir /src && tar -xzf /tmp/minio.tar.gz -C /src && tar -xzf /tmp/mc.tar.gz -C /src
WORKDIR /src/minio-RELEASE.2025-04-22T22-12-26Z
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build CGO_ENABLED=0 GOMAXPROCS=2 go build -p 2 -o /out/minio .
WORKDIR /src/mc-RELEASE.2025-04-16T18-13-26Z
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build CGO_ENABLED=0 GOMAXPROCS=2 go build -p 2 -o /out/mc .

FROM debian:bookworm-slim AS runtime
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl && rm -rf /var/lib/apt/lists/*

FROM runtime AS server
COPY --from=build /out/minio /usr/local/bin/minio
ENTRYPOINT ["minio"]

FROM runtime AS client
COPY --from=build /out/mc /usr/local/bin/mc
ENTRYPOINT ["mc"]
