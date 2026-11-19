package custompatch

import (
	"context"
	"os"
	"testing"

	"github.com/PatchMon/PatchMon/server-source-code/internal/database"
	"github.com/PatchMon/PatchMon/server-source-code/internal/pgtest"
)

func TestMain(m *testing.M) { os.Exit(pgtest.Main(m)) }

func newEnv(t *testing.T) (context.Context, *database.DB) {
	t.Helper()
	db := pgtest.Open(t)
	SetDefaultDB(db)
	ctx := context.Background()
	if err := EnsureSchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	// Idempotent: a second call must not fail.
	if err := EnsureSchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	return ctx, db
}

func addHost(t *testing.T, ctx context.Context, db *database.DB, id, agentVersion string) {
	t.Helper()
	_, err := db.Exec(ctx, `INSERT INTO hosts (id, friendly_name, os_type, os_version, updated_at, api_id, api_key, agent_version)
		VALUES ($1, $1, 'linux', 'x', now(), $2, $4, $3)`, id, "api-"+id, agentVersion, "key-"+id)
	if err != nil {
		t.Fatal(err)
	}
}

func msg() map[string]interface{} {
	return map[string]interface{}{"type": "run_patch", "patch_type": "patch_all"}
}

func TestDecorate_NoCommandLeavesMessageUntouched(t *testing.T) {
	ctx, db := newEnv(t)
	addHost(t, ctx, db, "h-none", "2.1.9-custom.1")
	m := msg()
	DecorateRunPatch(ctx, m, DispatchParams{HostID: "h-none", RunID: "r-none"}, nil)
	if _, ok := m[MessageField]; ok || len(m) != 2 {
		t.Fatalf("message must be untouched: %v", m)
	}
}

func TestDecorate_OneShotIsConsumedAndIdempotent(t *testing.T) {
	ctx, db := newEnv(t)
	addHost(t, ctx, db, "h-one", "2.1.9-custom.1")
	if _, err := UpsertHostCmd(ctx, db, "h-one", "systemctl restart hister", false, 120, "u1"); err != nil {
		t.Fatal(err)
	}
	m := msg()
	DecorateRunPatch(ctx, m, DispatchParams{HostID: "h-one", RunID: "r1"}, nil)
	spec, ok := m[MessageField].(map[string]interface{})
	if !ok || spec["cmd"] != "systemctl restart hister" || spec["timeout_s"] != 120 || spec["phase"] != "post" {
		t.Fatalf("unexpected spec: %v", m[MessageField])
	}
	if c, _ := GetHostCmd(ctx, db, "h-one"); c != nil {
		t.Fatal("one-shot command must be consumed")
	}
	run, _ := GetRunCmd(ctx, db, "r1")
	if run == nil || run.Status != StatusClaimed || run.SetBy != "u1" {
		t.Fatalf("run record: %+v", run)
	}
	// Re-dispatch of the same run resends the same command.
	m2 := msg()
	DecorateRunPatch(ctx, m2, DispatchParams{HostID: "h-one", RunID: "r1"}, nil)
	if s2, _ := m2[MessageField].(map[string]interface{}); s2 == nil || s2["cmd"] != "systemctl restart hister" {
		t.Fatalf("re-dispatch must resend: %v", m2)
	}
	// A different run gets nothing.
	m3 := msg()
	DecorateRunPatch(ctx, m3, DispatchParams{HostID: "h-one", RunID: "r2"}, nil)
	if _, ok := m3[MessageField]; ok {
		t.Fatal("next run must not carry a consumed command")
	}
}

func TestDecorate_PersistentIsKept(t *testing.T) {
	ctx, db := newEnv(t)
	addHost(t, ctx, db, "h-per", "2.1.9-custom.2")
	if _, err := UpsertHostCmd(ctx, db, "h-per", "true", true, 0, ""); err != nil {
		t.Fatal(err)
	}
	for _, run := range []string{"p1", "p2"} {
		m := msg()
		DecorateRunPatch(ctx, m, DispatchParams{HostID: "h-per", RunID: run}, nil)
		if _, ok := m[MessageField]; !ok {
			t.Fatalf("run %s must carry the persistent command", run)
		}
	}
	if c, _ := GetHostCmd(ctx, db, "h-per"); c == nil || c.TimeoutSec != DefaultTimeoutSec {
		t.Fatalf("persistent command must stay with default timeout: %+v", c)
	}
}

func TestDecorate_StockAgentIsSkippedNotConsumed(t *testing.T) {
	ctx, db := newEnv(t)
	addHost(t, ctx, db, "h-old", "2.1.8")
	if _, err := UpsertHostCmd(ctx, db, "h-old", "echo hi", false, 0, "u1"); err != nil {
		t.Fatal(err)
	}
	m := msg()
	DecorateRunPatch(ctx, m, DispatchParams{HostID: "h-old", RunID: "o1"}, nil)
	if _, ok := m[MessageField]; ok {
		t.Fatal("a stock agent must not be sent the command")
	}
	if c, _ := GetHostCmd(ctx, db, "h-old"); c == nil {
		t.Fatal("command must stay pending")
	}
	if run, _ := GetRunCmd(ctx, db, "o1"); run == nil || run.Status != StatusSkippedUnsupported {
		t.Fatalf("expected skipped record, got %+v", run)
	}
	// Agent gets updated, the same run is dispatched again: now it claims.
	if _, err := db.Exec(ctx, `UPDATE hosts SET agent_version = '2.1.9-custom.1' WHERE id = 'h-old'`); err != nil {
		t.Fatal(err)
	}
	m2 := msg()
	DecorateRunPatch(ctx, m2, DispatchParams{HostID: "h-old", RunID: "o1"}, nil)
	if _, ok := m2[MessageField]; !ok {
		t.Fatal("after the agent update the run must carry the command")
	}
	if run, _ := GetRunCmd(ctx, db, "o1"); run == nil || run.Status != StatusClaimed {
		t.Fatalf("expected claimed, got %+v", run)
	}
}

func TestDecorate_DryRunAndWindowsDoNotConsume(t *testing.T) {
	ctx, db := newEnv(t)
	addHost(t, ctx, db, "h-dry", "2.1.9-custom.1")
	if _, err := UpsertHostCmd(ctx, db, "h-dry", "echo hi", false, 0, ""); err != nil {
		t.Fatal(err)
	}
	m := msg()
	DecorateRunPatch(ctx, m, DispatchParams{HostID: "h-dry", RunID: "d1", DryRun: true}, nil)
	if m[MessageFieldDry] != true || m[MessageField] != nil {
		t.Fatalf("dry run: %v", m)
	}
	m2 := msg()
	DecorateRunPatch(ctx, m2, DispatchParams{HostID: "h-dry", RunID: "d2", Windows: true}, nil)
	if _, ok := m2[MessageField]; ok {
		t.Fatal("windows must never receive a command")
	}
	if c, _ := GetHostCmd(ctx, db, "h-dry"); c == nil {
		t.Fatal("command must stay pending after dry run / windows")
	}
}
