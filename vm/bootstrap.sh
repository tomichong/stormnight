#!/usr/bin/env bash
set -euo pipefail
REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
COMPOSE_FILE="${REPO_ROOT}/.devcontainer/money-module-docker-compose.yml"
command -v docker >/dev/null
command -v python3 >/dev/null
docker compose version >/dev/null
EXISTING_VOLUME="$(docker volume ls -q --filter "label=com.docker.compose.project=${COMPOSE_PROJECT_NAME:-stormnight}" --filter label=com.docker.compose.volume=postgres_mm_data)"
if [ -n "$EXISTING_VOLUME" ]; then export MM_EXISTING_VOLUME=1; else export MM_EXISTING_VOLUME=0; fi
python3 "${REPO_ROOT}/vm/prepare_secrets.py"
echo '[1/4] Building application and starting databases'
docker build -f "${REPO_ROOT}/money-module/Dockerfile" -t money-module "${REPO_ROOT}"
docker compose -f "$COMPOSE_FILE" up -d --build --wait warchest-postgres-mm warchest-tigerbeetle
echo '[2/4] Applying canonical migrations and runtime permissions'
docker compose -f "$COMPOSE_FILE" run --rm --no-deps migrate
echo '[3/4] Starting banking and Money Module'
docker compose -f "$COMPOSE_FILE" up -d --wait --wait-timeout 180 banking money_module
echo '[4/4] Checking public gRPC readiness'
docker compose -f "$COMPOSE_FILE" exec -T money_module /app/bin/healthcheck localhost:6767
echo 'Money Module is ready on port 6767; runtime secrets are persisted outside Git.'
