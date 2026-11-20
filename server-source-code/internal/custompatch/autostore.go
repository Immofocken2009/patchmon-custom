package custompatch

import (
	"context"
	"errors"
	"time"

	"github.com/PatchMon/PatchMon/server-source-code/internal/database"
	"github.com/jackc/pgx/v5"
)

// Auto-patch: per host group, patch a host as soon as its agent reports updates.

const (
	DefaultCooldownMin = 30
	MinCooldownMin     = 5
	MaxCooldownMin     = 10080

	EventAutoGroupSet = "custom_autopatch.group_set"
	EventAutoRun      = "custom_autopatch.run_created"
)

// NormalizeCooldown clamps the minimum spacing between two automatic runs of a host.
func NormalizeCooldown(m int) int {
	switch {
	case m <= 0:
		return DefaultCooldownMin
	case m < MinCooldownMin:
		return MinCooldownMin
	case m > MaxCooldownMin:
		return MaxCooldownMin
	}
	return m
}

// AutoGroup is one host group with its auto-patch settings (defaults: off).
type AutoGroup struct {
	GroupID     string     `json:"group_id"`
	Name        string     `json:"name"`
	Enabled     bool       `json:"enabled"`
	CooldownMin int        `json:"cooldown_min"`
	ExcludePVE  bool       `json:"exclude_pve"`
	Members     int        `json:"members"`
	WithUpdates int        `json:"with_updates"`
	UpdatedAt   *time.Time `json:"updated_at"`
	SetBy       string     `json:"set_by,omitempty"`
}

// ListAutoGroups returns every host group, with defaults for groups never configured.
func ListAutoGroups(ctx context.Context, db *database.DB) ([]AutoGroup, error) {
	rows, err := db.Raw(ctx, `
		SELECT g.id, g.name,
		       COALESCE(a.enabled, FALSE), COALESCE(a.cooldown_min, $1), COALESCE(a.exclude_pve, TRUE),
		       (SELECT count(*) FROM host_group_memberships m WHERE m.host_group_id = g.id),
		       (SELECT count(DISTINCT m.host_id) FROM host_group_memberships m
		          JOIN host_packages p ON p.host_id = m.host_id AND p.needs_update
		         WHERE m.host_group_id = g.id),
		       a.updated_at, a.set_by
		  FROM host_groups g
		  LEFT JOIN `+tableAutoGroup+` a ON a.group_id = g.id
		 ORDER BY g.name`, DefaultCooldownMin)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AutoGroup{}
	for rows.Next() {
		var g AutoGroup
		var setBy *string
		if err := rows.Scan(&g.GroupID, &g.Name, &g.Enabled, &g.CooldownMin, &g.ExcludePVE, &g.Members, &g.WithUpdates, &g.UpdatedAt, &setBy); err != nil {
			return nil, err
		}
		if setBy != nil {
			g.SetBy = *setBy
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// ErrNoSuchGroup is returned when the host group does not exist.
var ErrNoSuchGroup = errors.New("host group not found")

// UpsertAutoGroup stores the settings of one host group.
func UpsertAutoGroup(ctx context.Context, db *database.DB, groupID string, enabled bool, cooldownMin int, excludePVE bool, setBy string) error {
	var one int
	if err := db.RawQueryRow(ctx, `SELECT 1 FROM host_groups WHERE id = $1`, groupID).Scan(&one); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoSuchGroup
		}
		return err
	}
	var by any
	if setBy != "" {
		by = setBy
	}
	_, err := db.Exec(ctx, `
		INSERT INTO `+tableAutoGroup+` (group_id, enabled, cooldown_min, exclude_pve, set_by)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (group_id) DO UPDATE
		   SET enabled = EXCLUDED.enabled, cooldown_min = EXCLUDED.cooldown_min,
		       exclude_pve = EXCLUDED.exclude_pve, set_by = EXCLUDED.set_by, updated_at = now()`,
		groupID, enabled, NormalizeCooldown(cooldownMin), excludePVE, by)
	return err
}

// AutoCandidate is a host that should be patched now.
type AutoCandidate struct {
	HostID       string
	ApiID        string
	FriendlyName string
	GroupID      string
	Pending      int
	Fingerprint  string
}

// AutoCandidates lists hosts in enabled groups that report updates and are due.
//
// A host is due when ALL of these hold:
//   - its agent reported at least one update (host_packages.needs_update),
//   - it is active, not Windows, and no post-patch report is outstanding,
//   - it is not a Proxmox node while the group excludes nodes (package "proxmox-ve"),
//   - its last automatic run is older than the group cooldown, and
//   - the set of pending updates differs from the one the last automatic run
//     already tried (so updates that cannot be installed, e.g. held back, never
//     cause a patch loop; only NEW package versions trigger another run).
func AutoCandidates(ctx context.Context, db *database.DB, limit int) ([]AutoCandidate, error) {
	rows, err := db.Raw(ctx, `
		WITH pend AS (
		  SELECT host_id, count(*) AS n,
		         md5(string_agg(package_id || '=' || COALESCE(available_version, ''), ',' ORDER BY package_id)) AS fp
		    FROM host_packages WHERE needs_update GROUP BY host_id
		)
		SELECT DISTINCT ON (h.id) h.id, COALESCE(h.api_id, ''), h.friendly_name, g.group_id, pend.n, pend.fp
		  FROM hosts h
		  JOIN pend ON pend.host_id = h.id
		  JOIN host_group_memberships m ON m.host_id = h.id
		  JOIN `+tableAutoGroup+` g ON g.group_id = m.host_group_id AND g.enabled
		  LEFT JOIN LATERAL (
		        SELECT fingerprint, created_at FROM `+tableAutoLog+`
		         WHERE host_id = h.id ORDER BY created_at DESC LIMIT 1) last ON TRUE
		 WHERE h.status = 'active'
		   AND lower(h.os_type) NOT LIKE '%windows%'
		   AND h.awaiting_post_patch_report_run_id IS NULL
		   AND NOT (g.exclude_pve AND EXISTS (
		         SELECT 1 FROM host_packages hp JOIN packages pk ON pk.id = hp.package_id
		          WHERE hp.host_id = h.id AND pk.name = 'proxmox-ve'))
		   AND (last.created_at IS NULL
		        OR (last.fingerprint <> pend.fp
		            AND last.created_at <= now() - make_interval(mins => g.cooldown_min)))
		 ORDER BY h.id, g.cooldown_min`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AutoCandidate
	for rows.Next() {
		var c AutoCandidate
		if err := rows.Scan(&c.HostID, &c.ApiID, &c.FriendlyName, &c.GroupID, &c.Pending, &c.Fingerprint); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// RecordAutoRun remembers that an automatic run was created for the host.
func RecordAutoRun(ctx context.Context, db *database.DB, c AutoCandidate, runID string) error {
	_, err := db.Exec(ctx, `INSERT INTO `+tableAutoLog+` (host_id, group_id, run_id, fingerprint, pending)
		VALUES ($1, $2, $3, $4, $5)`, c.HostID, c.GroupID, runID, c.Fingerprint, c.Pending)
	return err
}
