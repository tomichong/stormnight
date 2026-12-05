#!/usr/bin/env bash
set -euo pipefail
REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
PROJECT="${COMPOSE_PROJECT_NAME:-stormnight}"
docker run --rm --network "${PROJECT}_devsoc-network" \
  -v "$REPO_ROOT:/src:ro" -v stormnight_test_modules:/go/pkg/mod \
  -v stormnight_test_build:/root/.cache/go-build -w /src/money-module \
  stormnight-tools go run ./cmd/bench "$@"
