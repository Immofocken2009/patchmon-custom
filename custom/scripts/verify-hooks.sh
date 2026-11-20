#!/usr/bin/env bash
# Verifies that every CUSTOM-PATCH hook is still present after a rebase and
# that the files the extension owns exist. A rebase that "applied cleanly" but
# silently lost a hook would otherwise only show up in production.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$ROOT"

fail=0
while read -r count file; do
  [ -z "${count:-}" ] && continue
  case "$count" in \#*) continue ;; esac
  got="$(grep -c 'CUSTOM-PATCH hook' "$file" 2>/dev/null || true)"
  if [ "${got:-0}" -ne "$count" ]; then
    echo "HOOK MISMATCH $file: expected $count, found ${got:-0}" >&2
    fail=1
  fi
done < custom/hooks.txt

for f in \
  server-source-code/internal/custompatch/dispatch.go \
  server-source-code/internal/custompatch/routes/routes.go \
  server-source-code/internal/custompatch/autopatch/runner.go \
  server-source-code/internal/custompatch/routes/updater_routes.go \
  frontend/src/components/custom/CustomUpdaterPanel.jsx \
  custom/updater/updater.py \
  frontend/src/components/custom/AutoPatchGroupsPanel.jsx \
  agent-source-code/cmd/patchmon-agent/commands/custom_command.go \
  frontend/src/components/custom/BulkPatchLauncher.jsx \
  frontend/src/components/custom/CustomPatchCommandPanel.jsx \
  frontend/src/components/custom/RunCustomCommandInfo.jsx; do
  [ -f "$f" ] || { echo "MISSING $f" >&2; fail=1; }
done

[ "$fail" -eq 0 ] && echo "hooks OK" || exit 1
