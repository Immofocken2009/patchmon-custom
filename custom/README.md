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
