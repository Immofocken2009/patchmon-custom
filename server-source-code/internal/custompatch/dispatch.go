package custompatch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"

	hostctx "github.com/PatchMon/PatchMon/server-source-code/internal/context"
	"github.com/PatchMon/PatchMon/server-source-code/internal/database"
	"github.com/PatchMon/PatchMon/server-source-code/internal/store"
	"github.com/jackc/pgx/v5"
)

// Audit events written by this extension.
const (
	EventSet     = "custom_patch_command.set"
	EventCleared = "custom_patch_command.cleared"
	EventClaimed = "custom_patch_command.claimed"
	EventSkipped = "custom_patch_command.skipped"
	EventRearmed = "custom_patch_command.rearmed"
	EventReboot  = "custom_host.reboot_requested"
)

// MessageField is the run_patch websocket field carrying the command. A stock
// agent drops unknown fields, so adding it is harmless for old agents.
const (
	MessageField    = "x_custom_command"
	MessageFieldDry = "x_custom_command_dry"
)

// DispatchParams identifies the run being dispatched.
type DispatchParams struct {
	HostID  string
	RunID   string
	DryRun  bool
	Windows bool
}

// SHA256Hex returns the hex SHA-256 of a command text (used in audit/output; the
// text itself never goes to the run output).
func SHA256Hex(cmd string) string {
	sum := sha256.Sum256([]byte(cmd))
	return hex.EncodeToString(sum[:])
}

// DecorateRunPatch adds the host's pending custom command to the run_patch
// message. It NEVER fails patching: on any error it logs and leaves msg as is.
//
//   - binds the command to the run at dispatch time (manual, bulk, scheduled and
//     approved runs all pass through here) and is idempotent per run id;
//   - one-shot commands are consumed in the same transaction that binds them;
//   - dry runs, Windows hosts and agents that cannot run the command never consume it.
func DecorateRunPatch(ctx context.Context, msg map[string]interface{}, p DispatchParams, log *slog.Logger) {
	if err := decorate(ctx, msg, p, log); err != nil && log != nil {
		log.Warn("custompatch: could not decorate run_patch, dispatching without custom command",
			"patch_run_id", p.RunID, "host_id", p.HostID, "error", err)
	}
}

func decorate(ctx context.Context, msg map[string]interface{}, p DispatchParams, log *slog.Logger) error {
	db := dbFromContext(hostctx.DBFromContext(ctx))
	if db == nil || p.HostID == "" || p.RunID == "" {
		return nil
	}
	if err := EnsureSchema(ctx, db); err != nil {
		return err
	}

	existing, err := GetRunCmd(ctx, db, p.RunID)
	if err != nil {
		return err
	}
	// Re-dispatch of a run that already claimed its command (agent was offline
	// when the first dispatch failed): resend the very same command.
	if existing != nil && existing.Status == StatusClaimed {
		attach(msg, existing.Command, existing.TimeoutSec)
		return nil
	}

	pending, err := GetHostCmd(ctx, db, p.HostID)
	if err != nil {
		return err
	}
	if pending == nil {
		return nil
	}
	if p.Windows {
		return nil // out of scope: Windows hosts are never given a command
	}
	if p.DryRun {
		msg[MessageFieldDry] = true
		return nil
	}

	host, err := GetHostInfo(ctx, db, p.HostID)
	if err != nil {
		return err
	}
	if host == nil || !IsCapableAgentVersion(host.AgentVersion) {
		return recordSkipped(ctx, db, pending, p, log)
	}

	run, err := claim(ctx, db, p)
	if err != nil {
		return err
	}
	if run == nil {
		return nil
	}
	attach(msg, run.Command, run.TimeoutSec)
	audit(ctx, db, log, run.SetBy, EventClaimed, p, run.Command, nil)
	return nil
}

func attach(msg map[string]interface{}, command string, timeoutSec int) {
	msg[MessageField] = map[string]interface{}{
		"cmd":       command,
		"timeout_s": NormalizeTimeout(timeoutSec),
		"phase":     "post",
	}
}

// claim binds the host's pending command to the run in one transaction and
// removes it unless it is persistent.
func claim(ctx context.Context, db *database.DB, p DispatchParams) (*RunCmd, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var (
		command    string
		timeoutSec int
		persistent bool
		setBy      *string
	)
	err = tx.QueryRow(ctx,
		`SELECT command, timeout_s, persistent, set_by FROM `+tableHostCmd+` WHERE host_id = $1 FOR UPDATE`,
		p.HostID).Scan(&command, &timeoutSec, &persistent, &setBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO `+tableRunCmd+` (patch_run_id, host_id, command, timeout_s, status, set_by)
		 VALUES ($1, $2, $3, $4, $5, $6)
		 ON CONFLICT (patch_run_id) DO UPDATE SET command = EXCLUDED.command, timeout_s = EXCLUDED.timeout_s,
		   status = EXCLUDED.status, set_by = EXCLUDED.set_by, claimed_at = now()`,
		p.RunID, p.HostID, command, timeoutSec, StatusClaimed, setBy); err != nil {
		return nil, err
	}
	if !persistent {
		if _, err := tx.Exec(ctx, `DELETE FROM `+tableHostCmd+` WHERE host_id = $1`, p.HostID); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	rc := &RunCmd{PatchRunID: p.RunID, HostID: p.HostID, Command: command, TimeoutSec: timeoutSec, Status: StatusClaimed}
	if setBy != nil {
		rc.SetBy = *setBy
	}
	return rc, nil
}

// recordSkipped notes that the run could not carry the command. The pending
// command stays in place for the next run.
func recordSkipped(ctx context.Context, db *database.DB, pending *HostCmd, p DispatchParams, log *slog.Logger) error {
	var by *string
	if pending.SetBy != "" {
		by = &pending.SetBy
	}
	n, err := db.Exec(ctx,
		`INSERT INTO `+tableRunCmd+` (patch_run_id, host_id, command, timeout_s, status, set_by)
		 VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT (patch_run_id) DO NOTHING`,
		p.RunID, p.HostID, pending.Command, pending.TimeoutSec, StatusSkippedUnsupported, by)
	if err != nil {
		return err
	}
	if n > 0 {
		audit(ctx, db, log, pending.SetBy, EventSkipped, p, pending.Command, map[string]any{"reason": "agent_unsupported"})
	}
	return nil
}

func audit(ctx context.Context, db *database.DB, log *slog.Logger, actor, event string, p DispatchParams, command string, extra map[string]any) {
	meta := map[string]any{
		"host_id":      p.HostID,
		"patch_run_id": p.RunID,
		"sha256":       SHA256Hex(command),
	}
	for k, v := range extra {
		meta[k] = v
	}
	err := store.NewAuditLogsStore(db).Record(ctx, store.AuditEntry{
		Event:       event,
		ActorUserID: actor,
		Success:     true,
		Metadata:    meta,
	})
	if err != nil && log != nil {
		log.Warn("custompatch: audit log write failed", "event", event, "error", err)
	}
}
