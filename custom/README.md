# PatchMon custom extension

Two features on top of upstream [PatchMon](https://github.com/PatchMon/PatchMon),
built so that official updates keep working:

1. **Bulk patch**: select several hosts on the Hosts page, *Patch selected*.
2. **Per-host root command**: on the Host detail page, a command that runs as
   **root** after that host's **next** patch run (one-shot, optionally persistent).
   In the bulk dialog every host gets its own command field.

3. **Reboot host**: a "Reboot host" button on the Host detail page. Type-the-name
   confirmation, Proxmox warning, audit log. The server refuses when the agent is
   too old or offline, or a patch run is active; the agent re-checks all of that
   itself, waits 5 seconds and then restarts the host.

## Agent builds

| Agent version | Adds |
|---|---|
| `2.1.9-custom.1` | post-patch command (`x_custom_command`) |
| `2.1.9-custom.2` | `reboot_host` message |

The server only offers a feature when the host's agent build supports it.

## How it stays upstream-compatible

| Concern | Approach |
|---|---|
| Code | New files only (`custompatch/`, `components/custom/`, `custom_command*.go`) plus a handful of one-line hooks marked `CUSTOM-PATCH hook` (see `hooks.txt`). |
| Database | **No migration, no sqlc.** Two `custom_pm_*` tables are created lazily with `CREATE TABLE IF NOT EXISTS`, without foreign keys. The stock server ignores them. `sql/drop.sql` removes them. |
| Image | Thin overlay (`Dockerfile.overlay`) on the **official** image: only the server binary and Linux agents are replaced. |
| Compose | Upstream `docker-compose.yml` is never edited. `deploy/compose.custom.yml` only swaps the image; remove one variable to go back to the official image. |
| Versions | Server keeps the upstream version (`2.1.8`). Agents are `<next patch>-custom.N` (`2.1.9-custom.1`): above stock 2.1.8 (so hosts update), below stock 2.1.9 (so upstream wins again). Tested in `versionorder_test.go`. |
| Old agents | A stock agent silently drops the new message field. The server therefore only sends/consumes a command for agents whose version contains `-custom.N`; otherwise the run records `skipped_agent_unsupported`, the command stays pending and the UI shows a red banner. The agent also prints `[custom-command] result exit=<n>` so the UI can tell "executed" from "dropped". |

## Layout

- `scripts/build.sh` build agents + server + overlay image (needs only git + docker)
- `scripts/test.sh` all checks in throw-away containers
- `scripts/check-upstream.sh` does the patch series still apply/build/pass on the newest upstream release?
- `scripts/verify-hooks.sh` guards against a rebase silently dropping a hook
- `UPGRADE.md` the update procedure

## Security model

A stored command is **root on the host**. Setting one requires
`can_manage_patching` **and** `can_manage_settings` (the same applies to rebooting a host); every set/clear/claim/skip/reboot is
written to the audit log with the command's SHA-256. The command text is never
echoed into the run output (only its hash). There is deliberately no per-host
opt-in file: anyone who controls PatchMon or its database gets root on every host
that runs a `-custom` agent.

## One-click update (Settings > Server Version)

After an official PatchMon release, one button applies it to the custom build:
rebase the patch series, let the GitHub Action test and build the image, back up
the database, deploy, wait until the server is healthy (and switch back if it
never is). The button does nothing else and takes no input.

How it is wired: the work is done by a small service on the Docker host
(`custom/updater/updater.py`, systemd unit `patchmon-updater`), never by the
PatchMon container, so PatchMon itself gets neither Docker access nor a GitHub
token. PatchMon only relays two calls (`status`, `run`) with a shared secret.
The service listens only on the gateway address of the compose network.

Install once on the host (needs python3, git, docker and `gh auth login` for root,
the GitHub token must be able to push to the repo and read packages):

```bash
sudo custom/updater/install.sh /opt/patchmon
cp custom/deploy/compose.custom.yml /opt/patchmon/compose.custom.yml
cd /opt/patchmon && docker compose up -d server
```

What the button does next, decided by the service:

- newer upstream release: `full` (rebase onto it, push `custom/vX.Y.Z` and tag
  `custom-X.Y.Z-1`, wait for the build, deploy `X.Y.Z-custom.1`)
- newer custom image of the same release: `deploy` only
- rebase conflict: nothing is pushed, the UI shows the conflicting files, resolve
  by hand as described in UPGRADE.md
- it never goes to an older upstream base than the running one

Status and progress are shown on the same page; the job state survives a restart
of the service (`/var/lib/patchmon-updater/state.json`).
