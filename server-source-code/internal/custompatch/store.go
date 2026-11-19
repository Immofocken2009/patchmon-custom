package custompatch

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/PatchMon/PatchMon/server-source-code/internal/database"
	"github.com/jackc/pgx/v5"
)

const (
	MaxCommandBytes   = 4096
	DefaultTimeoutSec = 600
	MinTimeoutSec     = 60
	MaxTimeoutSec     = 1800

	StatusClaimed            = "claimed"
	StatusSkippedUnsupported = "skipped_agent_unsupported"
)

// HostCmd is the pending command of one host.
type HostCmd struct {
	HostID     string    `json:"host_id"`
	Command    string    `json:"command"`
	Persistent bool      `json:"persistent"`
	TimeoutSec int       `json:"timeout_s"`
	SetBy      string    `json:"set_by,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// RunCmd is the command bound to one patch run.
type RunCmd struct {
	PatchRunID string    `json:"patch_run_id"`
	HostID     string    `json:"host_id"`
	Command    string    `json:"command"`
	TimeoutSec int       `json:"timeout_s"`
	Status     string    `json:"status"`
	SetBy      string    `json:"set_by,omitempty"`
	ClaimedAt  time.Time `json:"claimed_at"`
}

// ValidateCommand normalises and validates a user supplied command.
func ValidateCommand(cmd string) (string, error) {
	cmd = strings.ReplaceAll(cmd, "\r\n", "\n")
	cmd = strings.ReplaceAll(cmd, "\r", "\n")
	if strings.TrimSpace(cmd) == "" {
		return "", errors.New("command must not be empty")
	}
	if len(cmd) > MaxCommandBytes {
		return "", fmt.Errorf("command is too long (max %d bytes)", MaxCommandBytes)
	}
	if !utf8.ValidString(cmd) {
		return "", errors.New("command must be valid UTF-8")
	}
	if strings.ContainsRune(cmd, 0) {
		return "", errors.New("command must not contain NUL characters")
	}
	return cmd, nil
}

// NormalizeTimeout clamps a timeout to the allowed range (0 = default).
func NormalizeTimeout(s int) int {
	if s <= 0 {
		return DefaultTimeoutSec
	}
	if s < MinTimeoutSec {
		return MinTimeoutSec
	}
	if s > MaxTimeoutSec {
		return MaxTimeoutSec
	}
	return s
}

func scanHostCmd(row pgx.Row) (*HostCmd, error) {
	var c HostCmd
	var setBy *string
	err := row.Scan(&c.HostID, &c.Command, &c.Persistent, &c.TimeoutSec, &setBy, &c.CreatedAt, &c.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if setBy != nil {
		c.SetBy = *setBy
	}
	return &c, nil
}

const hostCmdCols = `host_id, command, persistent, timeout_s, set_by, created_at, updated_at`

// GetHostCmd returns the pending command of a host, or nil.
func GetHostCmd(ctx context.Context, db *database.DB, hostID string) (*HostCmd, error) {
	return scanHostCmd(db.RawQueryRow(ctx, `SELECT `+hostCmdCols+` FROM `+tableHostCmd+` WHERE host_id = $1`, hostID))
}

// UpsertHostCmd stores (replaces) the pending command of a host.
func UpsertHostCmd(ctx context.Context, db *database.DB, hostID, command string, persistent bool, timeoutSec int, setBy string) (*HostCmd, error) {
	var by *string
	if setBy != "" {
		by = &setBy
	}
	return scanHostCmd(db.RawQueryRow(ctx,
		`INSERT INTO `+tableHostCmd+` (host_id, command, persistent, timeout_s, set_by)
		 VALUES ($1, $2, $3, $4, $5)
		 ON CONFLICT (host_id) DO UPDATE SET command = EXCLUDED.command, persistent = EXCLUDED.persistent,
		   timeout_s = EXCLUDED.timeout_s, set_by = EXCLUDED.set_by, updated_at = now()
		 RETURNING `+hostCmdCols, hostID, command, persistent, NormalizeTimeout(timeoutSec), by))
}

// InsertHostCmdIfAbsent stores a command only when the host has none pending.
func InsertHostCmdIfAbsent(ctx context.Context, db *database.DB, hostID, command string, persistent bool, timeoutSec int, setBy string) (bool, error) {
	var by *string
	if setBy != "" {
		by = &setBy
	}
	n, err := db.Exec(ctx,
		`INSERT INTO `+tableHostCmd+` (host_id, command, persistent, timeout_s, set_by)
		 VALUES ($1, $2, $3, $4, $5) ON CONFLICT (host_id) DO NOTHING`,
		hostID, command, persistent, NormalizeTimeout(timeoutSec), by)
	return n > 0, err
}

// DeleteHostCmd removes the pending command; reports whether one existed.
func DeleteHostCmd(ctx context.Context, db *database.DB, hostID string) (bool, error) {
	n, err := db.Exec(ctx, `DELETE FROM `+tableHostCmd+` WHERE host_id = $1`, hostID)
	return n > 0, err
}

// GetRunCmd returns the command bound to a patch run, or nil.
func GetRunCmd(ctx context.Context, db *database.DB, runID string) (*RunCmd, error) {
	var c RunCmd
	var setBy *string
	err := db.RawQueryRow(ctx,
		`SELECT patch_run_id, host_id, command, timeout_s, status, set_by, claimed_at FROM `+tableRunCmd+` WHERE patch_run_id = $1`,
		runID).Scan(&c.PatchRunID, &c.HostID, &c.Command, &c.TimeoutSec, &c.Status, &setBy, &c.ClaimedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if setBy != nil {
		c.SetBy = *setBy
	}
	return &c, nil
}

// HostInfo is the little we need from the upstream hosts table.
type HostInfo struct {
	ID            string
	AgentVersion  *string
	ApiID         string
	FriendlyName  string
	KernelVersion *string
}

const hostInfoCols = `id, agent_version, api_id, friendly_name, kernel_version`

func scanHostInfo(row pgx.Row, h *HostInfo) error {
	var apiID, name *string
	if err := row.Scan(&h.ID, &h.AgentVersion, &apiID, &name, &h.KernelVersion); err != nil {
		return err
	}
	if apiID != nil {
		h.ApiID = *apiID
	}
	if name != nil {
		h.FriendlyName = *name
	}
	return nil
}

// GetHostInfo reads id and agent_version from the upstream hosts table (read only).
func GetHostInfo(ctx context.Context, db *database.DB, hostID string) (*HostInfo, error) {
	var h HostInfo
	err := scanHostInfo(db.RawQueryRow(ctx, `SELECT `+hostInfoCols+` FROM hosts WHERE id = $1`, hostID), &h)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &h, nil
}

// ListHostInfos reads several hosts at once (read only).
func ListHostInfos(ctx context.Context, db *database.DB, hostIDs []string) (map[string]*HostInfo, error) {
	out := make(map[string]*HostInfo, len(hostIDs))
	if len(hostIDs) == 0 {
		return out, nil
	}
	rows, err := db.Raw(ctx, `SELECT `+hostInfoCols+` FROM hosts WHERE id = ANY($1)`, hostIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		h := &HostInfo{}
		if err := scanHostInfo(rows, h); err != nil {
			return nil, err
		}
		out[h.ID] = h
	}
	return out, rows.Err()
}

// ListHostCmds returns the pending commands for the given hosts.
func ListHostCmds(ctx context.Context, db *database.DB, hostIDs []string) (map[string]*HostCmd, error) {
	out := make(map[string]*HostCmd, len(hostIDs))
	if len(hostIDs) == 0 {
		return out, nil
	}
	rows, err := db.Raw(ctx, `SELECT `+hostCmdCols+` FROM `+tableHostCmd+` WHERE host_id = ANY($1)`, hostIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var c HostCmd
		var setBy *string
		if err := rows.Scan(&c.HostID, &c.Command, &c.Persistent, &c.TimeoutSec, &setBy, &c.CreatedAt, &c.UpdatedAt); err != nil {
			return nil, err
		}
		if setBy != nil {
			c.SetBy = *setBy
		}
		out[c.HostID] = &c
	}
	return out, rows.Err()
}
