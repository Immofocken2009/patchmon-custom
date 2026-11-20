#!/usr/bin/env bash
# Run every check for the custom changes in throw-away containers:
# Go tests (custom + the upstream packages the hooks touch), agent tests,
# frontend lint + build, and the hook-presence check.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$ROOT"

GO_VERSION="$(awk '/^go /{print $2}' server-source-code/go.mod)"
GO_IMAGE="golang:${GO_VERSION}-alpine"
NET="pm-custom-test-$$"; DB="pm-custom-testdb-$$"
cleanup() { docker rm -f "$DB" >/dev/null 2>&1 || true; docker network rm "$NET" >/dev/null 2>&1 || true; }
trap cleanup EXIT

echo "==> hooks"
custom/scripts/verify-hooks.sh

echo "==> updater (python)"
python3 -I custom/updater/test_updater.py

docker network create "$NET" >/dev/null
docker run -d --name "$DB" --network "$NET" -e POSTGRES_USER=t -e POSTGRES_PASSWORD=t -e POSTGRES_DB=t postgres:17-alpine >/dev/null
for _ in $(seq 1 40); do docker exec "$DB" pg_isready -U t >/dev/null 2>&1 && break; sleep 1; done
docker volume create pm-gocache >/dev/null

# The server embeds the frontend; a placeholder is enough for compiling/testing.
mkdir -p server-source-code/cmd/server/static/frontend/dist
[ -e server-source-code/cmd/server/static/frontend/dist/index.html ] || echo '<html></html>' > server-source-code/cmd/server/static/frontend/dist/index.html

echo "==> server (vet, custom + queue + server tests)"
docker run --rm --network "$NET" -v "$ROOT":/src -v pm-gocache:/go -w /src/server-source-code \
  -e GOFLAGS=-buildvcs=false -e CI=true -e "PATCHMON_TEST_DATABASE_URL=postgresql://t:t@${DB}:5432/t?sslmode=disable" \
  "$GO_IMAGE" sh -c 'test -z "$(gofmt -l internal/custompatch)" && go vet ./internal/custompatch/... ./internal/queue/... ./internal/server/... ./cmd/... && go test -count=1 ./internal/custompatch/... ./internal/queue/... ./internal/server/...'

echo "==> agent (vet, cross-compile, tests)"
docker run --rm -v "$ROOT":/src -v pm-gocache:/go -w /src/agent-source-code \
  -e GOFLAGS=-buildvcs=false -e CGO_ENABLED=0 "$GO_IMAGE" sh -c \
  'go vet ./cmd/... && GOOS=windows go build -o /dev/null ./cmd/patchmon-agent && GOOS=freebsd go build -o /dev/null ./cmd/patchmon-agent && go test -count=1 ./...'

echo "==> frontend (biome + build)"
docker run --rm -v "$ROOT":/src -w /src -e NODE_OPTIONS=--max-old-space-size=1500 node:22-alpine sh -c \
  'npm ci --workspace=frontend --include=dev --include-workspace-root --no-audit --no-fund --loglevel=error && npx biome check frontend/src && npm run build --workspace=frontend'

echo
echo "ALL CHECKS PASSED"
