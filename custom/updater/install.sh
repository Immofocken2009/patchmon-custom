#!/usr/bin/env bash
# Installs the one-click update service on the Docker host (not in a container).
#
#   sudo custom/updater/install.sh [/opt/patchmon]
#
# What it does:
#   - copies updater.py to /opt/patchmon-updater and installs a systemd unit
#   - creates a random token in /etc/patchmon-updater.env (0600)
#   - binds the service to the gateway of the PatchMon compose network only
#   - writes CUSTOM_UPDATER_URL / CUSTOM_UPDATER_TOKEN into PatchMon's .env
# It needs: python3, git, docker, and an authenticated `gh` for root
# (gh auth login; the token must be allowed to push to the repo and read packages).
set -euo pipefail

COMPOSE_DIR="${1:-/opt/patchmon}"
SRC="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
INSTALL_DIR=/opt/patchmon-updater
ENV_FILE=/etc/patchmon-updater.env
PORT=8765

[ "$(id -u)" -eq 0 ] || { echo "run as root" >&2; exit 1; }
for c in python3 git docker gh; do command -v "$c" >/dev/null || { echo "missing: $c" >&2; exit 1; }; done
gh auth status >/dev/null 2>&1 || { echo "gh is not logged in for root (gh auth login)" >&2; exit 1; }
[ -f "$COMPOSE_DIR/.env" ] || { echo "no $COMPOSE_DIR/.env" >&2; exit 1; }

CFG_JSON="$(cd "$COMPOSE_DIR" && docker compose config --format json)"
PROJECT="$(printf '%s' "$CFG_JSON" | python3 -c 'import json,sys; print(json.load(sys.stdin)["name"])')"
NET="$(printf '%s' "$CFG_JSON" | python3 -c 'import json,sys; n=json.load(sys.stdin)["services"]["server"].get("networks") or {}; print(next(iter(n), ""))')"
[ -n "$NET" ] || { echo "the server service has no named network" >&2; exit 1; }
FULLNET="${PROJECT}_${NET}"
GW="$(docker network inspect "$FULLNET" --format '{{range .IPAM.Config}}{{.Gateway}}{{end}}')"
[ -n "$GW" ] || { echo "cannot find the gateway of docker network $FULLNET" >&2; exit 1; }
echo "compose network $FULLNET, gateway $GW"

mkdir -p "$INSTALL_DIR" /var/lib/patchmon-updater
install -m 0755 "$SRC/updater.py" "$INSTALL_DIR/updater.py"

if [ ! -f "$ENV_FILE" ]; then
  TOKEN="$(python3 -c 'import secrets; print(secrets.token_hex(32))')"
  umask 077
  cat >"$ENV_FILE" <<EOF
UPD_TOKEN=$TOKEN
UPD_BIND=$GW
UPD_PORT=$PORT
UPD_COMPOSE_DIR=$COMPOSE_DIR
UPD_REPO_DIR=$INSTALL_DIR/repo
EOF
  umask 022
else
  # keep the token, refresh the bind address
  sed -i "s#^UPD_BIND=.*#UPD_BIND=$GW#" "$ENV_FILE"
  TOKEN="$(sed -n 's/^UPD_TOKEN=//p' "$ENV_FILE")"
fi
chmod 600 "$ENV_FILE"

set_env() { # key value
  if grep -q "^$1=" "$COMPOSE_DIR/.env"; then sed -i "s#^$1=.*#$1=$2#" "$COMPOSE_DIR/.env"; else echo "$1=$2" >>"$COMPOSE_DIR/.env"; fi
}
set_env CUSTOM_UPDATER_URL "http://$GW:$PORT"
set_env CUSTOM_UPDATER_TOKEN "$TOKEN"

install -m 0644 "$SRC/patchmon-updater.service" /etc/systemd/system/patchmon-updater.service
systemctl daemon-reload
systemctl enable --now patchmon-updater.service
sleep 1
systemctl --no-pager --lines=3 status patchmon-updater.service || true

echo
echo "Done. PatchMon needs the compose passthrough from custom/deploy/compose.custom.yml"
echo "(copy it to $COMPOSE_DIR/compose.custom.yml) and a restart:"
echo "  cd $COMPOSE_DIR && docker compose up -d server"
