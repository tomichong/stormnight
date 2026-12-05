#!/usr/bin/env bash
set -euo pipefail
REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
PROJECT="${COMPOSE_PROJECT_NAME:?Select an isolated test/verify Compose project}"
case "$PROJECT" in *test*|*verify*) ;; *) echo 'Use an isolated project with test or verify in its name.' >&2; exit 1 ;; esac
COMPOSE_FILE="$REPO_ROOT/.devcontainer/money-module-docker-compose.yml"
EVIDENCE="$(mktemp -d "${TMPDIR:-/tmp}/stormnight-outage.XXXXXX")"
compose() { docker compose -p "$PROJECT" -f "$COMPOSE_FILE" "$@"; }
restore() {
  compose up -d warchest-postgres-mm warchest-tigerbeetle banking money_module
  # Compose --wait can fail immediately on a stale unhealthy state while Docker's
  # restart backoff is still in progress after a database outage. Wait for actual
  # public readiness instead; do not restart away the condition being tested.
  for ((attempt=0; attempt<90; attempt++)); do
    if compose exec -T money_module /app/bin/healthcheck localhost:6767 >/dev/null 2>&1; then
      return 0
    fi
    sleep 2
  done
  echo 'Public readiness did not recover within 180 seconds.' >&2
  return 1
}
trap restore EXIT
run_phase() {
  docker run --rm --security-opt seccomp=unconfined --network "${PROJECT}_devsoc-network" \
    --env-file "$REPO_ROOT/.devcontainer/migrate.runtime.env" \
    -e MM_INTEGRATION=1 -e "MM_OUTAGE_PHASE=$1" -e "MM_OUTAGE_DEPENDENCY=$2" \
    -v "$EVIDENCE:/evidence" -v "$REPO_ROOT:/src:ro" \
    -v stormnight_test_modules:/go/pkg/mod -v stormnight_test_build:/root/.cache/go-build \
    -w /src/money-module stormnight-tools go test -count=1 -v -timeout 120s -run '^TestDependencyOutage$' ./internal/integration
}
for dependency in warchest-tigerbeetle warchest-postgres-mm; do
  run_phase seed "$dependency"
  compose stop "$dependency"
  run_phase outage "$dependency"
  # Hold the outage beyond caller deadlines, then abruptly kill the coordinator.
  sleep 15
  if [ "$dependency" = warchest-tigerbeetle ]; then
    compose kill -s SIGKILL money_module
  fi
  restore
  run_phase verify "$dependency"
done
trap - EXIT
echo 'Dependency outages, admission bounds, and crash recovery verified.'
