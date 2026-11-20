package autopatch

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/PatchMon/PatchMon/server-source-code/internal/custompatch"
	"github.com/PatchMon/PatchMon/server-source-code/internal/database"
	"github.com/PatchMon/PatchMon/server-source-code/internal/db"
	"github.com/PatchMon/PatchMon/server-source-code/internal/pgtest"
	"github.com/PatchMon/PatchMon/server-source-code/internal/store"
	"github.com/hibiken/asynq"
)

func TestMain(m *testing.M) { os.Exit(pgtest.Main(m)) }

type fakeRuns struct {
	created   []string
	cancelled []string
	err       error
}

func (f *fakeRuns) CreateRun(_ context.Context, id, hostID, _, patchType string, _ *string, _ []string, _ *string, dryRun bool, _ *time.Time, _, _ *string, _ []byte, _ *store.CreateRunOpts) (string, error) {
	if f.err != nil {
		return "", f.err
	}
	if patchType != "patch_all" || dryRun {
		return "", errors.New("auto-patch must create plain patch_all runs")
	}
	f.created = append(f.created, hostID)
	return id, nil
}

func (f *fakeRuns) Cancel(_ context.Context, id, _ string) (int64, error) {
	f.cancelled = append(f.cancelled, id)
	return 1, nil
}

type fakePolicies struct{ delay time.Duration }

func (fakePolicies) ResolveEffectivePolicy(context.Context, string) (*db.PatchPolicy, error) {
	return nil, nil
}
func (p fakePolicies) ComputeRunAtWithMeta(*db.PatchPolicy, string) (time.Time, store.ScheduleMeta) {
	return time.Now().Add(p.delay), store.ScheduleMeta{Timezone: "UTC"}
}

type fakeQueue struct {
	tasks int
	err   error
}

func (f *fakeQueue) Enqueue(*asynq.Task, ...asynq.Option) (*asynq.TaskInfo, error) {
	if f.err != nil {
		return nil, f.err
	}
	f.tasks++
	return &asynq.TaskInfo{}, nil
}

type fakeConns map[string]bool

func (f fakeConns) IsConnected(apiID string) bool { return f[apiID] }

type fakeAudit struct{ events []string }

func (f *fakeAudit) Record(_ context.Context, e store.AuditEntry) error {
	f.events = append(f.events, e.Event)
	return nil
}

func setup(t *testing.T) (context.Context, *database.DB) {
	t.Helper()
	d := pgtest.Open(t)
	custompatch.SetDefaultDB(d)
	ctx := context.Background()
	if err := custompatch.EnsureSchema(ctx, d); err != nil {
		t.Fatal(err)
	}
	exec := func(q string, a ...any) {
		t.Helper()
		if _, err := d.Exec(ctx, q, a...); err != nil {
			t.Fatal(err)
		}
	}
	// The database is shared by the tests of this package: start clean.
	for _, tbl := range []string{"host_group_memberships", "host_packages", "packages", "hosts", "host_groups", "custom_pm_autopatch_group", "custom_pm_autopatch_log"} {
		exec("DELETE FROM " + tbl)
	}
	exec(`INSERT INTO host_groups (id, name, updated_at) VALUES ('g1','g1', now())`)
	exec(`INSERT INTO packages (id, name, updated_at) VALUES ('pk1','curl', now())`)
	for _, h := range []string{"on", "off"} {
		exec(`INSERT INTO hosts (id, friendly_name, os_type, os_version, updated_at, api_id, api_key) VALUES ($1,$1,'linux','x', now(), $2, $3)`, h, "api-"+h, "key-"+h)
		exec(`INSERT INTO host_group_memberships (id, host_id, host_group_id) VALUES ($1,$2,'g1')`, "m-"+h, h)
		exec(`INSERT INTO host_packages (id, host_id, package_id, current_version, available_version, needs_update) VALUES ($1,$2,'pk1','1','2',TRUE)`, "hp-"+h, h)
	}
	if err := custompatch.UpsertAutoGroup(ctx, d, "g1", true, 30, true, ""); err != nil {
		t.Fatal(err)
	}
	return ctx, d
}

func newRunner(d *database.DB, runs *fakeRuns, q *fakeQueue, conns fakeConns, audit *fakeAudit) *Runner {
	return &Runner{
		DB: d, Runs: runs, Policies: fakePolicies{}, Queue: q, Agents: conns, Audit: audit,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

func TestTick_CreatesRunOnlyForOnlineHostsAndOnlyOnce(t *testing.T) {
	ctx, d := setup(t)
	runs, q, audit := &fakeRuns{}, &fakeQueue{}, &fakeAudit{}
	r := newRunner(d, runs, q, fakeConns{"api-on": true}, audit)

	n, err := r.Tick(ctx)
	if err != nil || n != 1 || len(runs.created) != 1 || runs.created[0] != "on" || q.tasks != 1 {
		t.Fatalf("n=%d err=%v created=%v tasks=%d", n, err, runs.created, q.tasks)
	}
	if len(audit.events) != 1 || audit.events[0] != custompatch.EventAutoRun {
		t.Fatalf("audit: %v", audit.events)
	}
	// Same pending updates + cooldown: nothing more happens.
	n, _ = r.Tick(ctx)
	if n != 0 || len(runs.created) != 1 {
		t.Fatalf("second tick must not create runs, n=%d created=%v", n, runs.created)
	}
	// The offline host comes online and is picked up.
	r.Agents = fakeConns{"api-on": true, "api-off": true}
	n, _ = r.Tick(ctx)
	if n != 1 || runs.created[len(runs.created)-1] != "off" {
		t.Fatalf("offline host must be patched once online, n=%d created=%v", n, runs.created)
	}
}

func TestTick_ActiveRunIsNotAnError(t *testing.T) {
	ctx, d := setup(t)
	runs, q := &fakeRuns{err: store.ErrHostHasActivePatchRun}, &fakeQueue{}
	r := newRunner(d, runs, q, fakeConns{"api-on": true, "api-off": true}, &fakeAudit{})
	n, err := r.Tick(ctx)
	if err != nil || n != 0 || q.tasks != 0 {
		t.Fatalf("n=%d err=%v tasks=%d", n, err, q.tasks)
	}
	// Nothing was recorded, so the hosts stay candidates for the next scan.
	c, _ := custompatch.AutoCandidates(ctx, d, 0)
	if len(c) != 2 {
		t.Fatalf("hosts must stay candidates, got %d", len(c))
	}
}

func TestTick_EnqueueFailureCancelsTheRun(t *testing.T) {
	ctx, d := setup(t)
	runs, q := &fakeRuns{}, &fakeQueue{err: errors.New("redis down")}
	r := newRunner(d, runs, q, fakeConns{"api-on": true}, &fakeAudit{})
	n, _ := r.Tick(ctx)
	if n != 0 || len(runs.cancelled) != 1 {
		t.Fatalf("a run that could not be queued must be cancelled, n=%d cancelled=%v", n, runs.cancelled)
	}
	c, _ := custompatch.AutoCandidates(ctx, d, 0)
	if len(c) != 2 {
		t.Fatalf("failed attempt must not count as an automatic run, got %d candidates", len(c))
	}
}

func TestTick_LimitsRunsPerScan(t *testing.T) {
	ctx, d := setup(t)
	for i := 0; i < 8; i++ {
		id := string(rune('a'+i)) + "-bulk"
		if _, err := d.Exec(ctx, `INSERT INTO hosts (id, friendly_name, os_type, os_version, updated_at, api_id, api_key) VALUES ($1,$1,'linux','x', now(), $2, $3)`, id, "api-"+id, "key-"+id); err != nil {
			t.Fatal(err)
		}
		d.Exec(ctx, `INSERT INTO host_group_memberships (id, host_id, host_group_id) VALUES ($1,$2,'g1')`, "m-"+id, id)
		d.Exec(ctx, `INSERT INTO host_packages (id, host_id, package_id, current_version, available_version, needs_update) VALUES ($1,$2,'pk1','1','2',TRUE)`, "hp-"+id, id)
	}
	conns := fakeConns{}
	for i := 0; i < 8; i++ {
		conns["api-"+string(rune('a'+i))+"-bulk"] = true
	}
	conns["api-on"], conns["api-off"] = true, true
	runs := &fakeRuns{}
	r := newRunner(d, runs, &fakeQueue{}, conns, &fakeAudit{})
	n, _ := r.Tick(ctx)
	if n != maxPerTick || len(runs.created) != maxPerTick {
		t.Fatalf("expected %d runs in one scan, got %d", maxPerTick, n)
	}
}
