#!/usr/bin/env bash
# Does the custom patch series still apply, build and pass on the newest
# upstream release? Never touches your branch or pushes anything: it works in a
# throw-away git worktree and leaves a local branch custom/<newtag> on success.
#
#   custom/scripts/check-upstream.sh [vX.Y.Z]     # default: newest upstream tag
#
# Exit codes: 0 ok / already current, 2 rebase conflict, 3 checks failed.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$ROOT"

git remote get-url upstream >/dev/null 2>&1 || git remote add upstream https://github.com/PatchMon/PatchMon.git
git fetch --quiet upstream --tags

OLD="$(git describe --tags --abbrev=0 --match 'v[0-9]*.[0-9]*.[0-9]*' HEAD)"
NEW="${1:-$(git tag --list 'v[0-9]*.[0-9]*.[0-9]*' --sort=-v:refname | grep -vE -- '-' | head -1)}"
echo "current base: $OLD   newest upstream: $NEW"
if [ "$OLD" = "$NEW" ]; then echo "already on the newest release"; exit 0; fi

# A custom image built on an OLDER base than the newest official image that ever
# ran against the database is refused by golang-migrate. Never go backwards.
if [ "$(printf '%s\n%s\n' "${OLD#v}" "${NEW#v}" | sort -V | tail -1)" != "${NEW#v}" ]; then
  echo "refusing: $NEW is older than the current base $OLD" >&2; exit 3
fi

WT="$(mktemp -d)"; BR="custom/$NEW"
cleanup() { git worktree remove --force "$WT" >/dev/null 2>&1 || true; }
trap cleanup EXIT

git worktree add -q -b "$BR" "$WT" HEAD
cd "$WT"
if ! git rebase --onto "$NEW" "$OLD" >/tmp/rebase.log 2>&1; then
  echo "REBASE CONFLICT onto $NEW:" >&2
  git diff --name-only --diff-filter=U >&2 || true
  git rebase --abort >/dev/null 2>&1 || true
  cd "$ROOT"; git worktree remove --force "$WT" >/dev/null 2>&1 || true; git branch -D "$BR" >/dev/null 2>&1 || true
  exit 2
fi

if ! custom/scripts/test.sh; then
  echo "CHECKS FAILED on $NEW (branch $BR kept for inspection)" >&2
  trap - EXIT; cd "$ROOT"; git worktree remove --force "$WT" >/dev/null 2>&1 || true
  exit 3
fi
cd "$ROOT"
echo "OK: custom changes apply to $NEW. Branch $BR created locally."
echo "Next: git switch $BR && custom/scripts/build.sh --custom-build 1"
