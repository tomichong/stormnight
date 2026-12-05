# syntax=docker/dockerfile:1
FROM golang:1.26-bookworm AS build
WORKDIR /app
COPY protos/ ./protos/
COPY money-module/go.mod money-module/go.sum ./money-module/
WORKDIR /app/money-module
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY money-module/ .
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=1 go build -trimpath -o /out/money-module . && \
    CGO_ENABLED=1 go build -trimpath -o /out/banking ./cmd/banking && \
    CGO_ENABLED=1 go build -trimpath -o /out/migrate ./cmd/migrate && \
    CGO_ENABLED=1 go build -trimpath -o /out/healthcheck ./cmd/healthcheck
FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates && rm -rf /var/lib/apt/lists/*
COPY --from=build /out/ /app/bin/
USER 65532:65532
EXPOSE 6767
CMD ["/app/bin/money-module"]
