#!/usr/bin/env bash
set -euo pipefail
REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
PROJECT="${COMPOSE_PROJECT_NAME:-stormnight}"
docker run --rm --security-opt seccomp=unconfined --network "${PROJECT}_devsoc-network" \
  --env-file "$REPO_ROOT/.devcontainer/migrate.runtime.env" \
  --env-file "$REPO_ROOT/.devcontainer/banking.runtime.env" \
  -e MM_INTEGRATION=1 -v "$REPO_ROOT:/src" \
  -v stormnight_test_modules:/go/pkg/mod -v stormnight_test_build:/root/.cache/go-build \
  -w /src/money-module stormnight-tools go test -count=1 -v ./internal/integration "$@"
