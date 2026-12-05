#!/usr/bin/env bash
set -euo pipefail
REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
docker build -f "$REPO_ROOT/vm/Dockerfile.tools" -t stormnight-tools "$REPO_ROOT"
docker run --rm -v "$REPO_ROOT:/src" -w /src/protos stormnight-tools \
  protoc -I . -I /usr/include --go_out=mm_pb --go_opt=paths=source_relative \
  --go-grpc_out=mm_pb --go-grpc_opt=paths=source_relative mm.proto
