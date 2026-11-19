#!/usr/bin/env bash
# Build the custom PatchMon server image (overlay on the official image).
#
# Needs only git + docker; frontend, Go and agent builds run in throw-away
# containers so the host needs no Node/Go toolchain.
#
#   custom/scripts/build.sh [--custom-build N] [--image NAME] [--push] [--skip-frontend]
#
# Version scheme (see custom/README.md):
#   server version  = upstream tag            (2.1.8)   -> keeps upstream update hints
#   agent version   = next patch + -custom.N  (2.1.9-custom.1)
#   image tag       = <upstream>-custom.N     (2.1.8-custom.1)
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$ROOT"

CUSTOM_BUILD=1
IMAGE="patchmon-server-custom"
PUSH=false
SKIP_FRONTEND=false
die() { echo "error: $*" >&2; exit 1; }

while [ $# -gt 0 ]; do
  case "$1" in
    --custom-build) CUSTOM_BUILD="${2:-}"; shift 2 ;;
    --image)        IMAGE="${2:-}"; shift 2 ;;
    --push)         PUSH=true; shift ;;
    --skip-frontend) SKIP_FRONTEND=true; shift ;;
    -h|--help)      sed -n '2,14p' "${BASH_SOURCE[0]}"; exit 0 ;;
    *) die "unknown option: $1" ;;
  esac
done

printf '%s' "$CUSTOM_BUILD" | grep -qE '^[0-9]+$' || die "--custom-build must be a number"

# Nearest official upstream tag below HEAD (vX.Y.Z only).
UP_TAG="$(git describe --tags --abbrev=0 --match 'v[0-9]*.[0-9]*.[0-9]*' --exclude '*-custom*' 2>/dev/null || true)"
[ -n "$UP_TAG" ] || die "no upstream tag found. Run: git fetch upstream --tags"
UPSTREAM_VERSION="${UP_TAG#v}"
printf '%s' "$UPSTREAM_VERSION" | grep -qE '^[0-9]+\.[0-9]+\.[0-9]+$' || die "unexpected tag $UP_TAG"

IFS=. read -r MAJ MIN PAT <<<"$UPSTREAM_VERSION"
AGENT_VERSION="${MAJ}.${MIN}.$((PAT + 1))-custom.${CUSTOM_BUILD}"
TAG="${UPSTREAM_VERSION}-custom.${CUSTOM_BUILD}"
BASE_IMAGE="ghcr.io/patchmon/patchmon-server:${UPSTREAM_VERSION}"
GO_VERSION="$(awk '/^go /{print $2}' server-source-code/go.mod)"
GO_IMAGE="golang:${GO_VERSION}-alpine"

echo "==> upstream base : ${UP_TAG}  (${BASE_IMAGE})"
echo "==> server version: ${UPSTREAM_VERSION}"
echo "==> agent version : ${AGENT_VERSION}"
echo "==> image         : ${IMAGE}:${TAG}"

rm -rf custom/.build
mkdir -p custom/.build/server custom/.build/agents

if [ "$SKIP_FRONTEND" = "false" ]; then
  echo "==> frontend"
  docker run --rm -v "$ROOT":/src -w /src -e NODE_OPTIONS=--max-old-space-size=1500 node:22-alpine sh -c \
    'npm ci --workspace=frontend --include=dev --include-workspace-root --no-audit --no-fund --loglevel=error && npm run build --workspace=frontend'
fi
[ -d frontend/dist ] || die "frontend/dist missing (do not use --skip-frontend on a clean checkout)"
rm -rf server-source-code/cmd/server/static/frontend/dist
mkdir -p server-source-code/cmd/server/static/frontend
cp -r frontend/dist server-source-code/cmd/server/static/frontend/

echo "==> agents + server (${GO_IMAGE})"
docker volume create pm-gocache >/dev/null
docker run --rm -v "$ROOT":/src -v pm-gocache:/go -w /src \
  -e GOFLAGS=-buildvcs=false -e CGO_ENABLED=0 -e AGENT_VERSION="$AGENT_VERSION" -e SERVER_VERSION="$UPSTREAM_VERSION" \
  "$GO_IMAGE" sh -c '
    set -e
    apk add --no-cache make >/dev/null
    make -C agent-source-code build-linux VERSION="$AGENT_VERSION"
    cp agent-source-code/build/patchmon-agent-linux-* custom/.build/agents/
    cd server-source-code
    for arch in amd64 arm64; do
      GOOS=linux GOARCH=$arch go build -ldflags="-s -w -X github.com/PatchMon/PatchMon/server-source-code/internal/config.DefaultVersion=${SERVER_VERSION}" \
        -o ../custom/.build/server/patchmon-server-linux-$arch ./cmd/server
    done'

echo "==> image"
docker pull "$BASE_IMAGE" >/dev/null
LABELS=(--label "org.opencontainers.image.version=${TAG}" --label "org.opencontainers.image.base.name=${BASE_IMAGE}")
[ -n "${GITHUB_REPOSITORY:-}" ] && LABELS+=(--label "org.opencontainers.image.source=https://github.com/${GITHUB_REPOSITORY}")
docker build -f custom/Dockerfile.overlay --build-arg BASE_IMAGE="$BASE_IMAGE" "${LABELS[@]}" -t "${IMAGE}:${TAG}" custom/.build

if [ "$PUSH" = "true" ]; then
  docker push "${IMAGE}:${TAG}"
fi
echo
echo "Built ${IMAGE}:${TAG}  (server ${UPSTREAM_VERSION}, agents ${AGENT_VERSION})"
