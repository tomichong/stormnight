#!/usr/bin/env bash
set -euo pipefail
REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
PROJECT="${COMPOSE_PROJECT_NAME:-stormnight}"
EVIDENCE="$(mktemp -d "${TMPDIR:-/tmp}/stormnight-persistence.XXXXXX")"
run_phase() {
  docker run --rm --security-opt seccomp=unconfined --network "${PROJECT}_devsoc-network" \
    --env-file "$REPO_ROOT/.devcontainer/migrate.runtime.env" \
    --env-file "$REPO_ROOT/.devcontainer/banking.runtime.env" \
    -e MM_INTEGRATION=1 -e "MM_PERSIST_PHASE=$1" -v "$EVIDENCE:/evidence" -v "$REPO_ROOT:/src" \
    -v stormnight_test_modules:/go/pkg/mod -v stormnight_test_build:/root/.cache/go-build \
    -w /src/money-module stormnight-tools go test -count=1 -v -run TestPersistenceAndRecovery ./internal/integration
}
run_phase seed
docker compose -p "$PROJECT" -f "$REPO_ROOT/.devcontainer/money-module-docker-compose.yml" down
docker compose -p "$PROJECT" -f "$REPO_ROOT/.devcontainer/money-module-docker-compose.yml" up -d --wait --wait-timeout 180
run_phase verify
echo 'Persistence and recovery verified. Non-sensitive fixture IDs saved in:' "$EVIDENCE"
