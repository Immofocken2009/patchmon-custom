# Updating to a new upstream release

Short way: Settings > Server Version > "Apply update, build and deploy" (see README, "One-click update").
The manual steps below are for rebase conflicts and as a fallback.

1. `custom/scripts/check-upstream.sh` (or let the scheduled workflow do it).
   It rebases the patch series onto the newest upstream tag in a throw-away
   worktree, runs `custom/scripts/test.sh` and leaves branch `custom/<tag>` locally.
   - exit 2: rebase conflict, resolve by hand (usually one of the hook lines).
   - exit 3: checks failed.
2. `git switch custom/<tag>` and build: `custom/scripts/build.sh --custom-build 1 --image ghcr.io/<you>/patchmon-server`
   (add `--push`). CI does the same when you push a tag `custom-<upstream version>-<build>`, e.g. `git tag custom-2.1.9-1 && git push origin custom-2.1.9-1`; the image lands in `ghcr.io/<you>/patchmon-server:<upstream>-custom.<build>`.
3. On the server:
   ```bash
   cd /opt/patchmon
   docker compose exec -T database pg_dump -U "$POSTGRES_USER" "$POSTGRES_DB" > backup-$(date +%F).sql
   # set PATCHMON_SERVER_IMAGE to the new tag in .env, then:
   docker compose pull server && docker compose up -d
   ```
4. Agents follow automatically (auto-update) because the new agent version
   (`<next patch>-custom.1`) outranks what the hosts run.

## Rules

- **Never run a custom image built on an OLDER upstream base than the newest official image that has ever run against this database.** golang-migrate refuses to start when the database is ahead of the binary. `check-upstream.sh` refuses to go backwards for the same reason. Always back up before switching images.
- Switching back to the official image is safe (the stock server ignores the `custom_pm_*` tables). Hosts keep their custom agent until the next upstream release replaces it; it behaves like a stock agent when the server never sends the command field.
- Roll out a new custom agent first on one unimportant host ("Update Now"), with global auto-update off, then enable auto-update again.
