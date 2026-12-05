# syntax=docker/dockerfile:1
FROM golang:1.26-bookworm AS build
WORKDIR /app
COPY protos/ ./protos/
COPY money-module/go.mod money-module/go.sum ./money-module/
WORKDIR /app/money-module
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY money-module/ .
# GOAMD64=v3 targets AVX2-era x86-64 (the Standard_F2als_v6 AMD EPYC supports it);
# -s -w strips debug symbols for smaller binaries and faster container start.
ENV CGO_ENABLED=1 GOAMD64=v3
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    go build -trimpath -ldflags="-s -w" -o /out/ . ./cmd/banking ./cmd/migrate ./cmd/healthcheck
FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates && rm -rf /var/lib/apt/lists/*
COPY --from=build /out/ /app/bin/
USER 65532:65532
EXPOSE 6767
CMD ["/app/bin/money-module"]
