// Package custompatch implements the custom "bulk patch / per-host root command"
// extension on top of upstream PatchMon.
//
// Design rules (upstream compatibility):
//   - No golang-migrate migration and no sqlc: tables are created lazily with
//     CREATE TABLE IF NOT EXISTS and carry the "custom_pm_" prefix.
//   - No foreign keys to upstream tables, so a future upstream migration that
//     recreates hosts/patch_runs can never be blocked by this extension.
//   - A stock server simply ignores the tables.
package custompatch

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/PatchMon/PatchMon/server-source-code/internal/database"
)

const (
	tableHostCmd = "custom_pm_host_patch_cmd"
	tableRunCmd  = "custom_pm_run_patch_cmd"

	tableAutoGroup = "custom_pm_autopatch_group"
	tableAutoLog   = "custom_pm_autopatch_log"
)

var schemaStatements = []string{
	`CREATE TABLE IF NOT EXISTS ` + tableHostCmd + ` (
		host_id    TEXT PRIMARY KEY,
		command    TEXT NOT NULL,
		persistent BOOLEAN NOT NULL DEFAULT FALSE,
		timeout_s  INTEGER NOT NULL DEFAULT 600,
		set_by     TEXT,
		created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
		updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
	)`,
	`CREATE TABLE IF NOT EXISTS ` + tableRunCmd + ` (
		patch_run_id TEXT PRIMARY KEY,
		host_id      TEXT NOT NULL,
		command      TEXT NOT NULL,
		timeout_s    INTEGER NOT NULL DEFAULT 600,
		status       TEXT NOT NULL,
		set_by       TEXT,
		claimed_at   TIMESTAMPTZ NOT NULL DEFAULT now()
	)`,
	`CREATE INDEX IF NOT EXISTS ` + tableRunCmd + `_host_idx ON ` + tableRunCmd + ` (host_id)`,
	`CREATE TABLE IF NOT EXISTS ` + tableAutoGroup + ` (
		group_id     TEXT PRIMARY KEY,
		enabled      BOOLEAN NOT NULL DEFAULT FALSE,
		cooldown_min INTEGER NOT NULL DEFAULT 30,
		exclude_pve  BOOLEAN NOT NULL DEFAULT TRUE,
		set_by       TEXT,
		created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
		updated_at   TIMESTAMPTZ NOT NULL DEFAULT now()
	)`,
	`CREATE TABLE IF NOT EXISTS ` + tableAutoLog + ` (
		id          BIGSERIAL PRIMARY KEY,
		host_id     TEXT NOT NULL,
		group_id    TEXT NOT NULL,
		run_id      TEXT NOT NULL,
		fingerprint TEXT NOT NULL,
		pending     INTEGER NOT NULL DEFAULT 0,
		created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
	)`,
	`CREATE INDEX IF NOT EXISTS ` + tableAutoLog + `_host_idx ON ` + tableAutoLog + ` (host_id, created_at DESC)`,
}

var (
	defaultDB  atomic.Pointer[database.DB]
	ensureMu   sync.Mutex
	ensuredFor = map[*database.DB]struct{}{}
)

// SetDefaultDB registers the process-wide database used when the request or task
// context carries none (single-tenant self-hosted mode). Called once from main.
func SetDefaultDB(db *database.DB) { defaultDB.Store(db) }

// dbFromContext returns the per-context DB if present, otherwise the default.
func dbFromContext(ctxDB *database.DB) *database.DB {
	if ctxDB != nil {
		return ctxDB
	}
	return defaultDB.Load()
}

// EnsureSchema creates the extension tables once per database handle.
func EnsureSchema(ctx context.Context, db *database.DB) error {
	ensureMu.Lock()
	defer ensureMu.Unlock()
	if _, ok := ensuredFor[db]; ok {
		return nil
	}
	for _, stmt := range schemaStatements {
		if _, err := db.Exec(ctx, stmt); err != nil {
			return err
		}
	}
	ensuredFor[db] = struct{}{}
	return nil
}
