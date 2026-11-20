package custompatch

import (
	"context"
	"testing"

	"github.com/PatchMon/PatchMon/server-source-code/internal/database"
)

func TestNormalizeCooldown(t *testing.T) {
	cases := map[int]int{-1: DefaultCooldownMin, 0: DefaultCooldownMin, 1: MinCooldownMin, 30: 30, 99999: MaxCooldownMin}
	for in, want := range cases {
		if got := NormalizeCooldown(in); got != want {
			t.Errorf("NormalizeCooldown(%d)=%d want %d", in, got, want)
		}
	}
}

func addGroup(t *testing.T, ctx context.Context, db *database.DB, id string) {
	t.Helper()
	if _, err := db.Exec(ctx, `INSERT INTO host_groups (id, name, updated_at) VALUES ($1, $1, now())`, id); err != nil {
		t.Fatal(err)
	}
}

func addMember(t *testing.T, ctx context.Context, db *database.DB, hostID, groupID string) {
	t.Helper()
	if _, err := db.Exec(ctx, `INSERT INTO host_group_memberships (id, host_id, host_group_id) VALUES ($1, $2, $3)`, "m-"+hostID+"-"+groupID, hostID, groupID); err != nil {
		t.Fatal(err)
	}
}

// setUpdates replaces the pending updates of a host with the given package=version pairs.
func setUpdates(t *testing.T, ctx context.Context, db *database.DB, hostID string, pkgs map[string]string) {
	t.Helper()
	if _, err := db.Exec(ctx, `DELETE FROM host_packages WHERE host_id = $1`, hostID); err != nil {
		t.Fatal(err)
	}
	for name, ver := range pkgs {
		if _, err := db.Exec(ctx, `INSERT INTO packages (id, name, updated_at) VALUES ($1, $1, now()) ON CONFLICT DO NOTHING`, "pk-"+name); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(ctx, `INSERT INTO host_packages (id, host_id, package_id, current_version, available_version, needs_update)
			VALUES ($1, $2, $3, '1', $4, TRUE)`, "hp-"+hostID+"-"+name, hostID, "pk-"+name, ver); err != nil {
			t.Fatal(err)
		}
	}
}

func candidateIDs(t *testing.T, ctx context.Context, db *database.DB) map[string]AutoCandidate {
	t.Helper()
	c, err := AutoCandidates(ctx, db, 0)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]AutoCandidate{}
	for _, x := range c {
		out[x.HostID] = x
	}
	return out
}

func TestAutoGroups_DefaultsAndUpsert(t *testing.T) {
	ctx, db := newEnv(t)
	addGroup(t, ctx, db, "g-defaults")
	gs, err := ListAutoGroups(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	var found *AutoGroup
	for i := range gs {
		if gs[i].GroupID == "g-defaults" {
			found = &gs[i]
		}
	}
	if found == nil || found.Enabled || found.CooldownMin != DefaultCooldownMin || !found.ExcludePVE {
		t.Fatalf("defaults must be off/30/exclude: %+v", found)
	}
	if err := UpsertAutoGroup(ctx, db, "g-defaults", true, 5000, false, "u1"); err != nil {
		t.Fatal(err)
	}
	gs, _ = ListAutoGroups(ctx, db)
	for _, g := range gs {
		if g.GroupID == "g-defaults" && (!g.Enabled || g.CooldownMin != 5000 || g.ExcludePVE || g.SetBy != "u1") {
			t.Fatalf("not stored: %+v", g)
		}
	}
	if err := UpsertAutoGroup(ctx, db, "no-such-group", true, 30, true, ""); err != ErrNoSuchGroup {
		t.Fatalf("want ErrNoSuchGroup, got %v", err)
	}
}

func TestAutoCandidates_Selection(t *testing.T) {
	ctx, db := newEnv(t)
	addGroup(t, ctx, db, "g-on")
	addGroup(t, ctx, db, "g-off")
	if err := UpsertAutoGroup(ctx, db, "g-on", true, 30, true, ""); err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"c-on", "c-off", "c-noupd", "c-win", "c-pve"} {
		addHost(t, ctx, db, h, "2.1.9-custom.2")
	}
	if _, err := db.Exec(ctx, `UPDATE hosts SET os_type = 'windows' WHERE id = 'c-win'`); err != nil {
		t.Fatal(err)
	}
	addMember(t, ctx, db, "c-on", "g-on")
	addMember(t, ctx, db, "c-off", "g-off")
	addMember(t, ctx, db, "c-noupd", "g-on")
	addMember(t, ctx, db, "c-win", "g-on")
	addMember(t, ctx, db, "c-pve", "g-on")
	for _, h := range []string{"c-on", "c-off", "c-win", "c-pve"} {
		setUpdates(t, ctx, db, h, map[string]string{"curl": "2"})
	}
	// c-pve is a Proxmox node: package proxmox-ve is installed.
	if _, err := db.Exec(ctx, `INSERT INTO packages (id, name, updated_at) VALUES ('pk-proxmox-ve','proxmox-ve', now()) ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO host_packages (id, host_id, package_id, current_version, needs_update) VALUES ('hp-pve','c-pve','pk-proxmox-ve','1',FALSE)`); err != nil {
		t.Fatal(err)
	}

	got := candidateIDs(t, ctx, db)
	if _, ok := got["c-on"]; !ok {
		t.Fatal("host in enabled group with updates must be a candidate")
	}
	for _, h := range []string{"c-off", "c-noupd", "c-win", "c-pve"} {
		if _, ok := got[h]; ok {
			t.Errorf("%s must not be a candidate", h)
		}
	}
	// With node exclusion off, the Proxmox node becomes a candidate.
	if err := UpsertAutoGroup(ctx, db, "g-on", true, 30, false, ""); err != nil {
		t.Fatal(err)
	}
	if _, ok := candidateIDs(t, ctx, db)["c-pve"]; !ok {
		t.Error("c-pve must be a candidate when exclude_pve is off")
	}
}

func TestAutoCandidates_NoLoopOnSamePendingSet(t *testing.T) {
	ctx, db := newEnv(t)
	addGroup(t, ctx, db, "g-loop")
	if err := UpsertAutoGroup(ctx, db, "g-loop", true, MinCooldownMin, true, ""); err != nil {
		t.Fatal(err)
	}
	addHost(t, ctx, db, "l-1", "2.1.9-custom.2")
	addMember(t, ctx, db, "l-1", "g-loop")
	setUpdates(t, ctx, db, "l-1", map[string]string{"libfoo": "2"})

	c := candidateIDs(t, ctx, db)["l-1"]
	if c.Pending != 1 || c.Fingerprint == "" {
		t.Fatalf("candidate: %+v", c)
	}
	if err := RecordAutoRun(ctx, db, c, "run-l1"); err != nil {
		t.Fatal(err)
	}
	// Right after a run: blocked by cooldown.
	if _, ok := candidateIDs(t, ctx, db)["l-1"]; ok {
		t.Fatal("must wait for the cooldown")
	}
	// Cooldown over but the SAME updates are still pending (held back): no loop.
	if _, err := db.Exec(ctx, `UPDATE `+tableAutoLog+` SET created_at = now() - interval '2 hours' WHERE host_id = 'l-1'`); err != nil {
		t.Fatal(err)
	}
	if _, ok := candidateIDs(t, ctx, db)["l-1"]; ok {
		t.Fatal("same pending set must not trigger another run")
	}
	// A new package version appears: due again.
	setUpdates(t, ctx, db, "l-1", map[string]string{"libfoo": "2", "curl": "9"})
	if _, ok := candidateIDs(t, ctx, db)["l-1"]; !ok {
		t.Fatal("new updates must trigger a run after the cooldown")
	}
}

func TestAutoCandidates_PostPatchReportPending(t *testing.T) {
	ctx, db := newEnv(t)
	addGroup(t, ctx, db, "g-rep")
	if err := UpsertAutoGroup(ctx, db, "g-rep", true, 30, true, ""); err != nil {
		t.Fatal(err)
	}
	addHost(t, ctx, db, "r-1", "2.1.9-custom.2")
	addMember(t, ctx, db, "r-1", "g-rep")
	setUpdates(t, ctx, db, "r-1", map[string]string{"x": "1"})
	if _, ok := candidateIDs(t, ctx, db)["r-1"]; !ok {
		t.Fatal("expected candidate")
	}
	if _, err := db.Exec(ctx, `INSERT INTO patch_runs (id, host_id, job_id, patch_type, status, updated_at) VALUES ('pr-1','r-1','j','patch_all','completed', now())`); err == nil {
		if _, err := db.Exec(ctx, `UPDATE hosts SET awaiting_post_patch_report_run_id = 'pr-1' WHERE id = 'r-1'`); err != nil {
			t.Fatal(err)
		}
		if _, ok := candidateIDs(t, ctx, db)["r-1"]; ok {
			t.Fatal("host awaiting its post-patch report must be skipped")
		}
	}
}
